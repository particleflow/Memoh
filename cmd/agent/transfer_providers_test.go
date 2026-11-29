package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/felinics/memoh/internal/computertarget"
	dbstore "github.com/felinics/memoh/internal/db/store"
	"github.com/felinics/memoh/internal/userruntime"
)

type transferProvisionStore struct {
	dbstore.RuntimeTransferStore
	record         dbstore.RuntimeTransferRecord
	reads, changes int
}

func (s *transferProvisionStore) ReadOwnedRuntimeTransfer(_ context.Context, runtime, owner string) (dbstore.RuntimeTransferRecord, error) {
	if runtime != s.record.RuntimeID || owner != s.record.UserID {
		return dbstore.RuntimeTransferRecord{}, errors.New("wrong runtime ownership")
	}
	s.reads++
	return s.record, nil
}

func (s *transferProvisionStore) ChangeRuntimeTransfer(_ context.Context, old, next dbstore.RuntimeTransferRecord) (bool, error) {
	s.changes++
	if old.CredentialID != "" || next.CredentialID == "" || next.Digest == "" || !next.ExpiresAt.IsZero() {
		return false, errors.New("not a first nonexpiring enrollment")
	}
	s.record = next
	return true, nil
}

func TestProvisionTransferCredentials(t *testing.T) {
	for _, name := range []string{"first", "existing", "disabled"} {
		t.Run(name, func(t *testing.T) {
			profile := computertarget.NativeHerdrProfile{InstanceID: "herdr-main", Session: "default", BashPath: `C:\Synthetic\Git\bin\bash.exe`, HerdrCLI: `C:\Synthetic\herdr.exe`, HerdrConfigRoot: `C:\Synthetic\herdr`, Agent: computertarget.AgentProfile{ExecutionMode: "pi-json-v1", Provider: "synthetic", Model: "fixture", ConfigDir: `C:\Synthetic\pi`}, Producer: computertarget.ProducerLocator{ProgramPath: `C:\Synthetic\producer.exe`, ConfigDir: `C:\Synthetic\config`, StateDir: `C:\Synthetic\state`}}
			raw, _ := json.Marshal(map[string]any{"herdr": profile})
			store := &transferProvisionStore{record: dbstore.RuntimeTransferRecord{UserID: uuid.NewString(), RuntimeID: uuid.NewString(), Provider: "memoh", Config: raw}}
			if name == "existing" {
				store.record.CredentialID = uuid.NewString()
			}
			credentials := userruntime.NewTransferCredentials(store, name != "disabled")
			enrollment, err := enrollTransferCredential(t.Context(), credentials, computertarget.Scope{UserID: store.record.UserID}, computertarget.Target{NativeRuntimeID: store.record.RuntimeID})
			switch name {
			case "first":
				if err != nil || store.reads != 2 || store.changes != 1 || !strings.HasPrefix(enrollment.Credential, "mft_"+store.record.CredentialID+".") {
					t.Fatalf("first enrollment error = %v, reads = %d, changes = %d", err, store.reads, store.changes)
				}
			case "existing":
				if err != nil || enrollment.Credential != "" || store.reads != 1 || store.changes != 0 {
					t.Fatalf("existing enrollment error = %v, reads = %d, changes = %d", err, store.reads, store.changes)
				}
			case "disabled":
				if !errors.Is(err, userruntime.ErrTransferUnavailable) || enrollment.Credential != "" || store.reads != 0 || store.changes != 0 {
					t.Fatalf("disabled enrollment error = %v, reads = %d, changes = %d", err, store.reads, store.changes)
				}
			}
		})
	}
}
