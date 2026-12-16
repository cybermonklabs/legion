package delivery

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// walkApplication names the pool of the walk of the stored pull requests a test holds a lock
// against, completionApplication the store of a completed pull request's, and headCopyApplication
// a head write's that copies its issue to the delivery row.
const (
	walkApplication       = "stored-attribution-walk"
	completionApplication = "completed-pull-request"
	headCopyApplication   = "head-issue-copy"
)

// heldIssueOwner holds issue's owner lock, as every writer of the issue holds it, in a transaction
// of the holder's, taken with store.LockOwner so the test needs none of the code it judges.
func heldIssueOwner(issue string) storetest.InvocationHold {
	return storetest.InvocationHold{
		Hold: func(ctx context.Context, conn *pgx.Conn) error {
			tx, err := conn.Begin(ctx)
			if err != nil {
				return err
			}
			return store.LockOwner(ctx, tx, store.IssueOwner(issue))
		},
		Release: `rollback`,
	}
}

// heldDeliveryRow is a transaction of another writer that holds acme/widgets#7's delivery row, as
// the issue.deployed marker or the intake's upsert of the row holds it.
var heldDeliveryRow = storetest.InvocationRows(`select 1 from delivery_pull_requests where repo = 'acme/widgets' and number = 7 for update`)

// heldHeadLinkReadLock is acme/widgets#7's head link read lock, held at session level as a head
// write of this build, the merge window's park and the merge bot's retirement hold it: the key
// refs.PullRequestHeadLockKeyOf hashes, spelled here so the test reads the same lock whatever
// spelling the code under test takes it in.
var heldHeadLinkReadLock = storetest.InvocationKey(`hashtextextended('pull-request-link-read:' || lower($1) || '#' || $2::bigint::text, 0)`, "acme/widgets", int64(7))

