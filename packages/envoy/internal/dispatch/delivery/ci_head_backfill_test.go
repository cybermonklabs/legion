package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// ci_head_backfill_test.go holds the copy of intake's CI evidence to its backfill and its
// retention (ci_head_backfill.go, ci_head_retention.go) and to the one sender of intake's read
// request (ci_head_ask.go): each pass of the loop asks intake for at most 10 enrolled heads that
// hold no revision, the head due longest first, none asked in the hour before and none of an
// installation whose newest reading since its counter's last reset used more than 80% of its
// limit, under a lease one process holds at a time, on the goroutine and the lease connection of
// another loop's pass, and logs its counts in one line; each ask puts the contract's read request
// in the CI store; the copy keeps the rows of every head the results read can read, at any age,
// and deletes the rows of each other head CIHeadRetainedFor after its newest revision, in all
// three tables together.

// ciRetentionNow is the moment the retention tests run the retention at.
var ciRetentionNow = time.Date(2026, time.December, 9, 12, 0, 0, 0, time.UTC)

// The heads of the retention tests: the open and the merged head of an issue's pull requests, a
// head no pull request has whose newest revision is 8 days old and one whose newest revision is 6
// days old, and an enrolled head no revision has reached.
const (
	ciKeptOpenHead     = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	ciKeptMergedHead   = "a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2"
	ciEightDaysOldHead = "a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3"
	ciSixDaysOldHead   = "a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4"
	ciEnrolledHead     = "a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5"
)

// ciHeadRows is how many rows each table of the copy holds of one head.
type ciHeadRows struct {
	heads, checks, statuses int
}

// ciRowsOfARevision is what writeCIHeadRevision leaves of a head: its row, two check runs and two
// commit statuses.
var ciRowsOfARevision = ciHeadRows{heads: 1, checks: 2, statuses: 2}

// newerCIObservation is the decision the retention tests apply revisions by: each of their heads
// takes one revision whose observations name each key once, so no two observations are compared.
func newerCIObservation[T any](_, incoming T) (T, bool) { return incoming, true }

// writeCIHeadRevision applies revision 1 of head at revisionAt through ApplyCIHeadRevision, in a
// transaction of its own, with two check runs and two commit statuses, so the head holds rows in
// each table of the copy.
func writeCIHeadRevision(t *testing.T, ctx context.Context, pool *store.Pool, head CIHead, revisionAt time.Time) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the revision of %s@%s: %v", head.Repo, head.HeadSHA, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	rev := CIHeadRevision{
		Head: head, Revision: 1, Settled: true, Complete: true, RevisionAt: revisionAt,
		Checks: []CopiedCheck{
			{CheckRun: cievidence.CheckRun{AppID: 15368, ID: 1, AppSlug: "github-actions", CheckSuiteID: 11, WorkflowEvent: "pull_request",
				Name: "go-checks", Status: "completed", Conclusion: "success", StartedAt: revisionAt.Add(-time.Minute),
				CompletedAt: revisionAt, URL: "https://github.com/" + head.Repo + "/runs/1"}},
			{CheckRun: cievidence.CheckRun{AppID: 15368, ID: 2, AppSlug: "github-actions", CheckSuiteID: 11, WorkflowEvent: "pull_request",
				Name: "lint", Status: "completed", Conclusion: "failure", StartedAt: revisionAt.Add(-time.Minute),
				CompletedAt: revisionAt, URL: "https://github.com/" + head.Repo + "/runs/2", Output: cievidence.Output{Title: "lint failed"}}},
		},
		Statuses: []CopiedStatus{
			{Status: cievidence.Status{Context: "deploy/preview", State: "success", CreatedAt: revisionAt, ID: 21, CreatorLogin: "octocat", CreatorID: 583231}},
			{Status: cievidence.Status{Context: "docs/build", State: "pending", CreatedAt: revisionAt, ID: 22}},
		},
	}
	applied, err := ApplyCIHeadRevision(ctx, tx, rev, newerCIObservation[CopiedCheck], newerCIObservation[CopiedStatus])
	if err != nil || !applied.Applied {
		t.Fatalf("apply revision 1 of %s@%s = %+v, %v; want it applied", head.Repo, head.HeadSHA, applied, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the revision of %s@%s: %v", head.Repo, head.HeadSHA, err)
	}
}

// readCIHeadRows is how many rows each table of the copy holds of head.
func readCIHeadRows(t *testing.T, ctx context.Context, pool *store.Pool, head CIHead) ciHeadRows {
	t.Helper()
	var rows ciHeadRows
	if err := pool.QueryRow(ctx, `
		select (select count(*) from ci_heads where repo = $1 and head_sha = $2),
			(select count(*) from ci_head_checks where repo = $1 and head_sha = $2),
			(select count(*) from ci_head_statuses where repo = $1 and head_sha = $2)`,
		head.Repo, head.HeadSHA).Scan(&rows.heads, &rows.checks, &rows.statuses); err != nil {
		t.Fatalf("count the rows of %s@%s: %v", head.Repo, head.HeadSHA, err)
	}
	return rows
}

// wantCIHeadRows fails the test for each table of the copy that holds another number of rows of
// head than want says, naming the table, so a retention that deletes a head from one table and
// leaves it in another fails on the table it left.
func wantCIHeadRows(t *testing.T, ctx context.Context, pool *store.Pool, head CIHead, want ciHeadRows, why string) {
	t.Helper()
	got := readCIHeadRows(t, ctx, pool, head)
	for _, table := range []struct {
		name      string
		got, want int
	}{
		{"ci_heads", got.heads, want.heads},
		{"ci_head_checks", got.checks, want.checks},
		{"ci_head_statuses", got.statuses, want.statuses},
	} {
		if table.got != table.want {
			t.Errorf("%s holds %d rows of %s@%s after the retention, want %d: %s", table.name, table.got, head.Repo, head.HeadSHA, table.want, why)
		}
	}
}

// TestAHeadTheResultsReadCanReadIsKeptAtAnyAge: R3. An issue holds an open pull request and a
// merged one, and the newest revision of each head is 30 days old, with check runs and commit
// statuses. The results read can read both heads, the open one as every read selects it and the
// merged one at a read that names its commit (`?at=`), so the retention deletes nothing of either.
func TestAHeadTheResultsReadCanReadIsKeptAtAnyAge(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 91)
	mergedAt := ciRetentionNow.Add(-40 * 24 * time.Hour)
	for _, row := range []PullRequestHead{
		{Repo: "acme/widgets", Number: 91, HeadSHA: ciKeptOpenHead, HeadRef: "legion/" + issue, BaseRef: "main",
			State: "open", IssueKey: &issue, AttributionSource: "branch", AttributionComplete: true},
		{Repo: "acme/widgets", Number: 92, HeadSHA: ciKeptMergedHead, HeadRef: "legion/" + issue, BaseRef: "main",
			State: "merged", IssueKey: &issue, AttributionSource: "branch", AttributionComplete: true,
			EventAt: &mergedAt, MergedAt: &mergedAt},
	} {
		if err := UpsertPullRequestHead(ctx, pool, nil, row); err != nil {
			t.Fatalf("store %s#%d: %v", row.Repo, row.Number, err)
		}
	}
	heads := []CIHead{CIHeadOf("acme/widgets", ciKeptOpenHead), CIHeadOf("acme/widgets", ciKeptMergedHead)}
	for _, head := range heads {
		writeCIHeadRevision(t, ctx, pool, head, ciRetentionNow.Add(-30*24*time.Hour))
	}

	deleted, err := unrenamed().DeleteCIHeadsTheResultsReadCannotRead(ctx, pool, ciRetentionNow)
	if err != nil {
		t.Fatalf("run the retention: %v", err)
	}
	if deleted != 0 {
		t.Errorf("the retention deleted %d heads, want none: the results read can read both heads", deleted)
	}
	for _, head := range heads {
		wantCIHeadRows(t, ctx, pool, head, ciRowsOfARevision, "the results read can read the head, so the copy keeps it at any age")
	}
}

