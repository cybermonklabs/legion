//go:build testhooks

package workflow_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	windowdelivery "github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

type heldCount struct {
	charged, total, worker int
	decision               string
}

var heldMainRequests = map[string]heldCount{
	"base_push_after_5s":           {charged: 3, total: 5, worker: 2, decision: "pass"},
	"base_push_after_20m":          {charged: 3, total: 10, worker: 2, decision: "pass"},
	"nothing_moves":                {charged: 3, total: 18, worker: 0, decision: "pass"},
	"push_burst":                   {charged: 5, total: 7, worker: 4, decision: "pass"},
	"revert_then_reconcile":        {charged: 4, total: 6, worker: 1, decision: "stale"},
	"lost_event_reconcile_repairs": {charged: 3, total: 8, worker: 2, decision: "pass"},
	"branch_read_fails_100s":       {charged: 6, total: 10, worker: 2, decision: "pass"},
	"unrelated_owe_while_held":     {charged: 3, total: 17, worker: 3, decision: "pass"},
	"own_commit_then_base_push":    {charged: 3, total: 7, worker: 1, decision: "stale"},
	"recheck_then_base_push":       {charged: 3, total: 6, worker: 2, decision: "pass"},
	"recheck_twice_then_base_push": {charged: 3, total: 7, worker: 2, decision: "pass"},
}

// TestAHeldReturnReadsGitHubNoMoreThanMain runs case 9b of
// TestAnOrdinaryNewHeadSendsTheDeliveryBackAndItsChecksRunAgain (a merge of a main newer than the
// recorded base, so GitHub's branch head is not the recorded base and the return is held) through
// two hours on each path below, on a clock that the test moves by moving the stored times of the
// check-states marks back. It counts every request of the settler's GitHub client and every call
// to its conflict worker, and requires each count no larger than main's (heldMainRequests), and
// join's decision at the end the same as main's.
func TestAHeldReturnReadsGitHubNoMoreThanMain(t *testing.T) {
	t.Parallel()
	for _, path := range heldPaths() {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			run := newHeldRun(t, path)
			run.until(t, 2*time.Hour)
			got := run.count(t)
			t.Logf("%s: charged %d, total %d, worker %d, branch reads at %v, decision %s",
				path.name, got.charged, got.total, got.worker, run.github.branchReads(), got.decision)
			main, measured := heldMainRequests[path.name]
			switch {
			case !measured:
				t.Errorf("no count of main for %s: this head is %+v", path.name, got)
			case got.charged > main.charged || got.total > main.total || got.worker > main.worker:
				t.Errorf("%s costs %+v; main costs %+v", path.name, got, main)
			case got.decision != main.decision:
				t.Errorf("%s ends with join's receipt %q; main ends with %q", path.name, got.decision, main.decision)
			}
		})
	}
}

