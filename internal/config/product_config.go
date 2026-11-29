package config

import (
	"strings"

	"github.com/felinics/memoh/internal/media"
)

type FilesConfig struct {
	// NetworkPolicy is distributed only by existing authenticated metadata GETs.
	NetworkPolicy *media.TransferNetworkPolicy `toml:"network_policy"`
	// DeviceTransfersEnabled mounts device-authenticated transfers after explicit setup.
	DeviceTransfersEnabled bool `toml:"device_transfers_enabled"`
	// OriginalsRoot keeps attachment originals outside disposable workspaces.
	// Empty preserves the legacy workspace-first storage behavior.
	// Load resolves a non-empty path against the process working directory.
	OriginalsRoot string `toml:"originals_root"`
	// MaxUploadBytes optionally bounds each HTTP attachment; zero admits any
	// single file up to the protocol ceiling instead of imposing a cap.
	MaxUploadBytes int64 `toml:"max_upload_bytes"`
}

// ModelCatalogSyncConfig identifies one existing provider to synchronize.
// ProviderID is a non-secret, stable provider UUID; empty disables discovery.
type ModelCatalogSyncConfig struct {
	ProviderID string `toml:"provider_id"`
}

const (
	EffortTieringModeActive = "active"
	EffortTieringModeOff    = "off"
)

// EffectiveEffortTieringMode normalizes the per-turn effort tiering rollout
// mode. Empty defaults to active; recognized is false when a non-empty value
// does not match active/off.
func (c AgentConfig) EffectiveEffortTieringMode() (mode string, recognized bool) {
	value := strings.TrimSpace(strings.ToLower(c.EffortTiering))
	switch value {
	case "":
		return EffortTieringModeActive, true
	case EffortTieringModeActive, EffortTieringModeOff:
		return value, true
	default:
		return EffortTieringModeActive, false
	}
}

// WorkspaceStorageConfig maps one existing NAS directory to its existing LAN
// share. Empty values disable computer storage; this does not mount a share.
type WorkspaceStorageConfig struct {
	Root      string `toml:"root"`
	ShareRoot string `toml:"share_root"`
}
