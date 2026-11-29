package computertarget

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/felinics/memoh/internal/deliverymeta"
)

func TestRoundDeliveryCredential(t *testing.T) {
	for _, name := range []string{"script", "error", "new-credential", "existing-credential", "revoke-error"} {
		t.Run(name, func(t *testing.T) {
			s, store, _ := serviceFixture(t)
			profile := syntheticNativeProfile()
			profile.Producer = ProducerLocator{ConfigDir: `C:\Fixture's\config`, StateDir: `C:\Fixture's\state`, ProgramPath: `C:\Fixture's\producer.exe`}
			store.record.RuntimeProviderConfig, _ = json.Marshal(map[string]any{"herdr": profile})
			scope := Scope{BotID: uuid.NewString(), UserID: uuid.NewString(), TargetID: uuid.NewString()}
			store.record.BotID, store.record.ID = scope.BotID, scope.TargetID
			s.permissions = permissionFunc(func(context.Context, string, string, string) (bool, error) { return true, nil })
			target, err := s.ResolveTarget(t.Context(), scope)
			if err != nil {
				t.Fatal(err)
			}
			p := batchFixtureProgress()
			plan := deliverymeta.Plan{Version: 2, Task: deliverymeta.Task{OperationID: uuid.NewString(), BotID: scope.BotID, UserID: scope.UserID, SessionID: uuid.NewString(), TargetID: scope.TargetID, RunID: "run", Attempt: p.Attempt, Generation: p.Generation, RootHash: deliverymeta.RootHash(target.WorkDir)}, Artifacts: []deliverymeta.Artifact{{SourceRef: "a/result.txt", Mime: "text/plain"}, {SourceRef: "a/notes.md", Mime: "text/plain"}, {SourceRef: "a/missing.md", Mime: "text/plain"}}}
			evidence := map[string]BatchFile{}
			for _, f := range plan.FilePlans()[:2] {
				evidence[f.DeliveryID()] = BatchFile{Hash: strings.Repeat("c", 64), Size: 9}
			}
			var scripts []string
			s.SetNativeCaller(func(_ context.Context, _ Scope, _ Target, method string, params map[string]any) (Receipt, error) {
				if method != "pi.round.enqueue-result" {
					t.Fatalf("unexpected method %q", method)
				}
				scripts = append(scripts, params["script"].(string))
				if name != "script" {
					return Receipt{}, ErrUnknown
				}
				return Receipt{Execution: "accepted", Result: json.RawMessage(`{}`)}, nil
			})
			denied := errors.New("enrollment failed")
			revokeError := errors.New("revocation failed")
			const credentialID = "fixture-credential-id"
			var revoked []string
			enrollments := 0
			s.SetTransferCredentialEnroller(func(_ context.Context, got Scope, endpoint Target) (string, string, func(context.Context, string) error, error) {
				enrollments++
				if got != scope || endpoint != target {
					t.Fatal("enrollment used another scope or runtime")
				}
				if name == "error" {
					return "", "", nil, denied
				}
				if name == "existing-credential" {
					return "", "", nil, nil
				}
				return "fixture's credential", credentialID, func(_ context.Context, id string) error {
					revoked = append(revoked, id)
					if name == "revoke-error" {
						return revokeError
					}
					return nil
				}, nil
			})
			err = s.AdvanceRoundDelivery(t.Context(), scope, &plan, evidence)
			if name == "error" {
				if !errors.Is(err, denied) || enrollments != 1 || len(scripts) != 0 {
					t.Fatalf("enrollment error = %v, enrollments = %d, calls = %d", err, enrollments, len(scripts))
				}
				return
			}
			if name != "script" {
				var wantRevoked []string
				if name != "existing-credential" {
					wantRevoked = []string{credentialID}
				}
				if !errors.Is(err, ErrUnknown) || errors.Is(err, revokeError) != (name == "revoke-error") || !slices.Equal(revoked, wantRevoked) || enrollments != 1 || len(scripts) != 1 {
					t.Fatalf("registration error = %v, revocations = %v, enrollments = %d, calls = %d", err, revoked, enrollments, len(scripts))
				}
				return
			}
			if err != nil || enrollments != 1 || len(scripts) != 1 || len(revoked) != 0 {
				t.Fatalf("registration error = %v, enrollments = %d, calls = %d", err, enrollments, len(scripts))
			}
			want := []string{
				`exec >/dev/null 2>&1`, `PATH="/usr/bin:$PATH"`, `set -e`,
				`export HERDR_PLUGIN_CONFIG_DIR='C:\Fixture'"'"'s\config' HERDR_PLUGIN_STATE_DIR='C:\Fixture'"'"'s\state'`,
				`umask 077`,
				`printf '%s' 'fixture'"'"'s credential' > "$(cygpath -u 'C:\Fixture'"'"'s\config')/device.credential.new"`,
				`mv -f "$(cygpath -u 'C:\Fixture'"'"'s\config')/device.credential.new" "$(cygpath -u 'C:\Fixture'"'"'s\config')/device.credential"`,
				`p="$(cygpath -u 'C:\Fixture'"'"'s\producer.exe')"`,
			}
			lines := strings.Split(strings.TrimSuffix(scripts[0], "\n"), "\n")
			if len(lines) != len(want)+2 || !slices.Equal(lines[:len(want)], want) {
				t.Fatal("credential setup and registration order or quoting changed")
			}
			for _, line := range lines[len(want):] {
				if !strings.HasSuffix(line, `' | base64 -d | "$p" -action enqueue-result`) {
					t.Fatal("expected one registration line per file with evidence")
				}
			}
		})
	}
}

func TestBatchProducerMaximumCountAndCommandBound(t *testing.T) {
	exerciseProducerCommandBound(t, 0)
}

func TestBatchProducerCompactCompletionCommandBound(t *testing.T) {
	exerciseProducerCommandBound(t, BatchCompletionVersion)
}

func exerciseProducerCommandBound(t *testing.T, completion int) {
	t.Helper()
	p := batchFixtureProgress()
	p.CompletionVersion = completion
	task := deliverymeta.Task{OperationID: uuid.NewString(), BotID: uuid.NewString(), UserID: uuid.NewString(), SessionID: uuid.NewString(), TargetID: uuid.NewString(), RunID: "fixture", Attempt: p.Attempt, Generation: p.Generation, RootHash: deliverymeta.RootHash(`C:\Synthetic`)}
	p.Producer = &deliverymeta.Plan{Version: 2, Task: task}
	for i := range deliverymeta.MaxArtifacts {
		p.Producer.Artifacts = append(p.Producer.Artifacts, deliverymeta.Artifact{SourceRef: fmt.Sprintf("file_%02d", i), Mime: "application/octet-stream"})
	}
	target := Target{NativeRuntimeID: uuid.NewString(), Producer: ProducerLocator{ProgramPath: `C:\Synthetic\producer.exe`, ConfigDir: `C:\Synthetic\producer-config`, StateDir: `C:\Synthetic\producer-state`}, WorkDir: `C:\Synthetic`, BashPath: `C:\Synthetic\Git\bin\bash.exe`, Agent: AgentProfile{Provider: "synthetic", Model: "synthetic"}}
	if err := ValidateBatchRequest(p, target, ".", "create declared results", target.Agent.Model); err != nil {
		t.Fatal("16 short declarations rejected", err)
	}
}
