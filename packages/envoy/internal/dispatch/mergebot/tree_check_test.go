package mergebot_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const treeRepo = "acme/widgets"
const groupCommit = "9a37e1f1d8f7749a98577071132b136c59617362"
const memberHead = "a52774f50fb068d8c00f8603bab5745f0bc51c20"
const groupRef = "refs/heads/gh-readonly-queue/main/pr-8338-f6e969538d9747d457ad3cf40e39593b7e7e07c6"

// treeGitHub replaces only GitHub; each transition below uses the real database store.
type treeGitHub struct {
	mu        sync.Mutex
	tree      string
	checks    map[string][]int64
	checkRuns map[int64]githubapp.CheckRun
	hidden    map[int64]bool
	heads     map[int]string
	closed    map[int]bool
	runs      []mergebot.StagingRun
	jobs      []mergebot.RunJob
	jobsByRun map[int64][]mergebot.RunJob
}

func (g *treeGitHub) PullRequest(_ context.Context, _ string, number int) (mergebot.PullRequestState, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return mergebot.PullRequestState{Head: g.heads[number], Closed: g.closed[number]}, nil
}
func (g *treeGitHub) CommitTree(context.Context, string, string) (string, error) { return g.tree, nil }
func (g *treeGitHub) CheckRunsByExternalID(_ context.Context, _, _, id string) ([]int64, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	var ids []int64
	for _, run := range g.checks[id] {
		if !g.hidden[run] {
			ids = append(ids, run)
		}
	}
	return ids, nil
}
func (g *treeGitHub) TreeCheckRuns(_ context.Context, _, head, name, external string) ([]githubapp.CheckRun, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	var runs []githubapp.CheckRun
	for _, run := range g.checkRuns {
		if !g.hidden[run.ID] && run.HeadSHA == head && run.Name == name && run.ExternalID == external {
			runs = append(runs, run)
		}
	}
	return runs, nil
}
func (g *treeGitHub) IntentRuns(context.Context, string, string, string) ([]mergebot.StagingRun, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]mergebot.StagingRun(nil), g.runs...), nil
}
func (g *treeGitHub) RunJobs(_ context.Context, _ string, run int64) ([]mergebot.RunJob, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if jobs, ok := g.jobsByRun[run]; ok {
		return jobs, nil
	}
	return g.jobs, nil
}

type treeWrites struct {
	gh               *treeGitHub
	posts            []githubapp.CheckRunPost
	dispatches       []string
	completions      []string
	completionTitles []string
	cancels          []int64
	visible          bool
}

func (w *treeWrites) PostCheck(_ context.Context, _ string, p githubapp.CheckRunPost) (int64, error) {
	w.gh.mu.Lock()
	defer w.gh.mu.Unlock()
	w.posts = append(w.posts, p)
	id := int64(500 + len(w.posts))
	w.gh.checks[p.ExternalID] = append(w.gh.checks[p.ExternalID], id)
	w.gh.checkRuns[id] = githubapp.CheckRun{ID: id, Name: p.Name, HeadSHA: p.HeadSHA, ExternalID: p.ExternalID, Status: p.Status, Conclusion: p.Conclusion}
	return id, nil
}
func (w *treeWrites) CompleteCheck(_ context.Context, _ string, id int64, c, title, _ string) error {
	w.gh.mu.Lock()
	defer w.gh.mu.Unlock()
	w.completions = append(w.completions, c)
	w.completionTitles = append(w.completionTitles, title)
	run := w.gh.checkRuns[id]
	run.Status, run.Conclusion = "completed", c
	w.gh.checkRuns[id] = run
	return nil
}
func (w *treeWrites) StartCI(_ context.Context, repo, ref, base, intent string) error {
	w.gh.mu.Lock()
	defer w.gh.mu.Unlock()
	if repo != treeRepo || ref != groupRef || base != "base" {
		return fmt.Errorf("wrong dispatch %s %s %s", repo, ref, base)
	}
	w.dispatches = append(w.dispatches, intent)
	if w.visible {
		w.gh.runs = []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 700, Attempt: 1, Completed: true}, Branch: strings.TrimPrefix(ref, "refs/heads/")}}
	}
	return nil
}
func (w *treeWrites) CancelCI(_ context.Context, _ string, run int64) error {
	w.gh.mu.Lock()
	defer w.gh.mu.Unlock()
	w.cancels = append(w.cancels, run)
	for i := range w.gh.runs {
		if w.gh.runs[i].ID == run {
			w.gh.runs[i].Completed = true
		}
	}
	return nil
}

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

