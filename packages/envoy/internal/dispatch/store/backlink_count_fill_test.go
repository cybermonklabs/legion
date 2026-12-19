package store_test

import (
	"context"
	"log/slog"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The store's own TestTheBacklinkCountMigrationsApplyBesideWritesInBothLockOrders holds every
// stored count to Q after the count's fill, which runs in refs, and refs imports the store, so
// this package, which may import both, lends it the fill.
func init() {
	store.RequireBacklinkCountsAreQAfterTheFill = requireBacklinkCountsAreQAfterTheFill
}

// requireBacklinkCountsAreQAfterTheFill registers this build's count definition over database, as
// a server of this release registers it once it has migrated, runs the definition's fill until it
// ends and its worker until it settles, and then holds every stored count to Q for a reader who
// wrote nothing, for alice and for bob (refstest.RequireBacklinkCountsAreQ).
func requireBacklinkCountsAreQAfterTheFill(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	logger := slog.New(slog.DiscardHandler)
	identity := refs.NewBacklinkIdentity(database.Pool, "backlink-migrations", logger)
	if err := identity.Refresh(ctx); err != nil {
		t.Fatalf("register this build's count definition: %v", err)
	}
	definition, ok := identity.Current()
	if !ok {
		t.Fatal("this build's process registered no count definition over a database its own migrations brought up to date")
	}
	fillContext, stopFill := context.WithCancel(ctx)
	filled := make(chan struct{})
	go func() {
		defer close(filled)
		refs.RunBacklinkFill(fillContext, identity, 1)
	}()
	testwait.Eventually(t, "the fill of the count definition registered after the count's migrations to end", func() bool {
		var ended bool
		if err := database.Pool.QueryRow(ctx, `select fill_ended_at is not null from issue_backlink_count_definitions where id = $1`, definition.ID).Scan(&ended); err != nil {
			t.Fatalf("read the fill: %v", err)
		}
		return ended
	})
	stopFill()
	testwait.Receive(t, "the fill loop to stop", filled)
	worker := &refs.BacklinkWorker{Pool: database.Pool, Definition: definition.ID, Process: "backlink-migrations", Logger: logger}
	refstest.SettleBacklinks(t, database.Pool, func(ctx context.Context) error {
		_, err := worker.Pass(ctx)
		return err
	}, definition.ID)
	refstest.RequireBacklinkCountsAreQ(t, database.Pool, refstest.BacklinkReads[model.Actor]{
		Credential: refs.VisibilityArg,
		Stored: func(ctx context.Context, issue, definition string, who model.Actor) (int, bool, error) {
			read, err := refs.ReadStoredBacklinkCount(ctx, database.Pool, issue, definition, who)
			return read.Count, read.Stored, err
		},
	}, definition.ID, []model.Actor{{}, {Kind: "user", ID: "alice"}, {Kind: "user", ID: "bob"}})
}
