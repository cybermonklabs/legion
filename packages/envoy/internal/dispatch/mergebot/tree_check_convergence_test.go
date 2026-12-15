package mergebot_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func expireTreePost(h *treeHarness) {
	h.t.Helper()
	h.exec(`update merge_bot_tree_checks set sending_at=clock_timestamp()-interval '2 minutes' where state='post_sending'`)
}
func assertTreeRunsCompleted(t *testing.T, h *treeHarness, ids ...int64) {
	t.Helper()
	h.gh.mu.Lock()
	defer h.gh.mu.Unlock()
	for _, id := range ids {
		r := h.gh.checkRuns[id]
		if r.Status != "completed" || r.Conclusion != "success" {
			t.Fatalf("run %d = %+v", id, r)
		}
	}
}
func assertTreeRecordedIDs(t *testing.T, h *treeHarness, ids ...int64) {
	t.Helper()
	var got []int64
	var first int64
	if err := h.pool.QueryRow(t.Context(), `select check_runs,check_run from merge_bot_tree_checks where kind='merge_group'`).Scan(&got, &first); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, ids) || first != ids[0] {
		t.Fatalf("recorded=%v first=%d want=%v", got, first, ids)
	}
}

func TestMergeBotGroupCheckADeadClaimBeforePostingWaitsForTheGrace(t *testing.T) {
	h := newTreeHarness(t)
	staging := h.authority(treeMembers())
	h.gh.heads[8338] = memberHead
	id := uuid.Must(uuid.NewV7())
	if _, err := h.st.StartTreeCheck(t.Context(), mergebot.TreeCheck{Repo: treeRepo, ID: id, Kind: "head", Number: 8338, HeadSHA: memberHead, Staging: staging, State: mergebot.TreePostSending, Claimant: uuid.Must(uuid.NewV7()), Verdict: "head_tested", Conclusion: "success"}); err != nil {
		t.Fatal(err)
	}
	h.step()
	if len(h.w.posts) != 0 {
		t.Fatal("claim taken over inside the grace")
	}
	expireTreePost(h)
	h.step()
	if len(h.w.posts) != 1 {
		t.Fatalf("posts=%d, want one after expiry", len(h.w.posts))
	}
}

func TestMergeBotGroupCheckAStalledClaimantConvergesAfterTakeover(t *testing.T) {
	h := newTreeHarness(t)
	h.group(treeQueue())
	barrier := &checkLookupBarrier{TreeCheckReads: h.gh, started: make(chan struct{}), release: make(chan struct{})}
	first := &mergebot.Bot{Modes: mergebot.Modes{treeRepo: mergebot.ModeLand}, TreeChecks: h.st, TreeGitHub: barrier, Writes: h.w}
	h.bot.TreeGitHub = barrier
	done := make(chan struct{})
	go func() { defer close(done); first.TreeStepForTest(t.Context(), treeRepo) }()
	awaitTreeBarrier(t, barrier.started, barrier.release, "stalled check lookup")
	expireTreePost(h)
	h.step()
	h.settle()
	h.step()
	if h.row().State != mergebot.TreeDone || len(h.w.posts) != 1 {
		t.Fatalf("takeover row=%+v posts=%d", h.row(), len(h.w.posts))
	}
	close(barrier.release)
	awaitTreeDone(t, done, "stalled check sender")
	h.step()
	if len(h.w.posts) != 1 || len(h.w.dispatches) != 1 {
		t.Fatalf("posts=%d dispatches=%d", len(h.w.posts), len(h.w.dispatches))
	}
	assertTreeRunsCompleted(t, h, 501)
	assertTreeRecordedIDs(t, h, 501)
}

type delayedCheckAcceptance struct {
	mergebot.LandWrites
	gh                *treeGitHub
	mu                sync.Mutex
	calls             int
	accepted, release chan struct{}
}

