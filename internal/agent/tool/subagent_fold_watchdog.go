package tools

import (
	"context"
	"time"
)

// keepFoldAlive covers synchronous compaction, which emits no stream events.
func (w *SubagentWatchdog) keepFoldAlive(ctx context.Context) func() {
	ctx, cancel := context.WithCancel(ctx)
	w.Touch()
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(max(time.Nanosecond, min(30*time.Second, w.timeout/3)))
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				w.Touch()
			}
		}
	}()
	return func() { cancel(); <-done; w.Touch() }
}

// SetWatchdogTimeout overrides the default inactivity window.
func (p *SpawnProvider) SetWatchdogTimeout(timeout time.Duration) { p.watchdogTimeout = timeout }
