package store

import "context"

// RuntimeTransferMountReader reads the current runtime profile for a verified selection.
type RuntimeTransferMountReader interface {
	ReadRuntimeTransferMount(ctx context.Context, userID, botID, targetID string) (BotRemoteRuntimeBindingRecord, error)
}
