package computertask

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/felinics/memoh/internal/computertarget"
	"github.com/felinics/memoh/internal/db"
	dbstore "github.com/felinics/memoh/internal/db/store"
	"github.com/felinics/memoh/internal/media"
	"github.com/felinics/memoh/internal/toolcontext"
)

type BatchChunk struct {
	Hash string `json:"hash"`
	Size int64  `json:"size"`
}
type BatchTransfer struct {
	Meta      computertarget.BatchFile `json:"meta"`
	Chunks    []BatchChunk             `json:"chunks"`
	Offset    int64                    `json:"offset"`
	ReadyHash string                   `json:"ready_hash,omitempty"`
}
type BatchDetails struct {
	DeliveryDirectory string                              `json:"delivery_directory,omitempty"`
	DeliveryEvidence  map[string]computertarget.BatchFile `json:"delivery_evidence,omitempty"`
	Rounds            []PiRound                           `json:"rounds,omitempty"`
	Progress          computertarget.BatchProgress        `json:"progress"`
	Receipt           *computertarget.BatchReceipt        `json:"receipt,omitempty"`
	Files             []BatchTransfer                     `json:"files,omitempty"`
	Result            *computertarget.PiJSONResult        `json:"result,omitempty"`
}

// storeBatchBytes verifies content-addressed readiness before recording a ref.
// Page bytes never enter conversation history or the operation JSON payload.
func (s *Service) storeBatchBytes(ctx context.Context, bot string, raw []byte) (string, error) {
	if s.assets == nil {
		return "", computertarget.ErrUnavailable
	}
	sum := sha256.Sum256(raw)
	want := hex.EncodeToString(sum[:])
	a, err := s.assets.Ingest(ctx, media.IngestInput{BotID: bot, Mime: "application/octet-stream", Reader: bytes.NewReader(raw), MaxBytes: int64(len(raw)) + 1, OriginalExt: ".bin"})
	if err != nil {
		return "", computertarget.ErrUnavailable
	}
	r, asset, err := s.assets.Open(ctx, bot, a.ContentHash)
	if err != nil {
		return "", computertarget.ErrUnavailable
	}
	defer func() { _ = r.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(r, int64(len(raw))+1))
	if err != nil || n != int64(len(raw)) || hex.EncodeToString(h.Sum(nil)) != want || asset.ContentHash != want || a.ContentHash != want {
		return "", computertarget.ErrUnknown
	}
	return want, nil
}

func (s *Service) finishBatchFile(ctx context.Context, bot string, f *BatchTransfer) error {
	// Only hashes/offsets are persisted. Reconstruct from verified cloud chunks,
	// bounded by the receipt limit, without refetching PC data after a restart.
	var data bytes.Buffer
	for _, chunk := range f.Chunks {
		r, asset, err := s.assets.Open(ctx, bot, chunk.Hash)
		if err != nil {
			return computertarget.ErrUnavailable
		}
		raw, readErr := io.ReadAll(io.LimitReader(r, chunk.Size+1))
		_ = r.Close()
		sum := sha256.Sum256(raw)
		if readErr != nil || int64(len(raw)) != chunk.Size || asset.ContentHash != chunk.Hash || hex.EncodeToString(sum[:]) != chunk.Hash {
			return computertarget.ErrUnknown
		}
		data.Write(raw)
		if int64(data.Len()) > f.Meta.Size {
			return computertarget.ErrUnknown
		}
	}
	sum := sha256.Sum256(data.Bytes())
	if int64(data.Len()) != f.Meta.Size || hex.EncodeToString(sum[:]) != f.Meta.Hash {
		return computertarget.ErrUnknown
	}
	hash, err := s.storeBatchBytes(ctx, bot, data.Bytes())
	if err != nil {
		return err
	}
	f.ReadyHash = hash
	return nil
}

func (s *Service) observeBatch(ctx context.Context, b toolcontext.ComputerBinding, r dbstore.ComputerOperationRecord, d Details) (Result, error) {
	return s.readBatch(ctx, b, r, d, false)
}