// TestAHeadTheResultsReadCannotReadIsDeletedSevenDaysAfterItsNewestRevision: R3. No pull request
// has any head of the copy. The newest revision of one head is 8 days old, and the retention
// deletes its rows in all three tables together; the newest revision of another is 6 days old, and
// its rows stay. A head a results read enrolled 30 days ago, which no revision has reached, holds
// no revision to age by, and stays for the backfill to ask intake for.
func TestAHeadTheResultsReadCannotReadIsDeletedSevenDaysAfterItsNewestRevision(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	old, recent := CIHeadOf("acme/widgets", ciEightDaysOldHead), CIHeadOf("acme/widgets", ciSixDaysOldHead)
	writeCIHeadRevision(t, ctx, pool, old, ciRetentionNow.Add(-8*24*time.Hour))
	writeCIHeadRevision(t, ctx, pool, recent, ciRetentionNow.Add(-6*24*time.Hour))
	enrolled := CIHeadOf("acme/widgets", ciEnrolledHead)
	if _, err := RecordCIParity(ctx, pool, nil, []CIHead{enrolled}, ciRetentionNow.Add(-30*24*time.Hour)); err != nil {
		t.Fatalf("enroll %s@%s: %v", enrolled.Repo, enrolled.HeadSHA, err)
	}

	deleted, err := unrenamed().DeleteCIHeadsTheResultsReadCannotRead(ctx, pool, ciRetentionNow)
	if err != nil {
		t.Fatalf("run the retention: %v", err)
	}
	if deleted != 1 {
		t.Errorf("the retention deleted %d heads, want 1: the head whose newest revision is 8 days old", deleted)
	}
	wantCIHeadRows(t, ctx, pool, old, ciHeadRows{}, "no read can read the head, and its newest revision is more than 7 days old")
	wantCIHeadRows(t, ctx, pool, recent, ciRowsOfARevision, "its newest revision is less than 7 days old")
	wantCIHeadRows(t, ctx, pool, enrolled, ciHeadRows{heads: 1}, "no revision of the head has arrived, so it has none to age by")
}

// ciBackfillStart is the moment each backfill test's loop starts at on its fake clock, and so the
// moment of its first pass.
var ciBackfillStart = time.Date(2026, time.December, 9, 12, 0, 0, 0, time.UTC)

// ciNumberedHeads is the n heads of repo whose commits are numbered first on (commitNumbered).
func ciNumberedHeads(repo string, first, n int) []CIHead {
	heads := make([]CIHead, n)
	for i := range heads {
		heads[i] = CIHeadOf(repo, commitNumbered(first+i))
	}
	return heads
}

// enrollCIHeads enrolls heads at enrolledAt, as a results read that found the copy holds no
// revision of them does (RecordCIParity).
func enrollCIHeads(t *testing.T, ctx context.Context, pool *store.Pool, enrolledAt time.Time, heads ...CIHead) {
	t.Helper()
	if _, err := RecordCIParity(ctx, pool, nil, heads, enrolledAt); err != nil {
		t.Fatalf("enroll %d heads: %v", len(heads), err)
	}
}

// ciHeadAsks is the ask a test hands its backfill loop (CIHeadAsk). It keeps each head it is
// handed, in order, and then answers what answer does, or that it asked where answer is nil.
type ciHeadAsks struct {
	mu     sync.Mutex
	heads  []CIHead
	answer CIHeadAsk
}

func (a *ciHeadAsks) ask(ctx context.Context, head CIHead, now time.Time) error {
	a.mu.Lock()
	a.heads = append(a.heads, head)
	a.mu.Unlock()
	if a.answer == nil {
		return nil
	}
	return a.answer(ctx, head, now)
}

// handed is every head the ask has been handed so far, in order.
func (a *ciHeadAsks) handed() []CIHead {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.heads)
}

// ciBackfillRun is one process's backfill loop over a test's database: its Run on a lease
// reservation of its own (storetest.Leases) and on a fake clock of its own, which stands at the
// run's start as Run begins, so the first pass is at that moment and each later pass comes when
// the test moves the fake past the loop's next tick. It keeps its log, one JSON object a line, and
// the heads its ask was handed, of which seen were handed in the passes passAt has returned.
type ciBackfillRun struct {
	clock *clocktest.Fake
	asks  *ciHeadAsks
	logs  *logtest.Buffer
	seen  int
}

// ciBackfillBesideLease is the lease of the pass a test's loop runs the backfill beside, and
// ciBackfillBesideInterval its period: the registry prune's minute (processes.PruneInterval), the
// pass the server runs the backfill beside.
const (
	ciBackfillBesideLease    = "ci-head-backfill-test-beside"
	ciBackfillBesideInterval = time.Minute
)

// startCIBackfill starts the backfill loop of pool, of no rename pairs, asking through asks, at
// start on a fake clock, beside a pass that does nothing, and stops it when the test ends.
func startCIBackfill(t *testing.T, pool *store.Pool, start time.Time, asks *ciHeadAsks) *ciBackfillRun {
	t.Helper()
	return startCIBackfillWith(t, pool, start, asks, CIHeadBudget{}, func(context.Context) {})
}

// startCIBackfillWith is startCIBackfill whose backfill holds back the heads of each installation
// budget says is low on budget (CIHeadBackfill.HoldBackBy), and whose loop runs it beside beside,
// the pass it runs every ciBackfillBesideInterval under ciBackfillBesideLease, on its goroutine
// and lease connection.
func startCIBackfillWith(t *testing.T, pool *store.Pool, start time.Time, asks *ciHeadAsks, budget CIHeadBudget, beside func(context.Context)) *ciBackfillRun {
	t.Helper()
	run := &ciBackfillRun{clock: clocktest.New(start), asks: asks, logs: &logtest.Buffer{}}
	backfill := NewCIHeadBackfill(pool, unrenamed(), asks.ask, run.clock, slog.New(slog.NewJSONHandler(run.logs, nil))).
		HoldBackBy(budget)
	leases := storetest.Leases(t, pool)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		backfill.Run(ctx, leases, LeasedPass{Lease: ciBackfillBesideLease, Interval: ciBackfillBesideInterval, Pass: beside})
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the backfill's Run to return once its context ended", done)
	})
	return run
}

// ciBackfillPass is what one pass did: the heads its ask was handed, in order, and its line
// ci_head_backfill_pass, decoded.
type ciBackfillPass struct {
	handed []CIHead
	line   map[string]any
}

// ciBackfillPassLine is line decoded (decodedLine), and whether it is the line a pass logs.
func ciBackfillPassLine(line string) (map[string]any, bool) {
	decoded, ok := decodedLine(line)
	return decoded, ok && decoded["msg"] == ciHeadBackfillPassLine
}

// isCIBackfillPassLine is whether line is the line a pass logs.
func isCIBackfillPassLine(line string) bool {
	_, ok := ciBackfillPassLine(line)
	return ok
}

