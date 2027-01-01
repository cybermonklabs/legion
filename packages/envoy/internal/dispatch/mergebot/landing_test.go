package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type landingGitHub struct {
	*stagingReads
	mu            sync.Mutex
	main          string
	commits       map[string]mergebot.Commit
	pulls         map[int]*landingPull
	stacks        map[int][]int
	checks        map[string]string
	calls         []string
	requests      map[string]*stackRequest
	members       int
	wrongTree     bool
	applied       []int
	commitN       int
	pending       int
	refuse        map[int]string
	fail, lose    map[int]bool
	failPostFor   map[string]bool
	failPostAt    map[string]bool
	onMerge       func()
	failStack     bool
	loseStack     bool
	stackMessage  func(int, string) string
	workflows     []bool
	autoMerge     map[int]bool
	onPost        func(githubapp.CheckRunPost)
	onPullRead    func(number int)
	onCommitRead  func(sha string)
	checkReadFail map[string]bool
	checkReads    []string
	unpaged       map[string]bool
	listFail      bool
	mainReadFails bool
	prepares      []int
	prepared      []bool
	failPrepare   bool
	texts         map[string]string
	messages      []string
	runs          map[postedRun]int64
	// stagingChecks and stagingStatuses are what GitHub holds at a commit (ChecksAt); checksReadAt
	// lists the commits ChecksAt read.
	stagingChecks   map[string][]mergewindow.CheckRun
	stagingStatuses map[string][]mergewindow.CommitStatus
	checksReadAt    []string
}

type postedRun struct{ head, externalID, conclusion string }

func (g *landingGitHub) PrepareMerge(ctx context.Context, _ string, workflows bool) (context.Context, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.failPrepare {
		return ctx, errors.New("the Contents: write token was not minted")
	}
	g.prepares = append(g.prepares, len(g.calls))
	g.prepared = append(g.prepared, workflows)
	return ctx, nil
}

type landingPull struct {
	head, base     string
	merged, closed bool
	mergeCommit    string
	mergedAt       time.Time
}

type stackRequest struct {
	top     int
	reads   int
	status  string
	reason  string
	commit  string
	message string
}

func (g *landingGitHub) record(format string, args ...any) {
	g.calls = append(g.calls, fmt.Sprintf(format, args...))
}

func (g *landingGitHub) numberOf(head string) int {
	for n, p := range g.pulls {
		if p.head == head {
			return n
		}
	}
	return 0
}

func (g *landingGitHub) apply(number int) string {
	g.commitN++
	g.applied = append(g.applied, number)
	sha := fmt.Sprintf("squash-%d-of-%d", g.commitN, number)
	tree := fmt.Sprintf("partial-%d", len(g.applied))
	if len(g.applied) == g.members {
		tree = "tree"
		if g.wrongTree {
			tree = "another-tree"
		}
	}
	at := botPassAt.Add(time.Duration(g.commitN) * time.Second)
	g.commits[sha] = mergebot.Commit{Tree: tree, Parents: []string{g.main}, CommittedAt: at, Message: fmt.Sprintf("pull request %d (#%d)", number, number)}
	g.main = sha
	p := g.pulls[number]
	p.merged, p.closed, p.mergeCommit, p.mergedAt = true, true, sha, at
	return sha
}

func (g *landingGitHub) pushMain() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.commitN++
	sha := fmt.Sprintf("outside-%d", g.commitN)
	g.commits[sha] = mergebot.Commit{Tree: "outside", Parents: []string{g.main}}
	g.main = sha
}

func (g *landingGitHub) PullRequest(_ context.Context, _ string, number int) (mergebot.PullRequestState, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.onPullRead != nil {
		g.onPullRead(number)
	}
	p, ok := g.pulls[number]
	if !ok {
		return mergebot.PullRequestState{}, fmt.Errorf("no pull request #%d", number)
	}
	sha := g.main
	var lower int
	if _, err := fmt.Sscanf(p.base, "branch-%d", &lower); err == nil && g.pulls[lower] != nil {
		sha = g.pulls[lower].head
	}
	return mergebot.PullRequestState{Head: p.head, Base: p.base, BaseSHA: sha, Merged: p.merged, Closed: p.closed, MergedAt: p.mergedAt, MergeCommit: p.mergeCommit}, nil
}

func (g *landingGitHub) OpenPullRequests(_ context.Context, _ string) ([]mergebot.HeadCheck, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.listFail {
		return nil, errors.New("the open pull request list was not read whole")
	}
	var open []mergebot.HeadCheck
	for _, n := range slices.Sorted(maps.Keys(g.pulls)) {
		if p := g.pulls[n]; !p.closed && !p.merged {
			h := mergebot.HeadCheck{Number: n, Head: p.head, Read: !g.unpaged[p.head]}
			if h.Read {
				h.Check = g.checks[p.head]
			}
			open = append(open, h)
		}
	}
	return open, nil
}

func (g *landingGitHub) BranchHead(ctx context.Context, _ string, branch string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if branch != botBranch {
		return "", fmt.Errorf("read branch %q", branch)
	}
	if ctx.Value(underWindowLease{}) == nil {
		if g.mainReadFails {
			return "", errors.New("GitHub did not answer the read of main")
		}
		return g.main, nil
	}
	g.record("read main")
	return g.main, nil
}

func (g *landingGitHub) Commit(_ context.Context, _ string, sha string) (mergebot.Commit, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.onCommitRead != nil {
		g.onCommitRead(sha)
	}
	c, ok := g.commits[sha]
	if number := 0; !ok {
		if _, err := fmt.Sscanf(sha, "sha-%d", &number); err != nil || g.pulls[number] == nil {
			return mergebot.Commit{}, fmt.Errorf("no commit %s", sha)
		}
		return g.commits[g.pulls[number].mergeCommit], nil
	}
	return c, nil
}

func (g *landingGitHub) CommitOnBranch(_ context.Context, _ string, tip, commit string) (bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for todo := []string{tip}; len(todo) > 0; {
		sha := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if sha == commit {
			return true, nil
		}
		todo = append(todo, g.commits[sha].Parents...)
	}
	return false, nil
}

func (g *landingGitHub) treeOn(base string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, pr := range g.pulls {
		if c, ok := g.commits[pr.mergeCommit]; ok && slices.Equal(c.Parents, []string{base}) {
			return c.Tree
		}
	}
	return ""
}

func (g *landingGitHub) PostCheck(ctx context.Context, _ string, post githubapp.CheckRunPost, beforeSend func(context.Context) error) (int64, error) {
	if beforeSend != nil {
		if err := beforeSend(ctx); err != nil {
			return 0, err
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if post.Name != "merge-bot" {
		return 0, fmt.Errorf("posted check %q", post.Name)
	}
	if g.onPost != nil {
		g.onPost(post)
	}
	if g.failPostFor[post.Conclusion] || post.Conclusion == "success" && g.failPostAt[post.HeadSHA] {
		return 0, errors.New("check post outcome unknown")
	}
	g.record("post #%d %s %s", g.numberOf(post.HeadSHA), post.HeadSHA, post.Conclusion)
	g.checks[post.HeadSHA] = post.Conclusion
	g.texts[post.HeadSHA] = post.Title + "\n" + post.Summary
	g.runs[postedRun{post.HeadSHA, post.ExternalID, post.Conclusion}] = int64(len(g.calls))
	if n := g.numberOf(post.HeadSHA); post.Conclusion == "success" && g.autoMerge[n] && !g.pulls[n].merged {
		g.record("auto-merge #%d", n)
		g.apply(n)
		if g.onMerge != nil {
			g.onMerge()
		}
	}
	return int64(len(g.calls)), nil
}

func (g *landingGitHub) CheckRunForPost(_ context.Context, _ string, post githubapp.CheckRunPost) (int64, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.runs[postedRun{post.HeadSHA, post.ExternalID, post.Conclusion}], nil
}

func (g *landingGitHub) text(head string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.texts[head]
}

func (g *landingGitHub) MergeBotCheck(_ context.Context, _ string, head string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.checkReadFail[head] {
		g.checkReads = append(g.checkReads, head+" unreadable")
		return "", errors.New("check runs unreadable")
	}
	g.checkReads = append(g.checkReads, head+" "+g.checks[head])
	return g.checks[head], nil
}

// ChecksAt answers the check runs of names the test put at sha, and the statuses there.
func (g *landingGitHub) ChecksAt(_ context.Context, _ string, sha string, names []string) ([]mergewindow.CheckRun, []mergewindow.CommitStatus, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.checksReadAt = append(g.checksReadAt, sha)
	runs := slices.DeleteFunc(slices.Clone(g.stagingChecks[sha]), func(run mergewindow.CheckRun) bool { return !slices.Contains(names, run.Name) })
	return runs, slices.Clone(g.stagingStatuses[sha]), nil
}

func (g *landingGitHub) checksRead() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.checksReadAt)
}