// movingPullRequests stores, on a database of its own, the merged pull requests acme/widgets#7 and
// on, count of them, each with a delivery row whose read inputs name ATTR-2 in its title and a head
// row a complete read credited to ATTR-1: the walk of the stored rows moves each head row and
// delivery row to ATTR-2, with the move's two events.
func movingPullRequests(t *testing.T, count int) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	ctx, pool := t.Context(), database.Pool
	seedAttributionIssues(t, ctx, pool, []string{"ATTR-1", "ATTR-2"}, nil)
	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	credited := "ATTR-1"
	for number := 7; number < 7+count; number++ {
		if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
			Repo: "acme/widgets", Number: number, Title: "ATTR-2: the work", URL: "https://github.com/acme/widgets/pull/" + strconv.Itoa(number),
			Author: "octocat", CreatedAt: &merged, MergedAt: &merged, IssueKey: &credited,
			Attribution: ownHead("acme/widgets", AttributionInputs{TitleKeys: []string{"ATTR-2"}}),
		}); err != nil {
			t.Fatalf("store the delivery row of #%d: %v", number, err)
		}
	}
	if _, err := pool.Exec(ctx, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, url)
		select 'acme/widgets', g, 'head-' || g, 'topic', 'main', 'merged', 'ATTR-1', 'title_body', 'https://github.com/acme/widgets/pull/' || g
		from generate_series(7, 6 + $1::int) g`, count); err != nil {
		t.Fatalf("store the head rows: %v", err)
	}
	return database
}

// walkPass runs one pass of the walk of the stored rows on pool, through a broker of its own.
func walkPass(ctx context.Context, pool *store.Pool) error {
	_, err := NewAttributor().AttributePullRequests(ctx, pool, events.NewBroker(), AttributionResolveBatch)
	return err
}

// walkHolding is a lock another writer holds against the walk's move of acme/widgets#7.
type walkHolding struct {
	name string
	hold storetest.InvocationHold
}

func walkHoldings() []walkHolding {
	return []walkHolding{
		{"the head link read lock", heldHeadLinkReadLock},
		{"the head row", storetest.InvocationRows(`select 1 from pull_request_heads where repo = 'acme/widgets' and number = 7 for update`)},
		{"the owner of the issue it reaches", heldIssueOwner("ATTR-2")},
		{"the delivery row", heldDeliveryRow},
	}
}

// The walk of the stored pull requests, beside each lock another writer holds against its move of
// a pull request for 6 s - the pull request's head link read lock, its head row, the owner of the
// issue the move reaches, its delivery row - waits for none (Verification v30): it answers before
// the holder lets go, every transaction of it ends within 5 s, and it writes no head row and no
// event, leaving the pull request credited as it was (each lock tried: pg_try_advisory_xact_lock,
// skip locked, store.TryOwnerLocks; logged at INFO as storedAttributionHeld). Once the holder has
// let go, the next pass moves the pull request.
func TestTheWalkOfStoredPullRequestsLeavesAPullRequestWhoseLocksAreHeld(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	for _, holding := range walkHoldings() {
		t.Run(holding.name, func(t *testing.T) {
			database := movingPullRequests(t, 1)
			storetest.RecordInvocationWrites(t, database, "pull_request_heads", "events")
			named := storetest.InvocationStore(t, database, walkApplication)
			err, invocation := storetest.WitnessInvocation(t, database, walkApplication, holding.hold, func(ctx context.Context) error {
				return walkPass(ctx, named.Pool)
			})
			if err != nil {
				t.Fatalf("the walk beside the held lock: %v", err)
			}
			invocation.RequireNoWait(t)
			headTrue(t, database, "the walk left the pull request credited as it was",
				`select issue_key = 'ATTR-1' from pull_request_heads where repo = 'acme/widgets' and number = 7`)
			if err := walkPass(t.Context(), database.Pool); err != nil {
				t.Fatalf("the walk once the holder let go: %v", err)
			}
			headTrue(t, database, "the walk once the holder let go moved the pull request",
				`select h.issue_key = 'ATTR-2' and d.issue_key = 'ATTR-2'
					and (select count(*) from events where type = '`+AttributionEventType+`') = 2
				from pull_request_heads h join delivery_pull_requests d on d.repo = h.repo and d.number = h.number
				where h.repo = 'acme/widgets' and h.number = 7`)
		})
	}
}

// completedPullRequest is acme/widgets#7 as the merge's completion stores it, its inputs naming
// ATTR-2.
func completedPullRequest() DeliveryPullRequest {
	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	return DeliveryPullRequest{
		Repo: "acme/widgets", Number: 7, Title: "ATTR-2: the work", URL: "https://github.com/acme/widgets/pull/7",
		Author: "octocat", CreatedAt: &merged, MergedAt: &merged,
		Attribution: ownHead("acme/widgets", AttributionInputs{TitleKeys: []string{"ATTR-2"}}),
	}
}

// The store of a completed pull request, beside a transaction that holds the pull request's head
// link read lock for 6 s, waits for the lock before its transaction begins (Verification v30, a
// moved lock wait's head test): from before the wait until the store commits, every transaction of
// it ends within 5 s, its bounded tries included; no transaction that waited is the one that wrote
// the delivery row; that one began after the holder let go; and the row holds the issue of the
// head row it follows.
func TestTheStoreOfACompletedPullRequestWaitsForItsHeadLinkReadLockOutsideItsTransaction(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	database := storetest.Open(t)
	seedAttributionIssues(t, t.Context(), database.Pool, []string{"ATTR-1", "ATTR-2"}, nil)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source)
		values ('acme/widgets', 7, 'head-7', 'topic', 'main', 'merged', 'ATTR-1', 'title_body')`); err != nil {
		t.Fatal(err)
	}
	storetest.RecordInvocationWrites(t, database, "delivery_pull_requests")
	named := storetest.InvocationStore(t, database, completionApplication)
	err, invocation := storetest.WitnessInvocation(t, database, completionApplication, heldHeadLinkReadLock, func(ctx context.Context) error {
		return NewAttributor().storeCompletedPullRequest(ctx, named.Pool, completedPullRequest())
	})
	if err != nil {
		t.Fatalf("the store of the completed pull request: %v", err)
	}
	invocation.RequireMovedWait(t)
	headTrue(t, database, "the completed row stands, credited as its head row is",
		`select issue_key = 'ATTR-1' and not partial from delivery_pull_requests where repo = 'acme/widgets' and number = 7`)
}