// isCIBackfillSkipLine is whether line is the line duty.Exclusive logs of a tick of the backfill's
// lease that ran no pass.
func isCIBackfillSkipLine(line string) bool {
	decoded, ok := decodedLine(line)
	return ok && decoded["msg"] == "dispatch duty: leased pass skipped" && decoded["lease"] == ciHeadBackfillLease
}

// passAt moves the run's fake to at, where it does not stand there already, and waits for the one
// pass that brings, at at: its line, which the pass logs last, so every ask it made has returned.
// at is at least the loop's period after the pass before it, so the fake passes the loop's next
// tick.
func (run *ciBackfillRun) passAt(t *testing.T, at time.Time) ciBackfillPass {
	t.Helper()
	if !run.clock.Now().Equal(at) {
		run.clock.Set(at)
	}
	logged := testwait.Next(t, "the backfill's pass at "+at.Format(time.RFC3339), run.logs.Stream(), isCIBackfillPassLine)
	line, _ := ciBackfillPassLine(logged)
	handed := run.asks.handed()
	pass := ciBackfillPass{handed: handed[run.seen:], line: line}
	run.seen = len(handed)
	return pass
}

// ciBackfillFields are the fields of the line a pass logs, in the order it logs them.
var ciBackfillFields = [...]string{"enrolled", "held", "held_back", "asked", "waiting", "deleted"}

// wantCIBackfillLine fails the test for each field of want whose count the pass's line does not
// hold, naming the field.
func wantCIBackfillLine(t *testing.T, pass ciBackfillPass, want map[string]int) {
	t.Helper()
	for _, field := range ciBackfillFields {
		count, ok := want[field]
		if !ok {
			continue
		}
		if got := pass.line[field]; got != float64(count) {
			t.Errorf("the pass's line holds %s %v, want %d: %v", field, got, count, pass.line)
		}
	}
}

// TestTheBackfillAsksAtMost10HeadsAPass: R2. 15 enrolled heads hold no revision, none of them asked
// before. The first pass asks intake for 10 of them, the bound of a pass, and the pass a period
// later asks for the other 5 and for none of the first 10, which were asked within the hour.
func TestTheBackfillAsksAtMost10HeadsAPass(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	heads := ciNumberedHeads("acme/widgets", 1, 15)
	enrollCIHeads(t, ctx, pool, ciBackfillStart.Add(-time.Hour), heads...)
	run := startCIBackfill(t, pool, ciBackfillStart, &ciHeadAsks{})

	first := run.passAt(t, ciBackfillStart)
	if len(first.handed) != 10 {
		t.Fatalf("the first pass asked intake for %d heads, want 10 of the 15 enrolled", len(first.handed))
	}
	wantCIBackfillLine(t, first, map[string]int{"asked": 10})
	second := run.passAt(t, ciBackfillStart.Add(ciHeadBackfillInterval))
	if len(second.handed) != 5 {
		t.Fatalf("the second pass asked intake for %d heads, want the 5 the first pass left", len(second.handed))
	}
	wantCIBackfillLine(t, second, map[string]int{"asked": 5})
	asked := map[CIHead]int{}
	for _, head := range first.handed {
		asked[head]++
	}
	for _, head := range second.handed {
		if asked[head] != 0 {
			t.Errorf("the second pass asked again for %s@%s, which the first pass asked for a period before", head.Repo, head.HeadSHA)
		}
		asked[head]++
	}
	for _, head := range heads {
		if asked[head] != 1 {
			t.Errorf("the two passes asked for %s@%s %d times, want once", head.Repo, head.HeadSHA, asked[head])
		}
	}
}

// TestTheBackfillAsksTheHeadDueLongestFirst: R2. A pass asks for the heads in the order each
// became due, the oldest first: a head never asked is due from its enrollment, and a head asked
// before is due an hour after its last ask. Each row runs on a database of its own.
//
// In "an older head behind newer heads that sort before it", 15 heads of acme/widgets are
// enrolled 3 hours before the first pass, then a head O of zz-org/tools, a repository that sorts
// after every other, 2 hours before it, and a minute before each of three passes a period apart 10
// newer heads of acme/gadgets, which sorts before O's: the first pass asks for 10 of the 15, and
// the second for the other 5 and for O, which no head enrolled after it passes over.
//
// In "a head asked over an hour ago between heads due before and after it", 8 heads are enrolled
// 3 hours before the pass; a head B 2 minutes before it; a head A, enrolled 3 hours before the pass
// and asked 61 minutes before it, so due a minute before it; and a head C 30 seconds before it.
// The pass asks for the 8, B and A, in that order, and not for C.
//
// In "a head due an hour after its ask between two heads due with it", a head A is asked exactly
// CIHeadAskAgainAfter before a moment half an hour before the pass, and heads B and C, whose SHAs
// sort before and after A's, are enrolled at that moment. The listing orders by an hour of its own
// (ciHeadsToAskStatement, the index ci_heads_unheld), which makes A due at that moment with B and
// C, so the pass asks for B, A and C, by SHA; an hour a microsecond longer would ask for A last,
// and one a microsecond shorter for A first.
func TestTheBackfillAsksTheHeadDueLongestFirst(t *testing.T) {
	t.Parallel()
	t.Run("an older head behind newer heads that sort before it", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		early := ciNumberedHeads("acme/widgets", 1, 15)
		enrollCIHeads(t, ctx, pool, ciBackfillStart.Add(-3*time.Hour), early...)
		older := CIHeadOf("zz-org/tools", commitNumbered(100))
		enrollCIHeads(t, ctx, pool, ciBackfillStart.Add(-2*time.Hour), older)
		// enrollNewer enrolls the 10 newer heads of the pass at at, a minute before it.
		enrollNewer := func(pass int, at time.Time) {
			enrollCIHeads(t, ctx, pool, at.Add(-time.Minute), ciNumberedHeads("acme/gadgets", 1000+10*pass, 10)...)
		}
		// The loop's first pass comes as it starts, so that pass's newer heads are enrolled before.
		enrollNewer(1, ciBackfillStart)
		run := startCIBackfill(t, pool, ciBackfillStart, &ciHeadAsks{})
		askedIn := 0
		for pass := 1; pass <= 3; pass++ {
			at := ciBackfillStart.Add(time.Duration(pass-1) * ciHeadBackfillInterval)
			if pass > 1 {
				enrollNewer(pass, at)
			}
			if slices.Contains(run.passAt(t, at).handed, older) {
				askedIn = pass
			}
		}
		if askedIn != 2 {
			t.Errorf("O, %s@%s, was asked in pass %d of the three (0 for none), want the second: only the 15 heads enrolled before it became due before it, and the first pass asks for 10 of them",
				older.Repo, older.HeadSHA, askedIn)
		}
	})
	t.Run("a head asked over an hour ago between heads due before and after it", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		first := ciNumberedHeads("acme/widgets", 1, 8)
		b, a, c := ciKeyOf(ciTestHead(21)), ciKeyOf(ciTestHead(22)), ciKeyOf(ciTestHead(23))
		enrollCIHeads(t, ctx, pool, ciBackfillStart.Add(-3*time.Hour), append(slices.Clone(first), a)...)
		if _, err := markCIHeadAsked(ctx, pool, a, ciBackfillStart.Add(-61*time.Minute)); err != nil {
			t.Fatalf("record the ask of A, %s@%s: %v", a.Repo, a.HeadSHA, err)
		}
		enrollCIHeads(t, ctx, pool, ciBackfillStart.Add(-2*time.Minute), b)
		enrollCIHeads(t, ctx, pool, ciBackfillStart.Add(-30*time.Second), c)
		run := startCIBackfill(t, pool, ciBackfillStart, &ciHeadAsks{})

		pass := run.passAt(t, ciBackfillStart)
		if want := append(slices.Clone(first), b, a); !slices.Equal(pass.handed, want) {
			t.Errorf("the pass asked intake for %v, want the 8 heads due first, B and A, in that order, %v: A became due a minute before the pass, after B and before C", pass.handed, want)
		}
	})
	t.Run("a head due an hour after its ask between two heads due with it", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		b, a, c := ciKeyOf(ciTestHead(1)), ciKeyOf(ciTestHead(2)), ciKeyOf(ciTestHead(3))
		due := ciBackfillStart.Add(-30 * time.Minute)
		enrollCIHeads(t, ctx, pool, due.Add(-3*time.Hour), a)
		if _, err := markCIHeadAsked(ctx, pool, a, due.Add(-CIHeadAskAgainAfter)); err != nil {
			t.Fatalf("record the ask of A, %s@%s: %v", a.Repo, a.HeadSHA, err)
		}
		enrollCIHeads(t, ctx, pool, due, b, c)
		run := startCIBackfill(t, pool, ciBackfillStart, &ciHeadAsks{})

		pass := run.passAt(t, ciBackfillStart)
		if want := []CIHead{b, a, c}; !slices.Equal(pass.handed, want) {
			t.Errorf("the pass asked intake for %v, want B, A and C, by SHA, %v: A, asked CIHeadAskAgainAfter (%s) before B and C were enrolled, is due with them where the listing's hour is CIHeadAskAgainAfter",
				pass.handed, want, CIHeadAskAgainAfter)
		}
	})
}