func (g *landingGitHub) editTitle(number int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refuse[number] = `Required status check "pr-title" is failing.`
}

func (g *landingGitHub) mergeOutside(number int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.record("outside merge #%d", number)
	g.apply(number)
}

func (g *landingGitHub) applyLostSquash(number int, message string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	sha := g.apply(number)
	commit := g.commits[sha]
	commit.Message += "\n\n" + message
	g.commits[sha] = commit
}

func (g *landingGitHub) posts() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []string
	for _, c := range g.calls {
		if strings.HasPrefix(c, "post ") {
			out = append(out, c)
		}
	}
	return out
}

func (g *landingGitHub) SquashMerge(_ context.Context, _ string, number int, head, message string, workflows bool) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.record("merge #%d %s", number, head)
	g.workflows = append(g.workflows, workflows)
	g.messages = append(g.messages, message)
	p, ok := g.pulls[number]
	switch {
	case !ok || p.merged || p.closed:
		return "", &mergebot.MergeRefusal{Reason: "Pull Request is not mergeable"}
	case p.head != head:
		return "", &mergebot.MergeRefusal{Reason: "Head branch was modified. Review and try the merge again."}
	case g.checks[head] != "success":
		return "", &mergebot.MergeRefusal{Reason: `Required status check "merge-bot" was not set by the expected GitHub app.`}
	case g.refuse[number] != "":
		return "", &mergebot.MergeRefusal{Reason: g.refuse[number]}
	case g.fail[number]:
		delete(g.fail, number)
		return "", errors.New("merge outcome unknown: HTTP 502")
	}
	sha := g.apply(number)
	if message != "" {
		c := g.commits[sha]
		c.Message += "\n\n" + message
		g.commits[sha] = c
	}
	if g.onMerge != nil {
		g.onMerge()
	}
	if g.lose[number] {
		delete(g.lose, number)
		return "", errors.New("merge outcome unknown: the answer was lost")
	}
	return sha, nil
}

func (g *landingGitHub) MergeStack(_ context.Context, _ string, top int, head, message string, workflows bool) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.record("merge-async #%d %s", top, head)
	g.workflows = append(g.workflows, workflows)
	if g.failStack {
		g.failStack = false
		return "", errors.New("merge-async outcome unknown: HTTP 502")
	}
	p, ok := g.pulls[top]
	if _, stacked := g.stacks[top]; !ok || !stacked || p.head != head || p.merged || p.closed {
		return "", &mergebot.MergeRefusal{Reason: "the top layer is not at the tested head of an open stack"}
	}
	if g.loseStack {
		g.loseStack = false
		g.applyStack(top, message)
		g.record("stack #%d merged", top)
		return "", errors.New("merge-async outcome unknown: the answer was lost")
	}
	id := fmt.Sprintf("request-%d", len(g.requests)+1)
	g.requests[id] = &stackRequest{top: top, status: mergebot.StackMergePending, message: message}
	return id, nil
}

func (g *landingGitHub) applyStack(top int, message string) string {
	var sha string
	for _, layer := range g.stacks[top] {
		sha = g.apply(layer)
		layerMessage := message
		if g.stackMessage != nil {
			layerMessage = g.stackMessage(layer, message)
		}
		if layerMessage != "" {
			commit := g.commits[sha]
			commit.Message += "\n\n" + layerMessage
			g.commits[sha] = commit
		}
	}
	return sha
}

func (g *landingGitHub) StackMerge(_ context.Context, _ string, top int, id string) (mergebot.StackMerge, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, ok := g.requests[id]
	if !ok || r.top != top {
		return mergebot.StackMerge{}, fmt.Errorf("no request %s of #%d", id, top)
	}
	if r.status == mergebot.StackMergePending {
		if r.reads < g.pending {
			r.reads++
			return mergebot.StackMerge{Status: r.status}, nil
		}
		r.status = mergebot.StackMergeMerged
		for _, layer := range g.stacks[top] {
			if g.checks[g.pulls[layer].head] != "success" {
				r.status, r.reason = mergebot.StackMergeFailed, `Required status check "merge-bot" was not set by the expected GitHub app.`
			}
		}
		if r.status == mergebot.StackMergeMerged {
			r.commit = g.applyStack(top, r.message)
			g.record("stack #%d merged", top)
		}
	}
	return mergebot.StackMerge{Status: r.status, Message: r.reason, Commit: r.commit}, nil
}

func (g *landingGitHub) merges() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []string
	for _, c := range g.calls {
		if strings.HasPrefix(c, "merge ") || strings.HasPrefix(c, "merge-async ") {
			out = append(out, c)
		}
	}
	return out
}

func (g *landingGitHub) check(head string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.checks[head]
}

func wireLandingGitHub(r *stagingRig, stacks ...[]int) *landingGitHub {
	g := &landingGitHub{stagingReads: r.g, main: "base", commits: map[string]mergebot.Commit{"base": {Tree: "base-tree"}},
		pulls: map[int]*landingPull{}, stacks: map[int][]int{}, checks: map[string]string{}, requests: map[string]*stackRequest{},
		refuse: map[int]string{}, fail: map[int]bool{}, lose: map[int]bool{}, failPostFor: map[string]bool{}, failPostAt: map[string]bool{},
		autoMerge: map[int]bool{}, checkReadFail: map[string]bool{}, unpaged: map[string]bool{}, texts: map[string]string{}, runs: map[postedRun]int64{}}
	for _, layers := range stacks {
		g.stacks[layers[len(layers)-1]] = layers
	}
	for _, m := range r.group.Members {
		base := botBranch
		if m.Lower != 0 {
			base = fmt.Sprintf("branch-%d", m.Lower)
		}
		g.pulls[m.Number] = &landingPull{head: m.Head, base: base}
		r.g.pull[m.Number] = mergebot.PullRequestState{Head: m.Head}
	}
	for i := range r.readiness.Snapshot.PullRequests {
		o := r.readiness.Snapshot.PullRequests[i].GitHubReadiness
		o.Rules.Required = append(o.Rules.Required, checknames.MergeBotCheck)
		o.Rules.Checks.CheckApps[checknames.MergeBotCheck] = []int64{mergewindow.MergeBotApp}
	}
	g.members = len(r.group.Members)
	r.builder.changeOn = g.treeOn
	r.b.StagingGitHub, r.b.Writes = g, g
	r.b.WindowLease = landingLease(r.p)
	mergebot.RestartForTest(r.b)
	return g
}

type underWindowLease struct{}

func landingLease(p *store.Pool) func(context.Context, func(context.Context) error) (bool, error) {
	window := &mergewindow.Evaluator{}
	return func(ctx context.Context, pass func(context.Context) error) (bool, error) {
		return window.LeasedPass(ctx, p, func(ctx context.Context) error {
			return pass(context.WithValue(ctx, underWindowLease{}, true))
		})
	}
}

func newLandingRig(t *testing.T, layers ...int) (*stagingRig, *landingGitHub) {
	t.Helper()
	return newLandingRigWithSize(t, 4, layers...)
}

func newLandingRigWithSize(t *testing.T, size int, layers ...int) (*stagingRig, *landingGitHub) {
	t.Helper()
	return finishLandingRig(t, newStagingRig(t), size, layers...)
}

func finishLandingRig(t *testing.T, r *stagingRig, size int, layers ...int) (*stagingRig, *landingGitHub) {
	t.Helper()
	if size != len(r.group.Members) {
		r.group.Members = r.group.Members[:size]
		r.group.Size = size
		r.recordGroup(t)
	}
	return startLandingRig(t, r, layers...)
}

func landingRigOn(t *testing.T, r *stagingRig, layers ...int) (*stagingRig, *landingGitHub) {
	t.Helper()
	return startLandingRig(t, r, layers...)
}

func startLandingRig(t *testing.T, r *stagingRig, layers ...int) (*stagingRig, *landingGitHub) {
	t.Helper()
	return passedLanding(t, r, stackLayers(t, r, layers...)...)
}

// stackLayers makes layers, members of r's group in group order, one stack on the bot branch and
// returns it in the form wireLandingGitHub takes. Fewer than two layers make no stack.
func stackLayers(t *testing.T, r *stagingRig, layers ...int) [][]int {
	t.Helper()
	if len(layers) < 2 {
		return nil
	}
	for i := range r.group.Members {
		if i > 0 && slices.Contains(layers, r.group.Members[i].Number) && slices.Contains(layers, r.group.Members[i-1].Number) {
			r.group.Members[i].Lower = r.group.Members[i-1].Number
		}
	}
	base := r.group.BaseSHA
	for i, n := range layers {
		pr := &r.readiness.Snapshot.PullRequests[slices.IndexFunc(r.readiness.Snapshot.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == n })]
		pr.Stack, pr.StackKnown = &mergewindow.StackPlace{Number: layers[0], Trunk: botBranch}, true
		if i > 0 {
			pr.BaseRef = fmt.Sprintf("branch-%d", layers[i-1])
		}
		setStagingGitHubInputs(pr, base)
		pr.GitHubReadiness.Rules.Ref = botBranch
		base = pr.Head
	}
	r.b.Stacks = mergebot.Stacks{stagingRepo: true}
	r.recordGroup(t)
	return [][]int{layers}
}

