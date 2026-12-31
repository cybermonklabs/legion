package delivery

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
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
	wrote, err := markWindowBaseForcePush(ctx, tx, "acme/widgets", "main", pushedAt, uncertain, false)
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

// A forced push that the window applies after a later forced push of the same branch changes
// nothing: the later push already dropped every list read before it, and the branch's last move is
// already confirmed. It writes no record, so it wakes no evaluator.
//
// Fails where the late push writes the branch's record again, every value as it was.
func TestALateForcePushAfterAConfirmedRewriteWritesNothing(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	var now time.Time
	if err := pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	record := func() string {
		t.Helper()
		var row string
		if err := pool.QueryRow(ctx, `select concat_ws(' ', pushed_at, invalidated_at, uncertain, rewritten_at) from merge_window_base_force_pushes
			where repo = 'acme/widgets' and base_ref = 'main'`).Scan(&row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	mark := func(pushedAt time.Time) bool {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer rollbackOnItsOwnContext(ctx, tx)
		wrote, err := markWindowBaseForcePush(ctx, tx, "acme/widgets", "main", &pushedAt, false, false)
		if err != nil {
			t.Fatalf("mark main forced at %v: %v", pushedAt, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		return wrote
	}
	if !mark(now.Add(-time.Minute)) {
		t.Fatal("control: the forced push a minute ago wrote no record")
	}
	kept := record()
	if mark(now.Add(-5 * time.Minute)) {
		t.Errorf("the forced push five minutes ago, applied after the one a minute ago, wrote the record of main")
	}
	if got := record(); got != kept {
		t.Errorf("the record of main is %q after the earlier forced push; want it kept as %q", got, kept)
	}
}

// A repair pass records a push that the window parked at the push's own time, as the window
// records a push applied late. A parked forced push older than a forced push that the window
// applied at once then changes nothing: the lists read since the later push stay current, as they
// would had the parked push been applied in its turn.
//
// Fails where the parked push loses its time: the repair counts it as the branch's newest move and
// drops both lists, which the pass then reads again.
func TestARepairRecordsAParkedPushAtItsPushTime(t *testing.T) {
	t.Parallel()
	r, g := codeOwnersRepairRig(t)
	ctx := t.Context()
	var now time.Time
	if err := r.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	later := now.Add(-time.Minute).Truncate(time.Second)
	markWindowMove(t, r, false, &later)
	if _, err := r.pool.Exec(ctx, `update pull_request_window_files set read_at = clock_timestamp()
		where repo = 'acme/widgets' and number in (7, 8)`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `
		create function refuse_force_push() returns trigger language plpgsql as $$ begin raise exception 'refused'; end $$;
		create trigger refused before insert on merge_window_base_force_pushes for each row execute function refuse_force_push()`); err != nil {
		t.Fatal(err)
	}
	envelope, _ := pushEnvelopeOf(t, "acme", "widgets", "refs/heads/main", windowTestPush("base-1", "base-0", "true", now.Add(-5*time.Minute)))
	in := &Intake{pool: r.pool, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	_, failures := in.route(ctx, nil, &envelope)
	err := joined(failures)
	var window *windowDeliveryError
	if !errors.As(err, &window) {
		t.Fatalf("route the forced push while its record is refused: %v; want the window's delivery error", err)
	}
	if _, err := in.parkPastCap(ctx, envelope.Topic, window); err != nil {
		t.Fatalf("park the forced push: %v", err)
	}
	if _, err := r.pool.Exec(ctx, `drop trigger refused on merge_window_base_force_pushes`); err != nil {
		t.Fatal(err)
	}
	if err := callPastPageRetries(t, r, func() error { return r.Repair(ctx) }); err != nil {
		t.Fatalf("the repair pass after the park: %v", err)
	}
	var owed int
	if err := r.pool.QueryRow(ctx, `select count(*) from merge_window_base_moves_owed where repo = 'acme/widgets'`).Scan(&owed); err != nil {
		t.Fatal(err)
	}
	if got := fileReadsOf(g, 7, 8); !slices.Equal(got, []int{1, 1}) || owed != 0 {
		t.Errorf("after the repair of a forced push parked from five minutes ago, the files of #7 and #8 were read %v times and %d moves are owed; want [1 1] and none: both lists were read after the push a minute ago", got, owed)
	}
}

// A repair pass that reads from GitHub a base tip older than the one a push event stored, where
// GitHub's compare answers that the stored tip descends from GitHub's, takes the answer for
// GitHub's lag while the push was applied less than a minute before the read began: it marks no
// rewrite, keeps the base's file lists and the stored tip, reads no CODEOWNERS file, counts as no
// complete read in its own line or in the pass's, and asks again at the next pass. Once the push is
// older than that, the same answer is a base reset to an older commit, as it is where no push moved
// the stored tip.
//
// Fails where every such answer counts as a rewrite: the first pass drops both lists and moves the
// stored base back to GitHub's older tip. Fails too where the pass that read every pull request at
// the lagging tip counts as a complete read.
func TestARepairTakesAnOlderGitHubTipJustAfterAPushForItsLag(t *testing.T) {
	t.Parallel()
	r, g := codeOwnersRepairRig(t)
	ctx := t.Context()
	var logs logtest.Buffer
	r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	if wrote, err := RecordWindowEnvelope(ctx, r.pool, []string{"acme/widgets"},
		`{"kind":"push","repo":"acme/widgets","ref":"refs/heads/main","before":"base","after":"base-2","forced":"false","code_owners_owed":"false"}`); err != nil || !wrote {
		t.Fatalf("record the push of main to base-2: wrote %t, %v", wrote, err)
	}
	g.mu.Lock()
	g.base, g.comparison = "base", "ahead"
	g.mu.Unlock()
	state := func() (string, int) {
		t.Helper()
		var base string
		var records int
		if err := r.pool.QueryRow(ctx, `select base_sha, (select count(*) from merge_window_base_force_pushes where repo = 'acme/widgets')
			from merge_window_repositories where repo = 'acme/widgets'`).Scan(&base, &records); err != nil {
			t.Fatal(err)
		}
		return base, records
	}
	var completeBefore, completeAfter time.Time
	if err := r.pool.QueryRow(ctx, `select complete_read_at from merge_window_repositories where repo = 'acme/widgets'`).Scan(&completeBefore); err != nil {
		t.Fatal(err)
	}
	g.mu.Lock()
	codeOwnersReads := g.codeOwnersReads
	g.mu.Unlock()
	if err := callPastPageRetries(t, r, func() error { return r.Repair(ctx) }); err != nil {
		t.Fatalf("the pass a moment after the push: %v", err)
	}
	if got := fileReadsOf(g, 7, 8); !slices.Equal(got, []int{1, 1}) {
		t.Errorf("after the pass that GitHub answered the older tip a moment after the push, the files of #7 and #8 were read %v times; want [1 1]", got)
	}
	if err := r.pool.QueryRow(ctx, `select complete_read_at from merge_window_repositories where repo = 'acme/widgets'`).Scan(&completeAfter); err != nil {
		t.Fatal(err)
	}
	g.mu.Lock()
	codeOwnersReadsAfter := g.codeOwnersReads
	g.mu.Unlock()
	if !completeAfter.Equal(completeBefore) || codeOwnersReadsAfter != codeOwnersReads {
		t.Errorf("the pass at the lagging tip left complete_read_at %v (was %v) and read CODEOWNERS %d times (was %d); want both kept", completeAfter, completeBefore, codeOwnersReadsAfter, codeOwnersReads)
	}
	var reads []int
	for line := range strings.Lines(logs.Lines("dispatch: merge window reconcile pass")) {
		var logged struct {
			CompleteReads int `json:"complete_reads"`
		}
		if err := json.Unmarshal([]byte(line), &logged); err != nil {
			t.Fatalf("decode the line %q: %v", line, err)
		}
		reads = append(reads, logged.CompleteReads)
	}
	if lines := logs.Lines("dispatch: merge window repository read"); !slices.Equal(reads, []int{0}) || lines != "" {
		t.Errorf("the pass at the lagging tip logged complete_reads %v and the repository lines %q; want [0] and no repository read line", reads, lines)
	}
	if base, records := state(); base != "base-2" || records != 0 {
		t.Fatalf("after the pass a moment after the push, the stored base is %q and %d force pushes are recorded; want base-2 and none", base, records)
	}
	if _, err := r.pool.Exec(ctx, `update merge_window_repositories set base_moved_at = base_moved_at - interval '2 minutes'
		where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	if err := callPastPageRetries(t, r, func() error { return r.Repair(ctx) }); err != nil {
		t.Fatalf("the pass two minutes after the push: %v", err)
	}
	if got := fileReadsOf(g, 7, 8); !slices.Equal(got, []int{2, 2}) {
		t.Errorf("after the pass that GitHub answered the older tip two minutes after the push, the files of #7 and #8 were read %v times; want [2 2]", got)
	}
	if base, records := state(); base != "base" || records != 1 {
		t.Errorf("after the pass two minutes after the push, the stored base is %q and %d force pushes are recorded; want GitHub's base and one rewrite", base, records)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if want := []string{"base...base-2", "base...base-2"}; !slices.Equal(g.comparisons, want) {
		t.Errorf("GitHub was asked to compare %q; want %q, once a pass", g.comparisons, want)
	}
}

// A repair pass that records a parked forced push and a later parked push with no force flag of the
// same branch keeps the forced push's time as the rewrite's, whether or not the window already
// recorded a newer move with no force flag, and whether or not the later push names a usable time.
// #7's list was read before the forced push and goes to the regular file step; #8's list was read
// between the two parked pushes, so only a move nobody can judge dropped it, and it waits for the
// catch-up allowance, which is spent before the pass.
//
// Fails where the parked pushes share one time, the later one's, where the repair marks the forced
// push first and takes its own clock as the rewrite's, or where a later push with no time lets the
// forced push count as the newest move: the rewrite takes a later time, and #8's list is read past
// the allowance.
func TestARepairKeepsAParkedForcePushsTimeApartFromALaterParkedMove(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ newer, timed bool }{{true, true}, {false, true}, {true, false}, {false, false}} {
		t.Run(fmt.Sprintf("a newer move recorded %t, the later push timed %t", row.newer, row.timed), func(t *testing.T) {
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
				where repo = 'acme/widgets' and number in (7, 8)`, now.Add(-10*time.Minute), now.Add(-3*time.Minute)); err != nil {
				t.Fatal(err)
			}
			if row.newer {
				at := now.Add(-time.Minute)
				markWindowMove(t, r, true, &at)
			}
			forced, later := now.Add(-5*time.Minute), now.Add(-2*time.Minute)
			parkWindowMove(t, r, windowBaseMoveOwed{ref: "main", pushedAt: &forced})
			move := windowBaseMoveOwed{ref: "main", uncertain: true}
			if row.timed {
				move.pushedAt = &later
			}
			parkWindowMove(t, r, move)
			if err := callPastPageRetries(t, r, func() error { return r.Repair(ctx) }); err != nil {
				t.Fatalf("the pass after both parked pushes: %v", err)
			}
			var rewritten *time.Time
			if err := r.pool.QueryRow(ctx, `select rewritten_at from merge_window_base_force_pushes
				where repo = 'acme/widgets' and base_ref = 'main'`).Scan(&rewritten); err != nil {
				t.Fatal(err)
			}
			if got := fileReadsOf(g, 7, 8); !slices.Equal(got, []int{2, 1}) || rewritten == nil || !rewritten.Equal(forced) {
				t.Errorf("with the catch-up allowance spent, the files of #7 and #8 were read %v times and main is rewritten at %v; want [2 1] and the parked forced push's time %v", got, rewritten, forced)
			}
		})
	}
}

// A parked push with no force flag and no usable push time is still marked beside a parked forced
// push of the same branch that is older than a forced push the window recorded since. #8's list was
// read after that later forced push, so only the parked move with no time drops it, and it waits
// for the catch-up allowance, which is spent before the pass.
//
// Fails where the parked forced push's time stands for both parked moves: the repair marks
// nothing, and #8's list stays current.
func TestARepairMarksAParkedMoveWithNoTimeBesideAParkedForcePush(t *testing.T) {
	t.Parallel()
	r, _ := codeOwnersRepairRig(t)
	ctx := t.Context()
	spendWindowCatchUpAllowance(t, r)
	var now time.Time
	if err := r.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	forced, later := now.Add(-5*time.Minute), now.Add(-2*time.Minute)
	parkWindowMove(t, r, windowBaseMoveOwed{ref: "main", pushedAt: &forced})
	markWindowMove(t, r, false, &later)
	if _, err := r.pool.Exec(ctx, `update pull_request_window_files set read_at = clock_timestamp() where repo = 'acme/widgets' and number = 8`); err != nil {
		t.Fatal(err)
	}
	parkWindowMove(t, r, windowBaseMoveOwed{ref: "main", uncertain: true})
	if err := callPastPageRetries(t, r, func() error { return r.Repair(ctx) }); err != nil {
		t.Fatalf("the pass after the parked pushes: %v", err)
	}
	var current int
	var uncertain bool
	if err := r.pool.QueryRow(ctx, `select (select count(*) from merge_window_current_file_lists where repo = 'acme/widgets' and number = 8),
		(select uncertain from merge_window_base_force_pushes where repo = 'acme/widgets' and base_ref = 'main')`).Scan(&current, &uncertain); err != nil {
		t.Fatal(err)
	}
	if current != 0 || !uncertain {
		t.Errorf("after the repair, %d lists of #8 are current and main's last move is uncertain %t; want none current and the parked move with no time marked", current, uncertain)
	}
}

func parkWindowMove(t *testing.T, r *WindowReconcile, move windowBaseMoveOwed) {
	t.Helper()
	if _, err := parkWindowEvent(t.Context(), r.pool, "acme/widgets", 0, "not_applied", errors.New("refused"), &move); err != nil {
		t.Fatalf("park the push of main at %v (uncertain %t): %v", move.pushedAt, move.uncertain, err)
	}
}

// A push event applied while the repair pass asks GitHub to compare its tip with the stored one
// leaves the pass's answer about a tip that is no longer the stored one, even where the branch
// moved away and back to the same commit. The pass marks no rewrite and keeps the stored tip, and
// the next pass asks again. Where the pushes may change the CODEOWNERS file, the pass also keeps
// the file stored for that tip and leaves read_at. Where each push says it does not touch the file,
// the file at GitHub's older tip is the stored tip's file, so the pass stores it and renews read_at.
//
// Fails where the pass judges the stored tip by its commit alone: it marks a rewrite and moves the
// stored base back to GitHub's older tip, which a push just left. Fails too where the pass stores
// the older tip's CODEOWNERS file beside the newer stored tip after a push that may change it, or
// renews read_at without the file of the stored tip. Fails too where any push makes the read not
// count: the pass raced by pushes that do not touch the file keeps read_at.
func TestARepairKeepsABaseTipPushedAgainDuringItsComparison(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, owed, content string
		renewed             bool
	}{
		{name: "pushes that may change CODEOWNERS", owed: "true", content: "skills/ @sjawhar\n"},
		{name: "pushes that do not touch CODEOWNERS", owed: "false", content: "README.md @sjawhar\n", renewed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, g := codeOwnersRepairRig(t)
			ctx := t.Context()
			push := func(before, after string) error {
				wrote, err := RecordWindowEnvelope(ctx, r.pool, []string{"acme/widgets"}, fmt.Sprintf(
					`{"kind":"push","repo":"acme/widgets","ref":"refs/heads/main","before":%q,"after":%q,"forced":"false","code_owners_owed":%q}`, before, after, row.owed))
				if err == nil && !wrote {
					err = fmt.Errorf("the push of main from %s to %s wrote nothing", before, after)
				}
				return err
			}
			if err := push("base", "base-2"); err != nil {
				t.Fatal(err)
			}
			if _, err := r.pool.Exec(ctx, `update merge_window_repositories set base_moved_at = base_moved_at - interval '2 minutes'
				where repo = 'acme/widgets'`); err != nil {
				t.Fatal(err)
			}
			before, _ := windowReadAt(t, ctx, r.pool)
			g.mu.Lock()
			g.base, g.comparison = "base", "ahead"
			g.codeOwners = map[string]string{".github/CODEOWNERS": "README.md @sjawhar\n"}
			g.comparing = func() {
				if err := errors.Join(push("base-2", "base"), push("base", "base-2")); err != nil {
					t.Errorf("move main away and back during the comparison: %v", err)
				}
			}
			g.mu.Unlock()
			if err := callPastPageRetries(t, r, func() error { return r.Repair(ctx) }); err != nil {
				t.Fatalf("the pass whose comparison a push outran: %v", err)
			}
			var base string
			var records int
			if err := r.pool.QueryRow(ctx, `select base_sha, (select count(*) from merge_window_base_force_pushes where repo = 'acme/widgets')
				from merge_window_repositories where repo = 'acme/widgets'`).Scan(&base, &records); err != nil {
				t.Fatal(err)
			}
			if base != "base-2" || records != 0 {
				t.Errorf("after the pass whose comparison a push outran, the stored base is %q and %d force pushes are recorded; want base-2 and none", base, records)
			}
			var content string
			if err := r.pool.QueryRow(ctx, `select content from merge_window_code_owners where repo = 'acme/widgets'`).Scan(&content); err != nil {
				t.Fatal(err)
			}
			if readAt, _ := windowReadAt(t, ctx, r.pool); content != row.content || readAt.After(before) != row.renewed {
				t.Errorf("after the pass whose comparison a push outran, the stored CODEOWNERS file is %q and read_at %s (was %s); want %q and read_at renewed %t",
					content, readAt, before, row.content, row.renewed)
			}
		})
	}
}