func (w *delayedCheckAcceptance) PostCheck(ctx context.Context, repo string, p githubapp.CheckRunPost) (int64, error) {
	id, err := w.LandWrites.PostCheck(ctx, repo, p)
	if err != nil {
		return id, err
	}
	w.mu.Lock()
	w.calls++
	first := w.calls == 1
	w.mu.Unlock()
	if first {
		w.gh.mu.Lock()
		w.gh.hidden[id] = true
		w.gh.mu.Unlock()
		close(w.accepted)
		<-w.release
		w.gh.mu.Lock()
		delete(w.gh.hidden, id)
		w.gh.mu.Unlock()
	}
	return id, nil
}
func TestMergeBotGroupCheckAnAcceptedPostHiddenPastTheGraceConverges(t *testing.T) {
	h := newTreeHarness(t)
	var logs bytes.Buffer
	h.bot.Log = slog.New(slog.NewTextHandler(&logs, nil))
	h.group(treeQueue())
	delayed := &delayedCheckAcceptance{LandWrites: h.w, gh: h.gh, accepted: make(chan struct{}), release: make(chan struct{})}
	first := &mergebot.Bot{Modes: mergebot.Modes{treeRepo: mergebot.ModeLand}, TreeChecks: h.st, TreeGitHub: h.gh, Writes: delayed, Log: h.bot.Log}
	done := make(chan struct{})
	go func() { defer close(done); first.TreeStepForTest(t.Context(), treeRepo) }()
	awaitTreeBarrier(t, delayed.accepted, delayed.release, "accepted check post")
	expireTreePost(h)
	h.step()
	if h.row().CheckRun != 502 {
		t.Fatalf("hidden run was not hidden: %+v", h.row())
	}
	close(delayed.release)
	awaitTreeDone(t, done, "accepted check sender")
	h.settle()
	h.step()
	assertTreeRunsCompleted(t, h, 501, 502)
	assertTreeRecordedIDs(t, h, 501, 502)
	if !strings.Contains(logs.String(), "duplicate check run") || !strings.Contains(logs.String(), groupCommit) {
		t.Fatalf("missing duplicate log: %s", logs.String())
	}
}

func TestMergeBotGroupCheckDuplicateCIRunsNeverChangeTheCanonicalResult(t *testing.T) {
	h := newTreeHarness(t)
	h.w.visible = false
	h.group(treeQueue())
	h.step()
	h.gh.runs = []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 800}}, {GroupRun: mergebot.GroupRun{ID: 700, Completed: true}}}
	h.gh.jobsByRun[800] = []mergebot.RunJob{{Name: "ci-ok (dispatch)", Status: "completed", Conclusion: "failure"}}
	h.settle()
	h.step()
	if c := h.row(); c.CIRun != 700 || c.Conclusion != "success" {
		t.Fatalf("canonical row=%+v", c)
	}
	h.gh.runs = []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 700, Completed: true}}, {GroupRun: mergebot.GroupRun{ID: 600}}}
	h.gh.jobsByRun[600] = []mergebot.RunJob{{Name: "ci-ok (dispatch)", Status: "completed", Conclusion: "failure"}}
	h.step()
	if c := h.row(); c.CIRun != 700 || c.Conclusion != "success" {
		t.Fatalf("late earlier run replaced the canonical result: %+v", c)
	}
	if !reflect.DeepEqual(h.w.cancels, []int64{800, 600}) {
		t.Fatalf("cancelled=%v", h.w.cancels)
	}
}

func TestMergeBotGroupCheckDuplicatesStayPendingThenLateRunsGetTheStoredConclusion(t *testing.T) {
	h := newTreeHarness(t)
	h.w.visible = false
	h.group(treeQueue())
	h.step()
	duplicate := h.w.posts[0]
	if _, err := h.w.PostCheck(t.Context(), treeRepo, duplicate); err != nil {
		t.Fatal(err)
	}
	h.gh.runs = []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 700}}}
	h.settle()
	h.step()
	for _, id := range []int64{501, 502} {
		if r := h.gh.checkRuns[id]; r.Status != "in_progress" || r.Conclusion != "" {
			t.Fatalf("premature completion %+v", r)
		}
	}
	if len(h.w.completions) != 0 {
		t.Fatalf("premature patches %v", h.w.completions)
	}
	h.gh.runs[0].Completed = true
	h.step()
	assertTreeRunsCompleted(t, h, 501, 502)
	if _, err := h.w.PostCheck(t.Context(), treeRepo, duplicate); err != nil {
		t.Fatal(err)
	}
	h.step()
	assertTreeRunsCompleted(t, h, 501, 502, 503)
	assertTreeRecordedIDs(t, h, 501, 502, 503)
}

