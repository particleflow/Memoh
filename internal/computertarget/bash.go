package computertarget

import (
	"encoding/base64"
	"fmt"
)

// bashScript wraps one foreground command: a fresh privileged Bash, stdin at
// EOF, at most 4096 output bytes, and the result as one JSON line. It always
// exits 0 so the caller can tell a result apart from a transport failure.
func bashScript(command string) string {
	body := base64.StdEncoding.EncodeToString([]byte(command))
	return fmt.Sprintf(`PATH="/usr/bin:$PATH"
set +e
set -o pipefail
case "$(command uname -s 2>/dev/null)" in
  MINGW*_NT-*|MSYS_NT-*) ;;
  *) printf '{"failure":"unsupported_bash_host"}\n'; exit 0 ;;
esac
for memoh_tool in base64 head cat; do
  if ! command -v "$memoh_tool" >/dev/null 2>&1; then
    printf '{"failure":"bash_tools_unavailable"}\n'; exit 0
  fi
done
memoh_body="$(printf '%%s' '%[1]s' | base64 --decode; printf '.')"
memoh_body="${memoh_body%%.}"
{
  "$BASH" --noprofile --norc -p -c "$memoh_body" </dev/null 2>&1 | {
    memoh_output="$(head -c 4096 | base64 -w 0)" || exit 125
    memoh_extra="$(head -c 1 | base64 -w 0)" || exit 125
    cat >/dev/null || exit 125
    memoh_truncated=false
    if [ -n "$memoh_extra" ]; then memoh_truncated=true; fi
    printf '{"output_base64":"%%s","truncated":%%s,' "$memoh_output" "$memoh_truncated"
  }
  memoh_codes=("${PIPESTATUS[@]}")
  if [ "${memoh_codes[1]}" -ne 0 ]; then printf '"exit_code":null}\n'; else printf '"exit_code":%%d}\n' "${memoh_codes[0]}"; fi
}
exit 0
`, body)
}
