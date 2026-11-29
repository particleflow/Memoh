package tools

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/felinics/memoh/internal/computertarget"
	"github.com/felinics/memoh/internal/hooks"
	"github.com/felinics/memoh/internal/toolcontext"
	"github.com/felinics/memoh/internal/workspace/bridge"
)

// PC conversations cannot cross computers, even without a bound directory.
// Native conversations may use Bot-authorized PCs; workdirPathForTarget keeps
// their native directory from leaking into a different machine's path base.
func ensureWorkdirPinnedTarget(session SessionContext, requestedTargetID string) error {
	requested := strings.TrimSpace(requestedTargetID)
	pinned := strings.TrimSpace(session.WorkspaceTargetID)
	if requested != "" && sessionUsesRemoteWorkspaceTarget(session) && !strings.EqualFold(pinned, requested) {
		return toolcontext.ErrComputerScope
	}
	if requested != "" && pinned == "" && sessionIsWorkdirBound(session) {
		return errors.New("this chat has a fixed working directory, which pins its execution location; omit target_id")
	}
	return nil
}

func (p *ContainerProvider) readWorkspaceMedia(ctx, opCtx context.Context, session SessionContext, client *bridge.Client, rawPath, filePath string, probe []byte, reader io.Reader) (any, bool, error) {
	// Video before the generic binary probe: the read tool does not decode
	// video, it returns a reference (mime, size, content hash) the model can
	// hand to a specialist bot. Delegating is the model's decision, not ours.
	if videoMime, isVideo, videoErr := readVideoContentType(probe, filePath); isVideo || videoErr != nil {
		if videoErr != nil {
			return nil, true, videoErr
		}
		result, err := readVideoReference(opCtx, client, strings.TrimSpace(rawPath), filePath, videoMime)
		return result, true, err
	}
	// Office containers before the generic binary probe: xlsx/docx are zip
	// binaries the image lane rejects; parse them into plain text instead.
	if officeKind, ok := readOfficeContentType(probe, filePath); ok {
		data, readErr := readAllAfterProbe(reader, probe)
		if readErr != nil {
			return nil, true, readErr
		}
		result, err := readOfficeResult(filePath, officeKind, data)
		return result, true, err
	}
	// Audio before the generic binary probe: an mp3 may carry no NUL byte in
	// its first 8KB, and audio needs its own content-scaled budget rather than
	// the image lane. The probe stream stays for the deferred close; the audio
	// branch re-opens the file under its own context.
	if audioMime, ok := readAudioContentType(probe, filePath); ok {
		result, err := p.execReadAudio(ctx, client, filePath, audioMime, session)
		return result, true, err
	}
	return nil, false, nil
}

func (p *ContainerProvider) execComputerTarget(ctx context.Context, session SessionContext, args execArgs, target resolvedToolTarget, hookWorkspace hooks.WorkspaceInfo, command, workDir string, timeout int32) (any, error) {
	if args.RunInBackground || args.BackgroundMode != "" || args.MaxDurationSeconds != nil {
		return nil, computertarget.ErrUnsupported
	}
	if timeout > 300 {
		timeout = 300
	}
	return p.execWithWorkspaceHooks(ctx, session, hookWorkspace, command, workDir, timeout, false, func() (any, error) {
		result, err := target.execute(ctx, computertarget.Request{Scope: computertarget.Scope{UserID: session.UserID}, Command: command, WorkDir: workDir, Timeout: time.Duration(timeout) * time.Second})
		if err != nil && result.State == "not_started" {
			return nil, err
		}
		// Preserve uncertain receipts instead of converting them into a
		// generic retryable tool failure or fabricating an exit code.
		if err != nil {
			return map[string]any{"result": result, "error": "The command outcome is uncertain or rejected. Inspect the retained Windows workspace before retrying; stopping the wait does not terminate the command."}, nil
		}
		return result, nil
	})
}