func TestMergeBotGroupCheckLateDuplicatesOnlyCompleteOnACurrentOpenHead(t *testing.T) {
	for _, state := range []string{"current", "moved", "closed"} {
		t.Run(state, func(t *testing.T) {
			h := newTreeHarness(t)
			h.staging(treeMembers(), "tree", "lands")
			h.step()
			late := h.w.posts[0]
			late.Status, late.Conclusion = "in_progress", ""
			if _, err := h.w.PostCheck(t.Context(), treeRepo, late); err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			h.bot.Log = slog.New(slog.NewTextHandler(&logs, nil))
			if state == "moved" {
				h.gh.heads[8338] = "new-head"
			}
			if state == "closed" {
				h.gh.closed[8338] = true
			}
			h.step()
			if state == "current" {
				assertTreeRunsCompleted(t, h, 501, 502)
			} else {
				if r := h.gh.checkRuns[502]; r.Status != "in_progress" {
					t.Fatalf("inactive head changed %+v", r)
				}
				if !strings.Contains(logs.String(), "inactive check head") || !strings.Contains(logs.String(), memberHead) {
					t.Fatalf("missing inactive-head log: %s", logs.String())
				}
			}
		})
	}
}

func TestMergeBotGroupCheckReconciliationBatchRotates(t *testing.T) {
	h := newTreeHarness(t)
	for n := range 3 {
		if _, err := h.st.StartTreeCheck(t.Context(), mergebot.TreeCheck{Repo: treeRepo, ID: uuid.Must(uuid.NewV7()), Kind: "head", Number: n + 1, HeadSHA: memberHead, State: mergebot.TreeDone, Conclusion: "success"}); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[uuid.UUID]bool{}
	for range 3 {
		rows, _, err := h.st.TreeChecksToReconcile(t.Context(), treeRepo, 1)
		if err != nil || len(rows) != 1 {
			t.Fatalf("batch=%v err=%v", rows, err)
		}
		if seen[rows[0].ID] {
			t.Fatal("reconciliation starved an older row")
		}
		seen[rows[0].ID] = true
	}
}

func TestMergeBotGroupCheckDestroyedOrOldGroupsStopReconciliation(t *testing.T) {
	for _, old := range []bool{false, true} {
		t.Run(map[bool]string{false: "destroyed", true: "old"}[old], func(t *testing.T) {
			h := newTreeHarness(t)
			h.group(treeQueue())
			h.step()
			late := h.w.posts[0]
			late.Status, late.Conclusion = "in_progress", ""
			if _, err := h.w.PostCheck(t.Context(), treeRepo, late); err != nil {
				t.Fatal(err)
			}
			if old {
				h.exec(`update merge_window_merge_groups set received_at=clock_timestamp()-interval '25 hours'`)
			} else {
				h.exec(`update merge_window_merge_groups set destroyed_at=clock_timestamp()`)
			}
			h.step()
			if h.gh.checkRuns[502].Status != "in_progress" {
				t.Fatal("inactive group duplicate was patched")
			}
		})
	}
}

func TestMergeBotGroupCheckRecordingRunsNeverForgetsAnEarlierObservation(t *testing.T) {
	h := newTreeHarness(t)
	c := mergebot.TreeCheck{Repo: treeRepo, ID: uuid.Must(uuid.NewV7()), Kind: "head", State: mergebot.TreeCIRunning, HeadSHA: memberHead, CheckRun: 502, CheckRuns: []int64{502}}
	if _, err := h.st.StartTreeCheck(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	for _, ids := range [][]int64{{502, 503}, {501, 502}} {
		if err := h.st.RecordTreeReconciled(t.Context(), treeRepo, c.ID, ids, true); err != nil {
			t.Fatal(err)
		}
	}
	c.State, c.Conclusion = mergebot.TreeCompleteIntended, "success"
	if ok, err := h.st.AdvanceTreeCheck(t.Context(), treeRepo, c.ID, mergebot.TreeCIRunning, c); err != nil || !ok {
		t.Fatalf("advance=%t %v", ok, err)
	}
	var ids []int64
	var first int64
	if err := h.pool.QueryRow(t.Context(), `select check_runs,check_run from merge_bot_tree_checks where id=$1`, c.ID).Scan(&ids, &first); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ids, []int64{501, 502, 503}) || first != 501 {
		t.Fatalf("recorded=%v first=%d, want [501 502 503]/501", ids, first)
	}
}

func TestMergeBotGroupCheckACIRunVisibleAfterStartFailureIsCancelled(t *testing.T) {
	h := newTreeHarness(t)
	h.w.visible = false
	h.group(treeQueue())
	h.step()
	for range 3 {
		h.exec(`update merge_bot_tree_checks set sending_at=clock_timestamp()-interval '6 minutes'`)
		h.step()
	}
	h.gh.runs = []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 700}}}
	h.step()
	if c := h.row(); c.Conclusion != "failure" || c.CIRun != 0 || !reflect.DeepEqual(h.w.cancels, []int64{700}) {
		t.Fatalf("late CI row=%+v cancels=%v", c, h.w.cancels)
	}
}