// ciBudgetInstallations is the installation lookup of
// TestTheBackfillHoldsBackTheHeadsOfAnInstallationLowOnBudget: acme/widgets on installation 1, and
// example-org/gadgets on installation 2.
var ciBudgetInstallations = map[string]int64{"acme/widgets": 1, "example-org/gadgets": 2}

// ciCoreReadings is the newest core reading of each installation that a test's backfill reads
// (CIHeadBudget.NewestCore), which the test changes between passes.
type ciCoreReadings struct {
	mu       sync.Mutex
	readings map[int64]githubrate.Bucket
}

// set makes reading installation's newest core reading, or leaves the installation with none
// where reading is nil.
func (r *ciCoreReadings) set(installation int64, reading *githubrate.Bucket) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if reading == nil {
		delete(r.readings, installation)
		return
	}
	r.readings[installation] = *reading
}

func (r *ciCoreReadings) newestCore(installation int64) (githubrate.Bucket, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	reading, ok := r.readings[installation]
	return reading, ok
}

// budget is the backfill's budget over the readings, whose installation lookup answers
// ciBudgetInstallations.
func (r *ciCoreReadings) budget() CIHeadBudget {
	return CIHeadBudget{
		InstallationOf: func(_ context.Context, owner, name string) (int64, error) {
			if installation, ok := ciBudgetInstallations[owner+"/"+name]; ok {
				return installation, nil
			}
			return 0, fmt.Errorf("no installation of the App covers %s/%s", owner, name)
		},
		NewestCore: r.newestCore,
	}
}

// TestTheBackfillHoldsBackTheHeadsOfAnInstallationLowOnBudget: R2. Each row runs on a database of
// its own. Each of the first four enrolls, all at one moment, heads of two installations that hold
// no revision, none of them asked before: more heads of acme/widgets, on installation 1, than a
// page of the backfill's list (ciHeadsToAskAPage), which come first in its order, as the heads
// became due at once and acme/widgets sorts first, and three of example-org/gadgets, on
// installation 2, which has no reading. Installation 1's limit is 15,000.
//
// In "a reading above 80% since the reset", installation 1's newest reading, of a counter that
// resets after the pass, has used 81% of its limit: the pass asks for none of its heads, counts
// each of them as held back for budget, and asks for installation 2's three heads, past every page
// of installation 1's.
//
// In "a later reading at 50%", after that pass, the pass a period later reads installation 1 at
// 50% of its limit and asks for the first 10 of the heads held back a period before: a head held
// back is not recorded as asked, and installation 2's heads, asked within the hour, are not asked
// again.
//
// In "a reading above 80% whose reset has passed", installation 1's reading at 81% is of a counter
// that has reset since, which holds nothing back: the pass asks for 10 of its heads, the bound of a
// pass.
//
// In "no reading", nothing has read installation 1's counter, which holds nothing back: the pass
// asks for 10 of its heads.
//
// In "a lookup that runs out of time", four heads each of acme/widgets, example-org/gadgets and
// example-user/tools, which sort in that order, are enrolled at one moment, and the newest reading
// of every installation has used 81% of its limit since its counter's last reset. The lookup of
// acme/widgets' installation runs out of time, as one does where GitHub does not answer. The pass
// looks that installation up once, logs the repository once at WARN, and looks up no other
// installation: it holds back no head of the three repositories and asks for the first 10, the
// bound of a pass, so a GitHub that answers no lookup holds the goroutine the backfill shares for
// one lookup's bound and not for one a repository.
func TestTheBackfillHoldsBackTheHeadsOfAnInstallationLowOnBudget(t *testing.T) {
	t.Parallel()
	widgets := ciNumberedHeads("acme/widgets", 1, ciHeadsToAskAPage+5)
	gadgets := ciNumberedHeads("example-org/gadgets", 1, 3)
	sinceReset := ciBackfillStart.Add(30 * time.Minute)
	low := &githubrate.Bucket{Used: 12150, Limit: 15000, Reset: sinceReset}
	half := &githubrate.Bucket{Used: 7500, Limit: 15000, Reset: sinceReset}
	lowBeforeReset := &githubrate.Bucket{Used: 12150, Limit: 15000, Reset: ciBackfillStart.Add(-time.Minute)}
	// A step is one pass: installation 1's newest reading at it, nil for none, the heads it asks
	// intake for, in order, and how many heads it holds back for budget.
	type step struct {
		after    time.Duration
		reading  *githubrate.Bucket
		want     []CIHead
		heldBack int
		why      string
	}
	heldBack := step{0, low, gadgets, len(widgets), "installation 1 has used 81% of its limit since its counter's last reset"}
	for _, row := range []struct {
		name  string
		steps []step
	}{
		{"a reading above 80% since the reset", []step{heldBack}},
		{"a later reading at 50%", []step{heldBack, {ciHeadBackfillInterval, half, widgets[:10], 0,
			"installation 1's later reading has used 50% of its limit, and installation 2's heads were asked within the hour"}}},
		{"a reading above 80% whose reset has passed", []step{{0, lowBeforeReset, widgets[:10], 0,
			"installation 1's reading at 81% is of a counter that has reset since"}}},
		{"no reading", []step{{0, nil, widgets[:10], 0, "nothing has read installation 1's counter"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			enrollCIHeads(t, ctx, pool, ciBackfillStart.Add(-time.Hour), append(slices.Clone(widgets), gadgets...)...)
			readings := &ciCoreReadings{readings: map[int64]githubrate.Bucket{}}
			// The loop's first pass comes as it starts, so the first step's reading is set before.
			readings.set(1, row.steps[0].reading)
			run := startCIBackfillWith(t, pool, ciBackfillStart, &ciHeadAsks{}, readings.budget(), func(context.Context) {})
			for _, step := range row.steps {
				readings.set(1, step.reading)
				pass := run.passAt(t, ciBackfillStart.Add(step.after))
				if !slices.Equal(pass.handed, step.want) {
					t.Fatalf("the pass %s after the start asked intake for %d heads %v, want %d heads %v: %s",
						step.after, len(pass.handed), pass.handed, len(step.want), step.want, step.why)
				}
				wantCIBackfillLine(t, pass, map[string]int{"held_back": step.heldBack, "asked": len(step.want)})
			}
		})
	}
	t.Run("a lookup that runs out of time", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		repos := []string{"acme/widgets", "example-org/gadgets", "example-user/tools"}
		var heads []CIHead
		for _, repo := range repos {
			heads = append(heads, ciNumberedHeads(repo, 1, 4)...)
		}
		enrollCIHeads(t, ctx, pool, ciBackfillStart.Add(-time.Hour), heads...)
		var mu sync.Mutex
		lookups := map[string]int{}
		budget := CIHeadBudget{
			InstallationOf: func(_ context.Context, owner, name string) (int64, error) {
				repo := owner + "/" + name
				mu.Lock()
				lookups[repo]++
				mu.Unlock()
				if repo == repos[0] {
					return 0, fmt.Errorf("read the installation of %s: %w", repo, context.DeadlineExceeded)
				}
				return int64(slices.Index(repos, repo) + 1), nil
			},
			NewestCore: func(int64) (githubrate.Bucket, bool) { return *low, true },
		}
		run := startCIBackfillWith(t, pool, ciBackfillStart, &ciHeadAsks{}, budget, func(context.Context) {})

		pass := run.passAt(t, ciBackfillStart)
		if want := heads[:10]; !slices.Equal(pass.handed, want) {
			t.Errorf("the pass asked intake for %d heads %v, want the first 10 %v: once a lookup ran out of time, the pass holds back no head of a repository it has not looked up",
				len(pass.handed), pass.handed, want)
		}
		wantCIBackfillLine(t, pass, map[string]int{"held_back": 0, "asked": 10})
		mu.Lock()
		looked := maps.Clone(lookups)
		mu.Unlock()
		if want := map[string]int{repos[0]: 1}; !maps.Equal(looked, want) {
			t.Errorf("the pass looked up the installations of %v, want %v: the lookup of %s ran out of time, which ends the pass's lookups", looked, want, repos[0])
		}
		warned := 0
		for _, line := range logtest.JSONLines(t, run.logs.String()) {
			if line["level"] == "WARN" && line["repo"] == repos[0] {
				warned++
			}
		}
		if warned != 1 {
			t.Errorf("%d WARN lines name %s, whose lookup ran out of time, want one: %s", warned, repos[0], run.logs.String())
		}
	})
}