func passedLanding(t *testing.T, r *stagingRig, stacks ...[]int) (*stagingRig, *landingGitHub) {
	t.Helper()
	g := wireLandingGitHub(r, stacks...)
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	finish := useBuildTesterForLanding(t, r)
	r.finish = finish
	lease := r.b.WindowLease
	r.b.WindowLease = func(context.Context, func(context.Context) error) (bool, error) { return false, nil }
	mergebot.SweptForTest(r.b, stagingRepo)
	r.step(t)
	finish(r.first(t), nil)
	r.step(t)
	r.b.WindowLease = lease
	mergebot.RestartForTest(r.b)
	if got := r.first(t).Verdict; got != mergebot.StagingPassed {
		t.Fatalf("staging verdict = %s", got)
	}
	if len(g.calls) != 0 {
		t.Fatalf("the bot wrote to GitHub without the window lease: %v", g.calls)
	}
	setLandingDBClock(r, func() time.Duration {
		if r.b.Now == nil {
			return 0
		}
		return r.b.Now().Sub(time.Now())
	})
	return r, g
}

func useBuildTesterForLanding(t *testing.T, r *stagingRig) func(mergebot.Staging, *mergebot.FailedTargetsFile) {
	t.Helper()
	tester, finish := mergebot.NewBuildLandingRigForTest(t, r.s, nil, "//pkg:core_test")
	r.b.BuildTester, r.b.NewStagingTester = tester, mergebot.TesterBuild
	return finish
}

func (r *stagingRig) landSteps(t *testing.T, g *landingGitHub, n int) {
	t.Helper()
	for range n {
		s := &r.readiness.Snapshot
		if s.BaseSHA != g.main {
			s.BaseSHA = g.main
			stamp := time.Now().UTC()
			for i := range s.PullRequests {
				p := &s.PullRequests[i]
				if o := p.GitHubReadiness; o != nil && p.BaseRef == s.DefaultBranch {
					o.ReadAt = stamp
					o.Base = g.main
					// The window's pass at the new main asks the git worker again, as the reader
					// reads GitHub's facts again: each member's answer is at the main it lands on.
					mergewindowtest.SetGitClean(p, g.main)
				}
			}
			s.GitHubReadinessCompleteAt = &stamp
			e := &r.readiness.Evaluation
			e.InputFingerprint = "landing-fixture:" + g.main
			if _, err := r.p.Exec(t.Context(), `update merge_window_passes set completed=$2 where repo=$1`, r.group.Repo, e.InputFingerprint); err != nil {
				t.Fatal(err)
			}
			// The window's repository row follows the push of main as the window applies a push
			// that is no force push (delivery's recordWindowPush): base_sha moves from the main the
			// row holds to the new one. The bot reads a member's stored facts only at the main that
			// row holds (LandingObservations). A second process of the same database (sweptProcess)
			// may hold an older snapshot, or see the push after the window applied it, so the row's
			// own main is the one the push moves it from.
			var before string
			if err := r.p.QueryRow(t.Context(), `select base_sha from merge_window_repositories where repo = $1 and default_branch = $2`,
				r.group.Repo, s.DefaultBranch).Scan(&before); err != nil {
				t.Fatalf("the window's row of %s on %s: %v", r.group.Repo, s.DefaultBranch, err)
			}
			if before != g.main {
				moved, err := r.p.Exec(t.Context(), `update merge_window_repositories set base_sha = $3, base_moved_at = clock_timestamp()
					where repo = $1 and default_branch = $2 and base_sha = $4 and $4 <> ''`, r.group.Repo, s.DefaultBranch, g.main, before)
				if err != nil {
					t.Fatal(err)
				}
				if moved.RowsAffected() != 1 {
					t.Fatalf("the window's row of %s moved %d rows from %q to %s; want one, as the window applies the push",
						r.group.Repo, moved.RowsAffected(), before, g.main)
				}
			}
			if err := r.p.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&e.PassAt); err != nil {
				t.Fatal(err)
			}
			e.Judgement = storetest.Judgement(t, r.p, e.PassAt)
		}
		r.step(t)
	}
}

func landed(t *testing.T, r *stagingRig) bool {
	t.Helper()
	s := r.first(t)
	var discarded bool
	if err := r.p.QueryRow(t.Context(), `select discarded_at is not null from merge_bot_stagings where repo=$1 and id=$2`, stagingRepo, s.ID).Scan(&discarded); err != nil {
		t.Fatal(err)
	}
	return (s.Verdict == mergebot.StagingPassed || s.Verdict == mergebot.StagingLands) && !s.EndedAt.IsZero() && !discarded
}

func landingFailure(t *testing.T, r *stagingRig) string {
	t.Helper()
	var failure string
	if err := r.p.QueryRow(t.Context(), `select landing_failure from merge_bot_stagings where repo=$1 and id=$2`, stagingRepo, r.first(t).ID).Scan(&failure); err != nil {
		t.Fatal(err)
	}
	return failure
}

func TestALandingDoesNotRecoverASquashOnRelease(t *testing.T) {
	w := newWaitingLanding(t, 1)
	s := w.first(t)
	if _, err := w.s.IntendMerge(t.Context(), s.Repo, s.ID, s.Members, w.g.main); err != nil {
		t.Fatal(err)
	}
	main := w.g.main
	w.g.main = "release-tip"
	w.g.pulls[1].base = "release"
	commit := w.g.apply(1)
	w.g.main = main
	w.step(t)
	rows, err := w.s.Merges(t.Context(), s.Repo, s.ID)
	if err != nil || len(rows) == 0 {
		t.Fatalf("read merge journal = %v, %v", rows, err)
	}
	for _, row := range rows {
		if !row.ConfirmedAt.IsZero() {
			t.Fatalf("confirmed %s as a landing on main although it was squashed into release", commit)
		}
	}
}

