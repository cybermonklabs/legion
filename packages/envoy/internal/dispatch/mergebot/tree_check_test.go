package mergebot_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const treeRepo = "acme/widgets"
const groupCommit = "9a37e1f1d8f7749a98577071132b136c59617362"
const memberHead = "a52774f50fb068d8c00f8603bab5745f0bc51c20"
const groupRef = "refs/heads/gh-readonly-queue/main/pr-8338-f6e969538d9747d457ad3cf40e39593b7e7e07c6"

// treeExternalID is the check run external_id the bot posts for intent id.
func treeExternalID(id uuid.UUID) string {
	sum := sha256.Sum256([]byte("merge-bot-check-v1\x00" + id.String()))
	return "merge-bot-" + hex.EncodeToString(sum[:])
}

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
	lastRef   string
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

// EventRuns lists the scripted push runs. A run a test scripts without a branch is listed on the
// branch the bot pushed last; a test that names another branch keeps it.
func (g *treeGitHub) EventRuns(_ context.Context, _, _, event string) ([]mergebot.StagingRun, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if event != mergebot.StagingRunEvent {
		return nil, fmt.Errorf("listed %s runs", event)
	}
	runs := append([]mergebot.StagingRun(nil), g.runs...)
	for i := range runs {
		if runs[i].Branch == "" {
			runs[i].Branch = g.lastRef
		}
	}
	return runs, nil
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
	pushes           []string
	pushTokens       []string // the token each push carried: contents-write, or contents-write-workflows
	deleted          []string
	completions      []string
	completionTitles []string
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

var treeCIRefPattern = regexp.MustCompile(`^automation/merge-bot/[0-9a-f-]{36}/[1-9][0-9]*$`)

// Stage is the staging worker's push of the merge group's head to the bot's branch, alone: GitHub
// then starts ci.yaml's push run 700 there while visible, and none otherwise.
func (w *treeWrites) Stage(_ context.Context, req conflicts.StageRequest) (conflicts.StageAnswer, error) {
	w.gh.mu.Lock()
	defer w.gh.mu.Unlock()
	if req.Repo != treeRepo || req.Base != groupCommit || req.ExpectSHA != groupCommit || !req.Push || len(req.Members) != 0 || !treeCIRefPattern.MatchString(req.Ref) {
		return conflicts.StageAnswer{}, fmt.Errorf("wrong push %+v", req)
	}
	w.pushes = append(w.pushes, req.Ref)
	w.pushTokens = append(w.pushTokens, req.Token)
	w.gh.lastRef = req.Ref
	if w.visible {
		w.gh.runs = []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 700, Attempt: 1, Completed: true}, Branch: req.Ref}}
	}
	return conflicts.StageAnswer{SHA: groupCommit, Pushed: true}, nil
}
func (w *treeWrites) DeleteStagingRefs(_ context.Context, req conflicts.DeleteRefsRequest) error {
	w.gh.mu.Lock()
	defer w.gh.mu.Unlock()
	w.deleted = append(w.deleted, req.Refs...)
	return nil
}
func (w *treeWrites) StagingAccess(_ context.Context, _ string, workflows bool) (mergebot.StagingAccess, error) {
	if workflows {
		return mergebot.StagingAccess{Token: "contents-write-workflows"}, nil
	}
	return mergebot.StagingAccess{Token: "contents-write"}, nil
}

// plainChanges is every member's change at any head as one file outside .github/workflows/, so
// each tree check push takes the plain access.
type plainChanges struct{ mergebot.StagingReads }

func (plainChanges) Changes(_ context.Context, _ string, n int, _ string) (mergebot.MemberChange, error) {
	return mergebot.MemberChange{Number: n, Files: []string{"pkg/x.go"}}, nil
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
	gh := &treeGitHub{tree: "tree", checks: map[string][]int64{}, checkRuns: map[int64]githubapp.CheckRun{}, hidden: map[int64]bool{}, heads: map[int]string{}, closed: map[int]bool{}, jobsByRun: map[int64][]mergebot.RunJob{}, jobs: []mergebot.RunJob{{Name: mergebot.CIOKCheck, HeadSHA: groupCommit, Status: "completed", Conclusion: "success"}}}
	w := &treeWrites{gh: gh, visible: true}
	return &treeHarness{t, pool, st, &mergebot.Bot{Modes: mergebot.Modes{treeRepo: mergebot.ModeLand}, TreeChecks: st, TreeGitHub: gh, StagingGitHub: plainChanges{}, Writes: w, Builder: w, Tokens: w, Now: func() time.Time { panic("tree check read the pod clock") }}, gh, w}
}
func (h *treeHarness) exec(q string, args ...any) {
	h.t.Helper()
	if _, err := h.pool.Exec(h.t.Context(), q, args...); err != nil {
		h.t.Fatal(err)
	}
}
func (h *treeHarness) step() { h.t.Helper(); h.bot.TreeStepForTest(h.t.Context(), treeRepo) }

