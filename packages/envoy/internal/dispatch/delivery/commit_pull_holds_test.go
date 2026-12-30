package delivery

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAHeldAnswerEndsAtItsBackstop(t *testing.T) {
	t.Parallel()
	claimed := time.Date(2026, 12, 18, 7, 15, 8, 123456000, time.UTC)
	ends := map[time.Time]bool{}
	earliest, latest := claimed.Add(CommitPullHeldMost), claimed
	for index := range 200 {
		sha := fmt.Sprintf("%040x", index*7919+1)
		end := CommitPullHeldUntil(sha, claimed)
		if again := CommitPullHeldUntil(sha, claimed); !again.Equal(end) {
			t.Fatalf("the hold of %s ends at %s and then at %s, want one moment", sha, end, again)
		}
		if end.Before(claimed.Add(CommitPullHeldMost/2)) || !end.Before(claimed.Add(CommitPullHeldMost)) {
			t.Fatalf("the hold of %s ends %s after its claim, want %s or more and under %s", sha, end.Sub(claimed), CommitPullHeldMost/2, CommitPullHeldMost)
		}
		if end.Sub(claimed)%time.Second != 0 {
			t.Fatalf("the hold of %s ends %s after its claim, want a whole number of seconds", sha, end.Sub(claimed))
		}
		ends[end] = true
		if end.Before(earliest) {
			earliest = end
		}
		if end.After(latest) {
			latest = end
		}
	}
	if len(ends) < 100 {
		t.Fatalf("200 commits held at one moment end at %d distinct moments, want at least 100", len(ends))
	}
	if spread := latest.Sub(earliest); spread < 35*time.Hour {
		t.Fatalf("200 commits held at one moment end within %s of each other, want at least 35 h", spread)
	}

	pool, ctx := deliveryTestPool(t)
	const sha = "1111111111111111111111111111111111111111"
	end := CommitPullHeldUntil(sha, claimed)
	if err := RecordCommitPullAnswered(ctx, pool, "acme/widgets", sha, end, claimed, false); err != nil {
		t.Fatal(err)
	}
	for _, read := range []struct {
		at             time.Time
		answered, held bool
	}{
		{claimed, true, true},
		{end.Add(-CommitPullSettledFor - time.Second), true, true},
		{end.Add(-CommitPullSettledFor), true, false},
		{end.Add(-time.Second), true, false},
		{end, false, false},
	} {
		answered, err := AnsweredCommitPulls(ctx, pool, []string{sha}, read.at)
		if err != nil {
			t.Fatal(err)
		}
		if held, found := answered[[2]string{"acme/widgets", sha}]; found != read.answered || held != read.held {
			t.Fatalf("the shared row %s before its end: answered %v, held %v; want answered %v, held %v",
				end.Sub(read.at), found, held, read.answered, read.held)
		}
	}
}

// A results sweep reads every listed issue at once, and every commit GitHub named no pull request
// headed at is asked about again once its hold ends. With holds of 12 to 24 h, a daily sweep found
// most of them unheld and asked GitHub once for each: 5,599 to 7,240 calls on cybermonklabs'
// installation in each of 24 Dec 21Z, 26 Dec 06Z and 27 Dec 01Z (INFRA-3663). A hold of 36 h or
// more and under 72 h covers the next day's sweep. A stored ETag would not do it: each pull
// request in GitHub's answer carries its repository's pushed_at, so the answer and its ETag change
// at every push to the repository.
func TestAHeldAnswerLastsADayAndAHalfOrMore(t *testing.T) {
	t.Parallel()
	claimed := time.Date(2026, 12, 28, 19, 0, 0, 0, time.UTC)
	for index := range 200 {
		sha := fmt.Sprintf("%040x", index*7919+1)
		if held := CommitPullHeldUntil(sha, claimed).Sub(claimed); held < 36*time.Hour || held >= 72*time.Hour {
			t.Fatalf("the hold of %s ends %s after its claim, want 36 h or more and under 72 h", sha, held)
		}
	}
}