// TestAHeldReturnWaitsForTheBaseWrite holds the return (case 9b) and requires that it reads
// GitHub's branch head again only after a change that can alter the return (a write of the
// recorded base, a change of the base branch of an open pull request of the issue, or a push to a
// branch that such a pull request is on) or at the backstop, and that such a change makes it read
// again by the next step of the mark's chain, main's backoff from the settle that stored the mark,
// at most one step after main would have read.
//
//   - nothing_moves: in three hours with no write of the base, and with the issue owed again for
//     another reason after two minutes, the settler reads the branch head when the head moves, and
//     then at the backstop (CheckStatesSchedule.HeldBackstop): each read comes an hour to an hour
//     and ten minutes (an hour and a backoff step) after the one before, and the last one less than
//     an hour and ten minutes before the end.
//   - base_push_returns: the head is an own commit after the merge, so the return is due once the
//     record catches up. The base write five minutes later makes the next settle read again and
//     send join's delivery back, within the backoff step that main would have read at.
//   - recheck_while_held: the same, with the base write after a minute, past main's first backoff
//     step, and the settle that holds the return also finds a joined decision stale
//     (core.ErrReportStale), so it leaves a recheck mark too. The recheck runs at main's first
//     backoff step (30 seconds), as on main, and the branch head is not read again before the base
//     write.
//   - same_base_after_revert: GitHub's head of main goes back to the recorded base with no event,
//     and the window reconcile then writes that same base, a write that owes the issue nothing
//     (check_states_owe_merge_basis). The write alone (the trigger check_states_base_moved) makes the
//     settler read again at its chain's next step after the write, 7m30s against main's 3m30s, and
//     send join's delivery back.
//   - owed_then_same_base_after_revert: while the return waits, the issue is owed again for
//     another reason at two minutes, and at sixteen minutes GitHub's head of main goes back to the
//     recorded base and the window reconcile writes that same base, which owes nothing. Main's
//     backoff starts again at the owe, so main reads again at 17m30s; the settler reads by then
//     too and sends join's delivery back.
//   - base_write_before_the_wait_is_stored: the base moves after the settle read GitHub's head and
//     before it stored its wait (CheckStatesHooks.AfterCompute), so the trigger finds no wait to
//     wake. The settler's own check after its commit makes it read again by main's first backoff
//     step and send join's delivery back.
//   - same_base_written_while_passed_over: while the return waits, the issue is owed again at two
//     minutes, and the settle of that owe passes over the waiting repository. After it stored its
//     mark and before it commits (CheckStatesHooks.AfterWait), GitHub's head of main goes back to
//     the recorded base and the window reconcile writes that same base, so the trigger wakes only
//     the marks already committed. Main reads at the owe and then at its first backoff step after
//     it, 2m30s; the settler's own check after its commit finds the row of the base written, and
//     the settler reads by 2m35s after its first read and sends join's delivery back.
//   - write_just_after_a_step: half a second after the chain's step at 3m30s, GitHub's head of
//     main goes back to the recorded base and the window reconcile writes that same base. The wake
//     makes the mark due at the chain's next step, so the settler reads that head from 7m30s and by
//     7m35s after its first read, one step after the step the write followed, and sends join's
//     delivery back, main's verdict. Main's steps come later than the chain's by main's own settle
//     times, and main reads a write in that gap at its step, so the settler reads such a write at
//     most one backoff step after main.
//   - other_owed_states_publish: while the return waits and nothing moves, the issue's check sets
//     lose their verification stamp at five minutes, so they are still to tell again (the mark a
//     settle in parts leaves on heads it has not told), an owe that is not the held mark. They are
//     told and stamped by eight minutes (main does so at its 7m30s backoff step), and no settle in
//     that time reads the branch head.
//   - moved_to_another_base: while the return waits, the pull request moves to release, a branch
//     one commit past the recorded base, with an own commit, which owes the issue. Join's delivery
//     is sent back by three minutes, as on main.
//   - moved_to_another_base_alone: the same move with no own commit, which owes the issue nothing.
//     The change of the base branch wakes the waiting mark (check_states_pull_base_moved), and
//     join's delivery is sent back by twelve minutes, as on main.
//   - moved_while_another_wake_holds_the_mark: the move of moved_to_another_base, while another
//     transaction holds the waiting mark and then rolls back, so the move's wake passes over the
//     mark and it still waits on the repository, as the hold of another pull request of the issue
//     on main would leave it. A waiting mark holds only pull requests on the default branch, so
//     the own commit's owe sends join's delivery back by three minutes, as on main.
//   - moved_while_the_wait_is_stored: the pull request moves to release, with no own commit, after
//     the settle that holds the return read it and before it stored its wait
//     (CheckStatesHooks.AfterCompute), so the change finds no mark that waits. The settler's own
//     check after its commit finds the issue's count of moves changed (check_states_issue_moves),
//     and join's delivery is sent back by 35 seconds (main's first backoff step is 30 seconds).
//   - pushed_to_another_base: while the return waits, another open pull request of the issue is on
//     release. The merge window's record of a push to a branch that no pull request of the issue is
//     on, at three minutes, leaves the branch head of main unread; its record of a push to release,
//     at five minutes (check_states_wake_pushed_branch), makes the settler read it again by main's
//     backoff step, and join's receipt still passes, as on main.
//   - pushed_while_the_wait_is_stored: another open pull request of the issue is on release from
//     the start, and the merge window records a push to release after the settle that holds the
//     return read the branch head of main and before it stored its wait. The settler's own check
//     after its commit makes it read that head again by 35 seconds.
func TestAHeldReturnWaitsForTheBaseWrite(t *testing.T) {
	t.Parallel()
	t.Run("nothing_moves", func(t *testing.T) {
		t.Parallel()
		run := newHeldRun(t, heldPath{name: "nothing_moves", events: []heldEvent{{2 * time.Minute, heldOwe}}})
		horizon, backstop := 3*time.Hour, time.Hour+10*time.Minute
		run.until(t, horizon)
		reads := run.github.branchReads()
		if len(reads) == 0 || reads[0] > time.Minute {
			t.Fatalf("the branch head was read at %v; want a read when the head moved", reads)
		}
		for index := 1; index < len(reads); index++ {
			if gap := reads[index] - reads[index-1]; gap < time.Hour || gap > backstop {
				t.Fatalf("with nothing moved the branch head was read at %v: two reads %v apart, want an hour to %v", reads, gap, backstop)
			}
		}
		if last := reads[len(reads)-1]; horizon-last >= backstop {
			t.Fatalf("with nothing moved the branch head was read at %v: none in the last %v, want the backstop's read", reads, horizon-last)
		}
		if decision := run.r.Decision(t); decision != "pass" {
			t.Fatalf("join's receipt is %q after three held hours; want pass", decision)
		}
	})
	t.Run("other_owed_states_publish", func(t *testing.T) {
		t.Parallel()
		var unstamped, left, stamped int64
		count := func(t *testing.T, run *heldRun, isStamped bool) int64 {
			return apitest.CountRows(t, run.r.f.Database, `select count(*) from check_state_sets where issue_key = $1 and (verification_serial is not null) = $2`, run.r.f.Issue.Key, isStamped)
		}
		run := newHeldRun(t, heldPath{name: "other_owed_states_publish", events: []heldEvent{
			{5 * time.Minute, func(t *testing.T, run *heldRun) {
				unstamped = run.r.h.Exec(`update check_state_sets set verification_serial = null where issue_key = $1`, run.r.f.Issue.Key).RowsAffected()
			}},
			{8 * time.Minute, func(t *testing.T, run *heldRun) { left, stamped = count(t, run, false), count(t, run, true) }},
		}})
		run.until(t, 9*time.Minute)
		if unstamped == 0 {
			t.Fatal("the issue had no check set to unstamp at 5m0s")
		}
		if left != 0 || stamped < unstamped {
			t.Fatalf("of the %d check sets unstamped at 5m0s, %d are unstamped and %d stamped at 8m0s; main stamps them at 7m30s", unstamped, left, stamped)
		}
		reads := run.github.branchReads()
		if len(reads) == 0 || reads[0] > time.Minute {
			t.Fatalf("the branch head was read at %v; want a read when the head moved", reads)
		}
		for _, at := range reads[1:] {
			if at < 9*time.Minute {
				t.Fatalf("the branch head was read at %v; want no read while the return waits and nothing moves", reads)
			}
		}
	})
	for _, moved := range []struct {
		name   string
		commit bool
		by     time.Duration
		held   bool
	}{
		{"moved_to_another_base", true, 3 * time.Minute, false},
		{"moved_to_another_base_alone", false, 12 * time.Minute, false},
		{"moved_while_another_wake_holds_the_mark", true, 3 * time.Minute, true},
	} {
		t.Run(moved.name, func(t *testing.T) {
			t.Parallel()
			var waiting, left int64
			decided := ""
			waitingRows := func(t *testing.T, run *heldRun) int64 {
				return apitest.CountRows(t, run.r.f.Database, `select count(*) from check_states_base_waits w
					join check_states_owed o on o.id = w.mark where o.issue_key = $1 and o.due_at > now()`, run.r.f.Issue.Key)
			}
			run := newHeldRun(t, heldPath{name: moved.name, ownCommit: true, events: []heldEvent{
				{2 * time.Minute, func(t *testing.T, run *heldRun) {
					waiting = waitingRows(t, run)
					if !moved.held {
						heldMoveToRelease(t, run, moved.commit)
						return
					}
					tx, err := run.r.f.Database.Pool.Begin(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					func() {
						defer tx.Rollback(t.Context())
						if _, err := tx.Exec(t.Context(), `select from check_states_owed o where o.issue_key = $1
							and exists (select from check_states_base_waits w where w.mark = o.id) for update`, run.r.f.Issue.Key); err != nil {
							t.Fatal(err)
						}
						heldMoveToRelease(t, run, moved.commit)
					}()
					left = waitingRows(t, run)
				}},
				{moved.by, func(t *testing.T, run *heldRun) { decided = run.r.Decision(t) }},
			}})
			heldServeRelease(run)
			run.until(t, moved.by+time.Minute)
			if waiting == 0 {
				t.Fatal("no mark waited for the base before the pull request moved to release")
			}
			if moved.held && left == 0 {
				t.Fatal("the move to release woke the mark that another transaction held; want it to still wait")
			}
			if decided != "stale" {
				t.Fatalf("join's receipt is %q at %v after the move to release at 2m0s (with an own commit: %t); want stale", decided, moved.by, moved.commit)
			}
		})
	}
	t.Run("moved_while_the_wait_is_stored", func(t *testing.T) {
		t.Parallel()
		decided := ""
		run := newHeldRun(t, heldPath{name: "moved_while_the_wait_is_stored", ownCommit: true,
			events:    []heldEvent{{35 * time.Second, func(t *testing.T, run *heldRun) { decided = run.r.Decision(t) }}},
			whileHeld: func(t *testing.T, run *heldRun) { heldMoveToRelease(t, run, false) }})
		heldServeRelease(run)
		run.until(t, time.Minute)
		if !run.wroteWhileHeld {
			t.Fatal("the pull request did not move to release while the return was held")
		}
		if decided != "stale" {
			t.Fatalf("join's receipt is %q at 35s after the move to release while the return was held; want stale", decided)
		}
	})
	t.Run("pushed_to_another_base", func(t *testing.T) {
		t.Parallel()
		run := newHeldRun(t, heldPath{name: "pushed_to_another_base", events: []heldEvent{
			{time.Minute, func(t *testing.T, run *heldRun) {
				apitest.WriteHeadOnBase(t, run.r.f.Database, mergewindowtest.Repo, apitest.SettlementPull+1, run.r.base, "open", run.r.f.Issue.Key, "release")
			}},
			{3 * time.Minute, heldPush("topic")},
			{5 * time.Minute, heldPush("release")},
		}})
		run.until(t, 10*time.Minute)
		reads := run.github.branchReads()
		if len(reads) < 2 || reads[1] < 5*time.Minute || reads[1]-reads[0] > 7*time.Minute+35*time.Second {
			t.Fatalf("the branch head was read at %v; want a read when the head moved, none after the push to topic at 3m0s, and the next one from the push to release at 5m0s, at most 7m35s after the first", reads)
		}
		if decision := run.r.Decision(t); decision != "pass" {
			t.Fatalf("join's receipt is %q at 10m0s; want pass", decision)
		}
	})
	t.Run("pushed_while_the_wait_is_stored", func(t *testing.T) {
		t.Parallel()
		run := newHeldRun(t, heldPath{name: "pushed_while_the_wait_is_stored",
			events: []heldEvent{{0, func(t *testing.T, run *heldRun) {
				apitest.WriteHeadOnBase(t, run.r.f.Database, mergewindowtest.Repo, apitest.SettlementPull+1, run.r.base, "open", run.r.f.Issue.Key, "release")
			}}},
			whileHeld: heldPush("release")})
		run.until(t, time.Minute)
		reads := run.github.branchReads()
		if !run.wroteWhileHeld || len(reads) < 2 || reads[1] > 35*time.Second {
			t.Fatalf("the branch head was read at %v, and the push to release while the return was held made: %t; want a second read by 35s",
				reads, run.wroteWhileHeld)
		}
	})
	for _, held := range []struct {
		path               heldPath
		horizon, after, by time.Duration
	}{
		{heldPath{name: "base_push_returns", ownCommit: true, events: []heldEvent{{5 * time.Minute, heldBasePush(1)}}},
			10 * time.Minute, 5 * time.Minute, 7*time.Minute + 35*time.Second},
		{heldPath{name: "recheck_while_held", ownCommit: true, rechecks: 1, events: []heldEvent{{time.Minute, heldBasePush(1)}}},
			2 * time.Minute, time.Minute, time.Minute + 35*time.Second},
		{heldPath{name: "same_base_after_revert", events: []heldEvent{{3 * time.Minute, heldTip(0)}, {5 * time.Minute, heldReconcile}}},
			10 * time.Minute, 5 * time.Minute, 7*time.Minute + 35*time.Second},
		{heldPath{name: "owed_then_same_base_after_revert", events: []heldEvent{{2 * time.Minute, heldOwe}, {16 * time.Minute, func(t *testing.T, run *heldRun) {
			heldTip(0)(t, run)
			heldReconcile(t, run)
		}}}},
			20 * time.Minute, 16 * time.Minute, 17*time.Minute + 35*time.Second},
		{heldPath{name: "base_write_before_the_wait_is_stored", ownCommit: true, whileHeld: heldBasePush(1)},
			2 * time.Minute, 0, 35 * time.Second},
		{heldPath{name: "same_base_written_while_passed_over", events: []heldEvent{{2 * time.Minute, heldOwe}},
			whilePassedOver: func(t *testing.T, run *heldRun) {
				heldTip(0)(t, run)
				heldReconcile(t, run)
			}},
			5 * time.Minute, 2 * time.Minute, 2*time.Minute + 35*time.Second},
		{heldPath{name: "write_just_after_a_step", events: []heldEvent{{3*time.Minute + 30*time.Second + 500*time.Millisecond, func(t *testing.T, run *heldRun) {
			heldTip(0)(t, run)
			heldReconcile(t, run)
		}}}},
			9 * time.Minute, 7*time.Minute + 30*time.Second, 7*time.Minute + 35*time.Second},
	} {
		t.Run(held.path.name, func(t *testing.T) {
			t.Parallel()
			run := newHeldRun(t, held.path)
			run.until(t, held.horizon)
			if run.rechecks != held.path.rechecks || held.path.whileHeld != nil && !run.wroteWhileHeld ||
				held.path.whilePassedOver != nil && !run.wrotePassedOver {
				t.Fatalf("the joined settle was answered stale %d times (want %d), the base write while held made: %t, and the base write while passed over made: %t",
					run.rechecks, held.path.rechecks, run.wroteWhileHeld, run.wrotePassedOver)
			}
			reads := run.github.branchReads()
			if len(reads) < 2 || reads[1] < held.after || reads[1]-reads[0] > held.by {
				t.Fatalf("the branch head was read at %v; want a read when the head moved and the next one from %v, at most %v after the first", reads, held.after, held.by)
			}
			if held.path.rechecks != 0 {
				next := time.Duration(-1)
				for _, at := range run.joinedAt {
					if at > run.staleAt {
						next = at
						break
					}
				}
				if hold := reads[0] - run.staleAt; hold < 0 || hold >= 10*time.Second || next < run.staleAt+30*time.Second || next >= run.staleAt+35*time.Second {
					t.Fatalf("the joined settle was answered stale at %v, the branch head was read at %v and the next joined settle ran at %v; want the stale answer in the round of the first read, and the recheck at main's first backoff step, from %v and before %v",
						run.staleAt, reads, next, run.staleAt+30*time.Second, run.staleAt+35*time.Second)
				}
			}
			if decision := run.r.Decision(t); decision != "stale" {
				t.Fatalf("join's receipt is %q at %v; want stale", decision, held.horizon)
			}
		})
	}
}

// TestAChangeWhileASettleRunsAddsNoSettle puts the rig's pull request on release, at a merge of
// release into the reported commit, so every pass stands and no return is held: no mark waits, and
// each settle with a mark reads release's head. After the first settle that read it and before
// that settle commits (CheckStatesHooks.AfterCompute), one change comes:
//
//   - quiet: none.
//   - push_to_release: the merge window records a push to release.
//   - moved_to_main: the pull request's base branch changes to main, with its head unchanged.
//
// Main owes the issue nothing for either change. Each change must cost no more return rounds,
// GitHub requests (total and charged) or conflict-worker calls than quiet, and end with quiet's
// decision.
func TestAChangeWhileASettleRunsAddsNoSettle(t *testing.T) {
	t.Parallel()
	quiet := measureChangeWhileSettling(t, "quiet")
	t.Logf("quiet: %+v", quiet)
	for _, change := range []string{"push_to_release", "moved_to_main"} {
		got := measureChangeWhileSettling(t, change)
		t.Logf("%s: %+v", change, got)
		if got.rounds > quiet.rounds || got.total > quiet.total || got.charged > quiet.charged || got.worker > quiet.worker ||
			got.decision != quiet.decision {
			t.Errorf("%s while a settle runs costs %+v; with no change the settles cost %+v", change, got, quiet)
		}
	}
}

type settlingCount struct {
	rounds, release, main, total, charged, worker int
	decision                                      string
}

type settlingGitHub struct {
	next                          http.RoundTripper
	mu                            sync.Mutex
	release, main, total, charged int
}

func (g *settlingGitHub) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := g.next.RoundTrip(request)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.total++
	switch {
	case strings.HasSuffix(request.URL.Path, "/git/ref/heads/release"):
		g.release++
	case strings.HasSuffix(request.URL.Path, "/git/ref/heads/main"):
		g.main++
	}
	if err == nil && response.StatusCode != http.StatusNotModified {
		g.charged++
	}
	return response, err
}