func TestMergeBotGroupCheckRecordedGroupTimeBoundsReconciliationWithoutAQueueRead(t *testing.T) {
	for _, oldRead := range []bool{false, true} {
		t.Run(map[bool]string{false: "no queue read", true: "older queue read"}[oldRead], func(t *testing.T) {
			h := newTreeHarness(t)
			if oldRead {
				h.group(treeQueue())
				h.exec(`update merge_bot_queue_reads set read_at=clock_timestamp()-interval '25 hours'`)
			} else {
				h.group(nil)
			}
			id := uuid.Must(uuid.NewV7())
			if _, err := h.st.StartTreeCheck(t.Context(), mergebot.TreeCheck{Repo: treeRepo, ID: id, Kind: "merge_group", HeadSHA: groupCommit, HeadRef: groupRef, BaseSHA: "base", State: mergebot.TreeDone, Verdict: "runs_ci", CIRun: 700, CheckRun: 501, Conclusion: "success"}); err != nil {
				t.Fatal(err)
			}
			h.gh.runs = []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 700, Completed: true}}}
			p := githubapp.CheckRunPost{Name: "merge-bot", HeadSHA: groupCommit, ExternalID: treeExternalID(id), Status: "in_progress"}
			if _, err := h.w.PostCheck(t.Context(), treeRepo, p); err != nil {
				t.Fatal(err)
			}
			h.step()
			assertTreeRunsCompleted(t, h, 501)
			if _, err := h.w.PostCheck(t.Context(), treeRepo, p); err != nil {
				t.Fatal(err)
			}
			h.exec(`update merge_window_merge_groups set received_at=clock_timestamp()-interval '25 hours'`)
			h.step()
			if h.gh.checkRuns[502].Status != "in_progress" {
				t.Fatal("group remained reconciled beyond its recorded lifetime")
			}
		})
	}
}

type staleIntentReads struct {
	mergebot.TreeCheckReads
	started, release chan struct{}
	first            bool
}

func (g *staleIntentReads) IntentRuns(ctx context.Context, repo, sha, intent string) ([]mergebot.StagingRun, error) {
	if !g.first {
		g.first = true
		close(g.started)
		<-g.release
		return []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 100}}, {GroupRun: mergebot.GroupRun{ID: 200}}}, nil
	}
	return g.TreeCheckReads.IntentRuns(ctx, repo, sha, intent)
}

func TestMergeBotGroupCheckStalePodCannotCancelStoredCanonicalRun(t *testing.T) {
	t.Run("control_later_visible_earlier_run_is_extra", TestMergeBotGroupCheckDuplicateCIRunsNeverChangeTheCanonicalResult)
	t.Run("stale_first_follow_loses_to_stored_binding", func(t *testing.T) {
		h := newTreeHarness(t)
		h.w.visible = false
		h.group(treeQueue())
		h.step()
		h.gh.runs = []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 200}}}
		h.gh.jobsByRun[200] = []mergebot.RunJob{{Name: "ci-ok (dispatch)", Status: "completed", Conclusion: "cancelled"}}
		h.settle()
		barrier := &staleIntentReads{TreeCheckReads: h.gh, started: make(chan struct{}), release: make(chan struct{})}
		stale := &mergebot.Bot{Modes: mergebot.Modes{treeRepo: mergebot.ModeLand}, TreeChecks: h.st, TreeGitHub: barrier, Writes: h.w}
		done := make(chan struct{})
		go func() { defer close(done); stale.TreeStepForTest(t.Context(), treeRepo) }()
		awaitTreeBarrier(t, barrier.started, barrier.release, "stale intent lookup")
		h.step()
		before := h.row()
		close(barrier.release)
		awaitTreeDone(t, done, "stale intent reader")
		if before.CIRun != 200 {
			t.Fatalf("control failed to bind run 200: %+v", before)
		}
		for _, id := range h.w.cancels {
			if id == 200 {
				t.Fatalf("stale pod cancelled stored canonical run 200: cancellations=%v after=%+v", h.w.cancels, h.row())
			}
		}
		if after := h.row(); after.CIRun != 200 || after.Conclusion == "cancelled" {
			t.Fatalf("stale pod changed the canonical result: %+v", after)
		}
	})
}

