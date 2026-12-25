package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestACommitPullReadIsClaimedOncePerSpan(t *testing.T) {
	t.Parallel()
	var reads CommitPullReads
	start := time.Date(2026, 11, 5, 7, 15, 8, 0, time.UTC)
	if reads.Refuses("acme/widgets", "abc", start) {
		t.Fatal("the read of a pair nothing holds answered that a claim would be refused, want granted")
	}
	if held := len(reads.holds); held != 0 {
		t.Fatalf("the read of a pair nothing holds left %d entries, want none", held)
	}
	if !reads.Claim("acme/widgets", "abc", start) {
		t.Fatal("the first claim of a pair was refused, want it granted")
	}
	inside := start.Add(CommitPullReadStaleAfter - time.Nanosecond)
	if !reads.Refuses("acme/widgets", "abc", inside) {
		t.Fatal("the read of a claimed pair inside its span answered that a claim would be granted, want refused")
	}
	if reads.Refuses("acme/widgets", "def", inside) || reads.Refuses("acme/gadgets", "abc", inside) {
		t.Fatal("the read of another pair answered that a claim would be refused, want each pair bounded on its own")
	}
	if held := len(reads.holds); held != 1 {
		t.Fatalf("the reads left %d entries, want the one claim's", held)
	}
	if reads.Claim("acme/widgets", "abc", inside) {
		t.Fatal("a claim inside the span was granted, want it refused")
	}
	if !reads.Claim("acme/widgets", "def", start) || !reads.Claim("acme/gadgets", "abc", start) {
		t.Fatal("a claim of another pair was refused, want each pair bounded on its own")
	}
	if reads.Refuses("acme/widgets", "abc", start.Add(CommitPullReadStaleAfter)) {
		t.Fatal("the read of a claimed pair one span later answered that a claim would be refused, want granted")
	}
	if !reads.Claim("acme/widgets", "abc", start.Add(CommitPullReadStaleAfter)) {
		t.Fatal("the claim one span later was refused, want it granted")
	}
}

func TestAClaimSweepsTheEntriesNoBoundCanRefuse(t *testing.T) {
	t.Parallel()
	var reads CommitPullReads
	start := time.Date(2026, 11, 5, 7, 15, 8, 0, time.UTC)
	for number := range commitPullReadSweepAt {
		if !reads.Claim("acme/widgets", fmt.Sprintf("%040x", number), start) {
			t.Fatalf("claim %d of a pair of its own was refused, want it granted", number)
		}
	}
	fresh := start.Add(CommitPullReadStaleAfter)
	if reads.Refuses("acme/widgets", "fresh", fresh) {
		t.Fatal("the read of a pair nothing holds answered that a claim would be refused, want granted")
	}
	if held := len(reads.holds); held != commitPullReadSweepAt {
		t.Fatalf("the read of a claim left %d entries, want the %d it found", held, commitPullReadSweepAt)
	}
	if !reads.Claim("acme/widgets", "fresh", fresh) {
		t.Fatal("a claim of a pair nothing is held for was refused, want it granted")
	}
	if held := len(reads.holds); held != 1 {
		t.Fatalf("the sweep left %d entries, want the one claim inside the span", held)
	}
	if reads.Claim("acme/widgets", "fresh", fresh.Add(time.Minute)) {
		t.Fatal("the entry the sweep kept refused nothing, want the bound to stand")
	}
}

