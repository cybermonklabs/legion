package delivery

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// headDropApplication names the pool of a head write that drops a second head row a test holds a
// lock against, and recordWatchApplication the CI record watch's.
const (
	headDropApplication    = "head-row-drop"
	recordWatchApplication = "ci-record-watch"
)

// headDropHolding is a lock another writer holds against the drop of acme/widgets#7's row stored
// under the spelling Acme/Widgets, which a head write under that spelling makes once it lands on
// the row acme/widgets, taken with SQL alone so the test needs none of the code it judges: each of
// the two rows, as the CI expiry's one-statement writes hold one, and the owner of the issue the
// dropped row credits, whose move to the surviving row's issue the drop appends.
type headDropHolding struct {
	name string
	hold storetest.InvocationHold
}

func headDropHoldings() []headDropHolding {
	return []headDropHolding{
		{"the surviving row", storetest.InvocationRows(`select 1 from pull_request_heads where repo = 'acme/widgets' and number = 7 for update`)},
		{"the dropped row", storetest.InvocationRows(`select 1 from pull_request_heads where repo = 'Acme/Widgets' and number = 7 for update`)},
		{"the owner of the dropped row's issue", heldIssueOwner("HEAD-706")},
	}
}

// headDropCase is a database of its own holding acme/widgets#7 under two spellings, acme/widgets,
// the row a write lands on, credited to HEAD-707, and Acme/Widgets, credited to HEAD-706, whose
// former head head-6 the drop moves onto the row that stays.
func headDropCase(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	seedHeadIssue(t, t.Context(), database.Pool, 706)
	seedHeadIssue(t, t.Context(), database.Pool, 707)
	for _, statement := range []string{
		`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, checked_at, issue_key, attribution_source)
			values ('acme/widgets', 7, 'head-7', 'topic', 'main', 'open', now(), now(), 'HEAD-707', 'title_body'),
			       ('Acme/Widgets', 7, 'head-7', 'topic', 'main', 'open', now() - interval '1 minute', now(), 'HEAD-706', 'title_body')`,
		`insert into pull_request_former_heads (repo, number, head_sha, event_at, left_at)
			values ('Acme/Widgets', 7, 'head-6', now(), now())`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	return database
}

// headDropWrite writes acme/widgets#7's head under the spelling Acme/Widgets, completely read and
// credited to HEAD-707, through pool and a broker of its own: it lands on acme/widgets and drops
// the row stored as Acme/Widgets (rekeyAndDropHead), appending the move from HEAD-706.
func headDropWrite(ctx context.Context, pool *store.Pool) error {
	return UpsertPullRequestHead(ctx, pool, events.NewBroker(), PullRequestHead{
		Repo: "Acme/Widgets", Number: 7, HeadSHA: "head-8", HeadRef: "topic", BaseRef: "main", State: "open",
		IssueKey: new("HEAD-707"), AttributionSource: string(sourceTitleBody), AttributionComplete: true,
		Title: "HEAD-707: the work", AttributionReason: "HEAD-707 mentioned in the title", URL: "https://github.com/Acme/Widgets/pull/7",
	})
}

// requireDropped fails t unless Acme/Widgets#7 is gone, its former head kept on acme/widgets#7,
// and the drop's move from HEAD-706 recorded once on that issue.
func requireDropped(t *testing.T, database *store.Store) {
	t.Helper()
	headTrue(t, database, "the second row dropped, its former head kept and its move recorded once", `select
		not exists (select 1 from pull_request_heads where repo = 'Acme/Widgets' and number = 7)
		and exists (select 1 from pull_request_former_heads where repo = 'acme/widgets' and number = 7 and head_sha = 'head-6')
		and (select count(*) from events where issue_key = 'HEAD-706' and type = '`+AttributionEventType+`') = 1`)
}

// A head write that drops a pull request's row stored under a second spelling, beside each lock
// another writer holds against the drop for 6 s - either row, or the owner of the dropped row's
// issue - waits for it before the transaction that writes begins (Verification v30, a moved lock
// wait's head test): the drop tries both rows (dropRowsTry) and its move's owners
// (store.TryOwnerLocks), and a refusal rolls the write back to wait outside it; from before the
// wait until the write commits, every transaction of it ends within 5 s, its bounded tries
// included; no transaction that waited is the one that wrote the rows; that one began after the
// holder let go; and the row is dropped with its former head kept and its move recorded.
func TestTheHeadWriteThatDropsASecondHeadRowWaitsForItsLocksOutsideItsTransaction(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	for _, holding := range headDropHoldings() {
		t.Run(holding.name, func(t *testing.T) {
			database := headDropCase(t)
			storetest.RecordInvocationWrites(t, database, "pull_request_heads")
			named := storetest.InvocationStore(t, database, headDropApplication)
			err, invocation := storetest.WitnessInvocation(t, database, headDropApplication, holding.hold, func(ctx context.Context) error {
				return headDropWrite(ctx, named.Pool)
			})
			if err != nil {
				t.Fatalf("the head write that drops the second row: %v", err)
			}
			invocation.RequireMovedWait(t)
			requireDropped(t, database)
		})
	}
}

// The head write whose context ends while it waits behind each lock answers the cancellation,
// leaves no transaction open and no lock held, and drops the row once the holder let go.
func TestTheHeadWriteThatDropsASecondHeadRowCancelledInItsWaitLeavesNothing(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	for _, holding := range headDropHoldings() {
		t.Run(holding.name, func(t *testing.T) {
			database := headDropCase(t)
			named := storetest.InvocationStore(t, database, headDropApplication)
			storetest.CancelledInvocation(t, database, headDropApplication, holding.hold, func(ctx context.Context) error {
				return headDropWrite(ctx, named.Pool)
			})
			if err := headDropWrite(t.Context(), database.Pool); err != nil {
				t.Fatalf("the head write once the holder let go: %v", err)
			}
			requireDropped(t, database)
		})
	}
}

// The CI record watch's write of a put, beside a transaction that holds the pull request's head
// row for 6 s, waits for nothing: it answers before the holder lets go, every transaction of it
// ends within 5 s, it writes no head row, and it marks the issue the pull request is attributed
// to, whose settle keeps the expiry. Once the holder has let go, the next put's write keeps the
// expiry on the row: a refused row's write drains at the record's next write, and at the settle
// its mark starts (the check states settler's recordCIExpiry, which waits outside).
func TestTheRecordWatchWriteLeavesAHeldHeadRowAndMarksItsIssues(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	database := storetest.Open(t)
	ctx := t.Context()
	seedMarksIssues(t, ctx, database.Pool)
	storeMarksHead(t, ctx, database.Pool, marksRepo, 70, watchH1, "open", marksIssue)
	clearMarks(t, ctx, database.Pool)
	storetest.RecordInvocationWrites(t, database, "pull_request_heads")
	named := storetest.InvocationStore(t, database, recordWatchApplication)
	watch := &recordWatch{pool: named.Pool, tuning: tuningFor(t)}
	expires := pgtype.Timestamptz{Time: time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond), Valid: true}
	held := storetest.InvocationRows(`select 1 from pull_request_heads where repo = 'acme/tools' and number = 70 for update`)
	err, invocation := storetest.WitnessInvocation(t, database, recordWatchApplication, held, func(ctx context.Context) error {
		return watch.writeRecord(ctx, marksRepo, 70, watchH1, expires, false)
	})
	if err != nil {
		t.Fatalf("writeRecord beside the held row: %v", err)
	}
	invocation.RequireNoWait(t)
	if marks := marksByIssue(t, ctx, database.Pool)[marksIssue]; marks == 0 {
		t.Errorf("the refused write marked %s %d times, want a mark for its settle to keep the expiry", marksIssue, marks)
	}
	requireRecordExpiry(t, database, nil)
	if err := watch.writeRecord(ctx, marksRepo, 70, watchH1, expires, false); err != nil {
		t.Fatalf("writeRecord once the holder let go: %v", err)
	}
	requireRecordExpiry(t, database, &expires.Time)
}

// requireRecordExpiry fails t unless acme/tools#70's row keeps want as when its CI record expires,
// nil for none.
func requireRecordExpiry(t *testing.T, database *store.Store, want *time.Time) {
	t.Helper()
	var kept *time.Time
	if err := database.Pool.QueryRow(t.Context(), `select ci_record_expires_at from pull_request_heads where repo = 'acme/tools' and number = 70`).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if (kept == nil) != (want == nil) || kept != nil && !kept.Equal(*want) {
		t.Fatalf("acme/tools#70 keeps its CI record's expiry at %v, want %v", kept, want)
	}
}