// TestAHeadAskedInTheLastHourIsNotAskedAgain: R2. An enrolled head that holds no revision is asked
// for at the first pass. The pass 59 minutes later leaves it out, as it was asked within the hour,
// and the pass 61 minutes after the ask asks for it again, as the copy still holds no revision.
func TestAHeadAskedInTheLastHourIsNotAskedAgain(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	head := ciKeyOf(ciTestHead(1))
	enrollCIHeads(t, ctx, pool, ciBackfillStart.Add(-time.Hour), head)
	run := startCIBackfill(t, pool, ciBackfillStart, &ciHeadAsks{})
	for _, step := range []struct {
		after time.Duration
		want  []CIHead
		why   string
	}{
		{0, []CIHead{head}, "the head is enrolled, holds no revision and was never asked for"},
		{59 * time.Minute, nil, "the head was asked for 59 minutes before, within the hour"},
		{61 * time.Minute, []CIHead{head}, "the head was asked for 61 minutes before and still holds no revision"},
	} {
		pass := run.passAt(t, ciBackfillStart.Add(step.after))
		if !slices.Equal(pass.handed, step.want) {
			t.Fatalf("the pass %s after the first asked intake for %v, want %v: %s", step.after, pass.handed, step.want, step.why)
		}
		wantCIBackfillLine(t, pass, map[string]int{"asked": len(step.want)})
	}
}

// TestAHeadWithARevisionIsAskedNoMore: R2. An enrolled head is asked for at the first pass, and
// then intake's revision of it is applied (ApplyCIHeadRevision). No later pass asks for it again,
// neither the one 61 minutes after the ask nor the one a day after it.
func TestAHeadWithARevisionIsAskedNoMore(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	head := ciKeyOf(ciTestHead(1))
	enrollCIHeads(t, ctx, pool, ciBackfillStart.Add(-time.Hour), head)
	run := startCIBackfill(t, pool, ciBackfillStart, &ciHeadAsks{})
	if first := run.passAt(t, ciBackfillStart); !slices.Equal(first.handed, []CIHead{head}) {
		t.Fatalf("the first pass asked intake for %v, want the enrolled head %v", first.handed, head)
	}
	writeCIHeadRevision(t, ctx, pool, head, ciBackfillStart.Add(time.Minute))
	for _, after := range []time.Duration{61 * time.Minute, 25 * time.Hour} {
		pass := run.passAt(t, ciBackfillStart.Add(after))
		if len(pass.handed) != 0 {
			t.Fatalf("the pass %s after the ask asked intake for %v, want nothing: the copy holds a revision of the head", after, pass.handed)
		}
		wantCIBackfillLine(t, pass, map[string]int{"asked": 0, "held": 1, "waiting": 0})
	}
}

// TestAFailedAskIsLoggedAndAskedAgainAtTheNextPass: R2. Of two enrolled heads, the ask of one
// fails. The pass logs that head at WARN, counts the one ask it sent, and still logs its line; the
// pass a period later asks for the head whose ask failed again, and not for the other, asked within
// the hour.
func TestAFailedAskIsLoggedAndAskedAgainAtTheNextPass(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	failing, sent := ciKeyOf(ciTestHead(1)), ciKeyOf(ciTestHead(2))
	enrollCIHeads(t, ctx, pool, ciBackfillStart.Add(-time.Hour), failing, sent)
	run := startCIBackfill(t, pool, ciBackfillStart, &ciHeadAsks{answer: func(_ context.Context, head CIHead, _ time.Time) error {
		if head == failing {
			return errors.New("intake's bucket refused the read request")
		}
		return nil
	}})

	first := run.passAt(t, ciBackfillStart)
	handed := slices.Clone(first.handed)
	slices.SortFunc(handed, compareCIHeads)
	if want := []CIHead{failing, sent}; !slices.Equal(handed, want) {
		t.Fatalf("the first pass asked intake for %v, want both enrolled heads %v", first.handed, want)
	}
	wantCIBackfillLine(t, first, map[string]int{"asked": 1})
	if _, ok := logtest.LineWhere(logtest.JSONLines(t, run.logs.String()), func(line map[string]any) bool {
		return line["level"] == "WARN" && line["repo"] == failing.Repo && line["head"] == failing.HeadSHA
	}); !ok {
		t.Errorf("no WARN line names the head whose ask failed, %s@%s: %s", failing.Repo, failing.HeadSHA, run.logs.String())
	}
	second := run.passAt(t, ciBackfillStart.Add(ciHeadBackfillInterval))
	if want := []CIHead{failing}; !slices.Equal(second.handed, want) {
		t.Fatalf("the second pass asked intake for %v, want %v: the head whose ask failed, and not the head asked within the hour", second.handed, want)
	}
}