func TestASettledCommitIsRefusedUntilItsSpanEndsAndTheSweepKeepsItUntilThen(t *testing.T) {
	t.Parallel()
	var reads CommitPullReads
	start := time.Date(2026, 11, 5, 7, 15, 8, 0, time.UTC)
	if !reads.Claim("acme/widgets", "abc", start) || !reads.Claim("acme/widgets", "def", start) {
		t.Fatal("the first claim of a pair was refused, want it granted")
	}
	reads.Settle("acme/widgets", "abc", start)
	if !reads.Refuses("acme/widgets", "abc", start.Add(CommitPullSettledFor-time.Nanosecond)) {
		t.Fatal("the read of a settled pair inside its span answered that a claim would be granted, want refused")
	}
	if reads.Claim("acme/widgets", "abc", start.Add(CommitPullSettledFor-time.Nanosecond)) {
		t.Fatal("a claim of a settled pair inside its span was granted, want it refused")
	}
	for number := range commitPullReadSweepAt {
		if !reads.Claim("acme/widgets", fmt.Sprintf("%040x", number), start) {
			t.Fatalf("claim %d of a pair of its own was refused, want it granted", number)
		}
	}
	if !reads.Claim("acme/widgets", "fresh", start.Add(CommitPullReadStaleAfter)) {
		t.Fatal("a claim of a pair nothing is held for was refused, want it granted")
	}
	if reads.Claim("acme/widgets", "abc", start.Add(CommitPullReadStaleAfter)) {
		t.Fatal("the swept pair was claimed again, want the settling kept: GitHub has answered about it")
	}
	if !reads.Claim("acme/widgets", "def", start.Add(CommitPullReadStaleAfter)) {
		t.Fatal("a claim of an unsettled pair one span later was refused, want it granted")
	}
	ended := start.Add(CommitPullSettledFor)
	if reads.Refuses("acme/widgets", "abc", ended) {
		t.Fatal("the read of the settled pair once its span had passed answered that a claim would be refused, want granted")
	}
	if !reads.Claim("acme/widgets", "abc", ended) {
		t.Fatal("a claim of the settled pair once its span had passed was refused, want it granted")
	}
	reads.Settle("acme/widgets", "ghi", start)
	for number := range commitPullReadSweepAt {
		if !reads.Claim("acme/widgets", fmt.Sprintf("%040x", number), ended) {
			t.Fatalf("claim %d past the settled span was refused, want it granted", number)
		}
	}
	if _, held := reads.holds[commitPullKey{repo: "acme/widgets", sha: "ghi"}]; held {
		t.Fatal("the sweep kept a settled pair whose span had passed, want it dropped with the rest")
	}
}

