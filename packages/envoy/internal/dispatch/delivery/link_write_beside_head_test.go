package delivery

import (
	"context"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// valueLockOnLinkReads gives the link reads a stamp's lock on the number of their pull request, which its first item takes alone.
const valueLockOnLinkReads = `create function public.link_reads_take_the_lock() returns trigger language plpgsql as $$ begin
		perform pg_advisory_xact_lock_shared(1397052244, hashtext('pull_request_items ' || new.repo || '#' || new.number));
		return new;
	end $$;
	create trigger link_reads_take_the_lock before insert on public.pull_request_link_reads for each row execute function public.link_reads_take_the_lock()`

// TestALinkWriteAndAHeadWriteDoNotWaitForEachOther holds an issue write that links a pull request open at its last
// statement while the pull request's head is written, and the head's write while the link is. Only a parked read makes one
// wait for the other: the head makes it due, and the link writes that row too.
func TestALinkWriteAndAHeadWriteDoNotWaitForEachOther(t *testing.T) {
	t.Parallel()
	for _, state := range []struct {
		name                 string
		stored, owed, parked bool
		before               string
		waits                bool
	}{
		{name: "a first head"},
		{name: "a first head whose read is owed", owed: true},
		{name: "a first head whose read is parked", owed: true, parked: true, waits: true},
		{name: "a head that moves to another project", stored: true},
		{name: "a head that moves to another project and whose read is owed", stored: true, owed: true},
		{name: "control: the link read takes the lock on its number", before: valueLockOnLinkReads, waits: true},
	} {
		for _, linkFirst := range []bool{true, false} {
			order := "the head is written first"
			if linkFirst {
				order = "the link is written first"
			}
			t.Run(state.name+"/"+order, func(t *testing.T) {
				t.Parallel()
				r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
				ctx, pool := t.Context(), r.pool
				seedLinkIssues(t, ctx, pool, 2)
				seedProjectRepository(t, ctx, pool, "MOVE", "Move", "acme/moved")
				if _, err := pool.Exec(ctx, `insert into issues (key, project_key, number, title, status, created_by, rank)
					values ('MOVE-1', 'MOVE', 1, 'MOVE-1', 'todo', '{"kind":"system","id":"test"}', 'MOVE-1')`); err != nil {
					t.Fatal(err)
				}
				if state.before != "" {
					if _, err := pool.Exec(ctx, state.before); err != nil {
						t.Fatal(err)
					}
				}
				if state.stored {
					seedReadHead(t, ctx, pool, parkedLinkRepo, 20, "open", "LINK-1")
				}
				if state.owed {
					markLinks(t, ctx, pool, windowAttributor(), parkedLinkURL)
				}
				if state.parked {
					if err := r.parkLinkReads(ctx, parkingTestRepo(t)); err != nil {
						t.Fatal(err)
					}
				}
				raceLinkAndHead(t, pool, linkFirst, state.waits)
				if err := (&store.Store{Pool: pool}).SettleItemClaimMarks(ctx, ""); err != nil {
					t.Fatal(err)
				}
				var due, linked, moved bool
				if err := pool.QueryRow(ctx, `select l.due_at <= clock_timestamp(), 'LINK-2' = any(i.item_claim_issue_keys), 'MOVE' = any(i.target_project_keys)
					from pull_request_link_reads l join pull_request_items i using (repo, number) where l.repo = $1 and l.number = 20`,
					parkedLinkRepo).Scan(&due, &linked, &moved); err != nil {
					t.Fatalf("read what both writes left: %v", err)
				}
				if !due || !linked || !moved {
					t.Errorf("after both writes the read is due: %t, the link claims the pull request: %t, the head's issue does: %t; want all three", due, linked, moved)
				}
			})
		}
	}
}

func raceLinkAndHead(t *testing.T, pool *store.Pool, linkFirst, waits bool) {
	t.Helper()
	issue := "MOVE-1"
	head := firstParkingTestHead()
	head.HeadSHA, head.IssueKey, head.Title, head.AttributionSource, head.AttributionComplete = "head-20-moved", &issue, issue+": the work", string(sourceTitleBody), true
	writeHead := func(pool *store.Pool) error {
		return UpsertPullRequestHead(t.Context(), pool, events.NewBroker(), head)
	}
	writeLink := func(pool *store.Pool) error {
		return pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error { return linkInTransaction(t.Context(), tx) })
	}
	first, second, last, begins := writeHead, writeLink, unparkLinkedRead, "issue_external_links"
	if linkFirst {
		first, second, last, begins = writeLink, writeHead, linkedReadsOwed, "pg_advisory_xact_lock"
	}
	pause := &pauseAfterQuery{sql: last, paused: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(pause.release) })
	defer release()
	held, raced := make(chan error, 1), make(chan error, 1)
	holder := storetest.Traced(t, pool, pause, nil)
	go func() { held <- first(holder) }()
	testwait.Receive(t, "the last statement of the first write", pause.paused)
	backend := windowFirstBackend{table: begins, pids: make(chan uint32, 1)}
	other := storetest.Traced(t, pool, backend, nil)
	go func() { raced <- second(other) }()
	ended := awaitParkingRace(t, pool, backend.pids, raced)
	if ended == waits {
		t.Errorf("the second write ended while the first was open: %t, want %t", ended, !waits)
	}
	release()
	if err := testwait.Receive(t, "the first write", held); err != nil {
		t.Fatal(err)
	}
	if !ended {
		if err := testwait.Receive(t, "the write that waited", raced); err != nil {
			t.Fatal(err)
		}
	}
}

func linkInTransaction(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ('LINK-2', $1, 'url')`, parkedLinkURL); err != nil {
		return err
	}
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		windowAttributor().QueueLinkedReads(b, []string{parkedLinkURL})
		return nil
	})
}