// The regular file step sorts the heads of a group with no outstanding failure first, then the oldest list first among equal
// failures, before it moves the places it keeps for failed heads ahead of the lists read before.
// A failed read followed by a successful one no longer moves a head back in the order.
func TestTheFileStepReadsTheListReadLongestAgoFirst(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	head := func(number int, base string) PullRequestHead {
		return PullRequestHead{Repo: "acme/widgets", Number: number, HeadSHA: "head-" + strconv.Itoa(number), BaseRef: base}
	}
	heads := []PullRequestHead{head(1, "main"), head(2, "main"), head(3, "release"), head(4, "release"), head(5, "main")}
	reads := map[windowFileKey]windowFileRead{
		windowFileKeyOf(heads[0]): {failedAt: at},
		windowFileKeyOf(heads[1]): {readAt: at.Add(time.Hour)},
		windowFileKeyOf(heads[2]): {failedAt: at.Add(-2 * time.Hour), readAt: at.Add(-time.Hour)},
		windowFileKeyOf(heads[4]): {readAt: at.Add(2 * time.Hour)},
	}
	slices.SortStableFunc(heads, windowFileReadOrder(reads))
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
// window cannot judge, and an ordinary push that names its flag moves no base. A push of a tag moves
// no branch.
//
// Fails where a push that creates or deletes the branch with no force flag counts as uncertain, so
// its lists wait for the catch-up allowance.
func TestABaseMoveIsUncertainOnlyWhereItsPushNamesNoForceFlag(t *testing.T) {
	t.Parallel()
	zero := strings.Repeat("0", 40)
	for _, row := range []struct {
		name, ref, before, after, forced string
		moved, uncertain                 bool
	}{
		{name: "a force push", before: "base", after: "base-2", forced: "true", moved: true},
		{name: "an ordinary push", before: "base", after: "base-2", forced: "false"},
		{name: "a changed tip with no force flag", before: "base", after: "base-2", moved: true, uncertain: true},
		{name: "a branch created with no force flag", before: zero, after: "base-2", moved: true},
		{name: "a branch deleted with no force flag", before: "base", after: zero, moved: true},
		{name: "a branch created by a push that says it was not forced", before: zero, after: "base-2", forced: "false", moved: true},
		{name: "a tag moved with no force flag", ref: "refs/tags/v1", before: "tag-1", after: "tag-2"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ref := cmp.Or(row.ref, "refs/heads/main")
			p := map[string]string{"ref": ref, "before": row.before, "after": row.after}
			if row.forced != "" {
				p[contracts.GithubPushForcedField] = row.forced
			}
			if _, moved, uncertain := windowPushMovesBase(p); moved != row.moved || uncertain != row.uncertain {
				t.Errorf("a push of %s from %s to %s with force flag %q moves the base %t (uncertain %t); want %t (uncertain %t)",
					ref, row.before, row.after, row.forced, moved, uncertain, row.moved, row.uncertain)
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