func (g *settlingGitHub) reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.release, g.main, g.total, g.charged = 0, 0, 0, 0
}

func (g *settlingGitHub) releaseReads() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.release
}

func measureChangeWhileSettling(t *testing.T, change string) settlingCount {
	t.Helper()
	r := newApprovalCommitRig(t)
	r.onRelease(t)
	head := r.mergeInto(t, r.release, "Merge release")
	r.readHead(t, head, "release")
	joined := &apitest.JoinedContentGitTransport{Dir: r.worktree, Env: r.h.Origin.Environment(), Compared: make(map[[2]string]int)}
	counted := &settlingGitHub{next: approvalBranchTransport{next: joined, tip: func(branch string) (string, bool) {
		switch branch {
		case "release":
			return r.release, true
		case "main":
			return r.base, true
		}
		return "", false
	}}}
	deps := (*api.ServerDepsForTest(r.f.Served))
	deps.GitHub = r.h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: counted}))
	owner, name, _ := strings.Cut(mergewindowtest.Repo, "/")
	token, _, err := deps.GitHub.RepositoryContentsToken(t.Context(), owner, name)
	if err != nil {
		t.Fatal(err)
	}
	joined.ContentsToken = token
	worker := &heldWorker{next: conflicts.NewHandler(t.TempDir(), r.h.Origin.URL(), 4)}
	server := httptest.NewServer(worker)
	t.Cleanup(server.Close)
	deps.ConflictWorker = conflicts.NewClient(server.URL, server.Client())
	var rounds int
	changed := false
	hooks := core.CheckStatesHooksForTest{}
	(*core.CheckStatesHooksAfterJoinedForTest(&hooks)) = func(_ string, err error) error {
		rounds++
		return err
	}
	(*core.CheckStatesHooksAfterComputeForTest(&hooks)) = func(string) {
		if changed || counted.releaseReads() == 0 {
			return
		}
		changed = true
		switch change {
		case "push_to_release":
			before := r.release
			r.release = r.h.Origin.Commit(t, r.worktree, before, "release moves again", map[string]string{"release_2.txt": "moved\n"})
			payload := fmt.Sprintf(`{"kind":"push","repo":%q,"ref":"refs/heads/release","before":%q,"after":%q,"forced":"false"}`,
				mergewindowtest.Repo, before, r.release)
			if _, err := windowdelivery.RecordWindowEnvelope(t.Context(), r.f.Database.Pool, []string{mergewindowtest.Repo}, payload); err != nil {
				t.Fatal(err)
			}
		case "moved_to_main":
			r.readHead(t, head, "main")
		}
	}
	settler := delivery.NewCheckStatesSettlerForTest(deps, nil, testserver.CheckStatesTestSchedule, hooks)
	counted.reset()
	worker.reset()
	settleRounds(t, settler, r.f.Issue.Key)
	if !changed {
		t.Fatalf("%s: no settle read release's head, so the change did not come while a settle ran", change)
	}
	counted.mu.Lock()
	got := settlingCount{rounds: rounds, release: counted.release, main: counted.main, total: counted.total, charged: counted.charged}
	counted.mu.Unlock()
	got.worker = worker.count()
	got.decision = r.Decision(t)
	return got
}

