package nativeherdr

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestHerdrAlignWaitReportsIdleWithoutPrompt(t *testing.T) {
	assertRoundWaitIdle(t, false, 600000)
}

func TestHerdrAlignWaitReportsIdleAfterPrompt(t *testing.T) {
	assertRoundWaitIdle(t, true, 1000)
}

func assertRoundWaitIdle(t *testing.T, promptSeen bool, idleMS int) {
	t.Helper()
	dir := t.TempDir()
	id := "11111111-1111-4111-8111-111111111111"
	prompt := "Read and execute the task file: C:\\Synthetic\\task.json"
	content := "{\"type\":\"session\"}\n{\"type\":\"model_change\"}\n"
	if promptSeen {
		user, err := json.Marshal(map[string]any{"type": "message", "id": "u", "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": prompt}}}})
		if err != nil {
			t.Fatal(err)
		}
		content += string(user) + "\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "fixture_"+id+".jsonl"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	config, _ := captureRoundWaitCommand(t, "pi.round.wait", nil)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "cmd.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd.exe /d /s /c "` + config.GetCommand() + `"`}
	input, _ := json.Marshal(map[string]any{"script": roundWaitPowerShell, "params": map[string]any{
		"directory": dir, "session_id": id, "prompt": prompt, "after_line": 0,
		"idle_already": false, "prompt_idle_ms": 1000, "idle_ms": idleMS,
	}})
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(string(input))
	out, err := cmd.Output()
	var got struct {
		Event      string `json:"event"`
		PromptSeen *bool  `json:"promptSeen"`
	}
	if err != nil || json.Unmarshal(out, &got) != nil || got.Event != "idle" || got.PromptSeen == nil || *got.PromptSeen != promptSeen {
		var stderr []byte
		if exit, ok := err.(*exec.ExitError); ok {
			stderr = exit.Stderr
		}
		t.Fatalf("want idle with promptSeen=%t: stdout=%q err=%v stderr=%s", promptSeen, out, err, strings.TrimSpace(string(stderr)))
	}
}

func TestHerdrAlignWaitFindsCompletedLineBeforeSubscription(t *testing.T) {
	dir := t.TempDir()
	id := "11111111-1111-4111-8111-111111111111"
	name := "fixture_" + id + ".jsonl"
	prompt := "Read and execute the task file: C:\\Synthetic\\雪.json"
	user, _ := json.Marshal(map[string]any{"type": "message", "id": "u", "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": prompt}}}})
	terminal := `{"type":"message","id":"a","parentId":"u","message":{"role":"assistant","stopReason":"stop"}}`
	if err := os.WriteFile(filepath.Join(dir, name), []byte(string(user)+"\n"+terminal+"\n"+`{"type":`), 0o600); err != nil {
		t.Fatal(err)
	}
	config, _ := captureRoundWaitCommand(t, "pi.round.wait", nil)
	cmd := exec.CommandContext(t.Context(), "cmd.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd.exe /d /s /c "` + config.GetCommand() + `"`}
	input, _ := json.Marshal(map[string]any{"script": roundWaitPowerShell, "params": map[string]any{"directory": dir, "session_id": id, "prompt": prompt, "after_line": 0, "idle_already": false}})
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(string(input))
	out, err := cmd.Output()
	var got struct {
		Event string `json:"event"`
		File  string `json:"file"`
		Line  int    `json:"line"`
	}
	if err != nil || json.Unmarshal(out, &got) != nil || got.Event != "round_end" || got.File != name || got.Line != 2 {
		var stderr []byte
		if exit, ok := err.(*exec.ExitError); ok {
			stderr = exit.Stderr
		}
		t.Fatalf("stdout=%q err=%v stderr=%s", out, err, strings.TrimSpace(string(stderr)))
	}
}
