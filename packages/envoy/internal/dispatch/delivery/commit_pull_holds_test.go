package delivery

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A held answer ends within a day of its claim, in its second half, at a moment the commit alone
// decides: every process computes the same end, and answers held together end spread over twelve
// hours rather than in one hour. The ends are whole seconds past the claim, so the spread is
// counted in seconds and not in nanoseconds, which would put every end within a few seconds of
// twelve hours. The shared row holds the pair until that end and not at it.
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
			t.Fatalf("the hold of %s ends %s after its claim, want 12 h or more and under 24 h", sha, end.Sub(claimed))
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
	if spread := latest.Sub(earliest); spread < 11*time.Hour {
		t.Fatalf("200 commits held at one moment end within %s of each other, want at least 11 h", spread)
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

// A writer whose own read finds the repository renamed records its short answer in the place of a
// held answer, which was recorded before the rename, so every process shares the short record. The
// later moment is kept between records made under one name: a writer that keeps the name leaves a
// held answer as it is, and a renamed writer's claim span leaves a renamed writer's settle.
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

// A head written at a commit ends every hold of that commit in its repository, whatever spelling
// of the repository each was recorded under, in the head write's own transaction: also where the
// event-time guard refuses the write's facts, and never where the transaction rolls back. Holds of
// another commit, and of the same commit in another repository, stand.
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

// requireHolds fails t unless the commit_pull_reads rows are exactly want, each a repository as
// recorded and a commit.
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

// A record's sweep of the ended holds passes over a row a head write's transaction has locked,
// rather than wait for that transaction: the row is swept by a later record, and a sweep that
// waited could cross a head write deleting the rows of two spellings of one pair. The record
// answers before any backend queues behind the head write's lock, and the locked row is still
// there once that transaction rolls back.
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
	if held, err := commitPullReadsHeld(ctx, holder, "acme/widgets", "locked"); err != nil || !held {
		t.Fatalf("read the holds of the pair: held %t, %v; want the row inserted above", held, err)
	}
	if _, err := holder.Exec(ctx, endCommitPullReads, "acme/widgets", "locked"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- RecordCommitPullAnswered(ctx, pool, "acme/widgets", "answered", now.Add(CommitPullReadStaleAfter), now, false)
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

// The evidence that GitHub's pull_request deliveries reach this deployment is a head effect the
// intake applied within the last CommitPullHeldMost, by the database's clock: no effect, another
// effect, and a head effect older than that are no evidence.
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
