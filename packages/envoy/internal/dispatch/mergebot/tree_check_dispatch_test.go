package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// treeDispatch is GitHub's staging-route workflow dispatch: Start answers the run it started, as
// return_run_details does, and Runs lists the workflow_dispatch runs at a commit.
type treeDispatch struct {
	gh         *treeGitHub
	starts     []stagingDispatchCall
	refuse     bool // every Start is a definite refusal and starts no run
	lost       bool // GitHub starts the run but its answer is lost
	completed  bool
	conclusion string
	ciOK       string // the started run's ci-ok (dispatch) conclusion
	ciOKHead   string // the commit its ci-ok (dispatch) ran at
}

func newTreeDispatch(h *treeHarness, ciOK string) *treeDispatch {
	d := &treeDispatch{gh: h.gh, completed: true, conclusion: ciOK, ciOK: ciOK, ciOKHead: groupCommit}
	h.bot.CIMode, h.bot.StagingDispatch = "dispatch", d
	return d
}
func (d *treeDispatch) Start(_ context.Context, repo, ref, base, intent string) (int64, error) {
	if parsed, err := uuid.Parse(intent); err != nil || parsed.Version() != 7 {
		return 0, errors.New("dispatch intent must be UUIDv7")
	}
	d.gh.mu.Lock()
	defer d.gh.mu.Unlock()
	d.starts = append(d.starts, stagingDispatchCall{repo, ref, base})
	if d.refuse {
		return 0, errors.New("POST dispatches: 422")
	}
	id := int64(700 + len(d.starts) - 1)
	d.gh.runs = append(d.gh.runs, mergebot.StagingRun{GroupRun: mergebot.GroupRun{ID: id, Attempt: 1, Completed: d.completed, Conclusion: d.conclusion}, Branch: strings.TrimPrefix(ref, "refs/heads/")})
	d.gh.jobsByRun[id] = []mergebot.RunJob{{Name: "ci-ok (dispatch)", HeadSHA: d.ciOKHead, Status: "completed", Conclusion: d.ciOK}}
	if d.lost {
		return 0, errors.New("dispatch answer lost")
	}
	return id, nil
}
func (d *treeDispatch) Runs(_ context.Context, _, sha string) ([]mergebot.StagingRun, error) {
	d.gh.mu.Lock()
	defer d.gh.mu.Unlock()
	if sha != groupCommit {
		return nil, nil
	}
	return append([]mergebot.StagingRun(nil), d.gh.runs...), nil
}
func (d *treeDispatch) assertStartedOnce(t *testing.T) {
	t.Helper()
	if want := (stagingDispatchCall{treeRepo, groupRef, "base"}); len(d.starts) != 1 || d.starts[0] != want {
		t.Fatalf("staging-route starts = %+v; want one %+v", d.starts, want)
	}
}

// identifiedTreeReads models the GitHub reader's contract: IntentRuns returns only dispatches
// whose display title contains exactly the requested durable intent. Runs on the same SHA and
// branch without that title or with another intent remain visible to the broad dispatch listing.
type identifiedTreeReads struct {
	*treeGitHub
	titles map[int64]string
}

func (g *identifiedTreeReads) IntentRuns(_ context.Context, _, _, intent string) ([]mergebot.StagingRun, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	var runs []mergebot.StagingRun
	for _, run := range g.runs {
		if g.titles[run.ID] == "merge-bot check "+intent {
			runs = append(runs, run)
		}
	}
	return runs, nil
}