func TestALandingRecoversAStoredSquashReplyWithoutThePullRequest(t *testing.T) {
	w := newWaitingLanding(t, 2)
	s := w.first(t)
	checks := map[int][]mergebot.GroupTargetCheck{1: {}, 2: {}}
	if bound, changed, err := w.s.BindLandingTargetChecks(t.Context(), s, s.Pushes[0].N, checks, true); err != nil || !bound || len(changed) != 0 {
		t.Fatalf("bind the tested target checks: bound=%v changed=%v err=%v", bound, changed, err)
	}
	id, err := w.s.IntendMerge(t.Context(), s.Repo, s.ID, s.Members[:1], w.g.main)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.s.PostedSuccess(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	w.g.pushMain()
	parent := w.g.main
	commit := w.g.apply(1)
	squash := w.g.commits[commit]
	squash.Message += "\n\n" + mergebot.LandMessageForTest(s, s.Members[0], false)
	w.g.commits[commit] = squash
	if err := w.s.RecordDirectMerge(t.Context(), id, commit); err != nil {
		t.Fatal(err)
	}
	delete(w.g.pulls, 1)
	w.b.StagingGitHub = changeHook{landingGitHub: w.g, onChanges: func(number int) error {
		if number != 1 {
			return nil
		}
		rows, err := w.s.Merges(t.Context(), s.Repo, s.ID)
		if err != nil || len(rows) == 0 || rows[0].ConfirmedAt.IsZero() {
			t.Errorf("recovery tried to reread changed files before confirming the stored squash: %v, %v", rows, err)
		}
		return errors.New("the pull request endpoint is down")
	}}
	w.g.pushMain()
	mergebot.RestartForTest(w.b)
	w.landSteps(t, w.g, 3)
	if !landed(t, w.stagingRig) || !slices.Equal(w.g.applied, []int{1, 2}) {
		t.Fatalf("landing did not resume past the stored squash reply: merges=%v\n%s", w.g.applied, w.logs.String())
	}
	rows, err := w.s.Merges(t.Context(), s.Repo, s.ID)
	if err != nil || len(rows) != 2 || rows[0].ConfirmedAt.IsZero() || rows[0].Layers[0].Commit != commit || rows[0].Layers[0].Parent != parent {
		t.Fatalf("journal = %+v, %v; want the confirmed reply %s on %s", rows, err, commit, parent)
	}
}

func TestMergeBotLandsDirectEachMemberPinnedToItsTestedHead(t *testing.T) {
	r, g := newLandingRig(t)
	if push := r.first(t).Pushes[0]; push.Run != 0 {
		t.Fatalf("build-service push carries GitHub run %d", push.Run)
	}
	r.landSteps(t, g, 4)
	want := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
	if got := g.merges(); !slices.Equal(got, want) {
		t.Fatalf("merges = %v, want %v", got, want)
	}
	if !landed(t, r) || g.commits[g.main].Tree != "tree" {
		t.Fatalf("landing did not finish on the tested tree: staging=%+v main tree=%s calls=%v logs=%s", r.first(t), g.commits[g.main].Tree, g.calls, r.logs.String())
	}
	r.step(t)
	if got := g.merges(); !slices.Equal(got, want) {
		t.Fatalf("a landed staging merged again: %v", got)
	}
}

// A direct build-service landing names the accepted build run and the member's tested head.
func TestMergeBotLandsDirectWithTheTrainsTrailers(t *testing.T) {
	r, g := newLandingRig(t)
	staging := r.first(t)
	if len(staging.Pushes) != 1 || staging.Pushes[0].Run != 0 {
		t.Fatalf("want one build-service push without a GitHub run, got %+v", staging.Pushes)
	}
	run := fmt.Sprintf("build:%s/%d", staging.ID, staging.Pushes[0].N)
	r.landSteps(t, g, 4)
	var want []string
	for n := 1; n <= 4; n++ {
		want = append(want, fmt.Sprintf("Train-Run: %s\nTrain-Member: #%d head-%d", run, n, n))
	}
	if !slices.Equal(g.messages, want) {
		t.Fatalf("squash messages = %q, want %q", g.messages, want)
	}
	if lines := logLines(r.logs.String(), noTrailers); len(lines) != 0 {
		t.Fatalf("squashes with trailers were reported as missing them: %v", lines)
	}
}

// A legacy GitHub staging names the Actions run of its last tested push.
// A last push without an Actions run supplies no legacy trailer.
func TestMergeBotLandMessageNamesTheLastRunAndTheTestedHead(t *testing.T) {
	head := strings.Repeat("ab", 20)
	member := mergebot.Member{Number: 12319, Head: head}
	s := mergebot.Staging{Members: []mergebot.Member{member}, Pushes: []mergebot.StagingPush{
		{N: 1, Reason: mergebot.PushFirst, Run: 51114548132},
		{N: 2, Reason: mergebot.PushRetry, Run: 51114600000},
	}}
	want := "Train-Run: 51114600000\nTrain-Member: #12319 " + head
	if got := mergebot.LandMessageForTest(s, member, false); got != want {
		t.Fatalf("message = %q, want %q", got, want)
	}
	s.Pushes = append(s.Pushes, mergebot.StagingPush{N: 3, Reason: mergebot.PushRunsAgain})
	if got := mergebot.LandMessageForTest(s, member, false); got != "" {
		t.Fatalf("a last push with no run found gave %q, want no message", got)
	}
}

// Git reads the numeric legacy run and the prefixed build journal identity as distinct values.
func TestMergeBotLandMessageIsWhatGitReadsAsTheTwoTrailers(t *testing.T) {
	head := strings.Repeat("0a", 20)
	member := mergebot.Member{Number: 7, Head: head}
	id := uuid.MustParse("01940000-0000-7000-8000-000000000001")
	for _, row := range []struct {
		tester, run string
		pushes      []mergebot.StagingPush
	}{
		{mergebot.TesterGitHub, "41", []mergebot.StagingPush{{N: 1, Run: 41}}},
		{mergebot.TesterBuild, "build:01940000-0000-7000-8000-000000000001/2", []mergebot.StagingPush{{N: 1}, {N: 2}}},
	} {
		t.Run(row.tester, func(t *testing.T) {
			s := mergebot.Staging{ID: id, Tester: row.tester, Members: []mergebot.Member{member}, Pushes: row.pushes}
			cmd := exec.Command("git", "interpret-trailers", "--parse", "--no-divider")
			cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
			cmd.Stdin = strings.NewReader("A change (#7)\n\n" + mergebot.LandMessageForTest(s, member, false))
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("git interpret-trailers: %v", err)
			}
			if want := "Train-Run: " + row.run + "\nTrain-Member: #7 " + head + "\n"; string(out) != want {
				t.Fatalf("git reads the trailers %q, want %q", out, want)
			}
		})
	}
}

// An urgent member's message ends with the release lane line, which release.yaml reads only as the
// last line of the squash commit's message, to run the push beside the build under way. The bot
// writes the whole body, so no pull request text follows that line, and git still reads all three
// lines as trailers. A last push without a run supplies no Train trailers, so the release lane line
// is the whole message.
func TestMergeBotLandMessageOfAnUrgentReleaseEndsWithTheReleaseLane(t *testing.T) {
	head := strings.Repeat("0b", 20)
	member := mergebot.Member{Number: 7, Head: head}
	s := mergebot.Staging{Members: []mergebot.Member{member}, Pushes: []mergebot.StagingPush{{N: 1, Reason: mergebot.PushFirst, Run: 41}}}
	got := mergebot.LandMessageForTest(s, member, true)
	if want := "Train-Run: 41\nTrain-Member: #7 " + head + "\nRelease-Lane: urgent"; got != want {
		t.Fatalf("message = %q, want %q", got, want)
	}
	if plain := mergebot.LandMessageForTest(s, member, false); !strings.HasPrefix(got, plain+"\n") {
		t.Fatalf("the urgent message %q does not start with the train's trailers %q", got, plain)
	}
	cmd := exec.Command("git", "interpret-trailers", "--parse", "--no-divider")
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	cmd.Stdin = strings.NewReader("A change (#7)\n\n" + got)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git interpret-trailers: %v", err)
	}
	if want := got + "\n"; string(out) != want {
		t.Fatalf("git reads the trailers %q, want %q", out, want)
	}
	s.Pushes = append(s.Pushes, mergebot.StagingPush{N: 2, Reason: mergebot.PushRunsAgain})
	if got, want := mergebot.LandMessageForTest(s, member, true), "Release-Lane: urgent"; got != want {
		t.Fatalf("an urgent member whose last push has no run gave %q, want %q", got, want)
	}
}

// A member whose pull request has the label urgent-release, in any capitals, lands with the release
// lane line after the train's trailers. The other members land as before, and the confirmation of
// each squash reads its trailers as valid.
func TestMergeBotLandsAnUrgentReleaseMemberWithTheReleaseLane(t *testing.T) {
	r, g := newLandingRig(t)
	staging := r.first(t)
	if len(staging.Pushes) != 1 || staging.Pushes[0].Run != 0 {
		t.Fatalf("control: want one build-service push without a GitHub run, got %+v", staging.Pushes)
	}
	run := fmt.Sprintf("build:%s/%d", staging.ID, staging.Pushes[0].N)
	i := slices.IndexFunc(r.readiness.Snapshot.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 2 })
	r.readiness.Snapshot.PullRequests[i].Labels = append(r.readiness.Snapshot.PullRequests[i].Labels, "Urgent-Release")
	r.landSteps(t, g, 4)
	var want []string
	for n := 1; n <= 4; n++ {
		message := fmt.Sprintf("Train-Run: %s\nTrain-Member: #%d head-%d", run, n, n)
		if n == 2 {
			message += "\nRelease-Lane: urgent"
		}
		want = append(want, message)
	}
	if !slices.Equal(g.messages, want) || !landed(t, r) {
		t.Fatalf("squash messages = %q, want %q; staging=%+v failure=%q", g.messages, want, r.first(t), landingFailure(t, r))
	}
	if lines := logLines(r.logs.String(), noTrailers); len(lines) != 0 {
		t.Fatalf("squashes with valid trailers were refused: %v", lines)
	}
}

func logLines(logs string, parts ...string) []string {
	var lines []string
	for line := range strings.SplitSeq(logs, "\n") {
		if !slices.ContainsFunc(parts, func(p string) bool { return !strings.Contains(line, p) }) {
			lines = append(lines, line)
		}
	}
	return lines
}

const noTrailers = "has invalid Train-Run or Train-Member trailers"

// A found squash with a malformed Train footer cannot use the same recovery path as a squash without Train trailers.
func TestMergeBotLandsDirectSayingWhichMergesCarryNoTrailers(t *testing.T) {
	t.Run("auto-merge with a malformed trailer", func(t *testing.T) {
		r, g := newLandingRig(t)
		staging := r.first(t)
		run := fmt.Sprintf("build:%s/%d", staging.ID, staging.Pushes[0].N)
		g.autoMerge[2] = true
		g.onMerge = func() {
			if g.pulls[2].mergeCommit != g.main {
				return
			}
			commit := g.commits[g.main]
			commit.Message += "\n\nTrain-Run: wrong-run"
			g.commits[g.main] = commit
		}
		r.landSteps(t, g, 3)
		failure := landingFailure(t, r)
		if landed(t, r) || !slices.Contains(g.calls, "auto-merge #2") ||
			!strings.Contains(failure, "#2's squash "+g.pulls[2].mergeCommit+" "+noTrailers+" for run "+run) {
			t.Fatalf("auto-merge with a malformed footer was not refused: failure=%q calls=%v", failure, g.calls)
		}
	})
	t.Run("answer lost", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.lose[1] = true
		r.step(t)
		r.landSteps(t, g, 3)
		if !landed(t, r) {
			t.Fatalf("the lost answer did not land: staging=%+v calls=%v", r.first(t), g.calls)
		}
		if lines := logLines(r.logs.String(), noTrailers); len(lines) != 0 {
			t.Fatalf("a merge that carries its trailers was logged as carrying none: %v", lines)
		}
	})
}