type treeHarness struct {
	t    *testing.T
	pool *store.Pool
	st   *mergebotstore.Store
	bot  *mergebot.Bot
	gh   *treeGitHub
	w    *treeWrites
}

func newTreeHarness(t *testing.T) *treeHarness {
	t.Helper()
	pool := storetest.Open(t).Pool
	st := mergebotstore.New(pool)
	gh := &treeGitHub{tree: "tree", checks: map[string][]int64{}, checkRuns: map[int64]githubapp.CheckRun{}, hidden: map[int64]bool{}, heads: map[int]string{}, closed: map[int]bool{}, jobsByRun: map[int64][]mergebot.RunJob{}, jobs: []mergebot.RunJob{{Name: "ci-ok (dispatch)", Status: "completed", Conclusion: "success"}}}
	w := &treeWrites{gh: gh, visible: true}
	return &treeHarness{t, pool, st, &mergebot.Bot{Modes: mergebot.Modes{treeRepo: mergebot.ModeLand}, TreeChecks: st, TreeGitHub: gh, Writes: w, Now: func() time.Time { panic("tree check read the pod clock") }}, gh, w}
}
func (h *treeHarness) exec(q string, args ...any) {
	h.t.Helper()
	if _, err := h.pool.Exec(h.t.Context(), q, args...); err != nil {
		h.t.Fatal(err)
	}
}
func (h *treeHarness) step() { h.t.Helper(); h.bot.TreeStepForTest(h.t.Context(), treeRepo) }
func (h *treeHarness) staging(ms []mergebot.Member, tree string, verdict string) uuid.UUID {
	h.t.Helper()
	id := uuid.Must(uuid.NewV7())
	rows := make([]map[string]any, len(ms))
	for i, m := range ms {
		rows[i] = map[string]any{"number": m.Number, "head": m.Head}
		h.gh.heads[m.Number] = m.Head
	}
	body, _ := json.Marshal(rows)
	h.exec(`insert into merge_bot_stagings(repo,id,group_id,base_sha,members,sha,tree,commits,verdict,ended_at,ended_mode) values($1,$2,$2,'base',$3,'staged',$4,'[]',$5,now(),$6)`, treeRepo, id, body, tree, verdict, h.bot.Modes[treeRepo])
	return id
}
func (h *treeHarness) group(groups []mergebot.QueueGroup) {
	h.t.Helper()
	h.exec(`insert into merge_window_merge_groups(repo,head_sha,head_ref,base_sha) values($1,$2,$3,'base')`, treeRepo, groupCommit, groupRef)
	if groups != nil {
		h.queue(groups)
	}
}
func (h *treeHarness) queue(groups []mergebot.QueueGroup) {
	h.t.Helper()
	gs := make([]map[string]any, len(groups))
	for i, g := range groups {
		es := make([]map[string]any, len(g.Entries))
		for j, e := range g.Entries {
			es[j] = map[string]any{"number": e.Number, "head": e.Head, "position": e.Position}
		}
		gs[i] = map[string]any{"group_sha": g.GroupSHA, "entries": es}
	}
	body, _ := json.Marshal(gs)
	h.exec(`insert into merge_bot_queue_reads(repo,read_at,groups) values($1,clock_timestamp(),$2)`, treeRepo, body)
}
func treeMembers() []mergebot.Member { return []mergebot.Member{{Number: 8338, Head: memberHead}} }
func treeQueue() []mergebot.QueueGroup {
	return []mergebot.QueueGroup{{GroupSHA: groupCommit, Entries: []mergebot.QueueEntry{{Number: 8338, Head: memberHead}}}}
}

