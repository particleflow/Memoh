package computertarget

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/felinics/memoh/internal/deliverymeta"
)

func taskInputProgress(t *testing.T, root string, data []byte) BatchProgress {
	t.Helper()
	p := batchFixtureProgress()
	sum := sha256.Sum256(data)
	p.Inputs = &deliverymeta.InputPlan{Version: 1, Task: deliverymeta.Task{OperationID: uuid.NewString(), BotID: uuid.NewString(), UserID: uuid.NewString(), SessionID: uuid.NewString(), TargetID: uuid.NewString(), RunID: "synthetic-input-run", Attempt: p.Attempt, Generation: p.Generation, RootHash: deliverymeta.RootHash(root)}, Files: []deliverymeta.Input{{ContentHash: hex.EncodeToString(sum[:]), SizeBytes: int64(len(data)), Mime: "application/octet-stream"}}}
	return p
}

func TestTaskInputDestinationKeepsRegisteredWindowsRoot(t *testing.T) {
	for _, root := range []string{`C:\Approved task root`, `\\synthetic-nas\workspace\computer`} {
		p := taskInputProgress(t, root, []byte("root-bound"))
		p.Inputs.Version = 2
		got, err := TaskInputDirectory(Target{WorkDir: root}, *p.Inputs)
		if err != nil || got != root+`\inputs\`+p.Attempt {
			t.Fatal("input escaped/rewrote registered root", got, err)
		}
		p.Inputs.Task.RootHash = strings.Repeat("0", 64)
		if _, err := TaskInputDirectory(Target{WorkDir: root}, *p.Inputs); err == nil {
			t.Fatal("wrong original root accepted")
		}
	}
}