func TestAFailedCommitPullReadAnswersFailedUntilItsSpanEnds(t *testing.T) {
	t.Parallel()
	var reads CommitPullReads
	start := time.Date(2026, 11, 5, 7, 15, 8, 0, time.UTC)
	readAt := start.Add(-time.Minute)
	for _, sha := range []string{"abc", "ghi"} {
		if !reads.Claim("acme/widgets", sha, start) {
			t.Fatalf("the first claim of %s was refused, want it granted", sha)
		}
		reads.Fail("acme/widgets", sha, start, EarlierRead{By: "read-of-" + sha, At: readAt}, errors.New("status 502 for "+sha))
	}
	inside := start.Add(CommitPullReadStaleAfter - time.Nanosecond)
	want := EarlierRead{By: "read-of-abc", At: readAt, Cause: "status 502 for abc"}
	if failed, held := reads.FailedBy("acme/widgets", "abc", inside); !held || failed != want {
		t.Fatalf("FailedBy of a failed pair inside its span = %+v, %t; want %+v, true", failed, held, want)
	}
	if failed, held := reads.FailedBy("acme/widgets", "def", inside); held {
		t.Fatalf("FailedBy of a pair nothing holds = %+v, true; want nothing", failed)
	}
	if failed, held := reads.FailedBy("acme/widgets", "abc", start.Add(CommitPullReadStaleAfter)); held {
		t.Fatalf("FailedBy of a failed pair once its span had passed = %+v, true; want nothing", failed)
	}
	var other CommitPullReads
	for _, sha := range []string{"inflight", "completed"} {
		if !other.Claim("acme/widgets", sha, start) {
			t.Fatalf("the first claim of %s was refused, want it granted", sha)
		}
	}
	other.Complete("acme/widgets", "completed", start)
	for _, sha := range []string{"inflight", "completed"} {
		if failed, held := other.FailedBy("acme/widgets", sha, inside); held {
			t.Fatalf("FailedBy of a pair held %v = %+v, true; want nothing", other.Held("acme/widgets", sha, inside), failed)
		}
	}
	again := start.Add(CommitPullReadStaleAfter)
	if !other.Claim("acme/widgets", "completed", again) {
		t.Fatal("the claim once the completed hold's span had passed was refused, want it granted")
	}
	other.Fail("acme/widgets", "completed", start, EarlierRead{By: "the first holder", At: start}, errors.New("late"))
	if failed, held := other.FailedBy("acme/widgets", "completed", again); held {
		t.Fatalf("FailedBy after the first holder's late Fail = %+v, true; want nothing: the claim in flight is the second holder's", failed)
	}
	if held := reads.Held("acme/widgets", "abc", inside); held != CommitPullFailed {
		t.Fatalf("a failed pair inside its span is held %v, want %v", held, CommitPullFailed)
	}
	if !reads.Refuses("acme/widgets", "abc", inside) {
		t.Fatal("the read of a failed pair inside its span answered that a claim would be granted, want refused")
	}
	if reads.Claim("acme/widgets", "abc", inside) {
		t.Fatal("a claim of a failed pair inside its span was granted, want it refused")
	}
	if held := reads.Held("acme/widgets", "abc", inside); held != CommitPullFailed {
		t.Fatalf("a failed pair a claim was refused is held %v, want %v still", held, CommitPullFailed)
	}
	for number := range commitPullReadSweepAt {
		if !reads.Claim("acme/widgets", fmt.Sprintf("%040x", number), start.Add(-CommitPullReadStaleAfter)) {
			t.Fatalf("claim %d of a pair of its own was refused, want it granted", number)
		}
	}
	if !reads.Claim("acme/widgets", "fresh", inside) {
		t.Fatal("a claim of a pair nothing is held for was refused, want it granted")
	}
	if _, kept := reads.holds[commitPullKey{repo: "acme/widgets", sha: "ghi"}]; !kept {
		t.Fatal("the sweep inside the failed span dropped the failed mark, want it kept until the span ends")
	}
	ended := start.Add(CommitPullReadStaleAfter)
	if held := reads.Held("acme/widgets", "abc", ended); held != CommitPullUnheld {
		t.Fatalf("a failed pair once its span had passed is held %v, want %v", held, CommitPullUnheld)
	}
	if !reads.Claim("acme/widgets", "abc", ended) {
		t.Fatal("a claim of a failed pair once its span had passed was refused, want it granted")
	}
	for number := range commitPullReadSweepAt {
		if !reads.Claim("acme/widgets", fmt.Sprintf("%040x", number), ended) {
			t.Fatalf("claim %d past the failed span was refused, want it granted", number)
		}
	}
	if _, kept := reads.holds[commitPullKey{repo: "acme/widgets", sha: "ghi"}]; kept {
		t.Fatal("the sweep kept a failed mark whose span had passed, want it dropped with the rest")
	}

	var released CommitPullReads
	if !released.Claim("acme/widgets", "abc", start) {
		t.Fatal("the first claim was refused, want it granted")
	}
	released.Release("acme/widgets", "abc", start)
	if released.Refuses("acme/widgets", "abc", start) {
		t.Fatal("the released pair refuses a claim, want none: no claim, failed mark or settle")
	}
	if held := len(released.holds); held != 0 {
		t.Fatalf("the release left %d entries, want none", held)
	}
	if !released.Claim("acme/widgets", "abc", start) {
		t.Fatal("the claim after the release was refused, want it granted at once")
	}
}