func TestMergeBotLandsDirectSayingASquashHasAMalformedRunTrailer(t *testing.T) {
	r, g := newLandingRig(t)
	g.onMerge = func() {
		if g.applied[len(g.applied)-1] == 2 {
			commit := g.commits[g.main]
			commit.Message = "Pull request 2\n\nTrain-Run: build:invalid/0\nTrain-Member: #2 head-2"
			g.commits[g.main] = commit
		}
	}
	r.landSteps(t, g, 2)
	failure := landingFailure(t, r)
	if landed(t, r) || !strings.Contains(failure, "#2's squash "+g.pulls[2].mergeCommit+" "+noTrailers) || g.pulls[3].merged {
		t.Fatalf("the malformed run trailer did not stop landing: failure=%q calls=%v", failure, g.calls)
	}
}

func TestMergeBotLandsDirectAfterPeerReadRecovers(t *testing.T) {
	r, g := newLandingRig(t)
	original := r.readiness.Evaluation
	r.readiness.Evaluation.Admissions = slices.DeleteFunc(slices.Clone(original.Admissions), func(a mergewindow.Admission) bool {
		return a.Number == 2
	})
	r.readiness.Evaluation.Heads = []mergewindow.HeadVerdict{{
		Head: "head-2",
		PullRequests: []mergewindow.PullRequestVerdict{{
			Number: 2, Kind: mergewindow.NotJudged, PeerReadUntil: time.Now().Add(mergewindow.GitHubReadBound),
		}},
	}}
	r.step(t)
	if st := r.first(t); len(g.posts())+len(g.merges()) != 0 || !st.EndedAt.IsZero() || landingFailure(t, r) != "" {
		t.Fatalf("pending read wrote to GitHub or ended the staging: calls=%v staging=%+v", g.calls, st)
	}
	r.readiness.Evaluation = original
	r.landSteps(t, g, 4)
	if len(g.merges()) != len(r.group.Members) || !landed(t, r) {
		t.Fatalf("the recovered verdict did not release the tested group: calls=%v staging=%+v", g.calls, r.first(t))
	}
}

func TestMergeBotLandsDirectAfterConflictReadRecovers(t *testing.T) {
	r, g := newLandingRig(t)
	started := r.first(t)
	if started.Verdict != mergebot.StagingPassed || len(started.Pushes) != 1 {
		t.Fatalf("fixture did not reach landing with a tested run: %+v", started)
	}
	original := r.readiness.Evaluation
	r.readiness.Evaluation.Admissions = slices.DeleteFunc(slices.Clone(original.Admissions), func(a mergewindow.Admission) bool {
		return a.Number == 2
	})
	r.readiness.Evaluation.Heads = []mergewindow.HeadVerdict{{
		Head: "head-2",
		PullRequests: []mergewindow.PullRequestVerdict{{
			Number: 2, Kind: mergewindow.NotJudged, ConflictReadPending: true,
		}},
	}}
	r.step(t)
	if st := r.first(t); len(g.posts())+len(g.merges()) != 0 || !st.EndedAt.IsZero() || landingFailure(t, r) != "" || len(departures(t, r, started.ID)) != 0 {
		t.Fatalf("pending conflict wrote to GitHub or ended the tested staging: calls=%v staging=%+v", g.calls, st)
	}
	r.readiness.Evaluation = original
	r.landSteps(t, g, 4)
	ended := r.first(t)
	if len(g.merges()) != len(r.group.Members) || !landed(t, r) || ended.ID != started.ID || len(ended.Pushes) != 1 || ended.Pushes[0].Run != started.Pushes[0].Run {
		t.Fatalf("recovered conflict answer did not release the original staging and run: calls=%v staging=%+v", g.calls, ended)
	}
}

func TestMergeBotLandsDirectNothingBeforeTheStagingPasses(t *testing.T) {
	r := newStagingRig(t)
	g := wireLandingGitHub(r)
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	r.g.mu.Lock()
	for run := int64(100); run <= 3000; run += 100 {
		r.g.jobs[run] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, HeadSHA: "sha", Status: "in_progress"}}
	}
	r.g.mu.Unlock()
	for range 3 {
		r.step(t)
	}
	if s := r.first(t); s.Verdict != "" || len(g.calls) != 0 {
		t.Fatalf("a staging whose run has not passed reached GitHub: staging=%+v calls=%v", s, g.calls)
	}
}

func TestMergeBotLandsDirectWaitsForTheBuildTester(t *testing.T) {
	r, g := newLandingRig(t)
	staging := r.first(t)
	tester := r.b.BuildTester
	r.b.BuildTester = nil
	r.step(t)
	if len(g.calls) != 0 || !r.first(t).EndedAt.IsZero() {
		t.Fatalf("a staging whose build tester is unavailable reached GitHub: calls=%v staging=%+v", g.calls, r.first(t))
	}
	r.b.BuildTester = tester
	r.landSteps(t, g, 4)
	intents, err := r.s.MainBuildIntents(t.Context(), stagingRepo, staging.ID)
	if err != nil || !landed(t, r) || len(intents) != 1 || intents[0].MainCommit != g.main {
		t.Fatalf("the recovered landing did not queue the exact main build: landed=%t main=%s intents=%+v err=%v",
			landed(t, r), g.main, intents, err)
	}
}

func TestMergeBotLandsDirectOnAMainThatMovedToTheBaseTree(t *testing.T) {
	r, g := newLandingRig(t)
	g.commits["same-tree"] = mergebot.Commit{Tree: "base-tree", Parents: []string{"base"}}
	g.main = "same-tree"
	r.step(t)
	if len(g.merges()) != 0 || landingFailure(t, r) != "" {
		t.Fatalf("a same-tree base move must wait for a fresh observation: calls=%v failure=%q", g.calls, landingFailure(t, r))
	}
	r.landSteps(t, g, 4)
	if first := g.commits["squash-1-of-1"]; len(g.merges()) != len(r.group.Members) || !landed(t, r) || len(first.Parents) != 1 || first.Parents[0] != "same-tree" {
		t.Fatalf("main at the base tree: merges=%v staging=%+v failure=%q", g.merges(), r.first(t), landingFailure(t, r))
	}
}

func TestMergeBotLandsDirectNothingFromADiscardedStaging(t *testing.T) {
	r, g := newLandingRig(t)
	if err := r.s.FailLanding(t.Context(), stagingRepo, r.first(t).ID, "stopped"); err != nil {
		t.Fatal(err)
	}
	holdNewStagings(r)
	r.step(t)
	r.step(t)
	if len(g.merges()) != 0 || landed(t, r) || r.first(t).EndedAt.IsZero() {
		t.Fatalf("a discarded staging landed: merges=%v staging=%+v", g.merges(), r.first(t))
	}
}

// GitHub knows of a title edit before the window reads the failed check. Its refusal ends nothing, and
// at the window's next read the member leaves before a second call, and the others merge.
func TestMergeBotReadyStopsOnATitleEdit(t *testing.T) {
	r, g := newLandingRig(t)
	r.step(t)
	g.editTitle(2)
	r.landSteps(t, g, 1)
	if failure := landingFailure(t, r); failure != "" || g.check("head-2") != "failure" || !strings.Contains(g.text("head-2"), `"pr-title" is failing`) {
		t.Fatalf("after the refusal: failure=%q head-2 %q %q", failure, g.check("head-2"), g.text("head-2"))
	}
	pulls := r.readiness.Snapshot.PullRequests
	edited := *pulls[1].GitHubReadiness
	checks := *edited.HeadChecks
	checks.Contexts = slices.Clone(checks.Contexts)
	checks.Contexts[0].Conclusion = "FAILURE"
	edited.HeadChecks = &checks
	pulls[1].GitHubReadiness = &edited
	r.landSteps(t, g, 2)
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}) || !landed(t, r) {
		t.Fatalf("merges = %v, landed %t; want #2 refused once and every other member merged\n%s", got, landed(t, r), r.logs.String())
	}
	if left := departures(t, r, r.first(t).ID); len(left) != 1 || !strings.HasPrefix(left[2].test, "member #2 is not ready: ") || g.check("head-2") != "failure" {
		t.Fatalf("left %+v, head-2 %q; want #2 alone, not ready", left, g.check("head-2"))
	}
}

