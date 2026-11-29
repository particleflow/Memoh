package postgresstore

import (
	"context"

	"github.com/felinics/memoh/internal/db"
	dbstore "github.com/felinics/memoh/internal/db/store"
)

var _ dbstore.RuntimeTransferMountReader = (*Store)(nil)

func (s *Store) ReadRuntimeTransferMount(ctx context.Context, userID, botID, targetID string) (dbstore.BotRemoteRuntimeBindingRecord, error) {
	if _, err := db.ParseUUID(userID); err != nil {
		return dbstore.BotRemoteRuntimeBindingRecord{}, err
	}
	return s.GetMount(ctx, botID, targetID)
}
