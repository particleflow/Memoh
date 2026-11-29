package computertarget

import (
	"strings"

	"github.com/felinics/memoh/internal/deliverymeta"
)

// TaskInputDirectory derives a Windows destination from the selected immutable
// target root. A server-side NAS path is never interpreted as a PC path.
func TaskInputDirectory(target Target, p deliverymeta.InputPlan) (string, error) {
	if !p.Valid() || p.Task.RootHash != deliverymeta.RootHash(target.WorkDir) {
		return "", ErrUnsupported
	}
	if _, err := resolveWorkDir(target.WorkDir, "."); err != nil {
		return "", err
	}
	return strings.TrimRight(target.WorkDir, `\/`) + `\` + strings.ReplaceAll(p.Directory(), "/", `\`), nil
}
