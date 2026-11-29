package main

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/felinics/memoh/internal/transferclient"
)

func TestWriteStatusEnvelope(t *testing.T) {
	var output bytes.Buffer
	status := transferclient.QueueStatus{Registered: true}
	if code := writeStatus(&output, status, nil); code != 0 {
		t.Fatalf("writeStatus exit = %d", code)
	}
	var envelope map[string]any
	if err := json.Unmarshal(output.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope["registered"] != true {
		t.Fatalf("registered = %v, want true", envelope["registered"])
	}
	const removedKey = "feed" + "back_status"
	if _, present := envelope[removedKey]; present {
		t.Errorf("unexpected key %q", removedKey)
	}
}