// A results sweep claims every commit at one moment, and a sweep each day after it, at the same
// hour, asks again about each commit whose hold has ended and holds it anew. With holds spread by
// the commit alone, each commit kept the length of its hold: the commits due every second day and
// those due every third day all came due at the sixth day's sweep, all 200 of these, and again
// every sixth day. Spread by the commit and the claim, the next day's sweep asks about none, the
// second and third days' sweeps ask about each commit once, and no later sweep asks about more
// than two thirds of them.
func TestDailySweepsKeepTheHeldCommitsSpread(t *testing.T) {
	t.Parallel()
	first := time.Date(2026, 12, 24, 21, 10, 0, 0, time.UTC)
	shas := make([]string, 200)
	ends := make([]time.Time, len(shas))
	for index := range shas {
		shas[index] = fmt.Sprintf("%040x", index*7919+1)
		ends[index] = CommitPullHeldUntil(shas[index], first)
	}
	const days = 60
	asked := make([]int, days+1)
	for day := 1; day <= days; day++ {
		sweep := first.Add(time.Duration(day) * 24 * time.Hour)
		for index, sha := range shas {
			if !sweep.Before(ends[index]) {
				asked[day]++
				ends[index] = CommitPullHeldUntil(sha, sweep)
			}
		}
	}
	if asked[1] != 0 {
		t.Fatalf("the sweep a day after the first asked about %d of %d commits, want none; per day: %v", asked[1], len(shas), asked[1:])
	}
	if asked[2]+asked[3] != len(shas) {
		t.Fatalf("the sweeps two and three days after the first asked about %d and %d of %d commits, want each commit once; per day: %v",
			asked[2], asked[3], len(shas), asked[1:])
	}
	for day := 4; day <= days; day++ {
		if asked[day]*3 > len(shas)*2 {
			t.Fatalf("the sweep %d days after the first asked about %d of %d commits, want at most two thirds; per day: %v",
				day, asked[day], len(shas), asked[1:])
		}
	}
}

func TestARenamedWritersRecordReplacesAHeldAnswer(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	now := time.Date(2026, 12, 19, 7, 15, 8, 0, time.UTC)
	span, settled := now.Add(CommitPullReadStaleAfter), now.Add(CommitPullSettledFor)
	for _, row := range []struct {
		what, sha             string
		first                 time.Time
		firstRenamed, renamed bool
		want                  time.Time
	}{
		{"a renamed writer's claim span over a held answer", "held-renamed", CommitPullHeldUntil("held-renamed", now), false, true, span},
		{"a writer's claim span over a held answer", "held-kept", CommitPullHeldUntil("held-kept", now), false, false, CommitPullHeldUntil("held-kept", now)},
		{"a renamed writer's claim span over a renamed writer's settle", "settled-renamed", settled, true, true, settled},
	} {
		if err := RecordCommitPullAnswered(ctx, pool, "acme/widgets", row.sha, row.first, now, row.firstRenamed); err != nil {
			t.Fatal(err)
		}
		if err := RecordCommitPullAnswered(ctx, pool, "acme/widgets", row.sha, span, now, row.renamed); err != nil {
			t.Fatal(err)
		}
		var until time.Time
		if err := pool.QueryRow(ctx, `select not_before from commit_pull_reads where repo = 'acme/widgets' and sha = $1`, row.sha).Scan(&until); err != nil {
			t.Fatal(err)
		}
		if !until.Equal(row.want) {
			t.Errorf("%s: the row holds the pair until %s, want until %s", row.what, until, row.want)
		}
	}
}

