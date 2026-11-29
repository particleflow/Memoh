package transferclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/felinics/memoh/internal/deliverymeta"
)

// ProducerAdmission decodes the bounded record, including its upload token.
// The record cannot override the resolved source root.
func ProducerAdmission(input io.Reader, revision string) (ConfiguredAction, deliverymeta.Closed, error) {
	raw, err := io.ReadAll(io.LimitReader(input, 16385))
	if err != nil || len(raw) > 16384 {
		return ConfiguredAction{}, deliverymeta.Closed{}, ErrInvalid
	}
	var closed deliverymeta.Closed
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&closed) != nil || decoder.Decode(new(any)) != io.EOF || !closed.Valid() || !validID(revision) {
		return ConfiguredAction{}, closed, ErrInvalid
	}
	return producerAction(closed, revision), closed, nil
}

func producerAction(closed deliverymeta.Closed, revision string) ConfiguredAction {
	t := closed.Task
	id := closed.DeliveryID()
	job := Job{Version: 1, DeliveryID: id, SnapshotID: id, BotID: t.BotID, OperationID: t.OperationID, LocatorRevision: revision, Phase: "queued", Spec: Spec{SizeBytes: closed.SizeBytes, SHA256: closed.SHA256, Mime: closed.Artifact.Mime}, UploadToken: closed.UploadToken, Task: DeviceTask{UserID: t.UserID, SessionID: t.SessionID, TargetID: t.TargetID, RunID: t.RunID, Attempt: t.Attempt, Generation: t.Generation}}
	return ConfiguredAction{Kind: "enqueue-upload", DeliveryID: id, Job: job, SourceRef: closed.Artifact.SourceRef}
}

func EnqueueProducer(ctx context.Context, getenv func(string) string, revision string, limits QueueLimits, input io.Reader, transport *http.Client, now time.Time) (QueueStatus, error) {
	action, closed, err := ProducerAdmission(input, revision)
	if err != nil {
		return QueueStatus{}, err
	}
	cfg, err := OpenHostConfig(getenv)
	if err != nil {
		return QueueStatus{}, err
	}
	defer func() { _ = cfg.Close() }()
	if cfg.sourcePath == "" || deliverymeta.RootHash(cfg.sourcePath) != closed.Task.RootHash {
		return QueueStatus{}, ErrBinding
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	q, err := OpenHerdrQueue(getenv, revision, limits)
	if err != nil {
		return QueueStatus{}, err
	}
	defer func() { _ = q.Close() }()
	status, err := q.enqueueConfigured(ctx, cfg, action, transport, now)
	// Preserve correlation even when capacity rejects admission before a journal
	// exists. This is metadata, never evidence that admission succeeded.
	if status.Job.DeliveryID == "" {
		status.Job = action.Job
	}
	return status, err
}

func AdvanceProducer(ctx context.Context, getenv func(string) string, revision string, limits QueueLimits, transport *http.Client, now time.Time) (QueueStatus, error) {
	q, err := OpenHerdrQueue(getenv, revision, limits)
	if err != nil {
		return QueueStatus{}, err
	}
	if err = q.ReclaimConfirmed(ctx); err != nil {
		_ = q.Close()
		return QueueStatus{}, err
	}
	id, err := q.nextDueMatching(now, configuredWork)
	_ = q.Close()
	if err != nil {
		return QueueStatus{}, err
	}
	return advanceProducerID(ctx, getenv, revision, limits, id, transport, now)
}

func advanceProducerID(ctx context.Context, getenv func(string) string, revision string, limits QueueLimits, id string, transport *http.Client, now time.Time) (QueueStatus, error) {
	return advanceProducerIDWithKind(ctx, getenv, revision, limits, id, "advance", transport, now)
}

func advanceProducerIDWithKind(ctx context.Context, getenv func(string) string, revision string, limits QueueLimits, id, kind string, transport *http.Client, now time.Time) (QueueStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var status QueueStatus
	for range 64 {
		var err error
		status, err = InvokeConfiguredHerdr(ctx, getenv, revision, limits, ConfiguredAction{Kind: kind, DeliveryID: id}, transport, now)
		if err != nil {
			if errors.Is(err, ErrAdmissionPending) {
				return status, nil
			}
			return status, err
		}
		if status.Associated || status.AssociationBlocked || status.Job.Phase == "blocked" || status.Job.Phase == "canceled" || status.Job.Phase == "create_unknown" || status.Job.NextAttempt.After(now) || status.AssociationDue.After(now) {
			return status, nil
		}
		if ctx.Err() != nil {
			return status, ctx.Err()
		}
		now = time.Now()
	}
	return status, nil
}