// headIssueCopy writes acme/widgets#7's head, completely read and credited to ATTR-2, through pool
// and a broker of its own.
func headIssueCopy(ctx context.Context, pool *store.Pool) error {
	return UpsertPullRequestHead(ctx, pool, events.NewBroker(), attributedHeadRow(7, new("ATTR-2"), sourceTitleBody))
}

// A head write that moves a pull request, beside a transaction that holds its delivery row for 6
// s, waits for the row before the transaction that copies its issue to that row begins
// (Verification v30, a moved lock wait's head test): its copy (followHeadIssue) is a try of the
// row, whose refusal rolls the write back to wait outside it (store.Pool.WaitForRefusedTry); every
// transaction of it ends within 5 s, no transaction that waited is the one that wrote the head row
// and the delivery row, that one began after the holder let go, and both rows hold the issue
// written.
func TestTheHeadWriteWaitsForAHeldDeliveryRowOutsideItsTransaction(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	database := movingPullRequests(t, 1)
	if _, err := database.Pool.Exec(t.Context(), `update pull_request_heads set state = 'open' where repo = 'acme/widgets' and number = 7`); err != nil {
		t.Fatal(err)
	}
	storetest.RecordInvocationWrites(t, database, "pull_request_heads", "delivery_pull_requests")
	named := storetest.InvocationStore(t, database, headCopyApplication)
	err, invocation := storetest.WitnessInvocation(t, database, headCopyApplication, heldDeliveryRow, func(ctx context.Context) error {
		return headIssueCopy(ctx, named.Pool)
	})
	if err != nil {
		t.Fatalf("the head write: %v", err)
	}
	invocation.RequireMovedWait(t)
	if most := int(storetest.InvocationHoldSpan/store.SessionLockTry) + 3; len(invocation.Waiting) > most {
		t.Errorf("%d transactions of the head write waited for the held row, want at most %d: it tried the row again in fresh transactions rather than wait outside them", len(invocation.Waiting), most)
	}
	headTrue(t, database, "the head row and the delivery row hold the issue written",
		`select h.issue_key = 'ATTR-2' and d.issue_key = 'ATTR-2' and d.attribution_inputs_stale
		from pull_request_heads h join delivery_pull_requests d on d.repo = h.repo and d.number = h.number
		where h.repo = 'acme/widgets' and h.number = 7`)
}

// attributionSliceBound is the most one slice of the walk of the stored pull requests may cost:
// its judgement's statement, charged as its execution and planning time plus every page it touches
// as a cold read at coldPageCharge, and its transaction, by the time from its BEGIN to its COMMIT:
// half of the 2.5 s past which the transaction recipe slices a whole-table read.
const attributionSliceBound = 1250 * time.Millisecond

// walkSliceFixture is how many moving pull requests the slice test stores: more than two slices.
const walkSliceFixture = 2*attributionSlice + 10

// walkSliceTracer records each transaction its pool opens, from its BEGIN to its COMMIT or
// ROLLBACK, with how many head rows it moved (moveStoredHeadRow).
type walkSliceTracer struct {
	mu    sync.Mutex
	open  map[*pgx.Conn]*walkSlice
	spans []walkSlice
}

// walkSlice is one transaction walkSliceTracer saw.
type walkSlice struct {
	began time.Time
	took  time.Duration
	moves int
}

func (w *walkSliceTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	sql := strings.ToLower(strings.TrimSpace(data.SQL))
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case strings.HasPrefix(sql, "begin"):
		w.open[conn] = &walkSlice{began: time.Now()}
	case sql == "commit" || sql == "rollback":
		if span := w.open[conn]; span != nil {
			span.took = time.Since(span.began)
			w.spans = append(w.spans, *span)
			delete(w.open, conn)
		}
	}
	return ctx
}

