package outbox

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func init() {
	catchUpRecipients = func(ctx context.Context, db *store.Store, opts catchUpOptions) (int64, int64, time.Time, bool, error) {
		setCatchUpOptions(db, opts)
		pass, err := db.CatchUpRecipients(ctx, model.PersonWordsEventTypesSQL)
		return pass.Read, pass.Written, pass.Bound, pass.Hidden, err
	}
	runRecipientsCatchUp = func(ctx context.Context, db *store.Store, interval time.Duration, opts catchUpOptions) {
		setCatchUpOptions(db, opts)
		RunRecipientsCatchUp(ctx, db, interval)
	}
}

// setCatchUpOptions sets opts on db's seams of the catch-up pass, each one opts leaves zero back to
// the store's own.
func setCatchUpOptions(db *store.Store, opts catchUpOptions) {
	db.RecipientsCatchUpBatch, db.RecipientsCatchUpMargin, db.RecipientsCatchUpAfterBatch = opts.Batch, opts.Margin, opts.AfterBatch
	db.RecipientsCatchUpAfterPass = nil
	if opts.AfterPass != nil {
		db.RecipientsCatchUpAfterPass = func(pass store.CatchUp) {
			opts.AfterPass(pass.Read, pass.Written, pass.Bound, pass.Hidden)
		}
	}
}
