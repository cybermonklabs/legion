package delivery

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

// A base rewrite that GitHub proves, where the repair pass finds the base moved with no push event,
// drops the base's file lists as a confirmed rewrite, so the regular file step reads them again, as
// it does after a push whose event says it was forced. Only a move nobody can judge waits for the
// catch-up allowance. The allowance is spent before the pass, and the files of #7 and #8 are still
// read again in that pass.
//
// Fails where a proven rewrite counts as uncertain: both lists wait up to an hour for the allowance,
// and a busy repository's lists for several hours.
func TestARewriteGitHubProvesIsReadPastASpentCatchUpAllowance(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, comparison string
		lost, bootstrap  bool
	}{
		{name: "a force push", comparison: "diverged"},
		{name: "an old base GitHub no longer holds", comparison: "gone", lost: true},
		{name: "a force push with bootstrap lists pending", comparison: "diverged", bootstrap: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, g := codeOwnersRepairRig(t)
			ctx := t.Context()
			if row.bootstrap {
				migrateSavedWindowLists(t, r.pool)
			}
			spendWindowCatchUpAllowance(t, r)
			g.mu.Lock()
			g.base, g.comparison, g.lostCommits = "base-2", row.comparison, row.lost
			g.mu.Unlock()
			if err := callPastPageRetries(t, r, func() error { return r.Repair(ctx) }); err != nil {
				t.Fatalf("the pass that finds the base rewritten: %v", err)
			}
			var records int
			var uncertain bool
			if err := r.pool.QueryRow(ctx, `select count(*), coalesce(bool_or(uncertain), false) from merge_window_base_force_pushes
				where repo = 'acme/widgets'`).Scan(&records, &uncertain); err != nil {
				t.Fatal(err)
			}
			if got := fileReadsOf(g, 7, 8); !slices.Equal(got, []int{2, 2}) || records != 1 || uncertain {
				t.Errorf("with the catch-up allowance spent, the files of #7 and #8 were read %v times and %d force pushes are recorded (uncertain %t); want [2 2] and one confirmed rewrite",
					got, records, uncertain)
			}
		})
	}
}

// A confirmed rewrite that an uncertain move follows before the next pass still leaves the lists
// the rewrite dropped to the regular file step: the uncertain move holds back, under the catch-up
// allowance, only the lists read after the rewrite. The allowance is spent before both passes, so
// the first pass reads the files of #7 and #8 again, and the pass after a second uncertain move
// does not.
//
// Fails where the uncertain move's mark makes every stale list of the branch a catch-up list: both
// lists then wait for the allowance in the first pass, up to an hour.
func TestAnUncertainMoveLeavesAConfirmedRewritesListsToTheRegularStep(t *testing.T) {
	t.Parallel()
	r, g := codeOwnersRepairRig(t)
	ctx := t.Context()
	spendWindowCatchUpAllowance(t, r)
	markWindowMove(t, r, false, nil)
	markWindowMove(t, r, true, nil)
	if err := callPastPageRetries(t, r, func() error { return r.Repair(ctx) }); err != nil {
		t.Fatalf("the pass after the rewrite and the uncertain move: %v", err)
	}
	if got := fileReadsOf(g, 7, 8); !slices.Equal(got, []int{2, 2}) {
		t.Errorf("after a confirmed rewrite and then an uncertain move, with the catch-up allowance spent, the files of #7 and #8 were read %v times; want [2 2]: the rewrite dropped both lists", got)
	}
	markWindowMove(t, r, true, nil)
	var current int
	if err := r.pool.QueryRow(ctx, `select count(*) from merge_window_current_file_lists where repo = 'acme/widgets' and number in (7, 8)`).Scan(&current); err != nil {
		t.Fatal(err)
	}
	if current != 0 {
		t.Fatalf("after the second uncertain move, %d of the lists of #7 and #8 are current; want both stale", current)
	}
	if err := callPastPageRetries(t, r, func() error { return r.Repair(ctx) }); err != nil {
		t.Fatalf("the pass after the second uncertain move: %v", err)
	}
	if got := fileReadsOf(g, 7, 8); !slices.Equal(got, []int{2, 2}) {
		t.Errorf("after a second uncertain move, with the catch-up allowance spent, the files of #7 and #8 were read %v times; want [2 2]: lists read after the rewrite wait for the allowance", got)
	}
}

