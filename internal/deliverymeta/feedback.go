package deliverymeta

import "path"

// AttemptDirectory is the existing layout shared by execution receipt writers
// and readers. It adds no root/configuration.
func AttemptDirectory(attempt string) (string, bool) {
	if !hex32.MatchString(attempt) {
		return "", false
	}
	return path.Join(".memoh-computer", "attempts", attempt), true
}