func (h *treeHarness) settle() {
	h.t.Helper()
	h.exec(`update merge_bot_tree_checks set sending_at=sending_at-make_interval(secs => $1) where state='ci_sending'`, mergebot.StagingRunGrace.Seconds())
}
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

func (h *treeHarness) authority(ms []mergebot.Member) uuid.UUID {
	h.t.Helper()
	id := h.staging(ms, "tree", "passed")
	h.exec(`update merge_bot_stagings set tree_heads_recorded_at=now() where repo=$1 and id=$2`, treeRepo, id)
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
	if c.Verdict != verdict || len(h.w.pushes) != starts {
		h.t.Fatalf("verdict=%s pushes=%d, want %s/%d", c.Verdict, len(h.w.pushes), verdict, starts)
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

func TestMergeBotGroupCheckUsesAnInFlightPassedStaging(t *testing.T) {
	h := newTreeHarness(t)
	id := h.staging(treeMembers(), "tree", "passed")
	h.exec(`update merge_bot_stagings set tested_at=ended_at, ended_at=null where repo=$1 and id=$2`, treeRepo, id)
	h.group(treeQueue())
	h.step()
	h.assertVerdict("tested_tree", 0)
	if c := h.row(); c.State != mergebot.TreeDone || c.Conclusion != "success" {
		t.Fatalf("landing check = %+v, want completed success", c)
	}
}

func TestMergeBotGroupCheckDoesNotUseARevokedStagingThatKeptItsPassingVerdict(t *testing.T) {
	later := mergebot.Member{Number: 9000, Head: "later"}
	for _, tc := range []struct {
		name   string
		staged []mergebot.Member
		queue  []mergebot.QueueGroup
	}{
		{"exact", treeMembers(), treeQueue()},
		{"prefix", append(treeMembers(), later), treeQueueWithSuffix(later)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTreeHarness(t)
			id := h.staging(tc.staged, "tree", "passed")
			h.exec(`update merge_bot_stagings set tested_at=ended_at,ended_at=null where repo=$1 and id=$2`, treeRepo, id)
			h.queue(tc.queue)
			var at time.Time
			if err := h.pool.QueryRow(t.Context(), `select max(read_at) from merge_bot_queue_reads where repo=$1`, treeRepo).Scan(&at); err != nil {
				t.Fatal(err)
			}
			exact, prefix, hasExact, hasPrefix, err := h.st.PassedStagingFor(t.Context(), treeRepo, treeMembers(), at)
			found := (tc.name == "exact" && hasExact && exact.ID == id && !hasPrefix) || (tc.name == "prefix" && hasPrefix && prefix.ID == id && !hasExact)
			if err != nil || !found {
				t.Fatalf("control: exact=%s/%t prefix=%s/%t err=%v, want %s as the %s candidate", exact.ID, hasExact, prefix.ID, hasPrefix, err, id, tc.name)
			}
			if err := h.st.FailLanding(t.Context(), treeRepo, id, "unexpected position"); err != nil {
				t.Fatal(err)
			}
			var verdict string
			var inFlight, discarded bool
			if err := h.pool.QueryRow(t.Context(), `select verdict,ended_at is null,discarded_at is not null from merge_bot_stagings where repo=$1 and id=$2`, treeRepo, id).Scan(&verdict, &inFlight, &discarded); err != nil || verdict != "passed" || !inFlight || !discarded {
				t.Fatalf("revoked landing verdict=%s inFlight=%t discarded=%t err=%v, want a discarded in-flight staging that still reads passed", verdict, inFlight, discarded, err)
			}
			exact, prefix, hasExact, hasPrefix, err = h.st.PassedStagingFor(t.Context(), treeRepo, treeMembers(), at)
			if err != nil || hasExact || hasPrefix {
				t.Fatalf("revoked staging is still a candidate: exact=%s/%t prefix=%s/%t err=%v", exact.ID, hasExact, prefix.ID, hasPrefix, err)
			}
		})
	}
}
func TestDiscardingLandingRevokesItsHeadCheck(t *testing.T) {
	h := newTreeHarness(t)
	id := h.staging(treeMembers(), "tree", "passed")
	h.exec(`update merge_bot_stagings set tested_at=ended_at, ended_at=null where repo=$1 and id=$2`, treeRepo, id)
	h.step()
	if len(h.w.posts) != 1 || h.w.posts[0].HeadSHA != memberHead || h.w.posts[0].Conclusion != "success" {
		t.Fatalf("missing passing head check: %+v", h.w.posts)
	}
	// A second run of the same intent, which GitHub lists only after the first was revoked: a
	// post whose answer was lost.
	first := h.gh.checkRuns[501]
	h.gh.checkRuns[502] = githubapp.CheckRun{ID: 502, Name: first.Name, HeadSHA: first.HeadSHA, ExternalID: first.ExternalID, Status: "completed", Conclusion: "success"}
	h.gh.hidden[502] = true
	if ok, err := h.st.DiscardStaging(t.Context(), treeRepo, id, "not_ready"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	for range 3 {
		h.step()
	}
	delete(h.gh.hidden, 502)
	for range 3 {
		h.step()
	}
	for _, run := range h.gh.checkRuns {
		if run.HeadSHA == memberHead && run.Conclusion == "success" {
			t.Fatalf("discarded staging still has a successful head check: %+v", run)
		}
	}
	if len(h.w.completions) != 2 || h.w.completions[0] != "failure" || h.w.completions[1] != "failure" {
		t.Fatalf("completions of runs 501 and 502 = %v, want one failure each", h.w.completions)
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

func TestMergeBotGroupCheckFailsAnEarlierGroupOfTheLandingBeforeItsLaterEntries(t *testing.T) {
	for _, inFlight := range []bool{true, false} {
		t.Run(map[bool]string{true: "in_flight", false: "ended"}[inFlight], func(t *testing.T) {
			h := newTreeHarness(t)
			id := h.staging([]mergebot.Member{{Number: 1, Head: "one"}, {Number: 8338, Head: memberHead}, {Number: 3, Head: "three"}}, "tree", "passed")
			h.exec(`update merge_bot_stagings set tested_at=ended_at,tree_heads_recorded_at=now() where repo=$1 and id=$2`, treeRepo, id)
			if inFlight {
				h.exec(`update merge_bot_stagings set ended_at=null where repo=$1 and id=$2`, treeRepo, id)
			}
			h.group([]mergebot.QueueGroup{{GroupSHA: "first", Entries: []mergebot.QueueEntry{{Number: 1, Head: "one"}}}, {GroupSHA: groupCommit, Entries: treeQueue()[0].Entries}})
			h.step()
			if inFlight {
				h.assertVerdict("earlier_part", 0)
			} else {
				h.assertVerdict("runs_ci", 1)
				// The bound members change no workflow file (plainChanges), so the push is plain.
				if !slices.Equal(h.w.pushTokens, []string{"contents-write"}) {
					t.Fatalf("push tokens=%v, want the plain access", h.w.pushTokens)
				}
			}
		})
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
				// No queue read bound the group, so no read says what its commit changes.
				if !slices.Equal(h.w.pushTokens, []string{"contents-write-workflows"}) {
					t.Fatalf("push tokens=%v, want the workflows access", h.w.pushTokens)
				}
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
	if c := h.row(); c.State != mergebot.TreeBinding || len(h.w.pushes) != 0 {
		t.Fatalf("row=%+v", c)
	}
}
func TestMergeBotGroupCheckPostsInProgressThenCompletes(t *testing.T) {
	h := newTreeHarness(t)
	h.group(treeQueue())
	h.step()
	h.settle()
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
			h.gh.checkRuns[501] = githubapp.CheckRun{ID: 501, Name: "merge-bot", HeadSHA: groupCommit, ExternalID: treeExternalID(id), Status: "in_progress"}
			h.bot.Modes[treeRepo] = mode
			h.step()
			if len(h.w.posts)+len(h.w.pushes)+len(h.w.completions)+len(h.w.deleted) != 0 {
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
	h.bot = &mergebot.Bot{Modes: mergebot.Modes{treeRepo: mergebot.ModeLand}, TreeChecks: h.st, TreeGitHub: h.gh, StagingGitHub: plainChanges{}, Writes: h.w, Builder: h.w, Tokens: h.w, Now: func() time.Time { panic("tree check read the pod clock") }}
	h.step()
	if len(h.w.posts) != 1 || h.row().CheckRun != 501 {
		t.Fatalf("POSTs=%d row=%+v", len(h.w.posts), h.row())
	}
}
func TestMergeBotGroupCheckAStopAfterThePushPushesNoSecond(t *testing.T) {
	h := newTreeHarness(t)
	h.group(treeQueue())
	h.bot.TreeChecks = &stopTreeAdvance{TreeCheckStore: h.st, from: mergebot.TreeCISending}
	h.step()
	if h.row().State != mergebot.TreeCISending {
		t.Fatalf("stop was retried within one step: %+v", h.row())
	}
	h.step()
	if len(h.w.pushes) != 1 || h.row().CIRun != 700 {
		t.Fatalf("pushes=%d row=%+v", len(h.w.pushes), h.row())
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
	if len(h.w.pushes) != 1 {
		t.Fatal("pushed again before grace")
	}
	h.gh.runs = []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 700, Completed: true}}}
	h.step()
	if len(h.w.pushes) != 1 || h.row().State != mergebot.TreeDone {
		t.Fatalf("pushes=%v row=%+v", h.w.pushes, h.row())
	}
}

// A push GitHub started no run for is pushed again, on the next branch, only after the grace, and
// at most three times; the check then fails, and every branch it pushed is deleted.
func TestMergeBotGroupCheckPushesAgainOnlyAfterTheGraceAndAtMostThrice(t *testing.T) {
	h := newTreeHarness(t)
	h.w.visible = false
	h.group(treeQueue())
	h.step()
	h.step()
	if len(h.w.pushes) != 1 {
		t.Fatal("repeated within grace")
	}
	for range 3 {
		h.settle()
		h.step()
	}
	id := h.row().ID.String()
	refs := []string{"automation/merge-bot/" + id + "/1", "automation/merge-bot/" + id + "/2", "automation/merge-bot/" + id + "/3"}
	if !slices.Equal(h.w.pushes, refs) || h.row().State != mergebot.TreeDone || h.row().Conclusion != "failure" || !slices.Equal(h.w.deleted, refs) {
		t.Fatalf("pushes=%v deleted=%v row=%+v", h.w.pushes, h.w.deleted, h.row())
	}
}

// unreadChanges refuses the first fails reads of a member's changed files, then reads each member's
// change as plainChanges does.
type unreadChanges struct {
	plainChanges
	fails int
	reads int
}

func (c *unreadChanges) Changes(ctx context.Context, repo string, n int, head string) (mergebot.MemberChange, error) {
	c.reads++
	if c.reads <= c.fails {
		return mergebot.MemberChange{}, errors.New("GitHub answered 502")
	}
	return c.plainChanges.Changes(ctx, repo, n, head)
}

// A merge group whose members' changed files cannot be read yet holds its CI start, and spends none
// of its CISendLimit starts on a read that failed: once the files read, it pushes on its first
// branch, and the run that push starts decides the check.
func TestMergeBotGroupCheckAnUnreadChangeListSpendsNoCIStart(t *testing.T) {
	h := newTreeHarness(t)
	changes := &unreadChanges{fails: mergebot.CISendLimit}
	h.bot.StagingGitHub = changes
	h.group(treeQueue())
	for range mergebot.CISendLimit {
		h.step()
		h.settle()
	}
	if len(h.w.pushes) != 0 || changes.reads != mergebot.CISendLimit {
		t.Fatalf("pushes=%v reads=%d before the files read; want no push after %d failed reads", h.w.pushes, changes.reads, mergebot.CISendLimit)
	}
	h.step()
	id := h.row().ID.String()
	if row := h.row(); !slices.Equal(h.w.pushes, []string{"automation/merge-bot/" + id + "/1"}) || row.CISends != 1 || row.Conclusion != "success" {
		t.Fatalf("pushes=%v row=%+v; want one push on the first branch, whose run passes the check", h.w.pushes, row)
	}
}
func TestMergeBotGroupCheckResumesEveryState(t *testing.T) {
	for _, state := range []mergebot.TreeCheckState{mergebot.TreeBinding, mergebot.TreePostIntended, mergebot.TreePostSending, mergebot.TreeCIIntended, mergebot.TreeCISending, mergebot.TreeCIRunning, mergebot.TreeCompleteIntended, mergebot.TreeDone} {
		t.Run(string(state), func(t *testing.T) {
			h := newTreeHarness(t)
			h.group(treeQueue())
			id := uuid.Must(uuid.NewV7())
			c := mergebot.TreeCheck{Repo: treeRepo, ID: id, Kind: "merge_group", HeadSHA: groupCommit, HeadRef: groupRef, BaseSHA: "base", State: state, Verdict: "runs_ci", CheckRun: 501, CIRun: 700, CISends: 1, Conclusion: "success"}
			if _, err := h.st.StartTreeCheck(t.Context(), c); err != nil {
				t.Fatal(err)
			}
			if state == mergebot.TreePostSending {
				h.exec(`update merge_bot_tree_checks set sending_at=clock_timestamp()-interval '2 minutes' where id=$1`, id)
			}
			h.gh.runs = []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 700, Completed: true}, Branch: "automation/merge-bot/" + id.String() + "/1"}}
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
			if len(h.w.posts) != wantPosts || len(h.w.pushes) != wantStarts || len(h.w.completions) != wantCompletes {
				t.Fatalf("requests posts/pushes/completes = %d/%d/%d, want %d/%d/%d", len(h.w.posts), len(h.w.pushes), len(h.w.completions), wantPosts, wantStarts, wantCompletes)
			}
		})
	}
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
		{"unfinished", []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}},
		{"failure", []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "completed", Conclusion: "failure"}}},
		{"skipped", []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "completed", Conclusion: "skipped"}}},
		{"cancelled", []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "completed", Conclusion: "cancelled"}}},
		{"neutral", []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "completed", Conclusion: "neutral"}}},
		{"unknown", []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "completed", Conclusion: "future-conclusion"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTreeHarness(t)
			h.gh.jobs = tc.jobs
			h.group(treeQueue())
			h.step()
			h.settle()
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
	h.settle()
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

func awaitTreeBarrier(t *testing.T, started <-chan struct{}, release chan struct{}, name string) {
	t.Helper()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatalf("%s barrier was not reached", name)
	}
}