func TestAHeadWrittenAtACommitEndsItsHolds(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const x, y = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	now := time.Now()
	for _, pair := range [][2]string{{"Acme/Widgets", x}, {"acme/widgets", y}, {"acme/gadgets", x}} {
		if err := RecordCommitPullAnswered(ctx, pool, pair[0], pair[1], now.Add(CommitPullHeldMost), now, false); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Date(2026, 12, 18, 7, 0, 0, 0, time.UTC)
	head := func(repo string, number int, sha string, eventAt time.Time) PullRequestHead {
		return PullRequestHead{
			Repo: repo, Number: number, HeadSHA: sha, HeadRef: "topic", BaseRef: "main", State: "open",
			AttributionSource: string(sourceNone), AttributionComplete: true, Title: "the work",
			URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), EventAt: &eventAt,
		}
	}

	if err := UpsertPullRequestHead(ctx, pool, nil, head("acme/widgets", 7, x, at)); err != nil {
		t.Fatal(err)
	}
	requireHolds(t, ctx, pool, "after #7 is written at x", [2]string{"acme/gadgets", x}, [2]string{"acme/widgets", y})

	if err := UpsertPullRequestHead(ctx, pool, nil, head("acme/widgets", 7, y, at.Add(-time.Second))); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := pool.QueryRow(ctx, `select head_sha from pull_request_heads where repo = 'acme/widgets' and number = 7`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != x {
		t.Fatalf("#7's head after an older write = %s, want %s: the event-time guard refuses the older write", stored, x)
	}
	requireHolds(t, ctx, pool, "after the guard refused #7's older write at y", [2]string{"acme/gadgets", x})

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := upsertPullRequestHeadInTx(ctx, tx, nil, head("acme/gadgets", 8, x, at)); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	requireHolds(t, ctx, pool, "after a write of #8 at x that rolled back", [2]string{"acme/gadgets", x})
}

func TestAHeadWriteLocksCommitPullRowsInRepositoryOrder(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const (
		fork   = "acme/gadgets"
		parent = "acme/widgets"
		number = 7
		sha    = "1111111111111111111111111111111111111111"
	)
	now := time.Now()
	for _, repo := range []string{fork, parent} {
		if err := RecordCommitPullAnswered(ctx, pool, repo, sha, now.Add(CommitPullHeldMost), now, false); err != nil {
			t.Fatal(err)
		}
	}
	in := identityIn{rowKey: parent, pullRepo: parent, headName: fork, headID: testRepositoryID(fork), source: identityGitHubRead}
	head := withTestHeadIDs(PullRequestHead{
		Repo: parent, Number: number, HeadSHA: sha, HeadRef: "topic", BaseRef: "main", State: "open",
		HeldRepositoryID: in.headID, VerifiedHeadRepository: fork, AttributionSource: string(sourceNone), AttributionComplete: true,
		Title: "the fork's work", URL: fmt.Sprintf("https://github.com/%s/pull/%d", parent, number), EventAt: &now,
	}).identifiedBy(in, headIdentity(in))

	writer, pid := oneConnectionPool(t, pool)
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() { rollbackOnItsOwnContext(ctx, holder) })
	defer release()
	const lockRow = `select repo from commit_pull_reads where repo = $1 and sha = $2 for update`
	if err := holder.QueryRow(ctx, lockRow, parent, sha).Scan(nil); err != nil {
		t.Fatalf("lock the %s commit pull read row: %v", parent, err)
	}
	probeFork := func() error {
		return pool.QueryRow(ctx, lockRow+` nowait`, fork, sha).Scan(nil)
	}
	if err := probeFork(); err != nil {
		t.Fatalf("the %s commit pull read row must be free before the writer starts: %v", fork, err)
	}

	writeCtx := testwait.Context(t)
	written := make(chan error, 1)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		written <- UpsertPullRequestHead(writeCtx, writer, nil, head)
	}()
	defer func() {
		release()
		testwait.ReceiveInCleanup(t, "the head writer to exit after the parent row was released", exited)
	}()
	if err, early := storetest.WaitForQueuedBehind(t, holder, pid, written); early {
		t.Fatalf("the head write answered %v before it waited on the %s commit pull read row", err, parent)
	}

	probeErr := probeFork()
	release()
	if err := testwait.Receive(t, "the head write after the parent row was released", written); err != nil {
		t.Fatalf("write the head after unlocking the %s commit pull read row: %v", parent, err)
	}
	requireHolds(t, ctx, pool, "after the fork head was written")
	if probeErr == nil {
		t.Fatalf("the %s commit pull read row was free while the head writer waited on %s", fork, parent)
	}
	if !store.ReadSQLState(probeErr).Is(pgerrcode.LockNotAvailable) {
		t.Fatalf("probe the %s commit pull read row while the head writer waits on %s: got %v, want lock_not_available", fork, parent, probeErr)
	}
}