// A forced push that the window applies after a later push with no force flag still confirms the
// rewrite of the lists read before its push time. The later push's mark left the lists of #7 and #8
// stale. #7's list was read before the forced push, so the regular file step reads it again; #8's
// list was read between the two pushes, so only the uncertain move dropped it, and it waits for the
// catch-up allowance, which is spent before the pass.
//
// Fails where the earlier push time makes the window skip the forced push's mark, so #7's list
// waits for the allowance too, or where the mark takes the later move's time as the rewrite's, so
// #8's list is read past the allowance.
func TestAForcePushAppliedAfterALaterUncertainMoveStillConfirmsTheRewrite(t *testing.T) {
	t.Parallel()
	r, g := codeOwnersRepairRig(t)
	ctx := t.Context()
	spendWindowCatchUpAllowance(t, r)
	var now time.Time
	if err := r.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `update pull_request_window_files
		set read_at = case number when 7 then $1::timestamptz else $2::timestamptz end
		where repo = 'acme/widgets' and number in (7, 8)`, now.Add(-10*time.Minute), now.Add(-2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	forced, later := now.Add(-5*time.Minute), now.Add(-time.Minute)
	markWindowMove(t, r, true, &later)
	var invalidated time.Time
	if err := r.pool.QueryRow(ctx, `select invalidated_at from merge_window_base_force_pushes
		where repo = 'acme/widgets' and base_ref = 'main'`).Scan(&invalidated); err != nil {
		t.Fatal(err)
	}
	markWindowMove(t, r, false, &forced)
	var after time.Time
	var rewritten *time.Time
	var uncertain bool
	if err := r.pool.QueryRow(ctx, `select invalidated_at, rewritten_at, uncertain from merge_window_base_force_pushes
		where repo = 'acme/widgets' and base_ref = 'main'`).Scan(&after, &rewritten, &uncertain); err != nil {
		t.Fatal(err)
	}
	if !after.Equal(invalidated) || rewritten == nil || !rewritten.Equal(forced) || !uncertain {
		t.Fatalf("after the earlier forced push, main is invalidated at %v (was %v), rewritten at %v, uncertain %t; want the invalidation kept, rewritten at the forced push's time %v and the later move still uncertain",
			after, invalidated, rewritten, uncertain, forced)
	}
	if err := callPastPageRetries(t, r, func() error { return r.Repair(ctx) }); err != nil {
		t.Fatalf("the pass after both pushes: %v", err)
	}
	if got := fileReadsOf(g, 7, 8); !slices.Equal(got, []int{2, 1}) {
		t.Errorf("with the catch-up allowance spent, the files of #7 and #8 were read %v times after the earlier forced push was applied last; want [2 1]", got)
	}
}

// A confirmed rewrite that an earlier release recorded, before the rewrite's time had a column or
// during a roll, still sends the lists read before it to the regular file step: the lists of #7
// and #8, which the upgrade to saved file lists left to the catch-up allowance, are read again with
// the allowance spent.
//
// Fails where the reads take a confirmed rewrite's time only from its own column, so both lists
// wait for the allowance, up to an hour.
func TestAConfirmedRewriteAnEarlierReleaseRecordedSendsSavedListsToTheRegularStep(t *testing.T) {
	t.Parallel()
	r, g := codeOwnersRepairRig(t)
	ctx := t.Context()
	migrateSavedWindowLists(t, r.pool)
	spendWindowCatchUpAllowance(t, r)
	tag, err := r.pool.Exec(ctx, `update merge_window_base_force_pushes
		set invalidated_at = clock_timestamp(), uncertain = false, rewritten_at = null
		where repo = 'acme/widgets' and base_ref = 'main' and bootstrap_at is not null`)
	if err != nil {
		t.Fatal(err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("the upgrade to saved file lists left %d records of main; want 1", tag.RowsAffected())
	}
	if err := callPastPageRetries(t, r, func() error { return r.Repair(ctx) }); err != nil {
		t.Fatalf("the pass after the earlier release's rewrite: %v", err)
	}
	if got := fileReadsOf(g, 7, 8); !slices.Equal(got, []int{2, 2}) {
		t.Errorf("with the catch-up allowance spent, the files of #7 and #8 were read %v times after a confirmed rewrite an earlier release recorded; want [2 2]", got)
	}
}

// An uncertain move after a confirmed rewrite holds back, under the catch-up allowance, only the
// lists read since the rewrite, and a second uncertain move keeps the rewrite's time: #8's list,
// read again between the rewrite and the first uncertain move, waits, while #7's list, which the
// rewrite dropped, is read again; after the second uncertain move both wait.
//
// Fails where an uncertain move takes its own time as the branch's last rewrite, or forgets the
// rewrite: #7's list then waits for the allowance in the first pass, or #7 and #8 are both read.
func TestAnUncertainMoveHoldsBackOnlyTheListsReadSinceTheRewrite(t *testing.T) {
	t.Parallel()
	r, g := codeOwnersRepairRig(t)
	ctx := t.Context()
	spendWindowCatchUpAllowance(t, r)
	markWindowMove(t, r, false, nil)
	if _, err := r.pool.Exec(ctx, `update pull_request_window_files set read_at = clock_timestamp()
		where repo = 'acme/widgets' and number = 8`); err != nil {
		t.Fatal(err)
	}
	markWindowMove(t, r, true, nil)
	if err := callPastPageRetries(t, r, func() error { return r.Repair(ctx) }); err != nil {
		t.Fatalf("the pass after the first uncertain move: %v", err)
	}
	if got := fileReadsOf(g, 7, 8); !slices.Equal(got, []int{2, 1}) {
		t.Errorf("after a rewrite, a read of #8 and an uncertain move, with the catch-up allowance spent, the files of #7 and #8 were read %v times; want [2 1]", got)
	}
	markWindowMove(t, r, true, nil)
	if err := callPastPageRetries(t, r, func() error { return r.Repair(ctx) }); err != nil {
		t.Fatalf("the pass after the second uncertain move: %v", err)
	}
	if got := fileReadsOf(g, 7, 8); !slices.Equal(got, []int{2, 1}) {
		t.Errorf("after a second uncertain move, with the catch-up allowance spent, the files of #7 and #8 were read %v times; want [2 1]: both lists were read since the rewrite", got)
	}
}

func markWindowMove(t *testing.T, r *WindowReconcile, uncertain bool, pushedAt *time.Time) {
	t.Helper()
	ctx := t.Context()
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	wrote, err := markWindowBaseForcePush(ctx, tx, "acme/widgets", "main", pushedAt, uncertain)
	if err != nil {
		t.Fatalf("mark main moved (uncertain %t): %v", uncertain, err)
	}
	if !wrote {
		t.Fatalf("the mark of main moved (uncertain %t) wrote no record", uncertain)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// The regular file step reads heads with no outstanding failure first, then reads the oldest list first among equal failures.
// A failed read followed by a successful one no longer moves a head back in the order.
func TestTheFileStepReadsTheListReadLongestAgoFirst(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	head := func(number int, base string) PullRequestHead {
		return PullRequestHead{Repo: "acme/widgets", Number: number, HeadSHA: "head-" + strconv.Itoa(number), BaseRef: base}
	}
	heads := []PullRequestHead{head(1, "main"), head(2, "main"), head(3, "release"), head(4, "release"), head(5, "main")}
	failed := map[windowFileKey]time.Time{
		windowFileKeyOf(heads[0]): at,
		windowFileKeyOf(heads[2]): at.Add(-2 * time.Hour),
	}
	read := map[windowFileKey]time.Time{
		windowFileKeyOf(heads[1]): at.Add(time.Hour),
		windowFileKeyOf(heads[2]): at.Add(-time.Hour),
		windowFileKeyOf(heads[4]): at.Add(2 * time.Hour),
	}
	slices.SortStableFunc(heads, windowFileReadOrder(failed, read))
	var got []int
	for _, h := range heads {
		got = append(got, h.Number)
	}
	if want := []int{4, 3, 2, 5, 1}; !slices.Equal(got, want) {
		t.Errorf("the file step orders the heads %v; want %v: #4 has no list, #3's list is the oldest and its retry succeeded, then #2 and #5, and #1's read failed", got, want)
	}
}

// A push moves the base as a confirmed rewrite where its event says it was forced, or where it
// creates or deletes the branch. Only a changed tip whose push names no force flag is a move the
// window cannot judge, and an ordinary push that names its flag moves no base.
//
// Fails where a push that creates or deletes the branch with no force flag counts as uncertain, so
// its lists wait for the catch-up allowance.
func TestABaseMoveIsUncertainOnlyWhereItsPushNamesNoForceFlag(t *testing.T) {
	t.Parallel()
	zero := strings.Repeat("0", 40)
	for _, row := range []struct {
		name, before, after, forced string
		moved, uncertain            bool
	}{
		{name: "a force push", before: "base", after: "base-2", forced: "true", moved: true},
		{name: "an ordinary push", before: "base", after: "base-2", forced: "false"},
		{name: "a changed tip with no force flag", before: "base", after: "base-2", moved: true, uncertain: true},
		{name: "a branch created with no force flag", before: zero, after: "base-2", moved: true},
		{name: "a branch deleted with no force flag", before: "base", after: zero, moved: true},
		{name: "a branch created by a push that says it was not forced", before: zero, after: "base-2", forced: "false", moved: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			p := map[string]string{"ref": "refs/heads/main", "before": row.before, "after": row.after}
			if row.forced != "" {
				p[contracts.GithubPushForcedField] = row.forced
			}
			_, moved := windowPushMovesBase(p)
			if uncertain := moved && windowPushMoveUncertain(p); moved != row.moved || uncertain != row.uncertain {
				t.Errorf("a push from %s to %s with force flag %q moves the base %t (uncertain %t); want %t (uncertain %t)",
					row.before, row.after, row.forced, moved, uncertain, row.moved, row.uncertain)
			}
		})
	}
}

func spendWindowCatchUpAllowance(t *testing.T, r *WindowReconcile) {
	t.Helper()
	if _, err := r.pool.Exec(t.Context(), `
		insert into merge_window_file_bootstrap_budget (singleton, used, last_admitted_at) values (true, $1, clock_timestamp())
		on conflict (singleton) do update set used = excluded.used, last_admitted_at = excluded.last_admitted_at`, windowFileBootstrapRequests); err != nil {
		t.Fatal(err)
	}
}