// TestAFailedAskRestoresItsPreviousRecord checks the durable record after a failed send.
// A failed or cancelled send restores a null or due previous asked_at. A newer timestamp
// recorded before the failed send returns survives the old attempt's restore.
func TestAFailedAskRestoresItsPreviousRecord(t *testing.T) {
	t.Parallel()
	previous := ciBackfillStart.Add(-2 * time.Hour)
	newer := ciBackfillStart.Add(time.Minute)
	for _, tc := range []struct {
		name         string
		previous     *time.Time
		cancelCaller bool
		recordNewer  bool
	}{
		{name: "a failed first ask"},
		{name: "a failed repeat ask", previous: &previous},
		{name: "a cancelled first ask", cancelCaller: true},
		{name: "a cancelled repeat ask", previous: &previous, cancelCaller: true},
		{name: "a newer ask before the failed send returns", previous: &previous, recordNewer: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			head := ciKeyOf(ciTestHead(1))
			enrollCIHeads(t, ctx, pool, ciBackfillStart.Add(-3*time.Hour), head)
			if tc.previous != nil {
				if _, err := markCIHeadAsked(ctx, pool, head, *tc.previous); err != nil {
					t.Fatalf("record the previous ask: %v", err)
				}
			}
			askCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			asks := &ciHeadAsks{answer: func(sendCtx context.Context, head CIHead, now time.Time) error {
				var recordedAt time.Time
				if err := pool.QueryRow(ctx, `select asked_at from ci_heads where repo = $1 and head_sha = $2`, head.Repo, head.HeadSHA).Scan(&recordedAt); err != nil {
					t.Fatalf("read the committed ask before the send returns: %v", err)
				}
				if !recordedAt.Equal(now) {
					t.Fatalf("the send sees its ask recorded at %s, want this attempt's moment %s", recordedAt, now)
				}
				if tc.recordNewer {
					if _, err := markCIHeadAsked(ctx, pool, head, newer); err != nil {
						t.Fatalf("record a newer ask before the failed send returns: %v", err)
					}
				}
				if tc.cancelCaller {
					cancel()
					return sendCtx.Err()
				}
				return errors.New("intake's bucket refused the read request")
			}}
			logs := &logtest.Buffer{}
			backfill := NewCIHeadBackfill(pool, unrenamed(), asks.ask, clocktest.New(ciBackfillStart),
				slog.New(slog.NewJSONHandler(logs, nil)))

			backfill.askIntake(askCtx, ciBackfillStart)
			if handed := asks.handed(); len(handed) != 1 {
				t.Fatalf("the pass sent %d asks, %v; want exactly one for the enrolled head", len(handed), handed)
			}
			var askedAt *time.Time
			if err := pool.QueryRow(ctx, `select asked_at from ci_heads where repo = $1 and head_sha = $2`, head.Repo, head.HeadSHA).Scan(&askedAt); err != nil {
				t.Fatalf("read the durable ask after askIntake returns: %v", err)
			}
			want := tc.previous
			if tc.recordNewer {
				want = &newer
			}
			if want == nil {
				if askedAt != nil {
					t.Errorf("the failed first ask leaves asked_at %s, want null", *askedAt)
				}
			} else if askedAt == nil || !askedAt.Equal(*want) {
				t.Errorf("the failed ask leaves asked_at %v, want %s", askedAt, *want)
			}
		})
	}
}

// TestTheBackfillRunsInOneProcessAtATime: R2, R3. The backfill makes one pass a period, in one
// process at a time, and a slow pass of the loop it runs beside puts its due pass off to that
// pass's end and never out of the period it fell due in. Each row runs on a database of its own.
//
// In "two processes on one database", two processes run the backfill's loop on one database, each
// on its own lease connection. The first one's pass holds its ask of the one enrolled head, and so
// the lease. The second one's pass, at the same moment, asks intake for nothing, deletes nothing of
// the head the retention removes, and logs no line of a pass: its tick logs only that the lease was
// held. The first process records its ask before sending it. Once the ask returns, its pass
// deletes that head's rows and logs its line.
//
// In "a slow pass beside the backfill", one process runs the backfill beside another loop's pass,
// on one goroutine. Its first pass at the start asks for the one enrolled head. The pass beside it,
// ticking when the backfill's next pass falls due, holds the goroutine for three minutes; a head
// enrolled meanwhile waits. Once that pass returns, the backfill's due pass runs at once, within
// the period it fell due in, and asks for that head.
func TestTheBackfillRunsInOneProcessAtATime(t *testing.T) {
	t.Parallel()
	t.Run("two processes on one database", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		enrolled, unreadable := ciKeyOf(ciTestHead(1)), ciKeyOf(ciTestHead(2))
		enrollCIHeads(t, ctx, pool, ciBackfillStart.Add(-time.Hour), enrolled)
		writeCIHeadRevision(t, ctx, pool, unreadable, ciBackfillStart.Add(-8*24*time.Hour))

		entered, release := make(chan struct{}), make(chan struct{})
		enter := sync.OnceFunc(func() { close(entered) })
		// Registered before any wait below, so a failure there still lets the first process's ask go.
		letGo := sync.OnceFunc(func() { close(release) })
		t.Cleanup(letGo)
		first := startCIBackfill(t, pool, ciBackfillStart, &ciHeadAsks{answer: func(ctx context.Context, _ CIHead, _ time.Time) error {
			enter()
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}})
		testwait.Receive(t, "the first process's pass to ask intake for the enrolled head", entered)

		second := startCIBackfill(t, pool, ciBackfillStart, &ciHeadAsks{})
		tick := testwait.Next(t, "the second process's first tick to skip or to pass", second.logs.Stream(), func(line string) bool {
			return isCIBackfillSkipLine(line) || isCIBackfillPassLine(line)
		})
		if isCIBackfillPassLine(tick) {
			t.Errorf("the second process ran a pass while the first held the lease: %s", tick)
		}
		if handed := second.asks.handed(); len(handed) != 0 {
			t.Errorf("the second process asked intake for %v while the first held the lease, want nothing", handed)
		}
		wantCIHeadRows(t, ctx, pool, unreadable, ciRowsOfARevision, "the second process's pass ran while the first held the lease")

		letGo()
		pass := first.passAt(t, ciBackfillStart)
		if !slices.Equal(pass.handed, []CIHead{enrolled}) {
			t.Errorf("the first process's pass asked intake for %v, want the enrolled head %v", pass.handed, enrolled)
		}
		wantCIBackfillLine(t, pass, map[string]int{"asked": 1, "deleted": 1})
		wantCIHeadRows(t, ctx, pool, unreadable, ciHeadRows{}, "the first process's pass ran the retention")
		for _, line := range logtest.JSONLines(t, second.logs.String()) {
			if line["msg"] == ciHeadBackfillPassLine {
				t.Errorf("the second process logged a pass's line, want none: %v", line)
			}
		}
	})
	t.Run("a slow pass beside the backfill", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		first, later := ciKeyOf(ciTestHead(1)), ciKeyOf(ciTestHead(2))
		enrollCIHeads(t, ctx, pool, ciBackfillStart.Add(-time.Hour), first)
		due := ciBackfillStart.Add(ciHeadBackfillInterval)
		entered, release := make(chan struct{}), make(chan struct{})
		enter := sync.OnceFunc(func() { close(entered) })
		letGo := sync.OnceFunc(func() { close(release) })
		t.Cleanup(letGo)
		// Only the first pass beside the backfill is slow: it begins at the first tick, which comes
		// once the clock reaches the backfill's next due moment.
		var slowOnce sync.Once
		run := startCIBackfillWith(t, pool, ciBackfillStart, &ciHeadAsks{}, CIHeadBudget{}, func(ctx context.Context) {
			slow := false
			slowOnce.Do(func() { slow = true })
			if !slow {
				return
			}
			enter()
			select {
			case <-release:
			case <-ctx.Done():
			}
		})
		if pass := run.passAt(t, ciBackfillStart); !slices.Equal(pass.handed, []CIHead{first}) {
			t.Fatalf("the first pass asked intake for %v, want the enrolled head %v", pass.handed, first)
		}

		run.clock.Set(due)
		testwait.Receive(t, "the pass beside the backfill to begin at the backfill's next due moment", entered)
		enrollCIHeads(t, ctx, pool, due, later)
		slow := due.Add(3 * time.Minute)
		run.clock.Set(slow)
		if handed := run.asks.handed(); len(handed) != 1 {
			t.Errorf("the backfill asked intake for %v while the pass beside it held their goroutine, want only the first pass's ask", handed)
		}
		letGo()
		pass := run.passAt(t, slow)
		if !slices.Equal(pass.handed, []CIHead{later}) {
			t.Errorf("the pass after the slow one asked intake for %v, want the head enrolled meanwhile %v", pass.handed, later)
		}
		wantCIBackfillLine(t, pass, map[string]int{"asked": 1})
		var askedAt time.Time
		if err := pool.QueryRow(ctx, `select asked_at from ci_heads where repo = $1 and head_sha = $2`, later.Repo, later.HeadSHA).Scan(&askedAt); err != nil {
			t.Fatalf("read the last ask of %s@%s: %v", later.Repo, later.HeadSHA, err)
		}
		if end := due.Add(ciHeadBackfillInterval); askedAt.Before(due) || !askedAt.Before(end) {
			t.Errorf("the pass due at %s asked at %s, want within its period, before %s", due, askedAt, end)
		}
	})
}