type heldPath struct {
	name            string
	ownCommit       bool
	failFor         time.Duration
	events          []heldEvent
	rechecks        int
	whileHeld       func(t *testing.T, run *heldRun)
	whilePassedOver func(t *testing.T, run *heldRun)
}

type heldEvent struct {
	at time.Duration
	do func(t *testing.T, run *heldRun)
}

func heldPaths() []heldPath {
	return []heldPath{
		{name: "base_push_after_5s", events: []heldEvent{{5 * time.Second, heldBasePush(1)}}},
		{name: "base_push_after_20m", events: []heldEvent{{20 * time.Minute, heldBasePush(1)}}},
		{name: "nothing_moves"},
		{name: "push_burst", events: []heldEvent{
			{5 * time.Second, heldBasePush(1)}, {6 * time.Second, heldTip(2)}, {7 * time.Second, heldBasePush(2)},
			{8 * time.Second, heldTip(3)}, {9 * time.Second, heldBasePush(3)},
		}},
		{name: "revert_then_reconcile", events: []heldEvent{{3 * time.Minute, heldTip(0)}, {5 * time.Minute, heldReconcile}}},
		{name: "lost_event_reconcile_repairs", events: []heldEvent{{5 * time.Minute, heldReconcile}}},
		{name: "branch_read_fails_100s", failFor: 100 * time.Second, events: []heldEvent{{20 * time.Minute, heldBasePush(1)}}},
		{name: "unrelated_owe_while_held", events: []heldEvent{{2 * time.Minute, heldOwe}, {20 * time.Minute, heldBasePush(1)}}},
		{name: "own_commit_then_base_push", ownCommit: true, events: []heldEvent{{5 * time.Minute, heldBasePush(1)}}},
		{name: "recheck_then_base_push", rechecks: 1, events: []heldEvent{{time.Minute, heldBasePush(1)}}},
		{name: "recheck_twice_then_base_push", rechecks: 2, events: []heldEvent{{2 * time.Minute, heldBasePush(1)}}},
	}
}