func treeQueueWithSuffix(suffix ...mergebot.Member) []mergebot.QueueGroup {
	groups := treeQueue()
	for i, member := range suffix {
		groups = append(groups, mergebot.QueueGroup{GroupSHA: fmt.Sprintf("later-%d", i), Entries: []mergebot.QueueEntry{{Number: member.Number, Head: member.Head}}})
	}
	return groups
}
func (h *treeHarness) row() mergebot.TreeCheck {
	h.t.Helper()
	var c mergebot.TreeCheck
	var staging *uuid.UUID
	err := h.pool.QueryRow(h.t.Context(), `select id,state,coalesce(verdict,''),coalesce(check_run,0),coalesce(ci_run,0),ci_sends,coalesce(conclusion,''),staging from merge_bot_tree_checks where repo=$1 and kind='merge_group'`, treeRepo).Scan(&c.ID, &c.State, &c.Verdict, &c.CheckRun, &c.CIRun, &c.CISends, &c.Conclusion, &staging)
	if err != nil {
		h.t.Fatal(err)
	}
	if staging != nil {
		c.Staging = *staging
	}
	return c
}
func (h *treeHarness) assertVerdict(verdict mergebot.TreeCheckVerdict, starts int) {
	h.t.Helper()
	c := h.row()
	if c.Verdict != verdict || len(h.w.dispatches) != starts {
		h.t.Fatalf("verdict=%s dispatches=%d, want %s/%d", c.Verdict, len(h.w.dispatches), verdict, starts)
	}
}

func (h *treeHarness) groupPosts() []githubapp.CheckRunPost {
	var posts []githubapp.CheckRunPost
	for _, post := range h.w.posts {
		if post.HeadSHA == groupCommit {
			posts = append(posts, post)
		}
	}
	return posts
}