func TestMergeBotGroupCheckDispatchRecoveryRejectsForeignRuns(t *testing.T) {
	for _, foreignTitle := range []string{"manual workflow dispatch", "merge-bot check 019404f0-0000-7000-8000-000000000099"} {
		t.Run(foreignTitle, func(t *testing.T) {
			h := newTreeHarness(t)
			newTreeDispatch(h, "success")
			h.group(treeQueue())
			id := uuid.Must(uuid.NewV7())
			h.bot.TreeGitHub = &identifiedTreeReads{treeGitHub: h.gh, titles: map[int64]string{700: foreignTitle}}
			h.gh.runs = []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 700, Attempt: 1, Completed: true}, Branch: strings.TrimPrefix(groupRef, "refs/heads/")}}
			h.gh.jobsByRun[700] = []mergebot.RunJob{{Name: "ci-ok (dispatch)", HeadSHA: groupCommit, Status: "completed", Conclusion: "success"}}
			if ok, err := h.st.StartTreeCheck(t.Context(), mergebot.TreeCheck{Repo: treeRepo, ID: id, Kind: mergebot.TreeKindMergeGroup,
				HeadSHA: groupCommit, HeadRef: groupRef, BaseSHA: "base", Verdict: mergebot.TreeRunsCI, State: mergebot.TreeCISending, CheckRun: 501, CISends: 1}); err != nil || !ok {
				t.Fatalf("insert: %t %v", ok, err)
			}
			h.exec(`update merge_bot_tree_checks set sending_at=clock_timestamp() where id=$1`, id)
			h.step()
			got := h.row()
			if got.CIRun != 0 || got.Conclusion == "success" || len(h.w.cancels) != 0 || len(h.w.completions) != 0 {
				t.Fatalf("foreign run was bound, cancelled or used for a verdict: row=%+v cancels=%v completions=%v", got, h.w.cancels, h.w.completions)
			}
		})
	}
}

func TestMergeBotGroupCheckDispatchCancelsOnlyMatchingIntentDuplicates(t *testing.T) {
	h := newTreeHarness(t)
	newTreeDispatch(h, "success")
	h.group(treeQueue())
	id := uuid.Must(uuid.NewV7())
	branch := strings.TrimPrefix(groupRef, "refs/heads/")
	h.bot.TreeGitHub = &identifiedTreeReads{treeGitHub: h.gh, titles: map[int64]string{
		700: "merge-bot check " + id.String(), 701: "merge-bot check " + id.String(),
		702: "manual workflow dispatch", 703: "merge-bot check 019404f0-0000-7000-8000-000000000099",
	}}
	h.gh.runs = []mergebot.StagingRun{
		{GroupRun: mergebot.GroupRun{ID: 700, Attempt: 1, Completed: true}, Branch: branch},
		{GroupRun: mergebot.GroupRun{ID: 701, Attempt: 1}, Branch: branch},
		{GroupRun: mergebot.GroupRun{ID: 702, Attempt: 1}, Branch: branch},
		{GroupRun: mergebot.GroupRun{ID: 703, Attempt: 1}, Branch: branch},
	}
	h.gh.jobsByRun[700] = []mergebot.RunJob{{Name: "ci-ok (dispatch)", HeadSHA: groupCommit, Status: "completed", Conclusion: "success"}}
	if ok, err := h.st.StartTreeCheck(t.Context(), mergebot.TreeCheck{Repo: treeRepo, ID: id, Kind: mergebot.TreeKindMergeGroup,
		HeadSHA: groupCommit, HeadRef: groupRef, BaseSHA: "base", Verdict: mergebot.TreeRunsCI, State: mergebot.TreeCISending, CheckRun: 501, CISends: 1}); err != nil || !ok {
		t.Fatalf("insert: %t %v", ok, err)
	}
	h.step()
	h.step()
	got := h.row()
	if got.CIRun != 700 || got.Conclusion != "success" || !slices.Equal(h.w.cancels, []int64{701}) {
		t.Fatalf("wrong canonical or duplicate cancellation: row=%+v cancelled=%v", got, h.w.cancels)
	}
}

func TestMergeBotGroupCheckDispatchRefusesAmbiguousCIOK(t *testing.T) {
	h := newTreeHarness(t)
	newTreeDispatch(h, "success")
	h.group(treeQueue())
	id := uuid.Must(uuid.NewV7())
	h.bot.TreeGitHub = &identifiedTreeReads{treeGitHub: h.gh, titles: map[int64]string{700: "merge-bot check " + id.String()}}
	h.gh.runs = []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 700, Attempt: 1, Completed: true}, Branch: strings.TrimPrefix(groupRef, "refs/heads/")}}
	h.gh.jobsByRun[700] = []mergebot.RunJob{
		{Name: "ci-ok (dispatch)", HeadSHA: groupCommit, Status: "completed", Conclusion: "success"},
		{Name: "ci-ok (dispatch)", HeadSHA: groupCommit, Status: "completed", Conclusion: "failure"},
	}
	if ok, err := h.st.StartTreeCheck(t.Context(), mergebot.TreeCheck{Repo: treeRepo, ID: id, Kind: mergebot.TreeKindMergeGroup,
		HeadSHA: groupCommit, HeadRef: groupRef, BaseSHA: "base", Verdict: mergebot.TreeRunsCI, State: mergebot.TreeCIRunning, CheckRun: 501, CIRun: 700}); err != nil || !ok {
		t.Fatalf("insert: %t %v", ok, err)
	}
	h.step()
	if got := h.row(); got.Conclusion == "success" {
		t.Fatalf("ambiguous ci-ok jobs passed the group: %+v", got)
	}
}