func heldBasePush(n int) func(t *testing.T, run *heldRun) {
	return func(t *testing.T, run *heldRun) {
		run.r.h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, run.mains[n], mergewindowtest.Repo)
	}
}

func heldTip(n int) func(t *testing.T, run *heldRun) {
	return func(t *testing.T, run *heldRun) { run.github.setTip(run.mains[n]) }
}

func heldReconcile(t *testing.T, run *heldRun) {
	run.r.h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, run.github.currentTip(), mergewindowtest.Repo)
}

func heldOwe(t *testing.T, run *heldRun) {
	run.r.h.Exec(`select check_states_owe($1)`, run.r.f.Issue.Key)
}

func heldMoveToRelease(t *testing.T, run *heldRun, commit bool) {
	t.Helper()
	var head string
	if err := run.r.f.Database.Pool.QueryRow(t.Context(), `select head_sha from pull_request_heads
		where repo = $1 and number = $2 and state = 'open'`, mergewindowtest.Repo, apitest.SettlementPull).Scan(&head); err != nil {
		t.Fatal(err)
	}
	run.r.release = run.r.h.Origin.Commit(t, run.r.worktree, run.r.base, "release moves past main", map[string]string{"release.txt": "release\n"})
	if commit {
		head = run.r.h.Origin.Commit(t, run.r.worktree, head, "An own commit on release", map[string]string{"own_release.txt": "own\n"})
	}
	run.r.readHead(t, head, "release")
}