func TestMergeBotGroupCheckBindsMembersFromTheQueueNotTheRefSuffix(t *testing.T) {
	h := newTreeHarness(t)
	h.staging(treeMembers(), "tree", "lands")
	h.group(treeQueue())
	h.step()
	h.assertVerdict("tested_tree", 0)
}
func TestMergeBotGroupCheckPassesTheLastGroupAtTheTestedTree(t *testing.T) {
	h := newTreeHarness(t)
	h.staging(treeMembers(), "tree", "passed")
	h.group(treeQueue())
	h.step()
	h.assertVerdict("tested_tree", 0)
	if c := h.row(); c.State != mergebot.TreeDone {
		t.Fatalf("state %s", c.State)
	}
}
func TestMergeBotGroupCheckRunsCIForALastGroupWhoseTreeDiffersInOneFile(t *testing.T) {
	h := newTreeHarness(t)
	h.staging(treeMembers(), "tree-before-one-file-change", "lands")
	h.group(treeQueue())
	h.step()
	h.assertVerdict("runs_ci", 1)
}
func TestMergeBotGroupCheckFailsAnEarlierGroupAndStartsNoCI(t *testing.T) {
	h := newTreeHarness(t)
	h.staging(append(treeMembers(), mergebot.Member{Number: 9000, Head: "later"}), "tree", "lands")
	h.group(treeQueueWithSuffix(mergebot.Member{Number: 9000, Head: "later"}))
	h.step()
	h.assertVerdict("earlier_part", 0)
	for _, p := range h.w.posts {
		if p.HeadSHA == groupCommit && p.Conclusion != "failure" {
			t.Fatalf("earlier part post %+v", p)
		}
	}
}
func TestMergeBotGroupCheckBindsAnEarlierGroupThroughCumulativeMembers(t *testing.T) {
	h := newTreeHarness(t)
	h.staging([]mergebot.Member{{Number: 1, Head: "one"}, {Number: 8338, Head: memberHead}, {Number: 3, Head: "three"}}, "tree", "lands")
	h.group([]mergebot.QueueGroup{{GroupSHA: "first", Entries: []mergebot.QueueEntry{{Number: 1, Head: "one"}}}, {GroupSHA: groupCommit, Entries: treeQueue()[0].Entries}, {GroupSHA: "third", Entries: []mergebot.QueueEntry{{Number: 3, Head: "three"}}}})
	h.step()
	h.assertVerdict("earlier_part", 0)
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
func TestMergeBotGroupCheckWaitsForTheQueueReadThatNamesTheGroup(t *testing.T) {
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprint(late), func(t *testing.T) {
			h := newTreeHarness(t)
			h.staging(treeMembers(), "tree", "lands")
			h.group(nil)
			h.step()
			if c := h.row(); c.State != mergebot.TreeBinding {
				t.Fatalf("state=%s", c.State)
			}
			if late {
				h.exec(`update merge_bot_tree_checks set intended_at=now()-interval '11 minutes' where kind='merge_group'`)
			} else {
				h.queue(treeQueue())
			}
			h.step()
			if late {
				h.assertVerdict("runs_ci", 1)
			} else {
				h.assertVerdict("tested_tree", 0)
			}
		})
	}
}
func TestMergeBotGroupCheckAnUnnamedEntryBindsNothing(t *testing.T) {
	h := newTreeHarness(t)
	h.staging(treeMembers(), "tree", "lands")
	q := treeQueue()
	q[0].Entries[0].Head = ""
	h.group(q)
	h.step()
	if c := h.row(); c.State != mergebot.TreeBinding || len(h.w.dispatches) != 0 {
		t.Fatalf("row=%+v", c)
	}
}
func TestMergeBotGroupCheckPostsInProgressThenCompletes(t *testing.T) {
	h := newTreeHarness(t)
	h.group(treeQueue())
	h.step()
	h.assertVerdict("runs_ci", 1)
	if len(h.w.posts) != 1 || h.w.posts[0].Status != "in_progress" || h.w.posts[0].Conclusion != "" || len(h.w.completions) != 1 || h.w.completions[0] != "success" {
		t.Fatalf("posts=%+v complete=%v", h.w.posts, h.w.completions)
	}
}
func TestMergeBotGroupCheckPassesEachMemberHeadAfterItsGroupPassed(t *testing.T) {
	h := newTreeHarness(t)
	h.staging([]mergebot.Member{{Number: 1, Head: "one"}, {Number: 2, Head: "two"}}, "tree", "lands")
	h.step()
	h.step()
	if len(h.w.posts) != 2 {
		t.Fatalf("head posts %v", h.w.posts)
	}
	for _, p := range h.w.posts {
		if p.Conclusion != "success" || p.Status != "completed" {
			t.Fatalf("post %+v", p)
		}
	}
}
func TestMergeBotGroupCheckSendsNothingOutsideLand(t *testing.T) {
	for _, mode := range []string{mergebot.ModeOff, mergebot.ModePrint, mergebot.ModeStage} {
		t.Run(mode, func(t *testing.T) {
			h := newTreeHarness(t)
			h.staging(treeMembers(), "tree", "lands")
			h.group(treeQueue())
			id := uuid.Must(uuid.NewV7())
			if _, err := h.st.StartTreeCheck(t.Context(), mergebot.TreeCheck{Repo: treeRepo, ID: id, Kind: "merge_group", HeadSHA: groupCommit, HeadRef: groupRef, BaseSHA: "base", State: mergebot.TreeDone, Verdict: "runs_ci", CIRun: 700, CheckRun: 501, Conclusion: "success"}); err != nil {
				t.Fatal(err)
			}
			h.gh.runs = []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 700, Completed: true}}, {GroupRun: mergebot.GroupRun{ID: 800}}}
			h.gh.checkRuns[501] = githubapp.CheckRun{ID: 501, Name: "merge-bot", HeadSHA: groupCommit, ExternalID: id.String(), Status: "in_progress"}
			h.bot.Modes[treeRepo] = mode
			h.step()
			if len(h.w.posts)+len(h.w.dispatches)+len(h.w.completions)+len(h.w.cancels) != 0 {
				t.Fatal("inactive mode wrote")
			}
		})
	}
}

