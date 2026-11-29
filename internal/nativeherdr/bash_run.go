package nativeherdr

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"time"

	"github.com/felinics/memoh/internal/computertarget"
	"github.com/felinics/memoh/internal/workspace/bridge"
)

// The command line is a fixed launcher. The Bash path, working directory, and
// script travel only as stdin data.
const bashRunPowerShell = `$ErrorActionPreference='Stop'
try {
  [Console]::InputEncoding=[Text.UTF8Encoding]::new($false)
  $p=[Console]::In.ReadToEnd() | Microsoft.PowerShell.Utility\ConvertFrom-Json
  $s=[Diagnostics.ProcessStartInfo]::new()
  $s.FileName=[string]$p.executable
  $s.Arguments='--noprofile --norc -p -s'
  if ([string]$p.cwd -ne '') { $s.WorkingDirectory=[string]$p.cwd }
  $s.UseShellExecute=$false
  $s.CreateNoWindow=$true
  $s.RedirectStandardOutput=$true
  $s.RedirectStandardError=$true
  $s.RedirectStandardInput=$true
  $c=[Diagnostics.Process]::new()
  $c.StartInfo=$s
  [void]$c.Start()
  $o=$c.StandardOutput.BaseStream.CopyToAsync([Console]::OpenStandardOutput())
  $e=$c.StandardError.BaseStream.CopyToAsync([Console]::OpenStandardError())
  $script=[Text.Encoding]::UTF8.GetBytes([string]$p.script)
  $c.StandardInput.BaseStream.Write($script,0,$script.Length)
  $c.StandardInput.Close()
  $c.WaitForExit()
  [void]$o.GetAwaiter().GetResult()
  [void]$e.GetAwaiter().GetResult()
  exit $c.ExitCode
} catch {
  [Console]::Error.WriteLine('Bash transport failed')
  exit 125
}`

var bashRunCommand = encodePowerShell(bashRunPowerShell)

func (e *Executor) runBash(ctx context.Context, scope computertarget.Scope, target computertarget.Target, params map[string]any) (computertarget.Receipt, error) {
	bash, _ := params["bash"].(string)
	script, _ := params["script"].(string)
	cwd, _ := params["cwd"].(string)
	if !validWindowsPath(bash) || script == "" || strings.ContainsRune(script, '\x00') || (cwd != "" && !validWindowsPath(cwd)) {
		return computertarget.Receipt{}, computertarget.ErrUnsupported
	}
	timeout := int32(-1)
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining < time.Second {
			return computertarget.Receipt{}, computertarget.ErrUnavailable
		}
		timeout = int32(math.Ceil(remaining.Seconds()))
	}
	input, err := json.Marshal(map[string]string{"executable": bash, "script": script, "cwd": cwd})
	if err != nil || len(input) > maxCLIInput {
		return computertarget.Receipt{}, computertarget.ErrUnsupported
	}
	client, info, err := e.resolve(ctx, scope, target)
	if err != nil {
		return computertarget.Receipt{}, err
	}
	if client == nil || info.Backend != bridge.WorkspaceBackendRemote || (info.OS != "win32" && info.OS != "windows") || info.DefaultWorkDir == "" {
		return computertarget.Receipt{}, computertarget.ErrUnsupported
	}
	if ctx.Err() != nil {
		return computertarget.Receipt{}, computertarget.ErrUnavailable
	}
	stdout, stderr, exit, err := execProcess(ctx, client, info.DefaultWorkDir, timeout, bashRunCommand, input, launcherOptions())
	if err != nil {
		return computertarget.Receipt{}, computertarget.ErrUnknown
	}
	if exit != 0 {
		result, _ := json.Marshal(map[string]int{"exit_code": exit, "stderr_bytes": len(stderr)})
		return computertarget.Receipt{Execution: "rejected", Result: result}, computertarget.ErrRejected
	}
	result, _ := json.Marshal(map[string]string{"stdout": string(stdout)})
	return computertarget.Receipt{Execution: "accepted", Result: result}, nil
}