func TestMergeBotGroupCheckUnfinishedRowsCannotStarveCurrentGroups(t *testing.T) {
	t.Run("control_current_group_passes", TestMergeBotGroupCheckPassesTheLastGroupAtTheTestedTree)
	for _, subject := range []string{"gone_group", "live_group_missing_run", "moved_head"} {
		t.Run(subject, func(t *testing.T) {
			h := newTreeHarness(t)
			const oldRows = 64
			counted := &countingTreeReads{TreeCheckReads: h.gh}
			h.bot.TreeGitHub = counted
			for i := range oldRows {
				sha := fmt.Sprintf("old-%d", i)
				kind, number := "merge_group", 0
				if subject == "live_group_missing_run" {
					h.exec(`insert into merge_window_merge_groups(repo,head_sha,head_ref,base_sha) values($1,$2,$3,'base')`, treeRepo, sha, groupRef)
				}
				if subject == "moved_head" {
					kind, number = "head", i+1
					h.gh.heads[number] = "new-head"
				}
				h.exec(`insert into merge_bot_tree_checks(repo,id,kind,number,head_sha,head_ref,base_sha,state,verdict,ci_run,check_run,intended_at)
				 values($1,$2,$3,$4,$5,$6,'base','ci_running','runs_ci',$7,$8,now()-interval '2 days')`,
					treeRepo, uuid.Must(uuid.NewV7()), kind, number, sha, groupRef, 7000+i, 9000+i)
			}
			h.staging(treeMembers(), "tree", "passed")
			h.group(treeQueue())
			// Each old live/moved row costs one read, each new head two, and the current group two.
			readsNeeded := oldRows + len(treeMembers())*2 + 2
			passes := (readsNeeded + mergebot.TreeReconcileReadsPerStep - 1) / mergebot.TreeReconcileReadsPerStep
			for range passes {
				before := counted.reads
				h.step()
				if used := counted.reads - before; used > mergebot.TreeReconcileReadsPerStep {
					t.Fatalf("fairness pass made %d reads, want at most 8", used)
				}
			}
			var state mergebot.TreeCheckState
			var verdict string
			if err := h.pool.QueryRow(t.Context(), `select state,coalesce(verdict,'') from merge_bot_tree_checks where repo=$1 and kind='merge_group' and head_sha=$2`, treeRepo, groupCommit).Scan(&state, &verdict); err != nil {
				t.Fatal(err)
			}
			if state != mergebot.TreeDone || verdict != "tested_tree" {
				t.Fatalf("old unfinished subjects starved current group: state=%s verdict=%s posts=%d", state, verdict, len(h.w.posts))
			}
			var active int
			if err := h.pool.QueryRow(t.Context(), `select count(*) from merge_bot_tree_checks where repo=$1 and head_sha like 'old-%' and reconcile_active`, treeRepo).Scan(&active); err != nil {
				t.Fatal(err)
			}
			want := 0
			if subject == "live_group_missing_run" {
				want = 64
			}
			if active != want {
				t.Fatalf("old active subjects=%d want=%d", active, want)
			}
		})
	}
}