var errTreeStop = errors.New("stop after remote accepted")

type stopTreeAdvance struct {
	mergebot.TreeCheckStore
	from mergebot.TreeCheckState
	once bool
}

func (s *stopTreeAdvance) AdvanceTreeCheck(ctx context.Context, repo string, id uuid.UUID, from mergebot.TreeCheckState, to mergebot.TreeCheck) (bool, error) {
	if from == s.from && !s.once {
		s.once = true
		return false, errTreeStop
	}
	return s.TreeCheckStore.AdvanceTreeCheck(ctx, repo, id, from, to)
}
func TestMergeBotGroupCheckAStopAfterGitHubAcceptedThePostPostsOnce(t *testing.T) {
	h := newTreeHarness(t)
	h.group(treeQueue())
	h.bot.TreeChecks = &stopTreeAdvance{TreeCheckStore: h.st, from: mergebot.TreePostSending}
	h.step()
	if h.row().State != mergebot.TreePostSending {
		t.Fatalf("stop was retried within one step: %+v", h.row())
	}
	h.exec(`update merge_bot_tree_checks set sending_at=clock_timestamp()-interval '2 minutes' where kind='merge_group'`)
	h.bot = &mergebot.Bot{Modes: mergebot.Modes{treeRepo: mergebot.ModeLand}, TreeChecks: h.st, TreeGitHub: h.gh, Writes: h.w, Now: func() time.Time { panic("tree check read the pod clock") }}
	h.step()
	if len(h.w.posts) != 1 || h.row().CheckRun != 501 {
		t.Fatalf("POSTs=%d row=%+v", len(h.w.posts), h.row())
	}
}
func TestMergeBotGroupCheckAStopAfterGitHubAcceptedTheDispatchSendsNoSecond(t *testing.T) {
	h := newTreeHarness(t)
	h.group(treeQueue())
	h.bot.TreeChecks = &stopTreeAdvance{TreeCheckStore: h.st, from: mergebot.TreeCISending}
	h.step()
	if h.row().State != mergebot.TreeCISending {
		t.Fatalf("stop was retried within one step: %+v", h.row())
	}
	h.exec(`update merge_bot_tree_checks set sending_at=now()-interval '6 minutes' where kind='merge_group'`)
	h.step()
	if len(h.w.dispatches) != 1 || h.row().CIRun != 700 {
		t.Fatalf("dispatches=%d row=%+v", len(h.w.dispatches), h.row())
	}
}
func TestMergeBotGroupCheckAStopRightAfterTheIntentPostsOnce(t *testing.T) {
	for _, afterBinding := range []bool{false, true} {
		t.Run(fmt.Sprint(afterBinding), func(t *testing.T) {
			h := newTreeHarness(t)
			h.group(treeQueue())
			if afterBinding {
				h.bot.TreeChecks = &stopTreeAdvance{TreeCheckStore: h.st, from: mergebot.TreeBinding}
			}
			id := uuid.Must(uuid.NewV7())
			if ok, err := h.st.StartTreeCheck(t.Context(), mergebot.TreeCheck{Repo: treeRepo, ID: id, Kind: "merge_group", HeadSHA: groupCommit, HeadRef: groupRef, BaseSHA: "base", State: mergebot.TreeBinding}); err != nil || !ok {
				t.Fatalf("insert %t %v", ok, err)
			}
			h.step()
			h.step()
			h.step()
			if len(h.w.posts) != 1 {
				t.Fatalf("POSTs=%d", len(h.w.posts))
			}
		})
	}
}
func TestMergeBotGroupCheckALateRunIsAwaitedNotSentAgain(t *testing.T) {
	h := newTreeHarness(t)
	h.w.visible = false
	h.group(treeQueue())
	h.step()
	h.exec(`update merge_bot_tree_checks set sending_at=now()-interval '3 minutes'`)
	h.step()
	if len(h.w.dispatches) != 1 {
		t.Fatal("sent before grace")
	}
	h.gh.runs = []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 700, Completed: true}}}
	h.step()
	if len(h.w.dispatches) != 1 || h.row().State != mergebot.TreeDone {
		t.Fatalf("dispatches=%v row=%+v", h.w.dispatches, h.row())
	}
}
func TestMergeBotGroupCheckSendsAgainOnlyAfterTheGraceAndAtMostThrice(t *testing.T) {
	h := newTreeHarness(t)
	h.w.visible = false
	h.group(treeQueue())
	h.step()
	h.step()
	if len(h.w.dispatches) != 1 {
		t.Fatal("repeated within grace")
	}
	for range 3 {
		h.exec(`update merge_bot_tree_checks set sending_at=now()-interval '6 minutes'`)
		h.step()
	}
	if len(h.w.dispatches) != 3 || h.row().State != mergebot.TreeDone || h.row().Conclusion != "failure" {
		t.Fatalf("dispatches=%v row=%+v", h.w.dispatches, h.row())
	}
}
func TestMergeBotGroupCheckResumesEveryState(t *testing.T) {
	for _, state := range []mergebot.TreeCheckState{mergebot.TreeBinding, mergebot.TreePostIntended, mergebot.TreePostSending, mergebot.TreeCIIntended, mergebot.TreeCISending, mergebot.TreeCIDispatched, mergebot.TreeCIRunning, mergebot.TreeCompleteIntended, mergebot.TreeDone} {
		t.Run(string(state), func(t *testing.T) {
			h := newTreeHarness(t)
			h.group(treeQueue())
			id := uuid.Must(uuid.NewV7())
			c := mergebot.TreeCheck{Repo: treeRepo, ID: id, Kind: "merge_group", HeadSHA: groupCommit, HeadRef: groupRef, BaseSHA: "base", State: state, Verdict: "runs_ci", CheckRun: 501, CIRun: 700, Conclusion: "success"}
			if _, err := h.st.StartTreeCheck(t.Context(), c); err != nil {
				t.Fatal(err)
			}
			if state == mergebot.TreePostSending {
				h.exec(`update merge_bot_tree_checks set sending_at=clock_timestamp()-interval '2 minutes' where id=$1`, id)
			}
			h.gh.runs = []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 700, Completed: true}}}
			h.step()
			if h.row().State != mergebot.TreeDone {
				t.Fatalf("row %+v", h.row())
			}
			wantPosts, wantStarts, wantCompletes := 0, 0, 1
			switch state {
			case mergebot.TreeBinding, mergebot.TreePostIntended, mergebot.TreePostSending:
				wantPosts, wantStarts = 1, 1
			case mergebot.TreeCIIntended:
				wantStarts = 1
			case mergebot.TreeDone:
				wantCompletes = 0
			}
			if len(h.w.posts) != wantPosts || len(h.w.dispatches) != wantStarts || len(h.w.completions) != wantCompletes {
				t.Fatalf("requests posts/starts/completes = %d/%d/%d, want %d/%d/%d", len(h.w.posts), len(h.w.dispatches), len(h.w.completions), wantPosts, wantStarts, wantCompletes)
			}
		})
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
					h.gh.checks[id.String()] = []int64{501}
					h.gh.checkRuns[501] = githubapp.CheckRun{ID: 501, Name: "merge-bot", HeadSHA: groupCommit, ExternalID: id.String(), Status: "in_progress"}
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
func TestMergeBotGroupCheckExactTreeTakesPrecedenceButWrongTreeDoesNotHideAPrefix(t *testing.T) {
	for _, same := range []bool{false, true} {
		t.Run(fmt.Sprint(same), func(t *testing.T) {
			h := newTreeHarness(t)
			tree := "other"
			if same {
				tree = "tree"
			}
			h.staging(treeMembers(), tree, "lands")
			h.staging(append(treeMembers(), mergebot.Member{Number: 9, Head: "nine"}), "tree", "lands")
			h.group(treeQueueWithSuffix(mergebot.Member{Number: 9, Head: "nine"}))
			h.step()
			want := mergebot.TreeEarlierPart
			if same {
				want = mergebot.TreeTestedTree
			}
			h.assertVerdict(want, 0)
		})
	}
}
func TestMergeBotGroupCheckTwoPodsCreateEachHeadIntentOnce(t *testing.T) {
	h := newTreeHarness(t)
	h.staging(treeMembers(), "tree", "lands")
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if _, err := h.st.NewMergeGroups(t.Context(), treeRepo, 10); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	var n int
	if err := h.pool.QueryRow(t.Context(), `select count(*) from merge_bot_tree_checks where kind='head'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("head intents=%d err=%v", n, err)
	}
}

func TestMergeBotGroupCheckPassedStagingLookupKeepsOlderProofAndOrderedHeads(t *testing.T) {
	h := newTreeHarness(t)
	members := append(treeMembers(), mergebot.Member{Number: 9, Head: "nine"})
	old := h.staging(members, "tree", "passed")
	h.exec(`update merge_bot_stagings set ended_at=now()-interval '1 hour' where id=$1`, old)
	h.staging([]mergebot.Member{{Number: 20, Head: "newer"}}, "other", "leaves")
	h.queue(treeQueueWithSuffix(members[1]))
	var at time.Time
	if err := h.pool.QueryRow(t.Context(), `select max(read_at) from merge_bot_queue_reads where repo=$1`, treeRepo).Scan(&at); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name          string
		members       []mergebot.Member
		exact, prefix bool
	}{
		{"whole", members, true, false},
		{"prefix", members[:1], false, true},
		{"different order", []mergebot.Member{members[1], members[0]}, false, false},
		{"different head", []mergebot.Member{{Number: 8338, Head: "another"}}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exact, prefix, hasExact, hasPrefix, err := h.st.PassedStagingFor(t.Context(), treeRepo, tc.members, at)
			if err != nil || hasExact != tc.exact || hasPrefix != tc.prefix || (hasExact && exact.ID != old) || (hasPrefix && prefix.ID != old) {
				t.Fatalf("exact=%s/%t prefix=%s/%t err=%v", exact.ID, hasExact, prefix.ID, hasPrefix, err)
			}
		})
	}
}

func TestMergeBotGroupCheckBuildingIndexesEachPrefixOnce(t *testing.T) {
	h := newTreeHarness(t)
	id := uuid.Must(uuid.NewV7())
	h.exec(`insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits) values($1,$2,$2,'base','[{"number":1,"head":"one"},{"number":2,"head":"two"}]','[]')`, treeRepo, id)
	count := func(want int) {
		t.Helper()
		var n int
		if err := h.pool.QueryRow(t.Context(), `select count(*) from merge_bot_staging_prefixes where repo=$1 and staging=$2`, treeRepo, id).Scan(&n); err != nil || n != want {
			t.Fatalf("prefix rows=%d want=%d err=%v", n, want, err)
		}
	}
	count(0)
	h.exec(`update merge_bot_stagings set sha='built',tree='tree' where id=$1`, id)
	count(2)
	h.exec(`update merge_bot_stagings set sha='built' where id=$1`, id)
	count(2)
}

func TestMergeBotGroupCheckMissingOrUnfinishedSummaryFails(t *testing.T) {
	for _, tc := range []struct {
		name string
		jobs []mergebot.RunJob
	}{
		{"missing", nil},
		{"unfinished", []mergebot.RunJob{{Name: "ci-ok (dispatch)", Status: "in_progress"}}},
		{"failure", []mergebot.RunJob{{Name: "ci-ok (dispatch)", Status: "completed", Conclusion: "failure"}}},
		{"skipped", []mergebot.RunJob{{Name: "ci-ok (dispatch)", Status: "completed", Conclusion: "skipped"}}},
		{"cancelled", []mergebot.RunJob{{Name: "ci-ok (dispatch)", Status: "completed", Conclusion: "cancelled"}}},
		{"neutral", []mergebot.RunJob{{Name: "ci-ok (dispatch)", Status: "completed", Conclusion: "neutral"}}},
		{"unknown", []mergebot.RunJob{{Name: "ci-ok (dispatch)", Status: "completed", Conclusion: "future-conclusion"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTreeHarness(t)
			h.gh.jobs = tc.jobs
			h.group(treeQueue())
			h.step()
			if h.row().Conclusion != "failure" || len(h.w.completions) != 1 || h.w.completions[0] != "failure" {
				t.Fatalf("jobs=%+v row=%+v completions=%v", tc.jobs, h.row(), h.w.completions)
			}
		})
	}
}

func TestMergeBotGroupCheckRecoveryLeavesTheMergeGroupRunAlone(t *testing.T) {
	h := newTreeHarness(t)
	h.group(treeQueue())
	h.step()
	h.assertVerdict("runs_ci", 1)
	if c := h.row(); c.CIRun != 700 || c.State != mergebot.TreeDone {
		t.Fatalf("merge-group CI was not observed to completion: %+v", c)
	}
}

type checkLookupBarrier struct {
	mergebot.TreeCheckReads
	mu      sync.Mutex
	calls   int
	started chan struct{}
	release chan struct{}
}

func (b *checkLookupBarrier) CheckRunsByExternalID(context.Context, string, string, string) ([]int64, error) {
	b.mu.Lock()
	b.calls++
	first := b.calls == 1
	b.mu.Unlock()
	if first {
		close(b.started)
		<-b.release
	}
	return nil, nil
}

type serialCheckWrites struct {
	mergebot.LandWrites
	mu sync.Mutex
}

func (w *serialCheckWrites) PostCheck(ctx context.Context, repo string, post githubapp.CheckRunPost) (int64, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.LandWrites.PostCheck(ctx, repo, post)
}

func TestMergeBotGroupCheckConcurrentPodsPostOneCheck(t *testing.T) {
	h := newTreeHarness(t)
	id := uuid.Must(uuid.NewV7())
	h.gh.heads[8338] = memberHead
	if _, err := h.st.StartTreeCheck(t.Context(), mergebot.TreeCheck{Repo: treeRepo, ID: id, Kind: "head", Number: 8338, HeadSHA: memberHead, State: mergebot.TreePostIntended, Verdict: "head_tested"}); err != nil {
		t.Fatal(err)
	}
	barrier := &checkLookupBarrier{TreeCheckReads: h.gh, started: make(chan struct{}), release: make(chan struct{})}
	writes := &serialCheckWrites{LandWrites: h.w}
	first := &mergebot.Bot{Modes: mergebot.Modes{treeRepo: mergebot.ModeLand}, TreeChecks: h.st, TreeGitHub: barrier, Writes: writes}
	second := &mergebot.Bot{Modes: mergebot.Modes{treeRepo: mergebot.ModeLand}, TreeChecks: h.st, TreeGitHub: barrier, Writes: writes}
	done := make(chan struct{})
	go func() { defer close(done); first.TreeStepForTest(t.Context(), treeRepo) }()
	<-barrier.started
	second.TreeStepForTest(t.Context(), treeRepo)
	close(barrier.release)
	<-done
	if len(h.w.posts) != 1 {
		t.Fatalf("concurrent check POSTs=%d, want 1", len(h.w.posts))
	}
}