func TestMergeBotGroupCheckDispatchPassesTheTestedTree(t *testing.T) {
	h := newTreeHarness(t)
	d := newTreeDispatch(h, "success")
	h.staging(treeMembers(), "tree", "passed")
	h.group(treeQueue())
	h.step()

	h.assertVerdict("tested_tree", 0)
	if len(d.starts) != 0 {
		t.Fatalf("the tested tree started CI: %+v", d.starts)
	}
	if c := h.row(); c.State != mergebot.TreeDone || c.Conclusion != "success" {
		t.Fatalf("check=%+v", c)
	}
	if posts := h.groupPosts(); len(posts) != 1 || posts[0].Name != "merge-bot" || posts[0].Status != "completed" || posts[0].Conclusion != "success" {
		t.Fatalf("group posts=%+v", posts)
	}
}

func TestMergeBotGroupCheckDispatchFailsEarlierPart(t *testing.T) {
	h := newTreeHarness(t)
	d := newTreeDispatch(h, "success")
	h.staging(append(treeMembers(), mergebot.Member{Number: 9000, Head: "later"}), "larger-tree", "passed")
	h.group(treeQueueWithSuffix(mergebot.Member{Number: 9000, Head: "later"}))
	h.step()

	h.assertVerdict("earlier_part", 0)
	if len(d.starts) != 0 {
		t.Fatalf("an earlier part started CI: %+v", d.starts)
	}
	if c := h.row(); c.State != mergebot.TreeDone || c.Conclusion != "failure" {
		t.Fatalf("check=%+v", c)
	}
	posts := h.groupPosts()
	if len(posts) != 1 {
		t.Fatalf("group posts=%+v", posts)
	}
	p := posts[0]
	if p.Name != "merge-bot" || p.HeadSHA != groupCommit || p.Status != "completed" || p.Conclusion != "failure" || p.Title != "an earlier part of a tested group: the last merge group lands it" || p.Summary != p.Title {
		t.Fatalf("post=%+v", p)
	}
}

// In dispatch CI mode, a final merge group whose tree no passed staging tested, or whose members
// are still unbound after MembershipGrace, gets its own CI through the staging route's dispatch,
// and merge-bot follows that run's attempt-1 ci-ok (dispatch) at the group's head.
func TestMergeBotGroupCheckDispatchRunsCIOnAnUntestedTree(t *testing.T) {
	for _, scenario := range []string{"different_tree", "no_tested_staging", "unbound_after_grace"} {
		for _, outcome := range []struct{ name, ciOK, head, want string }{
			{"passes", "success", groupCommit, "success"},
			{"fails", "failure", groupCommit, "failure"},
			{"passes_at_another_commit", "success", "another-commit", "failure"},
		} {
			t.Run(scenario+"/"+outcome.name, func(t *testing.T) {
				h := newTreeHarness(t)
				d := newTreeDispatch(h, outcome.ciOK)
				d.ciOKHead = outcome.head
				if scenario != "no_tested_staging" {
					h.staging(treeMembers(), "different-tree", "passed")
				}
				if scenario == "unbound_after_grace" {
					h.group(nil)
					h.step()
					if c := h.row(); c.State != mergebot.TreeBinding || len(h.groupPosts()) != 0 || len(d.starts) != 0 {
						t.Fatalf("before grace check=%+v group posts=%+v starts=%v", c, h.groupPosts(), d.starts)
					}
					h.exec(`update merge_bot_tree_checks set intended_at=now()-interval '11 minutes' where kind='merge_group'`)
				} else {
					h.group(treeQueue())
				}
				h.step()

				d.assertStartedOnce(t)
				if len(h.w.dispatches) != 0 {
					t.Fatalf("intent dispatches=%v; dispatch mode starts CI only through the staging route", h.w.dispatches)
				}
				if c := h.row(); c.Verdict != mergebot.TreeRunsCI || c.State != mergebot.TreeDone || c.Conclusion != outcome.want || c.CISends != 1 || c.CIRun != 700 {
					t.Fatalf("check=%+v; want runs_ci done %s with run 700 after one send", c, outcome.want)
				}
				posts := h.groupPosts()
				if len(posts) != 1 || posts[0].Name != "merge-bot" || posts[0].Status != "in_progress" || posts[0].Conclusion != "" || posts[0].Title != "testing this merge group's tree" {
					t.Fatalf("group posts=%+v", posts)
				}
				if len(h.w.completions) != 1 || h.w.completions[0] != outcome.want || h.w.completionTitles[0] != "CI completed on this merge group" {
					t.Fatalf("completions=%v titles=%v; want %s", h.w.completions, h.w.completionTitles, outcome.want)
				}
			})
		}
	}
}

