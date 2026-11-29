package application

import (
	"slices"
	"strings"

	"github.com/felinics/memoh/internal/agent/turn"
)

func normalizeAdmittedDiscussMessages(messages []turn.DiscussMessage) []turn.DiscussMessage {
	admitted := slices.Clone(messages)
	for i, message := range admitted {
		if strings.EqualFold(message.Role, "user") {
			if raw, changed := normalizeUserContentParts(message.RawContent); changed {
				admitted[i].RawContent = raw
			}
		}
	}
	return admitted
}
