package tools

import (
	"errors"
	"testing"

	"github.com/felinics/memoh/internal/toolcontext"
)

func TestWorkspaceOperationsRejectCrossComputerBeforeResolution(t *testing.T) {
	targets := &containerTestTargetProvider{resolvedInput: "untouched"}
	p := NewContainerProvider(nil, targets, nil, "")
	session := SessionContext{BotID: "bot", WorkspaceTargetID: "pc-one"}
	ctx := t.Context()
	check := func(result any, err error) {
		t.Helper()
		if result != nil || !errors.Is(err, toolcontext.ErrComputerScope) || targets.resolvedInput != "untouched" {
			t.Fatalf("unexpected result %v, error %v, resolver input %q", result, err, targets.resolvedInput)
		}
	}
	check(p.execRead(ctx, session, readArgs{TargetID: "pc-two", Path: "note"}))
	check(p.execWrite(ctx, session, writeArgs{TargetID: "pc-two", Path: "note"}))
	check(p.execExec(ctx, session, execArgs{TargetID: "pc-two", Command: "dir"}))
}