func TestAClaimInFlightIsToldFromAFinishedOne(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 5, 7, 15, 8, 0, time.UTC)
	inside := start.Add(CommitPullReadStaleAfter - time.Nanosecond)
	for _, row := range []struct {
		name string
		end  func(reads *CommitPullReads)
		held CommitPullHold
		span time.Duration
	}{
		{"no terminal call yet", func(*CommitPullReads) {}, CommitPullInFlight, CommitPullReadStaleAfter},
		{"complete", func(reads *CommitPullReads) { reads.Complete("acme/widgets", "abc", start) }, CommitPullCompleted, CommitPullReadStaleAfter},
		{"settle", func(reads *CommitPullReads) { reads.Settle("acme/widgets", "abc", start) }, CommitPullCompleted, CommitPullSettledFor},
		{"fail", func(reads *CommitPullReads) {
			reads.Fail("acme/widgets", "abc", start, EarlierRead{By: "read-a", At: start}, errors.New("status 502"))
		}, CommitPullFailed, CommitPullReadStaleAfter},
		{"release", func(reads *CommitPullReads) { reads.Release("acme/widgets", "abc", start) }, CommitPullUnheld, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var reads CommitPullReads
			if held := reads.Held("acme/widgets", "abc", start); held != CommitPullUnheld {
				t.Fatalf("a pair nothing claimed is held %v, want %v", held, CommitPullUnheld)
			}
			if held := len(reads.holds); held != 0 {
				t.Fatalf("the read of a pair nothing holds left %d entries, want none", held)
			}
			if !reads.Claim("acme/widgets", "abc", start) {
				t.Fatal("the first claim of a pair was refused, want it granted")
			}
			if held := reads.Held("acme/widgets", "abc", start); held != CommitPullInFlight {
				t.Fatalf("a granted claim is held %v, want %v", held, CommitPullInFlight)
			}
			row.end(&reads)
			if held := reads.Held("acme/widgets", "abc", inside); held != row.held {
				t.Fatalf("after %s the pair is held %v inside the claim's span, want %v", row.name, held, row.held)
			}
			if refused := reads.Refuses("acme/widgets", "abc", inside); refused != (row.held != CommitPullUnheld) {
				t.Fatalf("after %s a claim inside the claim's span would be refused: %t, want %t", row.name, refused, row.held != CommitPullUnheld)
			}
			if row.span > 0 {
				if held := reads.Held("acme/widgets", "abc", start.Add(row.span-time.Nanosecond)); held != row.held {
					t.Fatalf("after %s the pair is held %v a nanosecond before its span ends, want %v", row.name, held, row.held)
				}
				if held := reads.Held("acme/widgets", "abc", start.Add(row.span)); held != CommitPullUnheld {
					t.Fatalf("after %s the pair is held %v once its span has passed, want %v", row.name, held, CommitPullUnheld)
				}
			}
		})
	}

	t.Run("a late terminal call of a claim that lapsed", func(t *testing.T) {
		t.Parallel()
		var reads CommitPullReads
		if !reads.Claim("acme/widgets", "abc", start) {
			t.Fatal("the first claim of a pair was refused, want it granted")
		}
		again := start.Add(CommitPullReadStaleAfter)
		if !reads.Claim("acme/widgets", "abc", again) {
			t.Fatal("the claim once the first one's span had passed was refused, want it granted")
		}
		for _, end := range []func(repoFull, sha string, claimed time.Time){
			func(repoFull, sha string, claimed time.Time) { reads.Complete(repoFull, sha, claimed) },
			func(repoFull, sha string, claimed time.Time) { reads.Settle(repoFull, sha, claimed) },
			func(repoFull, sha string, claimed time.Time) {
				reads.Fail(repoFull, sha, claimed, EarlierRead{By: "read-a", At: claimed}, errors.New("status 502"))
			},
			reads.Release,
		} {
			end("acme/widgets", "abc", start)
			if held := reads.Held("acme/widgets", "abc", again); held != CommitPullInFlight {
				t.Fatalf("the first holder's late terminal call left the second claim held %v, want %v", held, CommitPullInFlight)
			}
		}
	})
}

