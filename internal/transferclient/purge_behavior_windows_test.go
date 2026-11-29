//go:build windows

package transferclient

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestWindowsConfigurationAcceptsInheritedUserAccess(t *testing.T) {
	parent := nativeFixtureRoot(t, true)
	config := filepath.Join(parent, "config")
	if err := os.Mkdir(config, 0o700); err != nil {
		t.Fatal(err)
	}
	source := nativeFixtureRoot(t, false)
	path := filepath.Join(config, "transfer.json")
	wire, err := json.Marshal(hostConfigWire{Version: 1, Origin: "https://fixture.invalid", SourceRoot: source})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, wire, 0o600); err != nil {
		t.Fatal(err)
	}
	getenv := func(string) string { return config }
	for range 2 {
		if err := os.WriteFile(path, append(wire, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := OpenHostConfig(getenv)
		if err != nil {
			t.Fatal(err)
		}
		_ = cfg.Close()
	}
}
