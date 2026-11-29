package application

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestNormalizeUserContentPartsAtPersistence(t *testing.T) {
	t.Parallel()
	const mixed = `[{"type":"custom","n":2},{"type":"image","image":"!"},{"type":"image","image":"data:image/jpeg;base64,YQ=="}]`
	const reference = `<attachment content_hash="ca978112ca1bbdcafac231b39a23dc4da786eff8147c4e72b9807785afee48bb" mime="image/jpeg" size="1"/>`
	for _, tc := range []struct {
		name  string
		input string
		want  []map[string]any
	}{
		{"mixed", mixed, []map[string]any{{"type": "custom", "n": float64(2)}, {"type": "text", "text": reference}}},
		{"only invalid image", `[{"type":"image"}]`, []map[string]any{{"type": "text", "text": "[User sent an attachment]"}}},
		{"no image", `[{"type":"text","text":"hello"}]`, nil},
		{"empty array", `[]`, nil},
		{"invalid json", `[`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, changed := normalizeUserContentParts(json.RawMessage(tc.input))
			if changed != (tc.want != nil) || (got == nil) != (tc.want == nil) {
				t.Fatalf("got (%s, %t), want (%v, %t)", got, changed, tc.want, tc.want != nil)
			}
			if changed {
				var parts []map[string]any
				if err := json.Unmarshal(got, &parts); err != nil || !reflect.DeepEqual(parts, tc.want) {
					t.Fatalf("parts = %s, want %v (decode error %v)", got, tc.want, err)
				}
			}
		})
	}
}