func (s *Service) readBatch(ctx context.Context, b toolcontext.ComputerBinding, r dbstore.ComputerOperationRecord, d Details, diagnostics bool) (Result, error) {
	batch := d.Batch
	if batch == nil {
		return Result{}, ErrInvalid
	}
	pinned := computertarget.PinRegistration(ctx, scope(b, r.TargetID), r.TargetFingerprint)
	readCtx, cancel := context.WithTimeout(pinned, 20*time.Second)
	defer cancel()
	trace := computertarget.BatchReadTraceFromContext(readCtx)
	if trace != nil {
		trace.OperationRunID = r.RunID
		started := time.Now()
		defer func() {
			trace.ReadElapsedMS = time.Since(started).Milliseconds()
			trace.DeadlineExceeded = errors.Is(readCtx.Err(), context.DeadlineExceeded)
			trace.Canceled = errors.Is(readCtx.Err(), context.Canceled)
		}()
	}
	save := func() error {
		if trace != nil && trace.SaveKind != "" {
			trace.ExpectedRevision = r.Revision
		}
		// Recheck grant and mapping after reading/ingesting, before returning
		// private data. A concurrent receipt writer loses CAS; it cannot release
		// another operation or advance this operation's offsets silently.
		if _, _, err := s.load(ctx, b, r.ID); err != nil {
			if trace != nil && trace.SaveKind != "" {
				trace.Reason = "reader_authorization_recheck_failed"
				trace.SaveErrorClass = "authorization_recheck"
			}
			return err
		}
		r.Details, _ = json.Marshal(d)
		next, err := s.store.SaveComputerOperation(ctx, r)
		if err != nil {
			if trace != nil && trace.SaveKind != "" {
				trace.Reason = "reader_save_failed"
				trace.SaveErrorClass = "other"
				switch {
				case errors.Is(err, db.ErrNotFound):
					trace.SaveErrorClass = "no_matching_row"
				case errors.Is(err, context.DeadlineExceeded):
					trace.SaveErrorClass = "deadline"
				case errors.Is(err, context.Canceled):
					trace.SaveErrorClass = "canceled"
				}
			}
			return computertarget.ErrUnknown
		}
		r = next
		return nil
	}
	readPage := func(file computertarget.BatchFile, offset int64) ([]byte, error) {
		return s.relay.ReadBatchPage(readCtx, scope(b, r.TargetID), batch.Progress, *batch.Receipt, file, offset)
	}
	if batch.Receipt == nil {
		receipt, err := s.relay.ObserveBatch(readCtx, scope(b, r.TargetID), batch.Progress)
		if err != nil {
			if errors.Is(err, computertarget.ErrUnknown) {
				return result(r, d), err
			}
			return Result{}, err
		}
		if receipt == nil {
			return result(r, d), nil
		}
		batch.Receipt = receipt
		batch.Files = []BatchTransfer{{Meta: receipt.Stdout}, {Meta: receipt.Stderr}}
		// The exact invocation has exited. This releases only its own durable
		// slot, including on failure, without claiming Pi/AI success or retrying.
		r.State = "completed"
		d.Phase = "pi_exited_output_pending"
		if batch.Progress.CompletionVersion == computertarget.BatchCompletionVersion {
			d.Phase = "pi_exited_result_pending"
		}
		d.ExitCode = &receipt.ExitCode
		if err := save(); err != nil {
			return Result{}, err
		}
	}
	if batch.Progress.CompletionVersion == computertarget.BatchCompletionVersion && !diagnostics {
		if batch.Result != nil {
			return result(r, d), nil
		}
	}
	// Release the invocation slot, but do not claim AI success or expose refs.
	for _, f := range batch.Files {
		if f.Meta.Size > 64<<20 {
			if diagnostics {
				return result(r, d), computertarget.ErrUnsupported // never overwrite a known Pi outcome
			}
			batch.Result = &computertarget.PiJSONResult{Outcome: "output_limit"}
			d.Phase = "pi_output_limit"
			if err := save(); err != nil {
				return Result{}, err
			}
			s.reportTerminalOutcome(ctx, r, d)
			return result(r, d), nil
		}
	}
	if batch.Result != nil && !diagnostics {
		return result(r, d), nil
	}
	if s.assets == nil {
		return result(r, d), computertarget.ErrUnavailable
	}
	pages := 0
	for i := range batch.Files {
		f := &batch.Files[i]
		for f.Offset < f.Meta.Size && pages < 16 {
			if readCtx.Err() != nil {
				return result(r, d), nil
			}
			raw, err := readPage(f.Meta, f.Offset)
			if err != nil {
				if errors.Is(err, computertarget.ErrUnknown) {
					return result(r, d), err
				}
				return Result{}, err
			}
			hash, err := s.storeBatchBytes(ctx, b.BotID, raw)
			if err != nil {
				return Result{}, err
			}
			f.Chunks = append(f.Chunks, BatchChunk{Hash: hash, Size: int64(len(raw))})
			f.Offset += int64(len(raw))
			pages++
			if err := save(); err != nil {
				return Result{}, err
			}
		}
		if f.Offset != f.Meta.Size {
			return result(r, d), nil
		}
		if f.ReadyHash == "" && f.Meta.Size > 0 {
			if err := s.finishBatchFile(ctx, b.BotID, f); err != nil {
				return Result{}, err
			}
			if err := save(); err != nil {
				return Result{}, err
			}
		}
	}
	return result(r, d), nil // optional logs cannot decide or change the Pi result
}
