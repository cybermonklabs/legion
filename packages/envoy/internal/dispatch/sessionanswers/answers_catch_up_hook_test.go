package sessionanswers

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func init() {
	catchUpRecipients = func(ctx context.Context, db *store.Store) error {
		_, err := db.CatchUpRecipients(ctx, model.PersonWordsEventTypesSQL)
		return err
	}
}