// TestEachPassLogsItsHeadCounts: R7. The copy holds three enrolled heads with no revision, two of
// them enrolled 2 hours before the pass (one never asked for, one asked for 30 minutes before) and
// one enrolled 10 minutes before; a head enrolled 3 hours before that holds a revision of a day
// before; a head whose newest revision is 6 days old; and a head no pull request has whose newest
// revision is 8 days old, which the retention deletes. The backfill holds back no installation's
// heads. The pass logs one line, at INFO: 4 heads enrolled, 2 held once the retention has run, 0
// held back for budget, 2 asked (the two not asked within the hour), 2 that wait for a revision
// more than an hour, and 1 deleted.
func TestEachPassLogsItsHeadCounts(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	neverAsked, askedRecently, justEnrolled := ciKeyOf(ciTestHead(1)), ciKeyOf(ciTestHead(2)), ciKeyOf(ciTestHead(3))
	enrolledHeld, held, unreadable := ciKeyOf(ciTestHead(4)), ciKeyOf(ciTestHead(5)), ciKeyOf(ciTestHead(6))
	enrollCIHeads(t, ctx, pool, ciBackfillStart.Add(-2*time.Hour), neverAsked, askedRecently)
	if _, err := markCIHeadAsked(ctx, pool, askedRecently, ciBackfillStart.Add(-30*time.Minute)); err != nil {
		t.Fatalf("record the ask of %s@%s: %v", askedRecently.Repo, askedRecently.HeadSHA, err)
	}
	enrollCIHeads(t, ctx, pool, ciBackfillStart.Add(-10*time.Minute), justEnrolled)
	enrollCIHeads(t, ctx, pool, ciBackfillStart.Add(-3*time.Hour), enrolledHeld)
	writeCIHeadRevision(t, ctx, pool, enrolledHeld, ciBackfillStart.Add(-24*time.Hour))
	writeCIHeadRevision(t, ctx, pool, held, ciBackfillStart.Add(-6*24*time.Hour))
	writeCIHeadRevision(t, ctx, pool, unreadable, ciBackfillStart.Add(-8*24*time.Hour))
	run := startCIBackfill(t, pool, ciBackfillStart, &ciHeadAsks{})

	pass := run.passAt(t, ciBackfillStart)
	handed := slices.Clone(pass.handed)
	slices.SortFunc(handed, compareCIHeads)
	if want := []CIHead{neverAsked, justEnrolled}; !slices.Equal(handed, want) {
		t.Errorf("the pass asked intake for %v, want %v: the enrolled heads with no revision not asked within the hour", pass.handed, want)
	}
	wantCIBackfillLine(t, pass, map[string]int{"enrolled": 4, "held": 2, "held_back": 0, "asked": 2, "waiting": 2, "deleted": 1})
	if pass.line["level"] != "INFO" {
		t.Errorf("the pass's line is at %v, want INFO: %v", pass.line["level"], pass.line)
	}
	lines := 0
	for _, line := range logtest.JSONLines(t, run.logs.String()) {
		if line["msg"] == ciHeadBackfillPassLine {
			lines++
		}
	}
	if lines != 1 {
		t.Errorf("one pass logged %d lines %s, want one: %s", lines, ciHeadBackfillPassLine, run.logs.String())
	}
}

// The heads of TestAnEnrolledHeadIsAskedOfIntakeAtAnyAge: an issue's open pull request head, and
// another issue's newest head, of a pull request merged 30 days before the pass.
const (
	ciAskedOpenHead   = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
	ciAskedMergedHead = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
)

