package transferclient

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"os"
)

const budgetJournalBytes = 64 << 10

type budgetRecord struct {
	Version int      `json:"version"`
	Base    [32]byte `json:"base"`
	Bytes   int64    `json:"bytes"`
}

// Replay the existing budget journal under the admission lock.
func (q *DiskQueue) openBudgetLocator(actual, want []byte) (bool, error) {
	var base struct {
		Version        int
		Revision, Path string
		Limits         QueueLimits
	}
	if len(actual) == 0 || json.Unmarshal(actual, &base) != nil {
		return false, nil // Existing initialization/corruption checks own this path.
	}
	if base.Version != 4 {
		if base.Version == 3 && !bytes.Equal(actual, want) {
			changed := base
			changed.Limits.Bytes = q.limits.Bytes
			encoded, _ := json.Marshal(changed)
			if bytes.Equal(encoded, want) {
				return true, ErrVersion
			}
		}
		return false, nil
	}
	encoded, err := json.Marshal(base)
	if err != nil || !bytes.Equal(encoded, actual) || base.Limits.Bytes < 1 || base.Limits.Bytes > 1<<40 {
		return true, ErrStore
	}
	oldBytes := base.Limits.Bytes
	oldLimits := base.Limits
	oldLimits.Bytes = q.limits.Bytes
	if oldLimits != q.limits {
		return true, ErrVersion
	}
	base.Version, base.Limits = 3, q.limits
	expected, _ := json.Marshal(base)
	if !bytes.Equal(expected, want) {
		return true, ErrVersion // Root/revision/other limits cannot change here.
	}
	base.Limits.Bytes = oldBytes
	original, _ := json.Marshal(base)
	if oldBytes > q.limits.Bytes {
		return true, ErrVersion
	}
	flags := os.O_RDONLY
	if !q.readOnly {
		flags = os.O_RDWR
	}
	journal, err := q.file("capacity-updates", flags, 0o600)
	if err != nil {
		return true, err
	}
	defer func() { _ = journal.Close() }()
	hash := sha256.Sum256(original)
	current := int64(0)
	_, err = readJournalFramesMode(journal, budgetJournalBytes, !q.readOnly, func(raw []byte) error {
		var r budgetRecord
		if json.Unmarshal(raw, &r) != nil || r.Version != 1 || r.Base != hash || r.Bytes > 1<<40 || current == 0 && r.Bytes != oldBytes || current != 0 && r.Bytes <= current {
			return ErrStore
		}
		current = r.Bytes
		return nil
	})
	if err != nil {
		return true, err
	}
	if current == 0 {
		return true, ErrStore
	}
	if q.limits.Bytes != current {
		return true, ErrVersion
	}
	q.budgetBase = oldBytes
	return true, nil
}