func TestAHeadWriteEndsItsCommitHoldBeforeLockingARekeyOwner(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const number = 543
	issue := seedGadgetsIssue(t, ctx, pool, number)
	now := time.Now()
	surviving, dropped := collidingSpellings(t, ctx, pool, number, now.Add(-time.Minute))
	sha := fmt.Sprintf("%040x", number)
	url := fmt.Sprintf("https://github.com/%s/pull/%d", surviving, number)
	if _, err := pool.Exec(ctx, `
		update pull_request_heads set url = $5,
			issue_key = case when repo = $1 then $4::text end,
			attribution_source = case when repo = $1 then 'branch' else 'none' end
		where repo in ($1, $2) and number = $3
	`, dropped, surviving, number, issue, url); err != nil {
		t.Fatalf("credit only the head row that the rekey drops: %v", err)
	}
	if err := RecordCommitPullAnswered(ctx, pool, gadgetsRepo, sha, now.Add(CommitPullHeldMost), now, false); err != nil {
		t.Fatal(err)
	}
	head := PullRequestHead{
		Repo: dropped, Number: number, HeadSHA: sha, HeadRef: "legion/work", BaseRef: "main", State: "open",
		AttributionSource: string(sourceNone), AttributionComplete: true, Title: "the work", URL: url, EventAt: &now,
	}

	owner := store.IssueOwner(issue)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := store.LockOwner(ctx, tx, owner); err != nil {
			return err
		}
		taken, err := store.TryLockOwners(ctx, pool, owner)
		if err == nil && len(taken) != 0 {
			return fmt.Errorf("the probe took %s while another transaction held its owner lock", issue)
		}
		return err
	}); err != nil {
		t.Fatalf("control for the issue-owner lock probe: %v", err)
	}

	writer, pid := oneConnectionPool(t, pool)
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() { rollbackOnItsOwnContext(ctx, holder) })
	defer release()
	if err := holder.QueryRow(ctx, `
		select repo from commit_pull_reads where repo = $1 and sha = $2 for update
	`, gadgetsRepo, sha).Scan(nil); err != nil {
		t.Fatalf("lock the %s commit pull read row: %v", gadgetsRepo, err)
	}

	writeCtx := testwait.Context(t)
	written := make(chan error, 1)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		written <- UpsertPullRequestHead(writeCtx, writer, events.NewBroker(), head)
	}()
	defer func() {
		release()
		testwait.ReceiveInCleanup(t, "the rekey writer to exit after the commit row was released", exited)
	}()
	if err, early := storetest.WaitForQueuedBehind(t, holder, pid, written); early {
		t.Fatalf("the rekey write answered %v before waiting on the commit pull read row", err)
	}

	taken, probeErr := store.TryLockOwners(ctx, holder, owner)
	release()
	if err := testwait.Receive(t, "the rekey write after the commit row was released", written); err != nil {
		t.Fatalf("write the head after releasing the commit pull read row: %v", err)
	}
	requireHolds(t, ctx, pool, "after the rekey")
	if _, held := readParentRow(t, ctx, pool, dropped, number); held {
		t.Fatalf("the rekey kept the duplicate %s#%d", dropped, number)
	}
	if row, held := readParentRow(t, ctx, pool, surviving, number); !held || row.headSHA != sha || row.issueKey != nil {
		t.Fatalf("the surviving %s#%d row is present %t at %s, credited to %q, want it present at %s and uncredited",
			surviving, number, held, row.headSHA, creditedTo(row.issueKey), sha)
	}
	history := attributionEvents(t, ctx, pool, issue)
	if len(history) != 1 {
		t.Fatalf("%s's timeline has %d attribution events, want one loss of credit from the rekey", issue, len(history))
	}
	move := history[0].Payload
	if move.Repo != surviving || move.Number != number || move.URL != url || creditedTo(move.From) != issue || move.To != nil {
		t.Fatalf("%s's timeline has move %+v, want %s#%d at %s from %s to nobody", issue, move, surviving, number, url, issue)
	}
	if probeErr != nil {
		t.Fatalf("probe the owner lock for %s while the rekey writer waits on the commit pull read row: %v", issue, probeErr)
	}
	if !slices.Equal(taken, []store.Owner{owner}) {
		t.Fatalf("the owner lock for %s was held while the rekey writer waited on the commit pull read row", issue)
	}
}

