package application

import (
	"testing"

	toolapproval "github.com/felinics/memoh/internal/agent/decision/approval"
	"github.com/felinics/memoh/internal/inputsource"
)

// Pin current behavior when the approval responder and run requester differ.
func TestApprovalPinsCurrentRequesterAccount(t *testing.T) {
	t.Parallel()
	got := approvalRunConfigRequest(toolapproval.Request{}, ToolApprovalResponseInput{ActorUserID: "approver"}, "requester")
	if got.ActorAccountID != "requester" || got.UserID != "requester" {
		t.Fatalf("approval run config actor/user = %q/%q", got.ActorAccountID, got.UserID)
	}
}

func TestResumePinsCurrentUnknownSourceRejection(t *testing.T) {
	t.Parallel()
	for _, source := range []*inputsource.Source{nil, {Kind: inputsource.Unknown}} {
		data := resumeContext{Version: 4, ChatID: "bot", Query: "saved", ActorAccountID: "operator", InputSource: source}
		if data.resumable() {
			t.Fatalf("accepted v4 source %+v", source)
		}
	}
}