// A persisted CI intent resumes in dispatch CI mode through the staging route and follows its run.
// A claim whose run GitHub accepted binds it by the durable intent, exact commit and merge-group
// branch and starts no second one; a claim whose dispatch was never sent starts one after grace.
func TestMergeBotGroupCheckDispatchResumesAPersistedCIIntent(t *testing.T) {
	type resume struct {
		state    mergebot.TreeCheckState
		accepted bool // GitHub already started the claim's run
	}
	for _, r := range []resume{
		{mergebot.TreePostIntended, false}, {mergebot.TreePostSending, false}, {mergebot.TreeCIIntended, false},
		{mergebot.TreeCISending, true}, {mergebot.TreeCISending, false},
		{mergebot.TreeCIDispatched, true}, {mergebot.TreeCIDispatched, false},
		{mergebot.TreeCIRunning, true},
	} {
		for _, want := range []string{"success", "failure"} {
			t.Run(fmt.Sprintf("%s/accepted=%t/%s", r.state, r.accepted, want), func(t *testing.T) {
				h := newTreeHarness(t)
				d := newTreeDispatch(h, want)
				h.group(treeQueue())
				id := uuid.Must(uuid.NewV7())
				c := mergebot.TreeCheck{Repo: treeRepo, ID: id, Kind: "merge_group", HeadSHA: groupCommit, HeadRef: groupRef, BaseSHA: "base", State: r.state, Verdict: "runs_ci"}
				if r.state != mergebot.TreePostIntended {
					c.CheckRun = 501
					h.gh.checks[treeExternalID(id)] = []int64{501}
					h.gh.checkRuns[501] = githubapp.CheckRun{ID: 501, Name: "merge-bot", HeadSHA: groupCommit, ExternalID: treeExternalID(id), Status: "in_progress"}
				}
				claimed := r.state == mergebot.TreeCISending || r.state == mergebot.TreeCIDispatched || r.state == mergebot.TreeCIRunning
				if claimed {
					c.CISends = 1
				}
				if r.accepted {
					if _, err := d.Start(t.Context(), treeRepo, groupRef, "base", id.String()); err != nil {
						t.Fatal(err)
					}
					d.starts = nil
				}
				if r.state == mergebot.TreeCIRunning {
					c.CIRun = 700
				}
				if ok, err := h.st.StartTreeCheck(t.Context(), c); err != nil || !ok {
					t.Fatalf("insert %t %v", ok, err)
				}
				if r.state == mergebot.TreePostSending || r.state == mergebot.TreeCISending || r.state == mergebot.TreeCIDispatched {
					h.exec(`update merge_bot_tree_checks set sending_at=clock_timestamp()-interval '6 minutes' where id=$1`, id)
				}
				h.step()
				h.step()
				if got := h.row(); got.State != mergebot.TreeDone || got.Conclusion != want || got.CIRun != 700 {
					t.Fatalf("check=%+v; want done %s with run 700", got, want)
				}
				if r.accepted {
					if len(d.starts) != 0 {
						t.Fatalf("starts=%+v; the run GitHub already started must be followed, not started again", d.starts)
					}
				} else {
					d.assertStartedOnce(t)
				}
				if len(h.w.dispatches) != 0 || len(h.w.completions) != 1 || h.w.completions[0] != want || h.w.completionTitles[0] != "CI completed on this merge group" {
					t.Fatalf("intent dispatches=%v completions=%v titles=%v", h.w.dispatches, h.w.completions, h.w.completionTitles)
				}
			})
		}
	}
}