func heldServeRelease(run *heldRun) {
	run.github.next = approvalBranchTransport{next: run.github.next, tip: func(branch string) (string, bool) {
		return run.r.release, branch == "release"
	}}
}

func heldPush(branch string) func(t *testing.T, run *heldRun) {
	return func(t *testing.T, run *heldRun) {
		payload := fmt.Sprintf(`{"kind":"push","repo":%q,"ref":"refs/heads/%s","before":%q,"after":%q,"forced":"false"}`,
			mergewindowtest.Repo, branch, run.mains[2], run.mains[3])
		if _, err := windowdelivery.RecordWindowEnvelope(t.Context(), run.r.f.Database.Pool, []string{mergewindowtest.Repo}, payload); err != nil {
			t.Fatal(err)
		}
	}
}

type heldRun struct {
	r       *approvalCommitRig
	path    heldPath
	settler *delivery.CheckStatesSettlerForTest
	github  *heldGitHub
	worker  *heldWorker
	mains   []string
	start   time.Time
	shifted atomic.Int64
	next    int

	rechecks        int
	staleAt         time.Duration
	joinedAt        []time.Duration
	wroteWhileHeld  bool
	wrotePassedOver bool
}

func newHeldRun(t *testing.T, path heldPath) *heldRun {
	t.Helper()
	r := newApprovalCommitRig(t)
	run := &heldRun{r: r, path: path, mains: []string{r.base}}
	for n := 1; n <= 3; n++ {
		run.mains = append(run.mains, r.h.Origin.Commit(t, r.worktree, run.mains[n-1], fmt.Sprintf("main moves to %d", n),
			map[string]string{fmt.Sprintf("main_%d.txt", n): "moved\n"}))
	}
	run.github = &heldGitHub{tip: r.base, clock: run.clock, failFor: path.failFor}
	joined := &apitest.JoinedContentGitTransport{Dir: r.worktree, Env: r.h.Origin.Environment(), Compared: make(map[[2]string]int)}
	run.github.next = joined
	deps := (*api.ServerDepsForTest(r.f.Served))
	deps.GitHub = r.h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: run.github}))
	owner, name, _ := strings.Cut(mergewindowtest.Repo, "/")
	token, _, err := deps.GitHub.RepositoryContentsToken(t.Context(), owner, name)
	if err != nil {
		t.Fatal(err)
	}
	joined.ContentsToken = token
	run.worker = &heldWorker{next: conflicts.NewHandler(t.TempDir(), r.h.Origin.URL(), 4)}
	server := httptest.NewServer(run.worker)
	t.Cleanup(server.Close)
	deps.ConflictWorker = conflicts.NewClient(server.URL, server.Client())
	hooks := core.CheckStatesHooksForTest{}
	(*core.CheckStatesHooksAfterJoinedForTest(&hooks)) = func(_ string, err error) error {
		now := run.clock()
		if err == nil && run.rechecks < path.rechecks {
			run.rechecks++
			run.staleAt = now
			return core.ErrReportStaleForTest
		}
		run.joinedAt = append(run.joinedAt, now)
		return err
	}
	(*core.CheckStatesHooksAfterComputeForTest(&hooks)) = func(string) {
		if path.whileHeld != nil && !run.wroteWhileHeld && len(run.github.branchReads()) > 0 {
			run.wroteWhileHeld = true
			path.whileHeld(t, run)
		}
	}
	(*core.CheckStatesHooksAfterWaitForTest(&hooks)) = func(string) {
		if path.whilePassedOver != nil && !run.wrotePassedOver && run.next == len(path.events) {
			run.wrotePassedOver = true
			path.whilePassedOver(t, run)
		}
	}
	run.settler = delivery.NewCheckStatesSettlerForTest(deps, nil, testserver.CheckStatesTestSchedule, hooks)

	tree := r.git(t, "merge-tree", "--write-tree", run.mains[1], r.reported)
	head := r.git(t, "commit-tree", tree, "-p", r.reported, "-p", run.mains[1], "-m", "Merge a main newer than the recorded base")
	r.h.Origin.Push(t, r.worktree, head)
	if path.ownCommit {
		head = r.h.Origin.Commit(t, r.worktree, head, "An own commit after the merge", map[string]string{"own.txt": "own\n"})
	}
	run.github.reset()
	run.worker.reset()
	run.github.setTip(run.mains[1])
	r.readHead(t, head, "main")
	run.start = time.Now()
	return run
}