func (w *walkSliceTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (w *walkSliceTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (w *walkSliceTracer) TraceBatchQuery(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	if data.SQL != moveStoredHeadRow {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if span := w.open[conn]; span != nil {
		span.moves++
	}
}

func (w *walkSliceTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// walkJudgementCost is the charge of the walk's judgement of its first slice on pool, read from
// its plan in a transaction rolled back.
func walkJudgementCost(t *testing.T, ctx context.Context, pool *store.Pool) (time.Duration, int64) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var plan []byte
	if err := tx.QueryRow(ctx, `explain (analyze, buffers, format json) `+NewAttributor().batchQuery, attributionSlice, []string{}, []int{}).Scan(&plan); err != nil {
		t.Fatal(err)
	}
	var parsed []struct {
		Plan struct {
			Hit  int64 `json:"Shared Hit Blocks"`
			Read int64 `json:"Shared Read Blocks"`
		} `json:"Plan"`
		Planning struct {
			Hit  int64 `json:"Shared Hit Blocks"`
			Read int64 `json:"Shared Read Blocks"`
		} `json:"Planning"`
		PlanningTime  float64 `json:"Planning Time"`
		ExecutionTime float64 `json:"Execution Time"`
	}
	if err := json.Unmarshal(plan, &parsed); err != nil || len(parsed) != 1 {
		t.Fatalf("read the judgement's plan: %v", err)
	}
	p := parsed[0]
	pages := p.Plan.Hit + p.Plan.Read + p.Planning.Hit + p.Planning.Read
	spent := time.Duration((p.ExecutionTime + p.PlanningTime) * float64(time.Millisecond))
	return spent + time.Duration(pages)*coldPageCharge, pages
}

// A pass of the walk over more pull requests than two slices, every one of which moves, writes in
// slices (attributionSlice): each transaction moves at most a slice's head rows and lasts at most
// attributionSliceBound from its BEGIN to its COMMIT, the judgement of a slice costs at most that
// bound even where every page it touches is a cold read, and the pass moves every pull request
// once, with its two events, as one transaction over them all would.
func TestEachSliceOfTheStoredAttributionWalkStaysWithinItsBound(t *testing.T) {
	t.Parallel()
	database := movingPullRequests(t, walkSliceFixture)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `analyze delivery_pull_requests, pull_request_heads`); err != nil {
		t.Fatal(err)
	}
	cost, pages := walkJudgementCost(t, ctx, database.Pool)
	t.Logf("the judgement of a slice of %d rows: %d pages, charged %v", attributionSlice, pages, cost)
	if cost > attributionSliceBound {
		t.Errorf("the judgement of a slice costs %v (%d pages), want at most %v", cost, pages, attributionSliceBound)
	}
	tracer := &walkSliceTracer{open: map[*pgx.Conn]*walkSlice{}}
	if err := walkPass(ctx, storetest.Traced(t, database.Pool, tracer, nil)); err != nil {
		t.Fatalf("the pass: %v", err)
	}
	moved, slices := 0, 0
	for _, span := range tracer.spans {
		if span.moves == 0 {
			continue
		}
		slices++
		moved += span.moves
		t.Logf("a transaction of the walk moved %d head rows in %v", span.moves, span.took)
		if span.moves > attributionSlice {
			t.Errorf("a transaction of the walk moved %d head rows, want at most a slice's %d", span.moves, attributionSlice)
		}
		if span.took > attributionSliceBound {
			t.Errorf("a transaction of the walk that moved %d head rows lasted %v, want at most %v", span.moves, span.took, attributionSliceBound)
		}
	}
	if moved != walkSliceFixture || slices < 2 {
		t.Errorf("the pass moved %d head rows in %d transactions, want all %d in more than one", moved, slices, walkSliceFixture)
	}
	headTrue(t, database, "every pull request moved once, with its two events",
		`select count(*) filter (where h.issue_key = 'ATTR-2' and d.issue_key = 'ATTR-2') = `+strconv.Itoa(walkSliceFixture)+`
			and (select count(*) from events where type = '`+AttributionEventType+`') = `+strconv.Itoa(2*walkSliceFixture)+`
		from pull_request_heads h join delivery_pull_requests d on d.repo = h.repo and d.number = h.number`)
}
