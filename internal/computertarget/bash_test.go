package computertarget

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// runBashScript verifies the actual Bash script on Linux with a synthetic host check.
func runBashScript(t *testing.T, body string, simulateWindows bool) completion {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("Linux Bash semantics test; Windows launch acceptance is separate")
	}
	poison := filepath.Join(t.TempDir(), "bash-env")
	if err := os.WriteFile(poison, []byte("printf 'UNEXPECTED_PROFILE_OUTPUT\\n'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := bashScript(body)
	if simulateWindows {
		script = `command() {
  if [ "$1" = uname ]; then printf 'MINGW64_NT-SYNTHETIC\n'; else builtin command "$@"; fi
}
` + script
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	//nolint:gosec // Only fixed synthetic bodies from the test table reach this subprocess.
	cmd := exec.CommandContext(ctx, "/bin/bash", "--noprofile", "--norc", "-p", "-c", script)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C.UTF-8", "BASH_ENV=" + poison}
	return readBashScriptResult(t, cmd)
}

func readBashScriptResult(t *testing.T, cmd *exec.Cmd) completion {
	t.Helper()
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("Bash wrapper failed: %v, %q", err, output)
	}
	line, ending, found := strings.Cut(string(output), "\n")
	if !found || ending != "" {
		t.Fatalf("expected exactly one stdout line: %q", output)
	}
	result, err := parseCompletion(line)
	if err != nil {
		t.Fatalf("completion error: %v, stdout=%q", err, output)
	}
	return result
}

func TestBashScriptExecutionSemantics(t *testing.T) {
	for _, test := range []struct {
		name, body, output string
		exit               int
		truncated          bool
	}{
		{name: "normal_unicode", body: `printf 'MEMOH_NORMAL|%s|中文|✓\n' "$((6 * 7))"`, output: "MEMOH_NORMAL|42|中文|✓\n"},
		{name: "stderr_does_not_abort", body: `printf 'MEMOH_STDERR\n' >&2; printf 'MEMOH_AFTER\n'`, output: "MEMOH_STDERR\nMEMOH_AFTER\n"},
		{name: "nonzero", body: `printf 'MEMOH_NONZERO\n'; exit 7`, output: "MEMOH_NONZERO\n", exit: 7},
		{name: "drains_excess_without_sigpipe", body: `printf '%1000000s' ''`, output: strings.Repeat(" ", 4096), truncated: true},
		{name: "incomplete_utf8_suffix", body: `printf '%4095s' ''; printf '中文'`, output: strings.Repeat(" ", 4095), truncated: true},
		{name: "syntax_error_is_nonzero", body: `if`, exit: 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := runBashScript(t, test.body, true)
			if result.ExitCode == nil || *result.ExitCode != test.exit || result.Truncated != test.truncated || result.Failure != "" {
				t.Fatalf("result=%+v", result)
			}
			if test.name == "syntax_error_is_nonzero" {
				if !strings.Contains(result.Output, "syntax error") {
					t.Fatalf("missing diagnostic: %q", result.Output)
				}
			} else if result.Output != test.output {
				t.Fatalf("output=%q want=%q", result.Output, test.output)
			}
		})
	}
}

func TestBashHostGuardRejectsLinuxBeforeUserCommand(t *testing.T) {
	result := runBashScript(t, `printf 'MUST_NOT_RUN\n'`, false)
	if result.Failure != "unsupported_bash_host" || result.ExitCode != nil || result.Output != "" {
		t.Fatalf("result=%+v", result)
	}
}

func TestBashCompletionRejectsInvalidOutputAndExit(t *testing.T) {
	for _, payload := range []string{
		"", "not JSON",
		`{"output_base64":"%%%","exit_code":0}`,
		`{"output_base64":"/w==","exit_code":0,"truncated":true}`,
		`{"output_base64":"AA==","exit_code":0}`,
		`{"output_base64":"","exit_code":-1}`,
		`{"output_base64":"","exit_code":256}`,
		`{"output_base64":"","exit_code":null}`,
		`{"output_base64":"` + base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", 4097))) + `","exit_code":0}`,
		`{"failure":"unrecognized_failure"}`,
		`{"failure":"bash_tools_unavailable","exit_code":0}`,
	} {
		if _, err := parseCompletion(payload); !errors.Is(err, ErrUnknown) {
			t.Fatalf("accepted %s: %v", payload, err)
		}
	}
}

func TestBashScriptNeedsNoGitDirectoryOnPath(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("requires Git Bash on Windows")
	}
	bash, err := exec.LookPath("bash.exe")
	if err != nil || !filepath.IsAbs(bash) {
		t.Fatalf("cannot resolve absolute Bash executable: path=%q err=%v", bash, err)
	}
	cmd := exec.CommandContext(t.Context(), bash, "--noprofile", "--norc", "-c", bashScript("printf hi"))
	cmd.Env = append(os.Environ(), `PATH=C:\Windows\System32`, "BASH_ENV=")
	result := readBashScriptResult(t, cmd)
	if result.Output != "hi" || result.ExitCode == nil || *result.ExitCode != 0 || result.Truncated || result.Failure != "" {
		t.Fatalf("result=%+v", result)
	}
}
