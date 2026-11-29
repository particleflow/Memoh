package computertarget

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
)

func shellData(s string) string {
	return "$(printf '%s' '" + base64.StdEncoding.EncodeToString([]byte(s)) + "' | base64 --decode; printf '.')"
}

// launchBashScript shares the verified PowerShell-only launch boundary without
// the foreground wrapper's 4096-byte output truncation or shell interpretation.
func launchBashScript(script, bashPath string) string {
	encoded := base64.StdEncoding.EncodeToString([]byte(script))
	return fmt.Sprintf(`& { param([string]$memohBash) if ([IO.File]::Exists($memohBash)) { & $memohBash --noprofile --norc -p -c 'printf %%s %s | base64 --decode | /usr/bin/bash --noprofile --norc -p' } } '%s'`, encoded, strings.ReplaceAll(bashPath, "'", "''"))
}

func parseBatchReceipt(snapshot string, p BatchProgress) (*BatchReceipt, error) {
	start, end := "MEMOH_BATCH_"+p.Generation+":", ":END_BATCH_"+p.Generation
	var found *BatchReceipt
	for _, line := range strings.Split(strings.ReplaceAll(snapshot, "\r\n", "\n"), "\n") {
		if !strings.HasPrefix(line, start) || !strings.HasSuffix(line, end) {
			continue
		}
		if found != nil || len(line) > 16384 {
			return nil, ErrUnknown
		}
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSuffix(strings.TrimPrefix(line, start), end))
		if err != nil {
			return nil, ErrUnknown
		}
		var r BatchReceipt
		if json.Unmarshal(raw, &r) != nil || r.Validate(p) != nil {
			return nil, ErrUnknown
		}
		found = &r
	}
	return found, nil
}