func TestMergeBotLandsDirectCountingAMergeAlreadyDoneAsItsOwn(t *testing.T) {
	t.Run("answer lost", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.lose[1] = true
		r.step(t)
		r.landSteps(t, g, 3)
		want := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
		if got := g.merges(); !slices.Equal(got, want) || !landed(t, r) {
			t.Fatalf("lost answer: merges=%v want %v staging=%+v failure=%q logs=%s", got, want, r.first(t), landingFailure(t, r), r.logs.String())
		}
	})
	t.Run("merged at another head", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.lose[1] = true
		r.step(t)
		g.pulls[1].head = "pushed-before-the-merge"
		r.step(t)
		if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) || landed(t, r) || landingFailure(t, r) == "" {
			t.Fatalf("merged at another head: merges=%v staging=%+v failure=%q", got, r.first(t), landingFailure(t, r))
		}
	})
	for _, tc := range []string{"merged onto another parent", "main moved past the merge"} {
		t.Run(tc, func(t *testing.T) {
			r, g := newLandingRig(t)
			g.lose[1] = true
			r.step(t)
			switch tc {
			case "merged onto another parent":
				g.mu.Lock()
				squash := g.commits["squash-1-of-1"]
				squash.Parents = []string{"another-parent"}
				g.commits["squash-1-of-1"] = squash
				g.mu.Unlock()
			case "main moved past the merge":
				g.pushMain()
			}
			r.landSteps(t, g, 4)
			want := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
			if got := g.merges(); !slices.Equal(got, want) || !landed(t, r) || landingFailure(t, r) != "" {
				t.Fatalf("%s: merges=%v want %v staging=%+v failure=%q", tc, got, want, r.first(t), landingFailure(t, r))
			}
		})
	}
}

func TestMergeBotLandsDirectCountingAnAutoMergeOnItsPostAsItsOwn(t *testing.T) {
	t.Run("main at the auto-merge", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.autoMerge[2] = true
		r.landSteps(t, g, 5)
		want := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
		if got := g.merges(); !slices.Equal(got, want) || !landed(t, r) ||
			landingFailure(t, r) != "" || !slices.Contains(g.calls, "auto-merge #2") {
			t.Fatalf("auto-merge: merges=%v want %v staging=%+v failure=%q calls=%v", got, want, r.first(t), landingFailure(t, r), g.calls)
		}
		actions, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
		if err != nil || len(actions) != 4 || actions[1].Action != mergebot.MergeFoundDone ||
			actions[1].ConfirmedAt.IsZero() || actions[1].Layers[0].Commit != g.pulls[2].mergeCommit {
			t.Fatalf("auto-merge was not confirmed from the tested head and parent: actions=%+v err=%v", actions, err)
		}
	})
	t.Run("main moved past the auto-merge", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.autoMerge[2] = true
		g.onMerge = func() {
			if g.applied[len(g.applied)-1] == 2 {
				g.commitN++
				sha := fmt.Sprintf("outside-%d", g.commitN)
				g.commits[sha] = mergebot.Commit{Tree: "outside", Parents: []string{g.main}}
				g.main = sha
			}
		}
		r.landSteps(t, g, 6)
		want := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
		if got := g.merges(); !slices.Equal(got, want) || !landed(t, r) || landingFailure(t, r) != "" {
			t.Fatalf("auto-merge then a push: merges=%v want %v staging=%+v failure=%q", got, want, r.first(t), landingFailure(t, r))
		}
		actions, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
		if err != nil || len(actions) != 4 || actions[1].Action != mergebot.MergeFoundDone || actions[1].ConfirmedAt.IsZero() {
			t.Fatalf("the auto-merge was not counted as found done: actions=%+v err=%v", actions, err)
		}
	})
}

func TestMergeBotRetriesUnconfirmedSquashesWhenGitReturns(t *testing.T) {
	for _, tc := range []struct {
		name, git  string
		stack      bool
		applied    []int
		firstMerge string
	}{
		{name: "missing_git", applied: []int{1}, firstMerge: "merge #1 head-1"},
		{name: "failing_git", git: "#!/bin/sh\nexit 19\n", applied: []int{1}, firstMerge: "merge #1 head-1"},
		{name: "lost_stack_reply_with_missing_git", stack: true, applied: []int{1, 2}, firstMerge: "merge-async #2 head-2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stack []int
			if tc.stack {
				stack = []int{1, 2}
			}
			r, g := newLandingRig(t, stack...)
			g.loseStack = tc.stack
			staging, path := r.first(t), os.Getenv("PATH")
			dir := t.TempDir()
			if tc.git != "" {
				if err := os.WriteFile(filepath.Join(dir, "git"), []byte(tc.git), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", dir)
			r.step(t)
			rows, err := r.s.Merges(t.Context(), stagingRepo, staging.ID)
			if err != nil || len(rows) != 1 || !rows[0].ConfirmedAt.IsZero() || rows[0].Refused != "" ||
				rows[0].Action != mergebot.MergeSuccessPosted || !slices.Equal(g.applied, tc.applied) ||
				!slices.Equal(g.merges(), []string{tc.firstMerge}) || landingFailure(t, r) != "" ||
				!r.first(t).EndedAt.IsZero() || !strings.Contains(r.logs.String(), "git interpret-trailers") {
				t.Fatalf("unable to read Git should leave the squash unconfirmed for retry: rows=%+v err=%v applied=%v failure=%q calls=%v logs=%s",
					rows, err, g.applied, landingFailure(t, r), g.calls, r.logs.String())
			}
			t.Setenv("PATH", path)
			r.landSteps(t, g, 4-len(tc.applied))
			if !landed(t, r) || !slices.Equal(g.applied, []int{1, 2, 3, 4}) || landingFailure(t, r) != "" {
				t.Fatalf("landing did not resume after Git returned: staging=%+v failure=%q calls=%v", r.first(t), landingFailure(t, r), g.calls)
			}
		})
	}
}

func TestMergeBotCountsAStackFoundDoneWithoutTrainTrailers(t *testing.T) {
	r, g := newLandingRig(t, 1, 2)
	g.loseStack = true
	g.stackMessage = func(int, string) string { return "" }
	r.landSteps(t, g, 3)
	rows, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
	if !landed(t, r) || err != nil || len(rows) != 3 || rows[0].Action != mergebot.MergeFoundDone ||
		rows[0].ConfirmedAt.IsZero() || rows[0].Layers[0].Commit != "squash-1-of-1" || rows[0].Layers[1].Commit != "squash-2-of-2" {
		t.Fatalf("stack squashes at the tested heads and expected parents were not confirmed: rows=%+v err=%v failure=%q calls=%v",
			rows, err, landingFailure(t, r), g.calls)
	}
}

func TestMergeBotLandsDirectCheckingMainsTreeAfterTheLastMerge(t *testing.T) {
	r, g := newLandingRig(t)
	g.wrongTree = true
	r.landSteps(t, g, 4)
	holdNewStagings(r)
	r.step(t)
	if len(g.merges()) != len(r.group.Members) || !landed(t, r) || !strings.Contains(r.logs.String(), "another-tree") {
		t.Fatalf("an untested tree on main was not reported, or stopped the landing: merges=%v staging=%+v logs=%s", g.merges(), r.first(t), r.logs.String())
	}
	requireActualMainIntent(t, r, g, g.main)
}

func TestMergeBotRunsMainAfterItsLastSquashUsesAnUnexpectedParent(t *testing.T) {
	r, g := newLandingRig(t)
	r.b.BuildTester, _ = mergebot.NewBuildLandingRigForTest(t, r.s, nil, "//pkg:core_test")
	const outside = "outside-last-parent"
	last := r.group.Members[len(r.group.Members)-1]
	g.onPost = func(post githubapp.CheckRunPost) {
		if post.HeadSHA == last.Head && post.Conclusion == "success" {
			g.commits[outside] = mergebot.Commit{Tree: "outside-tree", Parents: []string{g.main}}
			g.main = outside
		}
	}
	r.landSteps(t, g, 4)
	if g.main == outside || !landed(t, r) || landingFailure(t, r) != "" {
		t.Fatalf("main moved under the last merge: tip=%s verdict=%s failure=%s", g.main, r.first(t).Verdict, landingFailure(t, r))
	}
	if lines := logLines(r.logs.String(), "main moved under a squash", "number=4"); len(lines) != 1 {
		t.Fatalf("want one line that says main moved under #4's squash:\n%s", r.logs.String())
	}
	intent := requireActualMainIntent(t, r, g, g.main)
	if intent.MainBase != outside {
		t.Fatalf("the main build uses %q instead of the squash's actual parent %q", intent.MainBase, outside)
	}
	requireSubmittedMainPlan(t, r, intent)
}

func TestMergeBotDoesNotHoldTheStagingSlotForAnUnboundMainIntent(t *testing.T) {
	for _, tc := range []struct {
		name string
		want string
	}{
		{name: "confirmed before intent metadata existed", want: "could not be closed after its confirmed merge"},
		{name: "direct response was not a squash", want: "is not a squash"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, g := newLandingRig(t)
			first := r.first(t)
			last := r.group.Members[len(r.group.Members)-1]
			if tc.name == "direct response was not a squash" {
				g.onMerge = func() {
					if len(g.applied) == g.members {
						commit := g.commits[g.main]
						commit.Parents = append(commit.Parents, "another-parent")
						g.commits[g.main] = commit
					}
				}
			} else {
				g.lose[last.Number] = true
				r.landSteps(t, g, 4)
				tag, err := r.p.Exec(t.Context(), `update merge_bot_merges
					set action='found_done', confirmed_at=clock_timestamp(),
						layers=jsonb_set(layers,'{0,commit}',to_jsonb($4::text))
					where repo=$1 and staging=$2 and layers->0->>'head'=$3 and confirmed_at is null`,
					stagingRepo, first.ID, last.Head, g.pulls[last.Number].mergeCommit)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("the legacy final merge fixture updated %d rows: %v", tag.RowsAffected(), err)
				}
			}
			if tc.name == "direct response was not a squash" {
				r.landSteps(t, g, 4)
			} else {
				r.step(t)
			}
			activeStaging, _, active, err := r.s.InFlightStaging(t.Context(), stagingRepo)
			if err != nil || active && activeStaging.ID == first.ID ||
				!strings.Contains(landingFailure(t, r), tc.want) || landed(t, r) {
				t.Fatalf("an unbound merge did not release the staging slot as failed: active=%t error=%v failure=%s",
					active, err, landingFailure(t, r))
			}
			if intents, err := r.s.MainBuildIntents(t.Context(), stagingRepo, first.ID); err != nil || len(intents) != 0 {
				t.Fatalf("an unbound merge produced main intents %+v, %v", intents, err)
			}
		})
	}
}

