package embedqueue

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAKeyFillGivesWayToTheEmbedder: the fill writes the windows of an item in the order of the table and the embedder in
// the order of their keys, so each can hold a row that the other waits for. The fill's limits for a lock and for its whole
// transaction lie under its deadlock_timeout, so it gives way before PostgreSQL ends one of the two. The embedder's session
// looks for a deadlock sooner than the fill's here, so a fill that waited longer would cost the embedder its commit.
func TestAKeyFillGivesWayToTheEmbedder(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	rows, _ := seedChangedDocument(t, database)
	for _, row := range rows {
		embedRowAs(t, database.Pool, row.kind, row.id, foreignIdentity)
		queueStoredWindow(t, database.Pool, row.kind, row.id)
	}
	deps, _ := takeTestQueue(t, Deps{Store: database, Embedder: &fakeEmbedder{}})
	unkey := `update embeddings set ` + strings.Join(store.RowSecurityClasses.KeyColumns("embeddings"), ` = null, `) + ` = null`
	withTableTriggersOff(t, database, "embeddings", func(q querier) { mustExec(t, q, unkey) })

	filler := storetest.SingleConnection(t, database)
	mustExec(t, filler.Pool, `set deadlock_timeout = '8s'`)
	var pid uint32
	if err := filler.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	walked, goOn, waited := make(chan struct{}), make(chan struct{}), false
	filled := make(chan error, 1)
	go func() {
		filled <- filler.FillKeysInBackground(ctx, slog.New(slog.DiscardHandler), clock.Real(), func(float64, int64, time.Duration, int64) time.Duration {
			var once bool
			if err := database.Pool.QueryRow(ctx, `select exists (select from key_fills where table_name = 'embeddings' and filled > 0 and next_block = 0 and done_at is null)`).Scan(&once); err != nil {
				t.Error(err)
			}
			if once && !waited {
				waited = true
				close(walked)
				<-goOn
			}
			return 0
		})
	}()
	testwait.Receive(t, "the first walk over the windows to end", walked)

	withTableTriggersOff(t, database, "embeddings", func(q querier) { mustExec(t, q, unkey) })
	var placed []string
	if err := database.Pool.QueryRow(ctx, `select array_agg(id order by ctid) from embeddings where kind = $1`, refs.DocumentWindowKind).Scan(&placed); err != nil || len(placed) != 3 || placed[0] != rows[0].id || placed[2] != rows[2].id {
		t.Fatalf("the windows lie as %q in the table (%v), want them against the order of their keys", placed, err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, holdEmbedding, rows[1].kind, rows[1].id); err != nil {
		t.Fatal(err)
	}
	stored := vectorsStored.of(deps, rows)
	committed := startBehind(t, database, holder, rowsWriter{stored.name, func(ctx context.Context, backend *store.Store) error {
		if _, err := backend.Pool.Exec(ctx, `set deadlock_timeout = '5s'`); err != nil {
			return err
		}
		return stored.run(ctx, backend)
	}})
	close(goOn)
	if err, early := storetest.WaitForQueuedBehind(t, holder, pid, filled); early {
		t.Fatalf("the fill did not wait for the held window: %v", err)
	}
	var free int
	if err := database.Pool.QueryRow(ctx, `select count(*) from (select from embeddings where kind = $1 and id = any($2) for update skip locked) held`,
		refs.DocumentWindowKind, []string{rows[0].id, rows[2].id}).Scan(&free); err != nil || free != 0 {
		t.Fatalf("%d windows are free (%v), want one held by the fill and one by the embedder", free, err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the embedder's commit", committed); err != nil {
		t.Errorf("the embedder's commit beside the fill: %v, want it to go through", err)
	}
	if err := testwait.Receive(t, "the fill to end", filled); err != nil {
		t.Errorf("the fill beside the embedder's commit: %v", err)
	}
	var keyed int
	if err := database.Pool.QueryRow(ctx, `select count(*) from embeddings where subject_project = 'ORDER' and model = $1`, deps.Embedder.Identity()).Scan(&keyed); err != nil || keyed != 3 {
		t.Errorf("%d windows have both the embedder's vector and their key (%v), want 3", keyed, err)
	}
}
