package computertarget

import (
	"context"
	"testing"
)

func TestHerdrAlignAllBackgroundDispatchesStopWithServer(t *testing.T) {
	for _, kind := range []string{"pi"} {
		t.Run(kind, func(t *testing.T) {
			f := newBatchResumeRelayFixture(t)
			var calls []string
			f.service.SetNativeCaller(func(_ context.Context, _ Scope, target Target, method string, _ map[string]any) (Receipt, error) {
				calls = append(calls, method)
				if method != "status.server" {
					return Receipt{}, ErrUnknown
				}
				return fixtureReceipt(map[string]any{"execution": "accepted", "result": map[string]any{"running": false, "status": "not_running", "session": target.Session}}), nil
			})
			f.progress.Phase = ""
			_, err := f.service.SubmitBatch(t.Context(), request().Scope, "sample task", ".", "fixture", f.progress, func(BatchProgress) error { return nil })
			if err == nil || len(calls) != 1 || calls[0] != "status.server" {
				t.Fatalf("err=%v calls=%v; want no creation or input", err, calls)
			}
		})
	}
}