func TestMergeBotGroupCheckUnfinishedBatchRotates(t *testing.T) {
	h := newTreeHarness(t)
	for number := range 3 {
		if _, err := h.st.StartTreeCheck(t.Context(), mergebot.TreeCheck{Repo: treeRepo, ID: uuid.Must(uuid.NewV7()), Kind: "head", Number: number + 1, HeadSHA: fmt.Sprint(number), State: mergebot.TreeCIRunning}); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[uuid.UUID]bool{}
	for range 3 {
		rows, _, err := h.st.UnfinishedTreeChecks(t.Context(), treeRepo, 1)
		if err != nil || len(rows) != 1 {
			t.Fatalf("unfinished batch=%v error=%v", rows, err)
		}
		if seen[rows[0].ID] {
			t.Fatalf("unfinished reader repeated %s before all rows were read", rows[0].ID)
		}
		seen[rows[0].ID] = true
	}
}

func TestMergeBotGroupCheckHistoricalPrefixCannotOverrideCurrentQueueStay(t *testing.T) {
	t.Run("control_differing_final_tree_runs_ci", TestMergeBotGroupCheckRunsCIForALastGroupWhoseTreeDiffersInOneFile)
	for _, suffixQueued := range []bool{false, true} {
		t.Run(fmt.Sprintf("older_larger_group_does_not_override_newer_final_group_suffix_%t", suffixQueued), func(t *testing.T) {
			h := newTreeHarness(t)
			suffix := mergebot.Member{Number: 9000, Head: "old-second-head"}
			old := h.staging(append(treeMembers(), suffix), "old-large-tree", "passed")
			h.exec(`update merge_bot_stagings set started_at=now()-interval '4 hours',ended_at=now()-interval '3 hours' where id=$1`, old)
			h.staging(treeMembers(), "current-tested-tree", "passed")
			h.gh.tree = "current-final-tree-differs"
			if suffixQueued {
				h.group(treeQueueWithSuffix(suffix))
			} else {
				h.group(treeQueue())
			}
			// The two passed stagings' head checks spend the first pass's read budget before the
			// merge-group base comparison; the dispatch follows on the next pass.
			h.step()
			h.step()
			h.assertVerdict("runs_ci", 1)
		})
	}
	t.Run("reentered_unchanged_head_has_a_new_queue_stay", func(t *testing.T) {
		h := newTreeHarness(t)
		old := h.staging(append(treeMembers(), mergebot.Member{Number: 9000, Head: "old-second-head"}), "old-large-tree", "passed")
		h.exec(`update merge_bot_stagings set started_at=now()-interval '4 hours',ended_at=now()-interval '3 hours' where id=$1`, old)
		oldRead := fmt.Sprintf(`[{"group_sha":"old-stay","entries":[{"number":8338,"head":%q}]}]`, memberHead)
		h.exec(`insert into merge_bot_queue_reads(repo,read_at,groups) values($1,now()-interval '2 hours',$2)`, treeRepo, oldRead)
		h.exec(`insert into merge_bot_queue_reads(repo,read_at,groups) values($1,now()-interval '1 hour','[]')`, treeRepo)
		h.gh.tree = "current-final-tree-differs"
		h.group(treeQueueWithSuffix(mergebot.Member{Number: 9000, Head: "old-second-head"}))
		h.step()
		h.assertVerdict("runs_ci", 1)
	})
}

func TestMergeBotGroupCheckCandidatesBelongToTheKnownMembershipSnapshot(t *testing.T) {
	for _, scenario := range []string{"fresh_after_reentry", "ambiguous_stay", "after_snapshot"} {
		t.Run(scenario, func(t *testing.T) {
			h := newTreeHarness(t)
			if scenario != "after_snapshot" {
				oldRead := fmt.Sprintf(`[{"group_sha":"old-stay","entries":[{"number":8338,"head":%q}]}]`, memberHead)
				h.exec(`insert into merge_bot_queue_reads(repo,read_at,groups) values($1,now()-interval '2 hours',$2)`, treeRepo, oldRead)
				h.exec(`insert into merge_bot_queue_reads(repo,read_at,groups) values($1,now()-interval '1 hour','[]')`, treeRepo)
			}
			members := append(treeMembers(), mergebot.Member{Number: 9000, Head: "later-head"})
			if scenario == "after_snapshot" {
				members = treeMembers()
			}
			h.staging(members, "tree", "passed")
			if scenario == "ambiguous_stay" {
				h.exec(`insert into merge_bot_queue_reads(repo,read_at,groups) values($1,now()-interval '30 minutes','[{"entries":[{"position":1}]}]')`, treeRepo)
			}
			if scenario == "after_snapshot" {
				h.group(treeQueue())
			} else {
				h.group(treeQueueWithSuffix(members[1]))
			}
			if scenario == "after_snapshot" {
				h.exec(`update merge_bot_queue_reads set read_at=now()-interval '10 minutes'`)
			}
			h.step()
			if scenario == "fresh_after_reentry" {
				h.assertVerdict("earlier_part", 0)
			} else {
				h.assertVerdict("runs_ci", 1)
			}
		})
	}
}

func TestMergeBotGroupCheckEarlierPartRequiresTheSuffixCurrentStay(t *testing.T) {
	for _, scenario := range []string{"still_queued", "left", "different_head", "wrong_order", "unnamed", "queued_before_staging"} {
		t.Run(scenario, func(t *testing.T) {
			h := newTreeHarness(t)
			b := mergebot.Member{Number: 9000, Head: "tested-b"}
			c := mergebot.Member{Number: 9001, Head: "tested-c"}
			if scenario == "queued_before_staging" {
				oldRead := fmt.Sprintf(`[{"entries":[{"number":8338,"head":%q},{"number":9000,"head":"tested-b"}]}]`, memberHead)
				h.exec(`insert into merge_bot_queue_reads(repo,read_at,groups) values($1,now()-interval '1 hour',$2)`, treeRepo, oldRead)
			}
			members := append(treeMembers(), b)
			if scenario == "wrong_order" {
				members = append(members, c)
			}
			h.staging(members, "larger-tree", "passed")
			groups := treeQueueWithSuffix(b)
			switch scenario {
			case "left":
				h.queue(groups)
				groups = treeQueue()
			case "different_head":
				groups[1].Entries[0].Head = "moved-b"
			case "wrong_order":
				groups = treeQueueWithSuffix(c, b)
			case "unnamed":
				groups[1].Entries = []mergebot.QueueEntry{{Position: 2}}
			}
			h.group(groups)
			h.step()
			if scenario == "still_queued" {
				h.assertVerdict("earlier_part", 0)
			} else {
				h.assertVerdict("runs_ci", 1)
			}
		})
	}
}

func TestMergeBotGroupCheckNewestApplicablePrefixSurvivesUnrelatedNewerGroups(t *testing.T) {
	for _, scenario := range []string{"only_applicable", "newer_not_queued", "newer_applicable", "many_newer_not_queued"} {
		t.Run(scenario, func(t *testing.T) {
			h := newTreeHarness(t)
			queued := mergebot.Member{Number: 9000, Head: "queued-suffix"}
			applicable := h.staging(append(treeMembers(), queued), "applicable-large-tree", "passed")
			want := applicable
			newerCount := 0
			if scenario == "newer_not_queued" || scenario == "newer_applicable" {
				newerCount = 1
			}
			if scenario == "many_newer_not_queued" {
				newerCount = 100
			}
			for n := range newerCount {
				suffix := mergebot.Member{Number: 9100 + n, Head: fmt.Sprintf("not-queued-%d", n)}
				if scenario == "newer_applicable" {
					suffix = queued
				}
				newer := h.staging(append(treeMembers(), suffix), "newer-large-tree", "passed")
				if scenario == "newer_applicable" {
					want = newer
				}
			}
			// Isolate merge-group applicability from unrelated head publication work.
			h.exec(`update merge_bot_stagings set tree_heads_recorded_at=now()`)
			h.group(treeQueueWithSuffix(queued))
			h.step()
			h.assertVerdict("earlier_part", 0)
			if got := h.row(); got.Staging != want {
				t.Fatalf("newest applicable staging=%s want=%s", got.Staging, want)
			}
		})
	}
}

type missingIntentReads struct {
	mergebot.TreeCheckReads
	started, release chan struct{}
	first            bool
}

func (g *missingIntentReads) IntentRuns(ctx context.Context, repo, sha, intent string) ([]mergebot.StagingRun, error) {
	if !g.first {
		g.first = true
		close(g.started)
		<-g.release
		return nil, nil
	}
	return g.TreeCheckReads.IntentRuns(ctx, repo, sha, intent)
}

type pausedCISendClaim struct {
	mergebot.TreeCheckStore
	claimed, release chan struct{}
	once             sync.Once
}

func (s *pausedCISendClaim) AdvanceTreeCheck(ctx context.Context, repo string, id uuid.UUID, from mergebot.TreeCheckState, to mergebot.TreeCheck) (bool, error) {
	changed, err := s.TreeCheckStore.AdvanceTreeCheck(ctx, repo, id, from, to)
	if err == nil && changed && from == mergebot.TreeCIIntended && to.State == mergebot.TreeCISending {
		s.once.Do(func() { close(s.claimed); <-s.release })
	}
	return changed, err
}

func TestMergeBotGroupCheckOverlappingPassesResendOnlyOnce(t *testing.T) {
	t.Run("control_sequential_resends_are_bounded", TestMergeBotGroupCheckSendsAgainOnlyAfterTheGraceAndAtMostThrice)
	for _, state := range []mergebot.TreeCheckState{mergebot.TreeCISending, mergebot.TreeCIDispatched} {
		t.Run(string(state), func(t *testing.T) {
			h := newTreeHarness(t)
			h.w.visible = false
			h.group(treeQueue())
			h.step()
			h.exec(`update merge_bot_tree_checks set state=$1,sending_at=clock_timestamp()-interval '6 minutes' where kind='merge_group'`, state)
			barrier := &missingIntentReads{TreeCheckReads: h.gh, started: make(chan struct{}), release: make(chan struct{})}
			stale := &mergebot.Bot{Modes: mergebot.Modes{treeRepo: mergebot.ModeLand}, TreeChecks: h.st, TreeGitHub: barrier, Writes: h.w}
			staleDone := make(chan struct{})
			go func() { defer close(staleDone); stale.TreeStepForTest(t.Context(), treeRepo) }()
			awaitTreeBarrier(t, barrier.started, barrier.release, "overlapping intent lookup")
			var freshDone chan struct{}
			var claim *pausedCISendClaim
			if state == mergebot.TreeCISending {
				claim = &pausedCISendClaim{TreeCheckStore: h.st, claimed: make(chan struct{}), release: make(chan struct{})}
				h.bot.TreeChecks = claim
				freshDone = make(chan struct{})
				go func() { defer close(freshDone); h.step() }()
				awaitTreeBarrier(t, claim.claimed, claim.release, "CI send claim")
			} else {
				h.step()
			}
			before := h.row()
			close(barrier.release)
			awaitTreeDone(t, staleDone, "stale intent sender")
			if claim != nil {
				close(claim.release)
				awaitTreeDone(t, freshDone, "fresh CI sender")
			}
			if before.CISends != 2 {
				t.Fatalf("control did not claim generation 2: %+v", before)
			}
			if after := h.row(); after.CISends != 2 || len(h.w.dispatches) != 2 {
				t.Fatalf("overlapping resend advanced one observed generation twice: sends=%d dispatches=%d row=%+v", after.CISends, len(h.w.dispatches), after)
			}
		})
	}
}

type slowCheckPost struct {
	mergebot.LandWrites
	hasDeadline bool
	allowance   time.Duration
	err         error
}

func (w *slowCheckPost) PostCheck(ctx context.Context, _ string, _ githubapp.CheckRunPost) (int64, error) {
	deadline, ok := ctx.Deadline()
	w.hasDeadline = ok
	if !ok {
		return 0, context.DeadlineExceeded
	}
	w.allowance = time.Until(deadline)
	<-ctx.Done()
	w.err = ctx.Err()
	return 0, w.err
}

func TestMergeBotGroupCheckSlowPostStopsAtItsReadDeadline(t *testing.T) {
	t.Parallel()
	h := newTreeHarness(t)
	h.group(treeQueue())
	slow := &slowCheckPost{LandWrites: h.w}
	h.bot.Writes = slow
	started := time.Now()
	h.step()
	elapsed := time.Since(started)
	if !slow.hasDeadline {
		t.Fatal("postTreeCheck gave the slow writer no deadline")
	}
	if slow.allowance <= 0 || slow.allowance > mergebot.OutcomeReadTimeout {
		t.Fatalf("post allowance=%s, want a positive bound at most %s", slow.allowance, mergebot.OutcomeReadTimeout)
	}
	if slow.err != context.DeadlineExceeded {
		t.Fatalf("slow post returned %v instead of its deadline", slow.err)
	}
	if elapsed > mergebot.OutcomeReadTimeout+5*time.Second {
		t.Fatalf("slow post took %s beyond its %s bound", elapsed, mergebot.OutcomeReadTimeout)
	}
	if h.row().State != mergebot.TreePostSending || len(h.w.posts) != 0 || len(h.w.dispatches) != 0 {
		t.Fatalf("uncertain post did not retain its recovery claim: %+v", h.row())
	}
}
