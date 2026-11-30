package deliverymeta

import (
	"bytes"
	"strings"
	"testing"
)

func TestSelectionV1TokenSignVerify(t *testing.T) {
	task := Task{BotID: "bot", UserID: "user", SessionID: "session", TargetID: "target", RunID: "run<>&", OperationID: "op", Attempt: "attempt", Generation: "generation"}
	want := []byte(`{"identity":{"Attempt":"attempt","Binding":{"BotID":"bot","RunID":"run\u003c\u003e\u0026","SessionID":"session","TargetID":"target","UserID":"user"},"Generation":"generation","OperationID":"op"},"reference":{"content_hash":"hash","direction":"upload","mime":"text/x-\u0026","size_bytes":7,"version":1}}`)
	selection := SelectionV1(task, "upload", "hash", 7, "text/x-&")
	if !bytes.Equal(selection, want) {
		t.Fatalf("selection changed: %s", selection)
	}
	signer := NewUploadTokens("selection-v1-test-key")
	token := signer.Sign(selection)
	if !ValidUploadToken(token) || !signer.Verify(token, want) || signer.Sign(want) != token {
		t.Fatal("signed v1 selection did not verify")
	}
	changed := bytes.Clone(want)
	changed[0] ^= 1
	if signer.Verify(token, changed) || NewUploadTokens("other-key").Verify(token, want) || signer.Verify("mtr_"+strings.Repeat("!", 43), want) {
		t.Fatal("changed selection, key, or token was accepted")
	}
}