func requireActualMainIntent(t *testing.T, r *stagingRig, g *landingGitHub, sha string) mergebot.BuildEvent {
	t.Helper()
	staging := r.first(t)
	commit := g.commits[sha]
	if len(commit.Parents) != 1 {
		t.Fatalf("fixture did not produce a squash at %s", sha)
	}
	intents, err := r.s.MainBuildIntents(t.Context(), stagingRepo, staging.ID)
	if err != nil || len(intents) != 1 || intents[0].MainCommit != sha ||
		intents[0].MainBase != commit.Parents[0] || intents[0].MainTree != commit.Tree {
		t.Fatalf("main intents = %+v, %v; want actual squash %s, tree %s, parent %s", intents, err, sha, commit.Tree, commit.Parents[0])
	}
	return intents[0]
}

func TestMergeBotLandsDirectAStackWithOneMergeAsyncOnTheTopLayer(t *testing.T) {
	r, g := newLandingRig(t, 2, 3)
	g.pending = 1
	r.step(t)
	want := []string{"read main", "post #1 head-1 success", "merge #1 head-1", "read main"}
	if !slices.Equal(g.calls, want) || landed(t, r) {
		t.Fatalf("first step calls =\n%s\nwant\n%s", strings.Join(g.calls, "\n"), strings.Join(want, "\n"))
	}
	r.landSteps(t, g, 1)
	want = append(want, "read main", "post #2 head-2 success", "post #3 head-3 success", "merge-async #3 head-3")
	if !slices.Equal(g.calls, want) || landed(t, r) {
		t.Fatalf("stack request calls = %v, want %v", g.calls, want)
	}
	r.step(t)
	r.landSteps(t, g, 1)
	wantMerges := []string{"merge #1 head-1", "merge-async #3 head-3", "merge #4 head-4"}
	if got := g.merges(); !slices.Equal(got, wantMerges) || !landed(t, r) {
		t.Fatalf("merges=%v want %v staging=%+v failure=%q calls=%v", got, wantMerges, r.first(t), landingFailure(t, r), g.calls)
	}
}

func TestMergeBotReadsOnlyTheAcceptedRunAndTestedMember(t *testing.T) {
	const build = "build:01940000-0000-7000-8000-000000000001/2"
	const prefix = "A change\n\nTrain-Run: "
	const members = "\nTrain-Member: #2 head-2\nTrain-Member: #3 head-3"
	member := mergebot.Member{Number: 3, Head: "head-3"}
	stack := []mergebot.Member{{Number: 2, Head: "head-2"}, member}
	for _, row := range []struct {
		name, message, run string
		members            []mergebot.Member
		want               bool
	}{
		{"legacy run", prefix + "41\nTrain-Member: #3 head-3", "41", stack[1:], true},
		{"empty_message", "", "41", stack[1:], false},
		{"dash_title", "--- Fix things (#3)\n\nTrain-Run: 41\nTrain-Member: #3 head-3", "41", stack[1:], true},
		{"extra_member_after_divider", "Fix things (#3)\n\nTrain-Run: 41\nTrain-Member: #3 head-3\n---\nTrain-Member: #9 head-9\nSigned-off-by: Fixture Coworker <coworker@example.invalid>", "41", stack[1:], false},
		{"unknown_train_trailer", prefix + "41\nTrain-Member: #3 head-3\nTrain-Extra: not part of this train", "41", stack[1:], false},
		{"stack members", prefix + build + members, build, stack, true},
		{"stack_with_signoff", prefix + build + members + "\nSigned-off-by: Fixture Coworker <coworker@example.invalid>", build, stack, true},
		{"signoff_with_an_extra_train_member", prefix + build + members + "\nSigned-off-by: Fixture Coworker <coworker@example.invalid>\nTrain-Member: #4 head-4", build, stack, false},
		{"prose in footer", prefix + build + members + "\nThis is part of the commit body.", build, stack, false},
		{"prose only", "A change\n\nI copied Train-Run: " + build + " and Train-Member: #3 head-3.", build, stack, false},
		{"duplicate run", prefix + build + members + "\nTrain-Run: " + build, build, stack, false},
		{"malformed build run", prefix + "build:invalid/0" + members, build, stack, false},
		{"wrong build push", prefix + "build:01940000-0000-7000-8000-000000000001/3" + members, build, stack, false},
		{"malformed numeric run", prefix + "41x\nTrain-Member: #3 head-3", "41", stack[1:], false},
		{"missing member", prefix + build + "\nTrain-Member: #2 head-2", build, stack, false},
		{"wrong head", prefix + build + "\nTrain-Member: #2 head-2\nTrain-Member: #3 other-head", build, stack, false},
		{"repeated member", prefix + build + members + "\nTrain-Member: #3 other-head", build, stack, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := mergebot.HasLandTrailersForTest(t.Context(), row.message, row.run, row.members...)
			if err != nil {
				t.Fatal(err)
			}
			if got != row.want {
				t.Fatalf("accepted %q for %+v with run %q = %t, want %t", row.message, row.members, row.run, got, row.want)
			}
		})
	}
}

func TestMergeBotLandTrailersAgreeWithGit(t *testing.T) {
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "trailer.separators")
	t.Setenv("GIT_CONFIG_VALUE_0", ";")
	dir := t.TempDir()
	const run = "build:01940000-0000-7000-8000-000000000001/2"
	const wantTrain = "train-run: " + run + "\ntrain-member: #2 head-2\ntrain-member: #3 head-3\n"
	const runLine = "Train-Run: " + run
	const member2 = "Train-Member: #2 head-2"
	const member3 = "Train-Member: #3 head-3"
	const signoff = "Signed-off-by: Fixture Person <person@example.invalid>"
	members := []mergebot.Member{{Number: 2, Head: "head-2"}, {Number: 3, Head: "head-3"}}
	type input struct {
		name, text string
	}
	corpus := []input{
		{"trailers only", "A change\n\n" + strings.Join([]string{runLine, member2, member3, signoff}, "\n")},
		{"mixed recognized paragraph", "A change\n\nA short explanation.\n" + strings.Join([]string{runLine, member2, member3, signoff}, "\n")},
	}
	footers := [][]string{
		{runLine, member2, member3},
		{runLine, member2, member3, signoff},
		{runLine, member3, member2, signoff},
		{runLine, member2, member3, member3, signoff},
		{member2, runLine, member2, member3, signoff},
		{runLine, member2, signoff},
		{runLine, "train-member : #2 head-2", member3, signoff},
		{runLine, "Train-Member: #2", " head-2", member3, signoff},
	}
	for _, footer := range footers {
		corpus = append(corpus, input{"without blank before footer", "Title\n" + strings.Join(footer, "\n")})
		for _, line := range []string{"Explanation.", "", "\twrapped text", "Reviewed-by: Reviewer", "# a comment", "---"} {
			for _, at := range []int{0, 2, len(footer)} {
				lines := slices.Insert(slices.Clone(footer), at, line)
				message := "Title\n\nEarlier: paragraph\n\n" + strings.Join(lines, "\n") + "\n"
				corpus = append(corpus,
					input{"LF", message},
					input{"CRLF", strings.ReplaceAll(message, "\n", "\r\n")})
			}
		}
	}
	var accepted, refused, mismatches int
	for i, item := range corpus {
		cmd := exec.CommandContext(t.Context(), "git", "interpret-trailers", "--parse", "--no-divider")
		cmd.Dir = dir
		cmd.Env = []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "LC_ALL=C"}
		cmd.Stdin = strings.NewReader(item.text)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git interpret-trailers --parse --no-divider: %v", err)
		}
		var train strings.Builder
		for line := range strings.SplitAfterSeq(string(out), "\n") {
			key, value, _ := strings.Cut(line, ":")
			if key := strings.ToLower(key); strings.HasPrefix(key, "train-") {
				train.WriteString(key + ":" + value)
			}
		}
		want := train.String() == wantTrain
		if i < 2 && !want {
			t.Fatalf("Git did not recognize the %s control: %q", item.name, out)
		}
		if want {
			accepted++
		} else {
			refused++
		}
		got, err := mergebot.HasLandTrailersForTest(t.Context(), item.text, run, members...)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			mismatches++
			if mismatches <= 5 {
				t.Errorf("case %d (%s): Dispatch accepted = %t, Git trailers %q, message %q", i, item.name, got, out, item.text)
			}
		}
	}
	t.Logf("compared %d messages against Git: %d accepted, %d refused, %d mismatches", len(corpus), accepted, refused, mismatches)
	if accepted == 0 || refused == 0 {
		t.Fatal("the corpus must exercise both accepted and refused Train trailers")
	}
}