func awaitTreeDone(t *testing.T, done <-chan struct{}, name string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s did not finish", name)
	}
}

func TestMergeBotGroupCheckConcurrentPodsPostOneCheck(t *testing.T) {
	h := newTreeHarness(t)
	staging := h.authority(treeMembers())
	id := uuid.Must(uuid.NewV7())
	h.gh.heads[8338] = memberHead
	if _, err := h.st.StartTreeCheck(t.Context(), mergebot.TreeCheck{Repo: treeRepo, ID: id, Kind: "head", Number: 8338, HeadSHA: memberHead, Staging: staging, State: mergebot.TreePostIntended, Verdict: "head_tested"}); err != nil {
		t.Fatal(err)
	}
	barrier := &checkLookupBarrier{TreeCheckReads: h.gh, started: make(chan struct{}), release: make(chan struct{})}
	writes := &serialCheckWrites{LandWrites: h.w}
	first := &mergebot.Bot{Modes: mergebot.Modes{treeRepo: mergebot.ModeLand}, TreeChecks: h.st, TreeGitHub: barrier, StagingGitHub: plainChanges{}, Writes: writes, Builder: h.w, Tokens: h.w}
	second := &mergebot.Bot{Modes: mergebot.Modes{treeRepo: mergebot.ModeLand}, TreeChecks: h.st, TreeGitHub: barrier, StagingGitHub: plainChanges{}, Writes: writes, Builder: h.w, Tokens: h.w}
	done := make(chan struct{})
	go func() { defer close(done); first.TreeStepForTest(t.Context(), treeRepo) }()
	awaitTreeBarrier(t, barrier.started, barrier.release, "concurrent check lookup")
	second.TreeStepForTest(t.Context(), treeRepo)
	close(barrier.release)
	awaitTreeDone(t, done, "concurrent check sender")
	if len(h.w.posts) != 1 {
		t.Fatalf("concurrent check POSTs=%d, want 1", len(h.w.posts))
	}
}