func (run *heldRun) clock() time.Duration {
	return time.Since(run.start) + time.Duration(run.shifted.Load())
}

func (run *heldRun) until(t *testing.T, horizon time.Duration) {
	t.Helper()
	events := run.path.events
	for {
		if run.next < len(events) && events[run.next].at <= run.clock() {
			events[run.next].do(t, run)
			run.next++
		}
		settleRounds(t, run.settler, run.r.f.Issue.Key)
		now := run.clock()
		pending := run.next < len(events) && events[run.next].at <= horizon
		if now >= horizon && !pending {
			break
		}
		step := horizon - now
		if pending {
			step = min(step, events[run.next].at-now)
		}
		if due, held := run.nextDue(t); held {
			step = min(step, max(due, time.Millisecond))
		}
		if step > 0 {
			run.shift(t, step)
			run.shifted.Add(int64(step))
		}
	}
	if run.next != len(events) {
		t.Fatalf("%s: %d of the path's %d events were applied by %v", run.path.name, run.next, len(events), horizon)
	}
}

func (run *heldRun) nextDue(t *testing.T) (time.Duration, bool) {
	t.Helper()
	var seconds *float64
	if err := run.r.f.Database.Pool.QueryRow(t.Context(), `select extract(epoch from min(due_at) - now())::float8
		from check_states_owed where issue_key = $1`, run.r.f.Issue.Key).Scan(&seconds); err != nil {
		t.Fatal(err)
	}
	if seconds == nil {
		return 0, false
	}
	return time.Duration(*seconds * float64(time.Second)), true
}

