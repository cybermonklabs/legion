//go:build testhooks

package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type commitDuringEachBatch struct {
	t        *testing.T
	database *store.Store
	armed    bool
	batches  int
	ids      []string
}

func (c *commitDuringEachBatch) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !c.armed || !strings.Contains(data.SQL, "insert into search_items ") {
		return ctx
	}
	c.batches++
	if c.batches <= 5 {
		id := uuid.NewString()
		searchItemsCommit(c.t, c.database, "commit a comment while a batch runs", []searchItemsStatement{insertSearchComment(id, "A comment that came in during a batch.")})
		c.ids = append(c.ids, id)
	}
	return ctx
}

func (c *commitDuringEachBatch) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// A write that commits while a worker batch runs is drained by the same pass, and a pass that keeps
// finding such writes still ends: after its first batch that took rows and was not full it makes one
// batch more, and then stops. The pass such a write wakes in another process is refused while this
// batch runs, so without the one batch more the write would wait for a pass after the gap; without
// the stop, a steady stream of writes would keep the pass sending batches. Here a comment commits at
// the start of every batch's write: the pass makes two batches, writes the comment queued before it
// and the one that came in during its first batch, and leaves the one that came in during its second.
// The worker's Store drains the parent issue first and its clock stands still, so each batch here asks
// for two rows and is not full, however slow the machine is.
//
// Negative controls: a pass that drains again only after a full batch leaves the second comment
// without its row; a pass that drains on while any batch took a row makes six batches.
func TestASearchWorkerPassDrainsWhatCameInDuringItsBatch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	during := &commitDuringEachBatch{t: t, database: database}
	worker := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, during)
	})
	worker.SetClockForTest(clocktest.New(time.Unix(0, 0).UTC()))
	drainSearchItems(t, ctx, worker)
	first := searchItemKey{"comment", uuid.NewString()}
	searchItemsCommit(t, database, "queue the first batch's own comment", []searchItemsStatement{insertSearchComment(first.id, "The batch's own comment.")})
	during.armed = true

	drainSearchItemsQueue(ctx, worker)
	if during.batches != 2 {
		t.Fatalf("the pass made %d batches that wrote search_items while a comment came in during each; want 2, its first and one more", during.batches)
	}
	stored := storedSearchItems(t, database, `where kind = 'comment' and id = any($1)`, []string{first.id, during.ids[0], during.ids[1]})
	for _, key := range []searchItemKey{first, {"comment", during.ids[0]}} {
		if _, held := stored[key]; !held {
			t.Errorf("the pass wrote no row for comment %s", key.id)
		}
	}
	if _, held := stored[searchItemKey{"comment", during.ids[1]}]; held {
		t.Error("the pass wrote the comment that came in during its second batch; want it left for the next pass")
	}
	if queued := countRows(t, database, `select count(*) from search_items_queue`); queued != 1 {
		t.Errorf("the pass left %d queue rows; want the one comment that came in during its second batch", queued)
	}
}
