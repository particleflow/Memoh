package deliverymeta

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"regexp"
)

// SelectionV1 encodes the bytes carried by the transfer context header. Its
// fields, key order and default JSON escaping are part of the v1 wire format.
func SelectionV1(task Task, direction, hash string, size int64, mime string) []byte {
	selection := map[string]any{
		"identity": map[string]any{
			"Binding":     map[string]string{"BotID": task.BotID, "UserID": task.UserID, "SessionID": task.SessionID, "TargetID": task.TargetID, "RunID": task.RunID},
			"OperationID": task.OperationID, "Attempt": task.Attempt, "Generation": task.Generation,
		},
		"reference": map[string]any{"version": 1, "direction": direction, "content_hash": hash, "size_bytes": size, "mime": mime},
	}
	// The wire shape uses only strings, integers, and maps with string keys.
	raw, _ := json.Marshal(selection)
	return raw
}

var uploadTokenPattern = regexp.MustCompile(`^mtr_[A-Za-z0-9_-]{43}$`)

func ValidUploadToken(token string) bool { return uploadTokenPattern.MatchString(token) }

type UploadTokens struct{ key []byte }

func NewUploadTokens(signingSecret string) UploadTokens {
	key, _ := hkdf.Key(sha256.New, []byte(signingSecret), nil, "memoh/computer-transfers/v1", sha256.Size)
	return UploadTokens{key: key}
}

func (t UploadTokens) Sign(selection []byte) string {
	mac := hmac.New(sha256.New, t.key)
	_, _ = mac.Write(selection)
	return "mtr_" + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (t UploadTokens) Verify(token string, selection []byte) bool {
	return hmac.Equal([]byte(token), []byte(t.Sign(selection)))
}
