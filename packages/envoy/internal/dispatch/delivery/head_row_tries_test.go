package delivery

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// headTryApplication names the pool of a head row write a test holds the row against.
const headTryApplication = "head-row-try"

// heldHeadRow is a transaction of another writer that holds acme/widgets#7's head row, as a
// reconcile's stamp, the CI expiry or the transaction recipe's holder does.
var heldHeadRow = storetest.InvocationRows(`select 1 from pull_request_heads where repo = 'acme/widgets' and number = 7 for update`)

// headTryCase is a database of its own holding acme/widgets#7's head row, open on topic into main,
// unattributed and stamped read at checked (null for unread).
func headTryCase(t *testing.T, checked *time.Time) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, checked_at)
		values ('acme/widgets', 7, 'head-7', 'topic', 'main', 'open', $1)`, checked); err != nil {
		t.Fatal(err)
	}
	return database
}

// headTrue fails t unless query answers true on database.
func headTrue(t *testing.T, database *store.Store, what, query string) {
	t.Helper()
	var holds bool
	if err := database.Pool.QueryRow(t.Context(), query).Scan(&holds); err != nil || !holds {
		t.Fatalf("%s: %t, %v; want true", what, holds, err)
	}
}

// headRowTryWrite is one write of a head row that takes no head link read lock: checked is the
// row's stamp before it, call the write, left what the row holds while the write leaves it, and
// wrote what it holds once the write has landed. linkRead, where set, is the owed link read row
// the write meets held instead of the head row, seeded due at 2000-01-01.
type headRowTryWrite struct {
	site        string
	checked     *time.Time
	linkRead    bool
	call        func(ctx context.Context, pool *store.Pool) error
	left, wrote string
}

func headRowTryWrites() []headRowTryWrite {
	read := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	stamp := time.Now().UTC().Truncate(time.Microsecond)
	window := &Attributor{mergeWindow: []string{"acme/widgets"}}
	return []headRowTryWrite{
		{site: "mark-head-checked",
			call: func(ctx context.Context, pool *store.Pool) error {
				return MarkPullRequestHeadChecked(ctx, pool, "acme/widgets", 7, stamp)
			},
			left:  `select checked_at is null from pull_request_heads where repo = 'acme/widgets' and number = 7`,
			wrote: `select checked_at is not null and attribution_rule > 0 from pull_request_heads where repo = 'acme/widgets' and number = 7`},
		{site: "stamp-refused-window-head",
			call: func(ctx context.Context, pool *store.Pool) error {
				return stampRefusedWindowHead(ctx, pool, "acme/widgets", 7, stamp)
			},
			left: `select checked_at is null and not exists (select 1 from pull_request_link_reads where repo = 'acme/widgets' and number = 7)
				from pull_request_heads where repo = 'acme/widgets' and number = 7`,
			wrote: `select checked_at is not null and exists (select 1 from pull_request_link_reads where repo = 'acme/widgets' and number = 7)
				from pull_request_heads where repo = 'acme/widgets' and number = 7`},
		{site: "leave-linked-heads-unread", checked: &read,
			call: func(ctx context.Context, pool *store.Pool) error {
				return (&Attributor{}).LeaveLinkedHeadsUnread(ctx, pool, []string{"https://github.com/Acme/Widgets/pull/7"})
			},
			left:  `select checked_at is not null from pull_request_heads where repo = 'acme/widgets' and number = 7`,
			wrote: `select checked_at is null from pull_request_heads where repo = 'acme/widgets' and number = 7`},
		{site: "leave-overtaken-head-unread", checked: &read,
			call: func(ctx context.Context, pool *store.Pool) error {
				unread, owed := (&Attributor{}).tryOweWindowReads(ctx, pool, "acme/widgets", 7)
				return errors.Join(unread, owed)
			},
			left:  `select checked_at is not null from pull_request_heads where repo = 'acme/widgets' and number = 7`,
			wrote: `select checked_at is null from pull_request_heads where repo = 'acme/widgets' and number = 7`},
		{site: "owe-overtaken-window-read", checked: &read, linkRead: true,
			call: func(ctx context.Context, pool *store.Pool) error {
				unread, owed := window.tryOweWindowReads(ctx, pool, "acme/widgets", 7)
				return errors.Join(unread, owed)
			},
			left:  `select due_at = '2000-01-01T00:00:00Z' from pull_request_link_reads where repo = 'acme/widgets' and number = 7`,
			wrote: `select due_at > '2000-01-01T00:00:00Z' from pull_request_link_reads where repo = 'acme/widgets' and number = 7`},
		{site: "leave-closed-heads-unread", checked: &read,
			call: func(ctx context.Context, pool *store.Pool) error {
				_, err := (&Attributor{}).LeaveClosedHeadsUnread(ctx, pool, "acme/widgets", "topic", "0000000000000000000000000000000000000000", "")
				return err
			},
			left:  `select checked_at is not null from pull_request_heads where repo = 'acme/widgets' and number = 7`,
			wrote: `select checked_at is null from pull_request_heads where repo = 'acme/widgets' and number = 7`},
	}
}

// Each write of a head row that takes no head link read lock, beside a transaction that holds the
// row for 6 s (the owed link read's row, for the window's owe), waits for nothing: it answers
// before the holder lets go, every transaction of it ends within 5 s, it writes no row of the held
// table, and it leaves the row as it was (its try, a lock_timeout of 1 ms, refused and logged at
// INFO as headRowTry with its site). Once the holder has let go, the same write lands: a refused
// row's write drains at the write's next pass or event.
func TestEachHeadRowTryLeavesAHeldRowForItsNextPass(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	for _, write := range headRowTryWrites() {
		t.Run(write.site, func(t *testing.T) {
			database := headTryCase(t, write.checked)
			held, tables := heldHeadRow, []string{"pull_request_heads", "pull_request_link_reads"}
			if write.linkRead {
				if _, err := database.Pool.Exec(t.Context(), `insert into pull_request_link_reads (repo, number, generation, due_at)
					values ('acme/widgets', 7, 1, '2000-01-01T00:00:00Z')`); err != nil {
					t.Fatal(err)
				}
				held = storetest.InvocationRows(`select 1 from pull_request_link_reads where repo = 'acme/widgets' and number = 7 for update`)
				tables = []string{"pull_request_link_reads"}
			}
			storetest.RecordInvocationWrites(t, database, tables...)
			named := storetest.InvocationStore(t, database, headTryApplication)
			err, invocation := storetest.WitnessInvocation(t, database, headTryApplication, held, func(ctx context.Context) error {
				return write.call(ctx, named.Pool)
			})
			if err != nil {
				t.Fatalf("the write beside the held row: %v", err)
			}
			invocation.RequireNoWait(t)
			headTrue(t, database, "the refused write left the row as it was", write.left)
			if err := write.call(t.Context(), database.Pool); err != nil {
				t.Fatalf("the write once the holder let go: %v", err)
			}
			headTrue(t, database, "the write once the holder let go landed", write.wrote)
		})
	}
}

// headWriteOf writes acme/widgets#7's head as head-8 through pool.
func headWriteOf(ctx context.Context, pool *store.Pool) error {
	return UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{Repo: "acme/widgets", Number: 7, HeadSHA: "head-8", HeadRef: "topic", BaseRef: "main", State: "open"})
}

// A head write, beside a transaction that holds the pull request's head row for 6 s and no head
// link read lock, waits for the row before its transaction begins (Verification v30, a moved lock
// wait's head test): from before the wait until the write commits, every transaction of it ends
// within 5 s, its bounded tries included; no transaction that waited is the one that wrote the row;
// that one began after the holder let go; the row holds the head written; and the write waited in
// a few tries of store.SessionLockTry outside its transactions, not in its 1 ms try of the row
// made again in one fresh transaction after another, which shows one waiting transaction per try.
func TestTheHeadWriteWaitsForAHeldRowOutsideItsTransaction(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	database := headTryCase(t, nil)
	storetest.RecordInvocationWrites(t, database, "pull_request_heads")
	named := storetest.InvocationStore(t, database, headTryApplication)
	err, invocation := storetest.WitnessInvocation(t, database, headTryApplication, heldHeadRow, func(ctx context.Context) error {
		return headWriteOf(ctx, named.Pool)
	})
	if err != nil {
		t.Fatalf("the head write: %v", err)
	}
	invocation.RequireMovedWait(t)
	if most := int(storetest.InvocationHoldSpan/store.SessionLockTry) + 3; len(invocation.Waiting) > most {
		t.Errorf("%d transactions of the head write waited for the held row, want at most %d: it tried the row again in fresh transactions rather than wait outside them", len(invocation.Waiting), most)
	}
	headTrue(t, database, "the head written stands", `select head_sha = 'head-8' from pull_request_heads where repo = 'acme/widgets' and number = 7`)
}

// A head write at a commit that a commit_pull_reads row holds ends that hold in its last batch
// (endCommitPullReads), as a try: RecordCommitPullAnswered's upsert and its sweep in any process
// hold such a row to their commit. Beside a transaction that holds the row for 6 s, the write's try
// is refused, its transaction rolls back, and it waits for the row outside any transaction before
// it writes again (headWriteBusy, site end-commit-holds): every transaction of it ends within 5 s,
// none that waited is the one that wrote, and that one began after the holder let go, with the
// head written and the commit's hold ended.
func TestTheHeadWriteWaitsForAHeldHoldOfItsCommitOutsideItsTransaction(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	database := headTryCase(t, nil)
	if _, err := database.Pool.Exec(t.Context(), `insert into commit_pull_reads (repo, sha, not_before, answered)
		values ('acme/widgets', 'head-8', now() + interval '1 hour', true)`); err != nil {
		t.Fatal(err)
	}
	storetest.RecordInvocationWrites(t, database, "pull_request_heads", "commit_pull_reads")
	named := storetest.InvocationStore(t, database, headTryApplication)
	held := storetest.InvocationRows(`select 1 from commit_pull_reads where repo = 'acme/widgets' and sha = 'head-8' for update`)
	err, invocation := storetest.WitnessInvocation(t, database, headTryApplication, held, func(ctx context.Context) error {
		return headWriteOf(ctx, named.Pool)
	})
	if err != nil {
		t.Fatalf("the head write: %v", err)
	}
	invocation.RequireMovedWait(t)
	headTrue(t, database, "the head written stands and its commit's hold is ended", `select head_sha = 'head-8'
		and not exists (select 1 from commit_pull_reads where sha = 'head-8') from pull_request_heads where repo = 'acme/widgets' and number = 7`)
}

// A head write whose context ends while it waits for the held row answers the cancellation, leaves
// no transaction open and no lock held, and writes the head once the holder let go.
func TestTheHeadWriteCancelledInItsRowWaitLeavesNothing(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	database := headTryCase(t, nil)
	named := storetest.InvocationStore(t, database, headTryApplication)
	storetest.CancelledInvocation(t, database, headTryApplication, heldHeadRow, func(ctx context.Context) error {
		return headWriteOf(ctx, named.Pool)
	})
	if err := headWriteOf(t.Context(), database.Pool); err != nil {
		t.Fatalf("the head write once the holder let go: %v", err)
	}
	headTrue(t, database, "the head written stands", `select head_sha = 'head-8' from pull_request_heads where repo = 'acme/widgets' and number = 7`)
}