// Both layers carry the stack's shared trailer list, even when the first response is lost.
func TestMergeBotReadsStackTrailersAfterTheirSquashesLand(t *testing.T) {
	for _, lost := range []bool{false, true} {
		t.Run(map[bool]string{false: "answered", true: "reply lost"}[lost], func(t *testing.T) {
			r, g := newLandingRig(t, 2, 3)
			staging := r.first(t)
			run := fmt.Sprintf("build:%s/%d", staging.ID, staging.Pushes[0].N)
			g.loseStack = lost
			r.landSteps(t, g, 3)
			if !landed(t, r) {
				t.Fatalf("the stack did not land: staging=%+v failure=%q calls=%v", r.first(t), landingFailure(t, r), g.calls)
			}
			logs := r.logs.String()
			if lines := logLines(logs, noTrailers); len(lines) != 0 {
				t.Fatalf("valid trailers reported missing: %v", lines)
			}
			stack := fmt.Sprintf("Train-Run: %s\nTrain-Member: #2 head-2\nTrain-Member: #3 head-3", run)
			for _, number := range []int{2, 3} {
				if message := g.commits[g.pulls[number].mergeCommit].Message; !strings.HasSuffix(message, "\n"+stack) {
					t.Fatalf("merge of #%d has message %q, want trailers %q", number, message, stack)
				}
			}
			want := []string{fmt.Sprintf("Train-Run: %s\nTrain-Member: #1 head-1", run), fmt.Sprintf("Train-Run: %s\nTrain-Member: #4 head-4", run)}
			if !slices.Equal(g.messages, want) {
				t.Fatalf("direct squash messages = %q, want %q", g.messages, want)
			}
		})
	}
}

func TestMergeBotRejectsAStackWithUnequalMemberTrailers(t *testing.T) {
	for _, fault := range []string{"missing_member", "extra_member", "extra_member_before_run", "reordered_members"} {
		t.Run(fault, func(t *testing.T) {
			r, g := newLandingRig(t, 2, 3)
			g.stackMessage = func(number int, message string) string {
				lines := strings.Split(message, "\n")
				switch fault {
				case "missing_member":
					return strings.Join([]string{lines[0], lines[number-1]}, "\n")
				case "extra_member":
					return message + "\nTrain-Member: #4 head-4"
				case "extra_member_before_run":
					return "Train-Member: #4 head-4\n" + message
				default:
					return strings.Join([]string{lines[0], lines[2], lines[1]}, "\n")
				}
			}
			r.landSteps(t, g, 3)
			if !g.pulls[2].merged || !g.pulls[3].merged {
				t.Fatalf("the stack fixture did not apply both squashes: %v", g.calls)
			}
			actions, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
			if err != nil {
				t.Fatal(err)
			}
			if g.pulls[4].merged || len(actions) != 2 || !actions[1].ConfirmedAt.IsZero() || landingFailure(t, r) == "" {
				t.Fatalf("invalid stack trailers were accepted: actions=%+v failure=%q calls=%v", actions, landingFailure(t, r), g.calls)
			}
		})
	}
}

func TestMergeBotLandsDirectNeverWithoutTheWindowLease(t *testing.T) {
	r, g := newLandingRig(t)
	r.b.WindowLease = func(context.Context, func(context.Context) error) (bool, error) { return false, nil }
	r.step(t)
	if len(g.calls) != 0 || r.first(t).Verdict != mergebot.StagingPassed || !r.first(t).EndedAt.IsZero() {
		t.Fatalf("landing ran without its lease: calls=%v staging=%+v", g.calls, r.first(t))
	}
}

func TestMergeBotLandsDirectNothingOutsideLandMode(t *testing.T) {
	for _, mode := range []string{mergebot.ModeOff, mergebot.ModePrint, mergebot.ModeStage} {
		t.Run(mode, func(t *testing.T) {
			r, g := newLandingRig(t)
			r.b.Modes[stagingRepo] = mode
			r.step(t)
			if len(g.merges()) != 0 {
				t.Fatalf("%s merged: %v", mode, g.merges())
			}
			if ended := !r.first(t).EndedAt.IsZero(); ended != (mode == mergebot.ModeStage) {
				t.Fatalf("%s: staging ended=%t", mode, ended)
			}
		})
	}
}

func TestMergeBotLandsDirectWithoutChangedOrUnreadyMembers(t *testing.T) {
	for _, kind := range []string{"moved", "closed", "merged", "missing required check"} {
		t.Run(kind, func(t *testing.T) {
			r, g := newLandingRig(t)
			switch kind {
			case "moved":
				g.pulls[1].head = "moved"
			case "closed":
				g.pulls[1].closed = true
			case "merged":
				g.pulls[1].merged, g.pulls[1].closed, g.pulls[1].mergeCommit = true, true, "someone-elses-merge"
				g.commits["someone-elses-merge"] = mergebot.Commit{Tree: "someone-elses-tree", Parents: []string{"another-parent"}}
			case "missing required check":
				o := r.readiness.Snapshot.PullRequests[0].GitHubReadiness
				o.Rules.Required = append(o.Rules.Required, "check-metadata")
				o.HeadChecks.Contexts = slices.DeleteFunc(o.HeadChecks.Contexts, func(c mergewindow.GitHubCheckEvidence) bool { return c.Name == "check-metadata" })
			}
			r.step(t)
			if kind == "merged" {
				if len(g.merges()) != 0 || g.check("head-1") == "success" || r.first(t).Verdict != mergebot.StagingNotReady {
					t.Fatalf("%s: merges=%v head-1 merge-bot=%q staging=%+v logs=%s", kind, g.merges(), g.check("head-1"), r.first(t), r.logs.String())
				}
				return
			}
			r.landSteps(t, g, 2)
			d := departures(t, r, r.first(t).ID)[1]
			if got := g.merges(); !slices.Equal(got, []string{"merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}) || g.check("head-1") == "success" ||
				!landed(t, r) || d.reason != mergebot.LeftNotReady {
				t.Fatalf("%s: merges=%v head-1 merge-bot=%q #1 departure=%+v staging=%+v logs=%s; want #1 gone and the others merged",
					kind, got, g.check("head-1"), d, r.first(t), r.logs.String())
			}
		})
	}
}

func TestMergeBotDrainMergesNothingNew(t *testing.T) {
	t.Run("before any merge", func(t *testing.T) {
		r, g := newLandingRig(t)
		r.b.Modes[stagingRepo] = mergebot.Drain("rollback-1")
		r.step(t)
		if len(g.merges()) != 0 || r.first(t).EndedAt.IsZero() || landed(t, r) {
			t.Fatalf("drain: merges=%v staging=%+v", g.merges(), r.first(t))
		}
	})
	t.Run("a stack merge running", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3)
		g.pending = 2
		r.landSteps(t, g, 2)
		r.b.Modes[stagingRepo] = mergebot.Drain("rollback-1")
		r.step(t)
		if !r.first(t).EndedAt.IsZero() {
			t.Fatalf("drain ended a landing while its stack merge ran: %+v", r.first(t))
		}
		r.step(t)
		r.step(t)
		if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge-async #3 head-3"}) || r.first(t).EndedAt.IsZero() || landed(t, r) {
			t.Fatalf("drain: merges=%v staging=%+v", got, r.first(t))
		}
	})
}
