package outbox

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RecipientsCatchUpInterval is the period of the recipients' catch-up tick (RunRecipientsCatchUp).
const RecipientsCatchUpInterval = 5 * time.Second

// RunRecipientsCatchUp runs a pass of the recipients' catch-up (store.CatchUpRecipients) on db
// every interval until ctx ends, the first one interval after it starts, so the boot's own pass
// is the only one before the process serves. Each pass reads only what was published above the
// cursor, or above the end of the process's previous read while no cursor exists, and the
// unpublished events that already hold a session subject: so an event a process of the build
// before this one publishes, while it holds the outbox, after a rollback and a roll forward, or
// from a process the live list no longer shows, gets its rows by the first tick after every
// transaction open at its publish has ended. A pass logs one line where it wrote rows or a hidden
// transaction start kept its cursor waiting, and one where it failed, after which the next tick
// tries again; the store logs an event it skipped.
func RunRecipientsCatchUp(ctx context.Context, db *store.Store, interval time.Duration) {
	ticks := time.NewTicker(interval)
	defer ticks.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks.C:
		}
		pass, err := db.CatchUpRecipients(ctx, model.PersonWordsEventTypesSQL)
		switch {
		case err != nil:
			if ctx.Err() == nil {
				slog.Warn("dispatch: a tick of the recipients' catch-up pass failed", "error", err)
			}
		case pass.Written > 0 || pass.Hidden:
			slog.Info("dispatch: a tick of the recipients' catch-up pass wrote rows or waits on a hidden start",
				"events", pass.Read, "rows", pass.Written, "cursor_waits", pass.Hidden)
		}
	}
}