func (run *heldRun) shift(t *testing.T, by time.Duration) {
	t.Helper()
	rows, err := run.r.f.Database.Pool.Query(t.Context(), `select table_name::text, column_name::text, data_type = 'ARRAY'
		from information_schema.columns where table_schema = 'public'
		  and table_name in ('check_states_owed', 'check_states_base_waits')
		  and (data_type = 'timestamp with time zone' or udt_name = '_timestamptz')
		order by table_name, column_name`)
	if err != nil {
		t.Fatal(err)
	}
	type column struct {
		table, name string
		array       bool
	}
	var columns []column
	for rows.Next() {
		var c column
		if err := rows.Scan(&c.table, &c.name, &c.array); err != nil {
			t.Fatal(err)
		}
		columns = append(columns, c)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(columns) == 0 {
		t.Fatal("the catalog names no time column of the check-states marks, so the clock cannot move")
	}
	for _, c := range columns {
		moved := fmt.Sprintf(`%s - make_interval(secs => $1)`, c.name)
		if c.array {
			moved = fmt.Sprintf(`array(select at - make_interval(secs => $1) from unnest(%s) with ordinality as step (at, n) order by step.n)`, c.name)
		}
		run.r.h.Exec(fmt.Sprintf(`update %s set %s = %s`, c.table, c.name, moved), by.Seconds())
	}
}

func (run *heldRun) count(t *testing.T) heldCount {
	t.Helper()
	charged, total := run.github.counts()
	return heldCount{charged: charged, total: total, worker: run.worker.count(), decision: run.r.Decision(t)}
}

type heldGitHub struct {
	next    http.RoundTripper
	clock   func() time.Duration
	failFor time.Duration

	mu             sync.Mutex
	tip            string
	charged, total int
	reads          []time.Duration
}

func (g *heldGitHub) RoundTrip(request *http.Request) (*http.Response, error) {
	branch := request.Method == http.MethodGet && strings.HasSuffix(request.URL.Path, "/repos/"+mergewindowtest.Repo+"/git/ref/heads/main")
	g.mu.Lock()
	g.total++
	tip := g.tip
	if branch {
		g.reads = append(g.reads, g.clock())
	}
	g.mu.Unlock()
	if !branch {
		response, err := g.next.RoundTrip(request)
		if err == nil && response.StatusCode != http.StatusNotModified {
			g.charge()
		}
		return response, err
	}
	answer := httptest.NewRecorder()
	etag := `"` + tip + `"`
	switch {
	case g.clock() < g.failFor:
		g.charge()
		answer.WriteHeader(http.StatusInternalServerError)
	case request.Header.Get("If-None-Match") == etag:
		answer.Header().Set("ETag", etag)
		answer.WriteHeader(http.StatusNotModified)
	default:
		g.charge()
		answer.Header().Set("Content-Type", "application/json")
		answer.Header().Set("ETag", etag)
		fmt.Fprintf(answer, `{"ref":"refs/heads/main","object":{"sha":%q,"type":"commit"}}`, tip)
	}
	return answer.Result(), nil
}

func (g *heldGitHub) charge() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.charged++
}

func (g *heldGitHub) setTip(tip string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.tip = tip
}

func (g *heldGitHub) currentTip() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.tip
}

func (g *heldGitHub) reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.charged, g.total, g.reads = 0, 0, nil
}

func (g *heldGitHub) counts() (charged, total int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.charged, g.total
}

func (g *heldGitHub) branchReads() []time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]time.Duration(nil), g.reads...)
}

type heldWorker struct {
	next  http.Handler
	mu    sync.Mutex
	calls int
}

func (w *heldWorker) ServeHTTP(response http.ResponseWriter, request *http.Request) {
	w.mu.Lock()
	w.calls++
	w.mu.Unlock()
	w.next.ServeHTTP(response, request)
}

func (w *heldWorker) reset() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls = 0
}

func (w *heldWorker) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.calls
}
