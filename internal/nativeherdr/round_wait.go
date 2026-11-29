package nativeherdr

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/felinics/memoh/internal/computertarget"
	"github.com/felinics/memoh/internal/workspace/bridge"
)

func (e *Executor) waitRound(ctx context.Context, scope computertarget.Scope, target computertarget.Target, params map[string]any) (computertarget.Receipt, error) {
	client, info, err := e.resolve(ctx, scope, target)
	if err != nil {
		return computertarget.Receipt{}, err
	}
	if ctx.Err() != nil || info.DefaultWorkDir == "" {
		return computertarget.Receipt{}, computertarget.ErrUnavailable
	}
	input, err := json.Marshal(map[string]any{
		"script": roundWaitPowerShell,
		"params": map[string]any{
			"directory": params["directory"], "session_id": params["sessionId"], "prompt": params["prompt"],
			"after_line": params["afterLine"], "idle_already": params["idleAlready"],
			"prompt_idle_ms": params["promptIdleMs"], "idle_ms": params["idleMs"],
		},
	})
	if err != nil {
		return computertarget.Receipt{}, err
	}
	stdout, stderr, code, err := execProcess(ctx, client, info.DefaultWorkDir, -1, scriptCommand, input, bridge.ExecOptions{})
	if err != nil {
		return computertarget.Receipt{}, err
	}
	valid := json.Valid(stdout)
	if code != 0 {
		var evidence json.RawMessage
		if valid {
			evidence = stdout
		}
		raw, _ := json.Marshal(map[string]any{"exit_code": code, "evidence": evidence, "stderr_bytes": len(stderr)})
		return computertarget.Receipt{Execution: "rejected", Result: raw}, computertarget.ErrRejected
	}
	if !valid {
		return computertarget.Receipt{}, computertarget.ErrUnknown
	}
	return computertarget.Receipt{Execution: "accepted", Result: stdout}, nil
}

func (e *Executor) taskLocalDate(ctx context.Context, scope computertarget.Scope, target computertarget.Target) (computertarget.Receipt, error) {
	client, info, err := e.resolve(ctx, scope, target)
	if err != nil {
		return computertarget.Receipt{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()
	command := encodePowerShell(`[Console]::WriteLine([DateTime]::Now.ToString('yyyy-MM-dd',[Globalization.CultureInfo]::InvariantCulture))`)
	stdout, _, code, err := execProcess(ctx, client, info.DefaultWorkDir, 30, command, nil, bridge.ExecOptions{})
	if err != nil {
		return computertarget.Receipt{}, err
	}
	if code != 0 {
		return computertarget.Receipt{}, computertarget.ErrUnknown
	}
	raw, _ := json.Marshal(map[string]string{"date": strings.TrimSpace(string(stdout))})
	return computertarget.Receipt{Execution: "accepted", Result: raw}, nil
}

const roundWaitPowerShell = `$ProgressPreference='SilentlyContinue'
if (-not (Test-Path -LiteralPath $p.directory -PathType Container)) { '{"event":"error","reason":"session_dir_not_found"}'; exit 2 }
$pattern='*_'+$p.session_id+'.jsonl'
$watcher=[IO.FileSystemWatcher]::new($p.directory,$pattern)
$watcher.NotifyFilter=[IO.NotifyFilters]'FileName, LastWrite, Size'
$null=Register-ObjectEvent $watcher Created -SourceIdentifier round_created
$null=Register-ObjectEvent $watcher Changed -SourceIdentifier round_changed
$null=Register-ObjectEvent $watcher Error -SourceIdentifier round_error
$watcher.EnableRaisingEvents=$true
$clock=[Diagnostics.Stopwatch]::StartNew()
$lastChange=0
$promptSeen=$false
try {
  do {
    $file=Get-ChildItem -LiteralPath $p.directory -Filter $pattern -File | Select-Object -First 1
    if ($file) {
      $text=[IO.File]::ReadAllText($file.FullName,[Text.Encoding]::UTF8)
      $last=$text.LastIndexOf([char]10)
      if ($last -ge 0) {
        $lines=$text.Substring(0,$last).Split([char]10)
        $active=$false
        $parents=@{}
        $candidate=$null
        for ($i=0; $i -lt $lines.Count; $i++) {
          $r=ConvertFrom-Json -InputObject $lines[$i]
          if ($r.type -eq 'message' -and $r.message.role -eq 'user') {
            if ($active) { break }
            $active=@($r.message.content | Where-Object { $_.type -eq 'text' -and $_.text -ceq $p.prompt }).Count -ne 0
            if ($active) { $promptSeen=$true }
            if ($active -and $r.id) { $parents[$r.id]=$true }
          } elseif ($active -and $r.id -and $r.parentId -and $parents.ContainsKey($r.parentId)) {
            $parents[$r.id]=$true
            if ($i+1 -gt $p.after_line -and $r.type -eq 'message' -and $r.message.role -eq 'assistant' -and $r.message.stopReason -in 'stop','error','aborted','length') {
              $candidate=@{event='round_end';file=$file.Name;line=$i+1;stopReason=$r.message.stopReason}
            }
          }
        }
        if ($candidate) { $candidate | ConvertTo-Json -Compress; break }
      }
    }
    do {
      $now=$clock.ElapsedMilliseconds
      $wait=$null
      if (-not $p.idle_already) {
        $idleLimit=if ($promptSeen) { [long]$p.idle_ms } else { [long]$p.prompt_idle_ms }
        $idleWait=$idleLimit-($now-$lastChange)
        if ($idleWait -le 0) { @{event='idle';promptSeen=$promptSeen} | ConvertTo-Json -Compress; break }
        if ($null -eq $wait -or $idleWait -lt $wait) { $wait=$idleWait }
      }
      $event=if ($null -eq $wait) { Wait-Event } else { Wait-Event -Timeout ([Math]::Max(1,[int][Math]::Ceiling($wait/1000))) }
    } while (-not $event)
    if (-not $event) { break }
    Remove-Event -EventIdentifier $event.EventIdentifier
    if ($event.SourceIdentifier -eq 'round_error') { '{"event":"error","reason":"session_watch_error"}'; exit 2 }
    $lastChange=$clock.ElapsedMilliseconds
  } while ($true)
} finally {
  $watcher.EnableRaisingEvents=$false
  Unregister-Event -SourceIdentifier round_created
  Unregister-Event -SourceIdentifier round_changed
  Unregister-Event -SourceIdentifier round_error
  $watcher.Dispose()
}`
