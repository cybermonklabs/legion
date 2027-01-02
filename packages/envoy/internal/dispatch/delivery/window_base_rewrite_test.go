package delivery

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
)

// baseRewriteRig is the reconcile of acme/widgets after its cold start: #7 and #8 open on main, the
// stored base GitHub's tip base, and the window's events caught up.
func baseRewriteRig(t *testing.T) (*WindowReconcile, *windowTestGitHub) {
	t.Helper()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	r.WithEventFeed(caughtUpFeed())
	fake.mu.Lock()
	fake.pulls = []map[string]any{windowTestPull(7, "main"), windowTestPull(8, "main")}
	fake.direct[7], fake.direct[8] = windowTestPull(7, "main"), windowTestPull(8, "main")
	fake.mu.Unlock()
	if err := r.Repair(t.Context()); err != nil {
		t.Fatalf("the cold start: %v", err)
	}
	return r, fake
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

func windowBaseRecord(t *testing.T, r *WindowReconcile) string {
	t.Helper()
	var row string
	if err := r.pool.QueryRow(t.Context(), `select concat_ws(' ', pushed_at, invalidated_at, uncertain, rewritten_at) from merge_window_base_force_pushes
		where repo = 'acme/widgets' and base_ref = 'main'`).Scan(&row); err != nil {
		t.Fatal(err)
	}
	return row
}

// A forced push that the window applies after a later forced push of the same branch changes
// nothing: the later push already invalidated every read before it, and the branch's last move is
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
// applied at once then changes nothing: the branch's record stays as the later push left it, so a
// repair read after the later push can still end, as it could had the parked push been applied in
// its turn.
//
// Fails where the parked push loses its time: the repair counts it as the branch's newest move and
// moves the record's invalidation to its own time.
func TestARepairRecordsAParkedPushAtItsPushTime(t *testing.T) {
	t.Parallel()
	r, _ := baseRewriteRig(t)
	ctx := t.Context()
	var now time.Time
	if err := r.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	later := now.Add(-time.Minute).Truncate(time.Second)
	markWindowMove(t, r, false, &later)
	kept := windowBaseRecord(t, r)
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
	var owed int
	if err := r.pool.QueryRow(ctx, `select count(*) from merge_window_base_moves_owed where repo = 'acme/widgets'`).Scan(&owed); err != nil || owed != 1 {
		t.Fatalf("control: after the park, %d moves are owed (%v); want the forced push owed", owed, err)
	}
	if err := callPastPageRetries(t, r, func() error { return r.Repair(ctx) }); err != nil {
		t.Fatalf("the repair pass after the park: %v", err)
	}
	if err := r.pool.QueryRow(ctx, `select count(*) from merge_window_base_moves_owed where repo = 'acme/widgets'`).Scan(&owed); err != nil {
		t.Fatal(err)
	}
	if got := windowBaseRecord(t, r); got != kept || owed != 0 {
		t.Errorf("after the repair of a forced push parked from five minutes ago, the record of main is %q and %d moves are owed; want it kept as %q and none: the push a minute ago is the newer move", got, owed, kept)
	}
}

// A repair pass that reads from GitHub a base tip older than the one a push event stored, where
// GitHub's compare answers that the stored tip descends from GitHub's, takes the answer for
// GitHub's lag while the push was applied less than windowBaseLag before the read began: it records
// no force push, keeps the stored tip, counts as no complete read in its own line or in the pass's,
// and asks again at the next pass. Once the push is older than that, the same answer is a base
// reset to an older commit, as it is where no push moved the stored tip.
//
// The newest commit that each gate reads follows the same rule.
//
// Fails where every such answer counts as a rewrite: the first pass records a force push and moves
// the stored base back to GitHub's older tip. Fails too where the pass that read every pull request
// at the lagging tip counts as a complete read.
func TestARepairTakesAnOlderGitHubTipJustAfterAPushForItsLag(t *testing.T) {
	t.Parallel()
	r, fake := baseRewriteRig(t)
	ctx := t.Context()
	var logs logtest.Buffer
	r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	if wrote, err := RecordWindowEnvelope(ctx, r.pool, []string{"acme/widgets"},
		`{"kind":"push","repo":"acme/widgets","ref":"refs/heads/main","before":"base","after":"base-2","forced":"false","code_owners_owed":"false"}`); err != nil || !wrote {
		t.Fatalf("record the push of main to base-2: wrote %t, %v", wrote, err)
	}
	fake.mu.Lock()
	fake.base, fake.comparison = "base", "ahead"
	fake.mu.Unlock()
	state := func() (string, int) {
		t.Helper()
		var base string
		var records int
		if err := r.pool.QueryRow(ctx, `select followed_commit, (select count(*) from merge_window_base_force_pushes where repo = 'acme/widgets')
			from merge_window_repositories where repo = 'acme/widgets'`).Scan(&base, &records); err != nil {
			t.Fatal(err)
		}
		if newest := newestCommitOfMain(t, r); newest != base {
			t.Errorf("the newest commit is %q where the window follows %q; want one", newest, base)
		}
		return base, records
	}
	_, completeBefore := windowReadAt(t, ctx, r.pool)
	if err := callPastPageRetries(t, r, func() error { return r.Repair(ctx) }); err != nil {
		t.Fatalf("the pass a moment after the push: %v", err)
	}
	if _, completeAfter := windowReadAt(t, ctx, r.pool); !completeAfter.Equal(completeBefore) {
		t.Errorf("the pass at the lagging tip left complete_read_at %v (was %v); want it kept", completeAfter, completeBefore)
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
	agePushOfMain(t, r)
	if err := callPastPageRetries(t, r, func() error { return r.Repair(ctx) }); err != nil {
		t.Fatalf("the pass two minutes after the push: %v", err)
	}
	if base, records := state(); base != "base" || records != 1 {
		t.Errorf("after the pass two minutes after the push, the stored base is %q and %d force pushes are recorded; want GitHub's base and one rewrite", base, records)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if want := []string{"base...base-2", "base...base-2"}; !slices.Equal(fake.comparisons, want) {
		t.Errorf("GitHub was asked to compare %q; want %q, once a pass", fake.comparisons, want)
	}
}

// A repair pass that records a parked forced push and a later parked push with no force flag of the
// same branch keeps the forced push's time as the rewrite's, whether or not the window already
// recorded a newer move with no force flag, and whether or not the later push names a usable time.
//
// Fails where the parked pushes share one time, the later one's, where the repair marks the forced
// push first and takes its own clock as the rewrite's, or where a later push with no time lets the
// forced push count as the newest move: the rewrite takes a later time.
func TestARepairKeepsAParkedForcePushsTimeApartFromALaterParkedMove(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ newer, timed bool }{{true, true}, {false, true}, {true, false}, {false, false}} {
		t.Run(fmt.Sprintf("a newer move recorded %t, the later push timed %t", row.newer, row.timed), func(t *testing.T) {
			t.Parallel()
			r, _ := baseRewriteRig(t)
			ctx := t.Context()
			var now time.Time
			if err := r.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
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
			if rewritten == nil || !rewritten.Equal(forced) {
				t.Errorf("main is rewritten at %v; want the parked forced push's time %v", rewritten, forced)
			}
		})
	}
}

// A parked push with no force flag and no usable push time is still marked beside a parked forced
// push of the same branch that is older than a forced push the window recorded since. #8's list
// was read after that later forced push, so only the parked move with no time leaves it stale.
//
// Fails where the parked forced push's time stands for both parked moves: the repair marks
// nothing, and #8's list stays current.
func TestARepairMarksAParkedMoveWithNoTimeBesideAParkedForcePush(t *testing.T) {
	t.Parallel()
	r, _ := baseRewriteRig(t)
	ctx := t.Context()
	var now time.Time
	if err := r.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	forced, later := now.Add(-5*time.Minute), now.Add(-2*time.Minute)
	parkWindowMove(t, r, windowBaseMoveOwed{ref: "main", pushedAt: &forced})
	markWindowMove(t, r, false, &later)
	if _, err := r.pool.Exec(ctx, `insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at)
		values ('acme/widgets', 8, 'head-8', 'main', '{a.go}', '', clock_timestamp())`); err != nil {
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

func agePushOfMain(t *testing.T, r *WindowReconcile) {
	t.Helper()
	for _, statement := range []string{
		`update merge_window_repositories set base_moved_at = base_moved_at - interval '2 minutes' where repo = 'acme/widgets'`,
		`update workflow_task_readiness_base_tips set pushed_at = pushed_at - interval '2 minutes', observed_at = observed_at - interval '2 minutes'
			where repo = 'acme/widgets' and base_ref = 'main'`,
	} {
		if _, err := r.pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

func newestCommitOfMain(t *testing.T, r *WindowReconcile) string {
	t.Helper()
	var sha string
	if err := r.pool.QueryRow(t.Context(), `select coalesce(sha, '') from workflow_task_readiness_base_tips
		where repo = 'acme/widgets' and base_ref = 'main'`).Scan(&sha); err != nil {
		t.Fatal(err)
	}
	return sha
}

// TestARenameThatTheWindowReadsFirstReadsTheRepositoryAgain renames the default branch where no other reader learned it.
func TestARenameThatTheWindowReadsFirstReadsTheRepositoryAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, base string }{
		{"the new branch stands at another commit", "base-2"},
		{"the new branch stands at the same commit", "base"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := baseRewriteRig(t)
			_, before := windowReadAt(t, t.Context(), r.pool)
			renameDefaultBranch(fake, "trunk", row.base, "behind")
			if err := callPastPageRetries(t, r, func() error { return r.Repair(t.Context()) }); err != nil {
				t.Fatal(err)
			}
			if _, after := windowReadAt(t, t.Context(), r.pool); !after.After(before) {
				t.Errorf("after the pass that read the new name, the last whole read is still that of %v", before)
			}
		})
	}
}

// TestALostForcePushBesideARenameIsMarked loses a force push of the branch that is the default one at the next pass.
func TestALostForcePushBesideARenameIsMarked(t *testing.T) {
	t.Parallel()
	for _, branch := range []string{"main", "trunk"} {
		t.Run(branch, func(t *testing.T) {
			t.Parallel()
			r, fake := baseRewriteRig(t)
			if err := pgx.BeginFunc(t.Context(), r.pool, func(tx pgx.Tx) error {
				_, err := RecordTaskBaseTip(t.Context(), tx, "acme/widgets", "trunk", "base", time.Now())
				return err
			}); err != nil {
				t.Fatal(err)
			}
			renameDefaultBranch(fake, branch, "base-2", "diverged")
			if err := callPastPageRetries(t, r, func() error { return r.Repair(t.Context()) }); err != nil {
				t.Fatal(err)
			}
			var marked string
			if err := r.pool.QueryRow(t.Context(), `select coalesce(string_agg(base_ref, ', '), 'none') from merge_window_base_force_pushes
				where repo = 'acme/widgets'`).Scan(&marked); err != nil || marked != branch {
				t.Errorf("the branches with a force push are %s (%v), want %s", marked, err, branch)
			}
		})
	}
}

// TestAForcePushThatARenameHidesIsMarkedAMinuteLater loses the force push that takes trunk back to an older commit, in
// the minute after the push that Dispatch stored. The window's first pass after the rename cannot tell it from GitHub's
// lag, and follows the older commit from then on.
func TestAForcePushThatARenameHidesIsMarkedAMinuteLater(t *testing.T) {
	t.Parallel()
	r, fake := baseRewriteRig(t)
	ctx := t.Context()
	if err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		_, err := RecordTaskBaseTip(ctx, tx, "acme/widgets", "trunk", "trunk-2", time.Now())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	renameDefaultBranch(fake, "trunk", "trunk-1", "ahead")
	for _, step := range []struct{ name, want string }{
		{"in the minute after the push", "trunk-2, marked none"},
		{"a minute later", "trunk-1, marked trunk"},
		{"once more", "trunk-1, marked trunk"},
	} {
		if err := callPastPageRetries(t, r, func() error { return r.Repair(ctx) }); err != nil {
			t.Fatalf("the pass %s: %v", step.name, err)
		}
		var got string
		if err := r.pool.QueryRow(ctx, `select coalesce(sha, 'not known') || ', marked ' ||
				(select coalesce(string_agg(base_ref, ', '), 'none') from merge_window_base_force_pushes where repo = 'acme/widgets')
			from workflow_task_readiness_base_tips where repo = 'acme/widgets' and base_ref = 'trunk'`).Scan(&got); err != nil || got != step.want {
			t.Errorf("after the pass %s the newest commit is %s (%v), want %s", step.name, got, err, step.want)
		}
		if _, err := r.pool.Exec(ctx, `update workflow_task_readiness_base_tips
			set pushed_at = pushed_at - interval '2 minutes', observed_at = observed_at - interval '2 minutes' where base_ref = 'trunk'`); err != nil {
			t.Fatal(err)
		}
	}
}

func renameDefaultBranch(fake *windowTestGitHub, branch, base, comparison string) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.branch, fake.base, fake.comparison = branch, base, comparison
	fake.pulls = []map[string]any{windowTestPull(7, branch), windowTestPull(8, branch)}
	fake.direct[7], fake.direct[8] = windowTestPull(7, branch), windowTestPull(8, branch)
}

// TestAPassTakesNoCommitThatTheLastPushLeftBehind lets the window's pass read from GitHub a commit that a push left
// behind seconds before. The newest commit stays as the pushes left it: not known after a lost push, until GitHub
// answers the commit that the last push named. An answer that is ahead of the newest commit counts at once, also where
// the window did not follow that commit yet. The repository is not one whose readiness a task waits on.
func TestAPassTakesNoCommitThatTheLastPushLeftBehind(t *testing.T) {
	t.Parallel()
	type push struct{ before, after string }
	for _, row := range []struct {
		name               string
		before, while      []push
		gate               string
		answer, comparison string
		lost               bool
		late               string
		want               string
	}{
		{name: "a gate read the commit of a lost push, and GitHub answers the next lost one", gate: "base-2", answer: "base-3", want: "base-3"},
		{name: "GitHub answers a lost push, then the one before it", before: []push{{"base", "base-2"}}, answer: "base-3", late: "base-2", want: "base-3"},
		{name: "GitHub answers a lost push after the next one", before: []push{{"base-2", "base-3"}}, answer: "base-2", comparison: "ahead"},
		{name: "GitHub answers the last push after a lost one", before: []push{{"base-2", "base-3"}}, answer: "base-3", want: "base-3"},
		{name: "two pushes come in while the pass compares the first with the commit before", while: []push{{"base", "base-2"}, {"base-2", "base-3"}},
			answer: "base-2", want: "base-3"},
		{name: "GitHub answers the commit from before a forced push", before: []push{{"base", "other"}}, answer: "base", comparison: "diverged", want: "other"},
		{name: "GitHub answers the commit from before a push, and does not know the pushed one yet", before: []push{{"base", "base-2"}}, answer: "base", comparison: "gone", lost: true, want: "base-2"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := baseRewriteRig(t)
			ctx := t.Context()
			apply := func(pushes []push) {
				for _, p := range pushes {
					if wrote, err := RecordWindowEnvelope(ctx, r.pool, []string{"acme/widgets"}, fmt.Sprintf(
						`{"kind":"push","repo":"acme/widgets","ref":"refs/heads/main","before":%q,"after":%q,"forced":"false","code_owners_owed":"false","pushed_at":%q}`,
						p.before, p.after, time.Now().Add(time.Second).UTC().Format(time.RFC3339))); err != nil {
						t.Errorf("record the push from %s to %s: wrote %t, %v", p.before, p.after, wrote, err)
					}
				}
			}
			apply(row.before)
			read := func(sha string, at time.Time) {
				t.Helper()
				if err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
					_, err := RecordTaskBaseTip(ctx, tx, "acme/widgets", "main", sha, at)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			if row.gate != "" {
				read(row.gate, time.Now())
			}
			var once sync.Once
			fake.mu.Lock()
			fake.base, fake.comparison, fake.lostCommits = row.answer, cmp.Or(row.comparison, "behind"), row.lost
			fake.recordRequest = func(req *http.Request) {
				if strings.Contains(req.URL.Path, "/compare/") {
					once.Do(func() { apply(row.while) })
				}
			}
			fake.mu.Unlock()
			if err := callPastPageRetries(t, r, func() error { return r.Repair(ctx) }); err != nil {
				t.Fatalf("the pass: %v", err)
			}
			if row.late != "" {
				read(row.late, time.Now().Add(time.Second))
			}
			if got := newestCommitOfMain(t, r); got != row.want {
				t.Errorf("the newest commit of main is %q, want %q", got, row.want)
			}
			var waits bool
			if err := r.pool.QueryRow(ctx, `select exists (select from workflow_task_readiness_repositories where repo = 'acme/widgets')`).Scan(&waits); err != nil || waits {
				t.Errorf("a task waits on the repository's readiness: %t, %v; the case needs one where none does", waits, err)
			}
		})
	}
}

// A push event applied while the repair pass asks GitHub to compare its tip with the stored one
// leaves the pass's answer about a tip that is no longer the stored one, even where the branch
// moved away and back to the same commit. The pass records no force push and keeps the stored tip,
// and the next pass asks again.
//
// Fails where the pass judges the stored tip by its commit alone: it records a rewrite and moves
// the stored base back to GitHub's older tip, which a push just left.
func TestARepairKeepsABaseTipPushedAgainDuringItsComparison(t *testing.T) {
	t.Parallel()
	r, fake := baseRewriteRig(t)
	ctx := t.Context()
	push := func(before, after string) error {
		wrote, err := RecordWindowEnvelope(ctx, r.pool, []string{"acme/widgets"}, fmt.Sprintf(
			`{"kind":"push","repo":"acme/widgets","ref":"refs/heads/main","before":%q,"after":%q,"forced":"false","code_owners_owed":"false"}`, before, after))
		if err == nil && !wrote {
			err = fmt.Errorf("the push of main from %s to %s wrote nothing", before, after)
		}
		return err
	}
	if err := push("base", "base-2"); err != nil {
		t.Fatal(err)
	}
	agePushOfMain(t, r)
	var once sync.Once
	fake.mu.Lock()
	fake.base, fake.comparison = "base", "ahead"
	fake.recordRequest = func(req *http.Request) {
		if strings.Contains(req.URL.Path, "/compare/") {
			once.Do(func() {
				if err := errors.Join(push("base-2", "base"), push("base", "base-2")); err != nil {
					t.Errorf("move main away and back during the comparison: %v", err)
				}
			})
		}
	}
	fake.mu.Unlock()
	if err := callPastPageRetries(t, r, func() error { return r.Repair(ctx) }); err != nil {
		t.Fatalf("the pass whose comparison a push outran: %v", err)
	}
	var base string
	var records int
	if err := r.pool.QueryRow(ctx, `select followed_commit, (select count(*) from merge_window_base_force_pushes where repo = 'acme/widgets')
		from merge_window_repositories where repo = 'acme/widgets'`).Scan(&base, &records); err != nil {
		t.Fatal(err)
	}
	if newest := newestCommitOfMain(t, r); base != "base-2" || newest != "base-2" || records != 0 {
		t.Errorf("after the pass whose comparison a push outran, the window follows %q, the newest commit is %q and %d force pushes are recorded; want base-2 for both and none",
			base, newest, records)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.comparisons) != 1 {
		t.Errorf("GitHub was asked to compare %q; want one comparison, the one the push outran", fake.comparisons)
	}
}

// A push moves the base as a confirmed rewrite where its event says it was forced, or where it
// creates or deletes the branch. Only a changed tip whose push names no force flag is a move the
// window cannot judge, and an ordinary push that names its flag moves no base. A push of a tag moves
// no branch. A flag other than "true" or "false" names no flag.
//
// Fails where a push that creates or deletes the branch with no force flag counts as uncertain, or
// where a flag of "unknown" counts as a flag (windowPushMovesBase reading the field as it is): that
// push then moves no base.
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
		{name: "a changed tip whose force flag is neither true nor false", before: "base", after: "base-2", forced: "unknown", moved: true, uncertain: true},
		{name: "a branch created with no force flag", before: zero, after: "base-2", moved: true},
		{name: "a branch deleted with no force flag", before: "base", after: zero, moved: true},
		{name: "a branch created by a push that says it was not forced", before: zero, after: "base-2", forced: "false", moved: true},
		{name: "a branch created by a push whose force flag is neither true nor false", before: zero, after: "base-2", forced: "unknown", moved: true},
		{name: "a branch deleted by a push whose force flag is neither true nor false", before: "base", after: zero, forced: "unknown", moved: true},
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

// Another reader than the window can learn the new name of a renamed default branch first. The window then owes a whole
// read, because its rules and its pull requests are those of the branch before.
func TestAnotherNameOfTheDefaultBranchOwesTheWindowAWholeRead(t *testing.T) {
	t.Parallel()
	r, _ := baseRewriteRig(t)
	for _, step := range []struct {
		branch string
		owed   bool
	}{{"main", false}, {"trunk", true}} {
		if _, err := r.pool.Exec(t.Context(), `update repository_default_branches set default_branch = $1 where repo = 'acme/widgets'`, step.branch); err != nil {
			t.Fatal(err)
		}
		if owed, err := r.windowColdStartOwed(t.Context(), "acme/widgets"); err != nil || owed != step.owed {
			t.Errorf("with the default branch %s, a whole read is owed: %t, %v, want %t", step.branch, owed, err, step.owed)
		}
	}
}