func requireHolds(t *testing.T, ctx context.Context, pool *store.Pool, when string, want ...[2]string) {
	t.Helper()
	rows, err := pool.Query(ctx, `select repo, sha from commit_pull_reads`)
	if err != nil {
		t.Fatal(err)
	}
	var held [][2]string
	var repo, sha string
	if _, err := pgx.ForEachRow(rows, []any{&repo, &sha}, func() error {
		held = append(held, [2]string{repo, sha})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	byPair := func(a, b [2]string) int { return strings.Compare(a[0]+" "+a[1], b[0]+" "+b[1]) }
	slices.SortFunc(held, byPair)
	slices.SortFunc(want, byPair)
	if !slices.Equal(held, want) {
		t.Fatalf("the holds %s = %v, want %v", when, held, want)
	}
}

func TestTheSweepPassesOverARowAHeadWriteHolds(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	now := time.Date(2026, 12, 18, 7, 15, 8, 0, time.UTC)
	if _, err := pool.Exec(ctx, `
		insert into commit_pull_reads (repo, sha, not_before, answered) values ('acme/widgets', 'locked', $1, true)
	`, now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() { _ = holder.Rollback(context.Background()) })
	defer release()
	if err := endCommitPullReads(ctx, holder, "acme/widgets", "locked"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		keyed := store.WithBeforeCommit(ctx, func(context.Context, pgx.Tx) error {
			return fmt.Errorf("discovery transaction ran the request's commit hook")
		})
		done <- RecordCommitPullAnswered(keyed, pool, "acme/widgets", "answered", now.Add(CommitPullReadStaleAfter), now, false)
	}()
	type outcome struct {
		answered bool
		err      error
	}
	got := testwait.Until(t, "the record to answer, or to queue behind the head write's lock", func() (outcome, bool) {
		select {
		case err := <-done:
			return outcome{answered: true, err: err}, true
		default:
		}
		waiting, err := storetest.LockWaiters(ctx, holder)
		if err != nil {
			return outcome{err: err}, true
		}
		return outcome{}, waiting > 0
	})
	release()
	if !got.answered {
		if got.err != nil {
			t.Fatal(got.err)
		}
		if err := testwait.Receive(t, "the record once the head write rolled back", done); err != nil {
			t.Fatal(err)
		}
		t.Fatal("the record's sweep queued behind the row a head write holds, want it to pass over the row")
	}
	if got.err != nil {
		t.Fatal(got.err)
	}
	answered, err := AnsweredCommitPulls(ctx, pool, []string{"answered"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, held := answered[[2]string{"acme/widgets", "answered"}]; !held {
		t.Fatal("the record answered, but its pair is not held: want it recorded beside the row it passed over")
	}
	var left int
	if err := pool.QueryRow(ctx, `select count(*) from commit_pull_reads where sha = 'locked'`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 1 {
		t.Fatalf("the locked row's count after the head write rolled back = %d, want 1: the sweep passed over it", left)
	}
}

func TestPullRequestEventsArriveReadsTheIntakesDeliveries(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	for _, row := range []struct {
		name, insert string
		arrive       bool
	}{
		{"no delivery applied", "", false},
		{"a run applied now", `insert into applied_deliveries (delivery_id, effect) values ('d-run', 'run')`, false},
		{"a head applied 25 h ago", `insert into applied_deliveries (delivery_id, effect, applied_at)
			values ('d-old', 'pull_request_head', now() - interval '25 hours')`, false},
		{"a head applied 23 h ago", `insert into applied_deliveries (delivery_id, effect, applied_at)
			values ('d-recent', 'pull_request_head', now() - interval '23 hours')`, true},
		{"a head applied now", `insert into applied_deliveries (delivery_id, effect) values ('d-now', 'pull_request_head')`, true},
	} {
		if row.insert != "" {
			if _, err := pool.Exec(ctx, row.insert); err != nil {
				t.Fatalf("%s: %v", row.name, err)
			}
		}
		arrive, err := PullRequestEventsArrive(ctx, pool)
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		if arrive != row.arrive {
			t.Fatalf("PullRequestEventsArrive with %s = %v, want %v", row.name, arrive, row.arrive)
		}
	}
}

func TestAHeadWriteWithoutACommitHoldNeedsNoCacheWriteLock(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo, number = "acme/widgets", 641
	const sha = "1111111111111111111111111111111111111111"
	requireHolds(t, ctx, pool, "before the head write")
	blocker, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOnItsOwnContext(ctx, blocker)
	if _, err := blocker.Exec(ctx, `lock table commit_pull_reads in share mode`); err != nil {
		t.Fatalf("hold a share lock on the commit pull reads table: %v", err)
	}
	withLockTimeout := func(write func(pgx.Tx) error) error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local lock_timeout = '250ms'`); err != nil {
				return err
			}
			return write(tx)
		})
	}
	if err := withLockTimeout(func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from commit_pull_reads where false`)
		return err
	}); !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Fatalf("control: an empty delete under a share lock returned %v, want lock_not_available", err)
	}

	now := time.Now()
	head := PullRequestHead{
		Repo: repo, Number: number, HeadSHA: sha, HeadRef: "topic", BaseRef: "main", State: "open",
		AttributionSource: string(sourceNone), AttributionComplete: true,
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), EventAt: &now,
	}
	if err := withLockTimeout(func(tx pgx.Tx) error {
		_, err := upsertPullRequestHeadInTx(ctx, tx, nil, head)
		return err
	}); err != nil {
		t.Fatalf("write the head without a cached hold while the table has a share lock: %v", err)
	}
	var storedSHA string
	if err := pool.QueryRow(ctx, `select head_sha from pull_request_heads where repo = $1 and number = $2`,
		repo, number).Scan(&storedSHA); err != nil || storedSHA != sha {
		t.Fatalf("stored head of %s#%d = %q, error %v, want %q", repo, number, storedSHA, err, sha)
	}
	requireHolds(t, ctx, pool, "after the head write")
}