// TestAnEnrolledHeadIsAskedOfIntakeAtAnyAge: R2. Two heads hold no revision: an issue's open pull
// request head, enrolled at the pass, and the newest head of another issue, whose pull request
// merged 30 days before the pass and which a results read enrolled at its merge. One pass of the
// loop, asking through Dispatch's one sender of intake's read request (CIHeadReads) on a
// connection made as the server makes the revisions reader's (natsgrant.DispatchCIRevisionsInbox),
// puts the read request of each head in the CI store, a bucket the test makes as intake does (the
// server makes none): at the head's key (cievidence.AskKey), naming the head, the backfill's reason
// and the pass's moment. The copy records that moment as each head's last ask.
func TestAnEnrolledHeadIsAskedOfIntakeAtAnyAge(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	url := testnats.URL(t)
	intake := testnats.Connect(t, url)
	t.Cleanup(intake.Close)
	js, err := jetstream.New(intake, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	bucket, err := js.CreateKeyValue(testnats.Context(t), jetstream.KeyValueConfig{Bucket: cievidence.BucketName, History: 1, Storage: jetstream.FileStorage})
	if err != nil {
		t.Fatalf("make the CI store %s: %v", cievidence.BucketName, err)
	}
	conn, err := natsgo.Connect(url, natsgo.Name(t.Name()+"/ci-reads"), natsgo.CustomInboxPrefix(natsgrant.DispatchCIRevisionsInbox))
	if err != nil {
		t.Fatalf("connect the sender: %v", err)
	}
	t.Cleanup(conn.Close)

	openIssue, mergedIssue := seedHeadIssue(t, ctx, pool, 95), seedHeadIssue(t, ctx, pool, 96)
	mergedAt := ciBackfillStart.Add(-30 * 24 * time.Hour)
	for _, row := range []PullRequestHead{
		{Repo: "acme/widgets", Number: 95, HeadSHA: ciAskedOpenHead, HeadRef: "legion/" + openIssue, BaseRef: "main",
			State: "open", IssueKey: &openIssue, AttributionSource: "branch", AttributionComplete: true},
		{Repo: "acme/widgets", Number: 96, HeadSHA: ciAskedMergedHead, HeadRef: "legion/" + mergedIssue, BaseRef: "main",
			State: "merged", IssueKey: &mergedIssue, AttributionSource: "branch", AttributionComplete: true,
			EventAt: &mergedAt, MergedAt: &mergedAt},
	} {
		if err := UpsertPullRequestHead(ctx, pool, nil, row); err != nil {
			t.Fatalf("store %s#%d: %v", row.Repo, row.Number, err)
		}
	}
	open, merged := CIHeadOf("acme/widgets", ciAskedOpenHead), CIHeadOf("acme/widgets", ciAskedMergedHead)
	enrollCIHeads(t, ctx, pool, ciBackfillStart, open)
	enrollCIHeads(t, ctx, pool, mergedAt, merged)
	reads := NewCIHeadReads(conn)
	run := startCIBackfill(t, pool, ciBackfillStart, &ciHeadAsks{answer: reads.AskForBackfill})

	pass := run.passAt(t, ciBackfillStart)
	wantCIBackfillLine(t, pass, map[string]int{"asked": 2})
	for _, head := range []CIHead{open, merged} {
		want := cievidence.ReadRequest{Head: cievidence.Head{Owner: "acme", Repo: "widgets", SHA: head.HeadSHA},
			Reason: ciHeadBackfillReason, AskedAt: ciBackfillStart}
		key := cievidence.AskKey(want.Head)
		entry, err := bucket.Get(ctx, key)
		if err != nil {
			t.Errorf("the CI store holds no read request at %s, the key of %s@%s: %v", key, head.Repo, head.HeadSHA, err)
			continue
		}
		var got cievidence.ReadRequest
		if err := json.Unmarshal(entry.Value(), &got); err != nil {
			t.Errorf("the value at %s is %s, no read request: %v", key, entry.Value(), err)
			continue
		}
		if got.Head != want.Head || got.Reason != want.Reason || !got.AskedAt.Equal(want.AskedAt) {
			t.Errorf("the read request at %s is %+v, want %+v: the head, the backfill's reason and the pass's moment", key, got, want)
		}
		var askedAt *time.Time
		if err := pool.QueryRow(ctx, `select asked_at from ci_heads where repo = $1 and head_sha = $2`, head.Repo, head.HeadSHA).Scan(&askedAt); err != nil {
			t.Fatalf("read the last ask of %s@%s: %v", head.Repo, head.HeadSHA, err)
		}
		if askedAt == nil || !askedAt.Equal(ciBackfillStart) {
			t.Errorf("the copy records the last ask of %s@%s at %v, want the pass's moment %s", head.Repo, head.HeadSHA, askedAt, ciBackfillStart)
		}
	}
}

// TestAnAskThatRunsOutOfTimeEndsThePassesAsks: R2. Of three enrolled heads, the first ask runs out
// of its time, as an ask does where the CI store does not answer. The pass logs that head at WARN
// and asks for no other head, so a store that answers nothing holds the goroutine the backfill
// shares for one ask's bound and not for one per head; the pass a period later asks for all three.
func TestAnAskThatRunsOutOfTimeEndsThePassesAsks(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	heads := ciNumberedHeads("acme/widgets", 1, 3)
	enrollCIHeads(t, ctx, pool, ciBackfillStart.Add(-time.Hour), heads...)
	var timedOut sync.Once
	run := startCIBackfill(t, pool, ciBackfillStart, &ciHeadAsks{answer: func(context.Context, CIHead, time.Time) error {
		err := error(nil)
		timedOut.Do(func() { err = fmt.Errorf("open the CI store: %w", context.DeadlineExceeded) })
		return err
	}})

	first := run.passAt(t, ciBackfillStart)
	if len(first.handed) != 1 {
		t.Fatalf("the first pass asked intake for %v, want one head: its first ask ran out of time", first.handed)
	}
	wantCIBackfillLine(t, first, map[string]int{"asked": 0})
	timed := first.handed[0]
	if _, ok := logtest.LineWhere(logtest.JSONLines(t, run.logs.String()), func(line map[string]any) bool {
		return line["level"] == "WARN" && line["repo"] == timed.Repo && line["head"] == timed.HeadSHA
	}); !ok {
		t.Errorf("no WARN line names the head whose ask ran out of time, %s@%s: %s", timed.Repo, timed.HeadSHA, run.logs.String())
	}
	second := run.passAt(t, ciBackfillStart.Add(ciHeadBackfillInterval))
	handed := slices.Clone(second.handed)
	slices.SortFunc(handed, compareCIHeads)
	if !slices.Equal(handed, heads) {
		t.Errorf("the second pass asked intake for %v, want all three heads %v: none was asked", second.handed, heads)
	}
}

// TestTheCIHeadReadSenderKeepsAPendingRequestAndOpensAMissingBucketAgain: R2. The sender's first
// ask finds no CI store, returns that failure and creates nothing. After intake makes its store,
// the same sender opens it and puts a request; a second ask for that head keeps the waiting
// request, answers false and is no error.
func TestTheCIHeadReadSenderKeepsAPendingRequestAndOpensAMissingBucketAgain(t *testing.T) {
	t.Parallel()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	ctx := testnats.Context(t)
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	reads := NewCIHeadReads(conn)
	head := ciKeyOf(ciTestHead(1))

	if put, err := reads.Ask(ctx, head, ciHeadBackfillReason, ciBackfillStart); put || !errors.Is(err, jetstream.ErrBucketNotFound) {
		t.Fatalf("an ask without the CI store put %t, error %v; want the missing store's error", put, err)
	}
	if _, err := js.KeyValue(ctx, cievidence.BucketName); !errors.Is(err, jetstream.ErrBucketNotFound) {
		t.Fatalf("the store after its failed open: %v; want it still absent, not created by the sender", err)
	}
	bucket, err := js.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: cievidence.BucketName, History: 1, Storage: jetstream.FileStorage})
	if err != nil {
		t.Fatalf("make the CI store: %v", err)
	}
	if put, err := reads.Ask(ctx, head, ciHeadBackfillReason, ciBackfillStart); err != nil || !put {
		t.Fatalf("an ask after intake made its store put %t, error %v; want a request put", put, err)
	}
	key := cievidence.AskKey(cievidence.Head{Owner: "acme", Repo: "widgets", SHA: head.HeadSHA})
	first, err := bucket.Get(ctx, key)
	if err != nil {
		t.Fatalf("read the first request at %s: %v", key, err)
	}
	if put, err := reads.Ask(ctx, head, "a later results read", ciBackfillStart.Add(time.Minute)); err != nil || put {
		t.Fatalf("an ask while one waits put %t, error %v; want no new request and no error", put, err)
	}
	waiting, err := bucket.Get(ctx, key)
	if err != nil {
		t.Fatalf("read the waiting request at %s: %v", key, err)
	}
	if string(waiting.Value()) != string(first.Value()) || waiting.Revision() != first.Revision() {
		t.Errorf("the waiting request at %s changed from %s (revision %d) to %s (revision %d)",
			key, first.Value(), first.Revision(), waiting.Value(), waiting.Revision())
	}
}