func TestACompletionIsToldFromOneBeforeAMark(t *testing.T) {
	t.Parallel()
	var reads CommitPullReads
	start := time.Date(2026, 11, 5, 7, 15, 8, 0, time.UTC)
	inside := start.Add(CommitPullReadStaleAfter - time.Nanosecond)
	counted := func(why string, want uint64) {
		t.Helper()
		if got := reads.Completions(); got != want {
			t.Fatalf("after %s the completions count %d, want %d", why, got, want)
		}
	}
	counted("nothing", 0)
	for _, sha := range []string{"before", "failed", "released", "inflight"} {
		if !reads.Claim("acme/widgets", sha, start) {
			t.Fatalf("the first claim of %s was refused, want it granted", sha)
		}
	}
	counted("four claims", 0)
	reads.Complete("acme/widgets", "before", start)
	counted("a completion", 1)
	mark := reads.Completions()
	reads.Fail("acme/widgets", "failed", start, EarlierRead{By: "read-a", At: start}, errors.New("status 502"))
	reads.Release("acme/widgets", "released", start)
	counted("a failed mark and a release", 1)

	if reads.CompletedSince("acme/widgets", "before", inside, mark) {
		t.Fatal("a completion counted at the mark reads completed since it, want before it")
	}
	if !reads.CompletedSince("acme/widgets", "before", inside, mark-1) {
		t.Fatal("a completion counted after an earlier mark reads not completed since it, want since")
	}
	for _, sha := range []string{"failed", "released", "inflight", "unclaimed"} {
		if reads.CompletedSince("acme/widgets", sha, inside, mark) {
			t.Fatalf("%s reads completed since the mark, want only a completed hold to", sha)
		}
	}

	reads.Complete("acme/widgets", "inflight", start)
	if !reads.Claim("acme/widgets", "settled", start) {
		t.Fatal("the first claim of settled was refused, want it granted")
	}
	reads.Settle("acme/widgets", "settled", start)
	counted("a second completion and a settle", 3)
	for _, sha := range []string{"inflight", "settled"} {
		if !reads.CompletedSince("acme/widgets", sha, inside, mark) {
			t.Fatalf("%s, completed after the mark, reads not completed since it, want since", sha)
		}
	}
	if reads.CompletedSince("acme/widgets", "inflight", start.Add(CommitPullReadStaleAfter), mark) {
		t.Fatal("a completion after the mark reads completed since it once its span has passed, want nothing held")
	}
	if !reads.CompletedSince("acme/widgets", "settled", start.Add(CommitPullSettledFor-time.Nanosecond), mark) {
		t.Fatal("a settle after the mark reads not completed since it inside its span, want since")
	}

	again := start.Add(CommitPullReadStaleAfter)
	if !reads.Claim("acme/widgets", "before", again) {
		t.Fatal("the claim once the first one's span had passed was refused, want it granted")
	}
	reads.Complete("acme/widgets", "before", start)
	reads.Settle("acme/widgets", "before", start)
	counted("the late terminal calls", 3)
}

func TestALateSettleLeavesAFinishedReplacementClaimAlone(t *testing.T) {
	t.Parallel()
	for _, finish := range []struct {
		name string
		end  func(*CommitPullReads, string, string, time.Time)
	}{
		{"completed", func(reads *CommitPullReads, repo, sha string, claimed time.Time) { reads.Complete(repo, sha, claimed) }},
		{"failed", func(reads *CommitPullReads, repo, sha string, claimed time.Time) {
			reads.Fail(repo, sha, claimed, EarlierRead{By: "read-b", At: claimed}, errors.New("the ask failed"))
		}},
		{"settled", func(reads *CommitPullReads, repo, sha string, claimed time.Time) { reads.Settle(repo, sha, claimed) }},
	} {
		t.Run(finish.name, func(t *testing.T) {
			t.Parallel()
			var reads CommitPullReads
			start := time.Date(2026, 11, 5, 7, 15, 8, 0, time.UTC)
			again := start.Add(CommitPullReadStaleAfter)
			if !reads.Claim("acme/widgets", "abc", start) || !reads.Claim("acme/widgets", "abc", again) {
				t.Fatal("the initial and replacement claims were not both granted")
			}
			finish.end(&reads, "acme/widgets", "abc", again)
			held, completions := reads.Held("acme/widgets", "abc", again), reads.Completions()
			reads.Settle("acme/widgets", "abc", start)
			if got := reads.Held("acme/widgets", "abc", again); got != held {
				t.Errorf("the late settle changed the newer hold from %v to %v", held, got)
			}
			if got := reads.Completions(); got != completions {
				t.Errorf("the late settle changed the completion count from %d to %d", completions, got)
			}
		})
	}
}