func TestAHeadWriteEndsAHoldRecordedWhileItWaitsForTheHeadRow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo, number = "acme/widgets", 642
	const sha = "2222222222222222222222222222222222222222"
	now := time.Now()
	earlier := now.Add(-time.Minute)
	head := PullRequestHead{
		Repo: repo, Number: number, HeadSHA: "1111111111111111111111111111111111111111",
		HeadRef: "topic", BaseRef: "main", State: "open",
		AttributionSource: string(sourceNone), AttributionComplete: true,
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), EventAt: &earlier,
	}
	if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
		t.Fatal(err)
	}
	requireHolds(t, ctx, pool, "before the writers start")

	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() { rollbackOnItsOwnContext(ctx, holder) })
	defer release()
	if err := holder.QueryRow(ctx, `select repo from pull_request_heads where repo = $1 and number = $2 for no key update`,
		repo, number).Scan(nil); err != nil {
		t.Fatalf("hold the row of %s#%d: %v", repo, number, err)
	}
	writer, pid := oneConnectionPool(t, pool)
	head.HeadSHA, head.EventAt = sha, &now
	written := make(chan error, 1)
	exited := make(chan struct{})
	writeCtx := testwait.Context(t)
	go func() {
		defer close(exited)
		written <- UpsertPullRequestHead(writeCtx, writer, nil, head)
	}()
	defer func() {
		release()
		testwait.ReceiveInCleanup(t, "the head writer to exit", exited)
	}()
	if early, answered := storetest.WaitForQueuedBehind(t, holder, pid, written); answered {
		t.Fatalf("the head write answered %v before waiting on its row", early)
	}
	if err := RecordCommitPullAnswered(ctx, pool, repo, sha, now.Add(CommitPullHeldMost), now, false); err != nil {
		t.Fatalf("record an answer while the head writer waits: %v", err)
	}
	requireHolds(t, ctx, pool, "while the head writer waits", [2]string{repo, sha})

	release()
	if err := testwait.Receive(t, "the head write after its row was released", written); err != nil {
		t.Fatal(err)
	}
	if row, found := readParentRow(t, ctx, pool, repo, number); !found || row.headSHA != sha {
		t.Fatalf("head of %s#%d is %s (found %t), want %s", repo, number, row.headSHA, found, sha)
	}
	requireHolds(t, ctx, pool, "after the head write")
}
