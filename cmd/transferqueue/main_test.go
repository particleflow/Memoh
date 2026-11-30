package main

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func TestAdmissionMetadataDeadlineAndBounds(t *testing.T) {
	r, w := io.Pipe()
	defer func() { _ = r.Close(); _ = w.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := readBoundedProducer(ctx, r); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("blocked stdin escaped finite budget", err)
	}
	if _, err := readBoundedProducer(t.Context(), strings.NewReader(strings.Repeat("x", 16385))); err == nil {
		t.Fatal("oversized metadata accepted")
	}
}