// A stop between the claim and the dispatch never leads to a second run: a stop after GitHub
// started the run binds that run, and a stop before the dispatch was sent waits DispatchGrace
// with no request, then starts the one run.
func TestMergeBotGroupCheckDispatchAStopBetweenClaimAndStartStartsOneRun(t *testing.T) {
	t.Run("after_github_started_the_run", func(t *testing.T) {
		h := newTreeHarness(t)
		d := newTreeDispatch(h, "success")
		d.lost = true
		h.group(treeQueue())
		h.step()
		if c := h.row(); c.State != mergebot.TreeCISending || c.CIRun != 0 || len(d.starts) != 1 {
			t.Fatalf("lost answer: check=%+v starts=%v", c, d.starts)
		}
		d.lost = false
		restartTreeBot(h)
		h.settle()
		h.step()
		if c := h.row(); len(d.starts) != 1 || c.CIRun != 700 || c.State != mergebot.TreeDone || c.Conclusion != "success" {
			t.Fatalf("restart: check=%+v starts=%v", c, d.starts)
		}
	})
	t.Run("before_the_dispatch_was_sent", func(t *testing.T) {
		h := newTreeHarness(t)
		d := newTreeDispatch(h, "success")
		h.group(treeQueue())
		h.bot.StagingDispatch = stopBeforeStart{}
		h.step()
		if c := h.row(); c.State != mergebot.TreeCISending || c.CISends != 1 || c.CIRun != 0 {
			t.Fatalf("stopped claim: check=%+v", c)
		}
		restartTreeBot(h)
		h.bot.StagingDispatch = d
		h.step()
		if c := h.row(); len(d.starts) != 0 || c.State != mergebot.TreeCISending {
			t.Fatalf("sent again within DispatchGrace: check=%+v starts=%v", c, d.starts)
		}
		h.exec(`update merge_bot_tree_checks set sending_at=now()-interval '6 minutes' where kind='merge_group'`)
		h.step()
		d.assertStartedOnce(t)
		if c := h.row(); c.CIRun != 700 || c.CISends != 2 || c.State != mergebot.TreeDone || c.Conclusion != "success" {
			t.Fatalf("check=%+v", c)
		}
	})
}

// A refused dispatch starts no run: merge-bot sends again only after DispatchGrace, at most
// CISendLimit times, then fails the merge group with the cause.
func TestMergeBotGroupCheckDispatchRefusedStartSendsAtMostThrice(t *testing.T) {
	h := newTreeHarness(t)
	d := newTreeDispatch(h, "success")
	d.refuse = true
	h.group(treeQueue())
	h.step()
	h.step()
	if len(d.starts) != 1 {
		t.Fatalf("starts=%v; repeated within grace", d.starts)
	}
	for range 3 {
		h.exec(`update merge_bot_tree_checks set sending_at=now()-interval '6 minutes' where kind='merge_group'`)
		h.step()
	}
	if c := h.row(); len(d.starts) != 3 || c.State != mergebot.TreeDone || c.Conclusion != "failure" || c.CIRun != 0 {
		t.Fatalf("starts=%v check=%+v", d.starts, c)
	}
	if len(h.w.completionTitles) != 1 || h.w.completionTitles[0] != "CI could not be started on this merge group" {
		t.Fatalf("titles=%v", h.w.completionTitles)
	}
}

// stopBeforeStart stands for a process that stopped after its claim committed and before its
// dispatch left: the request never reaches GitHub.
type stopBeforeStart struct{}

func (stopBeforeStart) Start(context.Context, string, string, string, string) (int64, error) {
	return 0, errors.New("process stopped before the dispatch was sent")
}
func (stopBeforeStart) Runs(context.Context, string, string) ([]mergebot.StagingRun, error) {
	return nil, nil
}

func restartTreeBot(h *treeHarness) {
	h.bot = &mergebot.Bot{Modes: mergebot.Modes{treeRepo: mergebot.ModeLand}, CIMode: h.bot.CIMode, StagingDispatch: h.bot.StagingDispatch,
		TreeChecks: h.st, TreeGitHub: h.gh, Writes: h.w, Now: func() time.Time { panic("tree check read the pod clock") }}
}