// A lock on an expired row holds no answered read back: the record writes its own pair's row
// alone, so it commits while another transaction holds an unrelated expired row, and the record is
// visible.
func TestAnAnsweredReadIsCommittedWhileAnUnrelatedExpiredRowIsLocked(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	now := time.Date(2026, 11, 5, 7, 15, 8, 0, time.UTC)
	if _, err := pool.Exec(ctx, `
		insert into commit_pull_reads (repo, sha, not_before)
		values ('acme/widgets', 'blocked', $1)
	`, now); err != nil {
		t.Fatal(err)
	}
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(ctx, `select 1 from commit_pull_reads where sha = 'blocked' for update`); err != nil {
		t.Fatal(err)
	}
	recorded := make(chan error, 1)
	go func() {
		recorded <- RecordCommitPullAnswered(ctx, pool, "acme/widgets", "answered", now.Add(CommitPullReadStaleAfter), now, false)
	}()
	if err := testwait.Receive(t, "recording the answered read while an unrelated expired row is locked", recorded); err != nil {
		t.Fatal(err)
	}
	answered, err := AnsweredCommitPulls(ctx, pool, []string{"answered"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, found := answered[[2]string{"acme/widgets", "answered"}]; !found {
		t.Error("the recorded answer is invisible while an unrelated expired row is locked")
	}
}

// One sweep after a read's records drops every record whose hold has ended at the caller's clock,
// whatever pair it is of, and keeps every record still standing. A record drops no row of another
// pair (RecordCommitPullAnswered), so each record stands until a sweep (SweepCommitPullReads).
func TestOneSweepDropsEveryExpiredRecord(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	now := time.Date(2026, 11, 5, 7, 15, 8, 0, time.UTC)
	records := []struct {
		repo, sha string
		notBefore time.Time
		stands    bool
	}{
		{"acme/widgets", "ended-at-now", now, false},
		{"acme/widgets", "ended-a-minute-ago", now.Add(-time.Minute), false},
		{"Acme/Gadgets", "ended-an-hour-ago", now.Add(-CommitPullSettledFor), false},
		{"acme/widgets", "standing-a-second", now.Add(time.Second), true},
		{"acme/gadgets", "standing-a-claim", now.Add(CommitPullReadStaleAfter), true},
		{"Acme/Widgets", "standing-a-settle", now.Add(CommitPullSettledFor), true},
	}
	var standing []string
	for _, record := range records {
		if err := RecordCommitPullAnswered(ctx, pool, record.repo, record.sha, record.notBefore, now, false); err != nil {
			t.Fatal(err)
		}
		if record.stands {
			standing = append(standing, record.sha)
		}
	}
	held := func() []string {
		t.Helper()
		rows, err := pool.Query(ctx, `select sha from commit_pull_reads order by sha`)
		if err != nil {
			t.Fatal(err)
		}
		shas, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return shas
	}
	if got := held(); len(got) != len(records) {
		t.Fatalf("the records left %v, want all %d until the sweep", got, len(records))
	}
	if err := SweepCommitPullReads(ctx, pool, now); err != nil {
		t.Fatal(err)
	}
	slices.Sort(standing)
	if got := held(); !slices.Equal(got, standing) {
		t.Errorf("the sweep left %v, want the records still standing at its clock, %v", got, standing)
	}
}

func TestAnsweredCommitPullReadsKeepTheLaterBoundAndIgnoreRepositoryCase(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	now := time.Date(2026, 11, 5, 7, 15, 8, 0, time.UTC)
	later := now.Add(CommitPullSettledFor)
	for _, bound := range []time.Time{later, now.Add(CommitPullReadStaleAfter)} {
		if err := RecordCommitPullAnswered(ctx, pool, "Acme/Widgets", "abc", bound, now, false); err != nil {
			t.Fatal(err)
		}
	}
	answered, err := AnsweredCommitPulls(ctx, pool, []string{"abc"}, later.Add(-time.Nanosecond))
	if err != nil {
		t.Fatal(err)
	}
	if held, found := answered[[2]string{"acme/widgets", "abc"}]; !found || held {
		t.Errorf("the pair is answered %v and held %v a nanosecond before its settle ends, want a settle that stands: "+
			"the shorter recording or repository case lost it", found, held)
	}
	answered, err = AnsweredCommitPulls(ctx, pool, []string{"abc"}, later)
	if err != nil {
		t.Fatal(err)
	}
	if len(answered) != 0 {
		t.Errorf("the answer still stands at its expiration: %v", answered)
	}

	if err := RecordCommitPullAnswered(ctx, pool, "Acme/Widgets", "def", now.Add(CommitPullHeldMost), now, false); err != nil {
		t.Fatal(err)
	}
	if err := RecordCommitPullAnswered(ctx, pool, "acme/widgets", "def", now.Add(CommitPullReadStaleAfter), now, false); err != nil {
		t.Fatal(err)
	}
	for _, read := range []struct {
		at   time.Time
		held bool
	}{{now, false}, {now.Add(CommitPullReadStaleAfter), true}} {
		answered, err := AnsweredCommitPulls(ctx, pool, []string{"def"}, read.at)
		if err != nil {
			t.Fatal(err)
		}
		if held, found := answered[[2]string{"acme/widgets", "def"}]; !found || held != read.held {
			t.Errorf("at %s the pair two spellings hold is answered %v and held %v, want answered and held %v: "+
				"the earlier spelling's moment decides", read.at, found, held, read.held)
		}
	}
}

func TestOnlyAnAcceptedCompletionSuppliesAnAnsweredReadBound(t *testing.T) {
	t.Parallel()
	for _, finish := range []struct {
		name string
		end  func(*CommitPullReads, string, string, time.Time) (time.Time, bool)
		span time.Duration
	}{
		{"complete", (*CommitPullReads).Complete, CommitPullReadStaleAfter},
		{"settle", (*CommitPullReads).Settle, CommitPullSettledFor},
	} {
		t.Run(finish.name, func(t *testing.T) {
			t.Parallel()
			var reads CommitPullReads
			start := time.Date(2026, 11, 5, 7, 15, 8, 0, time.UTC)
			if !reads.Claim("acme/widgets", "accepted", start) {
				t.Fatal("the accepted claim was refused")
			}
			until, accepted := finish.end(&reads, "acme/widgets", "accepted", start)
			if !accepted || !until.Equal(start.Add(finish.span)) {
				t.Fatalf("the accepted completion returned (%v, %t), want its hold's bound", until, accepted)
			}
			again := start.Add(CommitPullReadStaleAfter)
			if !reads.Claim("acme/widgets", "replaced", start) || !reads.Claim("acme/widgets", "replaced", again) {
				t.Fatal("the initial and replacement claims were not both granted")
			}
			reads.Fail("acme/widgets", "replaced", again, EarlierRead{By: "read-b", At: again}, errors.New("status 502"))
			until, accepted = finish.end(&reads, "acme/widgets", "replaced", start)
			if accepted || !until.IsZero() {
				t.Errorf("the rejected stale completion returned (%v, %t), want no recordable bound", until, accepted)
			}
			if got := reads.Completions(); got != 1 {
				t.Errorf("the rejected stale completion changed the completion count to %d, want 1", got)
			}
		})
	}
}
