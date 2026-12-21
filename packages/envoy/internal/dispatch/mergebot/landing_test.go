package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cireports"
	"github.com/sjawhar/envoy/internal/dispatch/citarget"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// landingGitHub stands in for GitHub as the landing reads and writes it with no merge queue: main's
// head, each commit's tree and parents, each member's pull request, the merge-bot check runs the
// App posted, and each merge the App asks for. As GitHub does (merge-queue-spike, arm a), it
// refuses a merge of a head where the App's merge-bot does not pass, and a stack merge fails unless
// it passes at every layer. Every call is recorded in order.
type landingGitHub struct {
	*stagingReads
	mu      sync.Mutex
	main    string
	commits map[string]mergebot.Commit
	pulls   map[int]*landingPull
	// stacks names each GitHub stack by its top layer: its layers, bottom first.
	stacks map[int][]int
	// checks is the conclusion of the App's last merge-bot check run on each head.
	checks   map[string]string
	calls    []string
	requests map[string]*stackRequest
	// members is how many pull requests the tested group holds: main's tree is the tested tree
	// once all of them merged, and wrongTree makes it another.
	members   int
	wrongTree bool
	applied   []int
	commitN   int
	// pending is how many reads of a stack merge answer pending before GitHub runs it.
	pending int
	// refuse answers a merge of the pull request with GitHub's refusal; fail and lose answer it
	// with an error of unknown outcome, fail before GitHub applies it and lose after.
	refuse          map[int]string
	reviewDecisions map[int]string
	fail, lose      map[int]bool
	failPostFor     map[string]bool
	// failPostAt answers a success post on the head with an error of unknown outcome.
	failPostAt map[string]bool
	// onMerge runs, holding the stand-in's lock, right after GitHub applies a merge.
	onMerge   func()
	failStack bool
	// workflows is whether each merge and stack merge, in order, asked for the workflows profile.
	workflows []bool
	// autoMerge is a pull request with GitHub's auto-merge on: GitHub merges it the moment the
	// App's merge-bot passes on its head.
	autoMerge map[int]bool
	// onPost runs, holding the stand-in's lock, before GitHub takes a check run post.
	onPost func(githubapp.CheckRunPost)
	// checkReadFail answers a read of the App's merge-bot check at the head with an error;
	// checkReads is each read, in order: the head and its answer.
	checkReadFail map[string]bool
	checkReads    []string
	// unpaged is a head whose page of the open pull request list holds no whole read of the App's
	// merge-bot check runs there, and listFail answers the list with an error.
	unpaged  map[string]bool
	listFail bool
	// prepares holds, for each merge credential the App minted (PrepareMerge), how many calls were
	// recorded before it, and prepared whether it asked for the workflows profile; failPrepare
	// answers the mint with an error.
	prepares    []int
	prepared    []bool
	failPrepare bool
	// texts is the title and summary of the App's last merge-bot check run on each head.
	texts map[string]string
}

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
	// mergedAt is when the pull request merged, as GitHub's merged_at and its squash commit's
	// committer date give it.
	mergedAt time.Time
}

type stackRequest struct {
	top    int
	reads  int
	status string
	reason string
	commit string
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

// apply makes the squash commit of number on main, as GitHub's merge does, committed when the pull
// request merges: a second after the pass for each commit main took.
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
	g.commits[sha] = mergebot.Commit{Tree: tree, Parents: []string{g.main}, CommittedAt: at}
	g.main = sha
	p := g.pulls[number]
	p.merged, p.closed, p.mergeCommit, p.mergedAt = true, true, sha, at
	return sha
}

// pushMain moves main by a push that is none of the bot's merges.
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
	p, ok := g.pulls[number]
	if !ok {
		return mergebot.PullRequestState{}, fmt.Errorf("no pull request #%d", number)
	}
	return mergebot.PullRequestState{Head: p.head, Base: p.base, Merged: p.merged, Closed: p.closed, MergedAt: p.mergedAt, MergeCommit: p.mergeCommit}, nil
}

// OpenPullRequests lists every pull request that is neither closed nor merged, by number, each at
// its head now, whether or not the window's read holds it, with the App's merge-bot check there
// unless the head is unpaged.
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

func (g *landingGitHub) BranchHead(_ context.Context, _ string, branch string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if branch != botBranch {
		return "", fmt.Errorf("read branch %q", branch)
	}
	g.record("read main")
	return g.main, nil
}

func (g *landingGitHub) Commit(_ context.Context, _ string, sha string) (mergebot.Commit, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	c, ok := g.commits[sha]
	if !ok {
		return mergebot.Commit{}, fmt.Errorf("no commit %s", sha)
	}
	return c, nil
}

func (g *landingGitHub) PostCheck(_ context.Context, _ string, post githubapp.CheckRunPost) (int64, error) {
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
	if n := g.numberOf(post.HeadSHA); post.Conclusion == "success" && g.autoMerge[n] && !g.pulls[n].merged {
		g.record("auto-merge #%d", n)
		g.apply(n)
		if g.onMerge != nil {
			g.onMerge()
		}
	}
	return int64(len(g.calls)), nil
}

// text is the title and summary of the App's last merge-bot check run on head.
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

// editTitle edits the pull request's title, its head unchanged, so that pr-title no longer passes
// at that head: GitHub refuses its merge, as it refuses any merge whose required check fails.
func (g *landingGitHub) editTitle(number int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refuse[number] = `Required status check "pr-title" is failing.`
}

// mergeOutside merges the pull request at its head as another token does, on main as it stands.
func (g *landingGitHub) mergeOutside(number int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.record("outside merge #%d", number)
	g.apply(number)
}

// posts is every check post of the calls, in order.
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

func (g *landingGitHub) SquashMerge(_ context.Context, _ string, number int, head string, workflows bool) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.record("merge #%d %s", number, head)
	g.workflows = append(g.workflows, workflows)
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
	if g.onMerge != nil {
		g.onMerge()
	}
	if g.lose[number] {
		delete(g.lose, number)
		return "", errors.New("merge outcome unknown: the answer was lost")
	}
	return sha, nil
}

func (g *landingGitHub) MergeStack(_ context.Context, _ string, top int, head string, workflows bool) (string, error) {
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
	id := fmt.Sprintf("request-%d", len(g.requests)+1)
	g.requests[id] = &stackRequest{top: top, status: mergebot.StackMergePending}
	return id, nil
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
		// GitHub evaluates the rules of every layer when the merge runs.
		r.status = mergebot.StackMergeMerged
		for _, layer := range g.stacks[top] {
			if g.checks[g.pulls[layer].head] != "success" {
				r.status, r.reason = mergebot.StackMergeFailed, `Required status check "merge-bot" was not set by the expected GitHub app.`
			}
		}
		if r.status == mergebot.StackMergeMerged {
			for _, layer := range g.stacks[top] {
				r.commit = g.apply(layer)
			}
			g.record("stack #%d merged", top)
		}
	}
	return mergebot.StackMerge{Status: r.status, Message: r.reason, Commit: r.commit}, nil
}

// merges is every merge request of the calls, in order.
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

// wireLandingGitHub wires a stand-in GitHub, main at the staging rig's base, as the landing's
// reads and writes, holding a pull request for each member of the rig's group, and the window
// lease. stacks names each GitHub stack among the members by its top layer.
func wireLandingGitHub(r *stagingRig, stacks ...[]int) *landingGitHub {
	g := &landingGitHub{stagingReads: r.g, main: "base", commits: map[string]mergebot.Commit{"base": {Tree: "base-tree"}},
		pulls: map[int]*landingPull{}, stacks: map[int][]int{}, checks: map[string]string{}, requests: map[string]*stackRequest{},
		refuse: map[int]string{}, fail: map[int]bool{}, lose: map[int]bool{}, failPostFor: map[string]bool{}, failPostAt: map[string]bool{},
		autoMerge: map[int]bool{}, checkReadFail: map[string]bool{}, unpaged: map[string]bool{}, texts: map[string]string{}}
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
	g.members = len(r.group.Members)
	r.b.StagingGitHub, r.b.Writes = g, g
	r.b.WindowLease = func(ctx context.Context, fn func(context.Context) error) (bool, error) {
		var callErr error
		ran := duty.Exclusive(ctx, slog.Default(), r.p, "merge-window", time.Time{}, 0, func(ctx context.Context) { callErr = fn(ctx) })
		return ran, callErr
	}
	return g
}

// newLandingRig is a staging rig in land mode whose group of four has passed its staging, with the
// stand-in GitHub wired as the landing's reads and writes. layers, if any, make a GitHub stack of
// the group's members of those numbers, bottom first, in a repository whose stack route is proven.
func newLandingRig(t *testing.T, layers ...int) (*stagingRig, *landingGitHub) {
	t.Helper()
	r := newStagingRig(t)
	var stacks [][]int
	if len(layers) > 1 {
		for i := range r.group.Members {
			if i > 0 && slices.Contains(layers, r.group.Members[i].Number) && slices.Contains(layers, r.group.Members[i-1].Number) {
				r.group.Members[i].Lower = r.group.Members[i-1].Number
			}
		}
		for i, n := range layers {
			pr := &r.readiness.Snapshot.PullRequests[slices.IndexFunc(r.readiness.Snapshot.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == n })]
			pr.Stack, pr.StackKnown = &mergewindow.StackPlace{Number: layers[0], Trunk: botBranch}, true
			if i > 0 {
				pr.BaseRef = fmt.Sprintf("branch-%d", layers[i-1])
			}
		}
		stacks = append(stacks, layers)
		r.b.Stacks = mergebot.Stacks{stagingRepo: true}
		r.recordGroup(t)
	}
	g := wireLandingGitHub(r, stacks...)
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	// The step that passes the staging goes on to land it; it lands nothing without the lease, so
	// each test starts from a passed staging whose landing has not begun.
	lease := r.b.WindowLease
	r.b.WindowLease = func(context.Context, func(context.Context) error) (bool, error) { return false, nil }
	r.step(t)
	r.b.WindowLease = lease
	if got := r.first(t).Verdict; got != mergebot.StagingPassed {
		t.Fatalf("staging verdict = %s", got)
	}
	if len(g.calls) != 0 {
		t.Fatalf("the bot wrote to GitHub without the window lease: %v", g.calls)
	}
	return r, g
}

// landed is whether the staging ended as a whole landing: passed, ended, never discarded.
func landed(t *testing.T, r *stagingRig) bool {
	t.Helper()
	s := r.first(t)
	var discarded bool
	if err := r.p.QueryRow(t.Context(), `select discarded_at is not null from merge_bot_stagings where repo=$1 and id=$2`, stagingRepo, s.ID).Scan(&discarded); err != nil {
		t.Fatal(err)
	}
	return s.Verdict == mergebot.StagingPassed && !s.EndedAt.IsZero() && !discarded
}

func landingFailure(t *testing.T, r *stagingRig) string {
	t.Helper()
	var failure string
	if err := r.p.QueryRow(t.Context(), `select landing_failure from merge_bot_stagings where repo=$1 and id=$2`, stagingRepo, r.first(t).ID).Scan(&failure); err != nil {
		t.Fatal(err)
	}
	return failure
}

// Each member merges once, squashed, pinned to the head its staging tested, one at a time in the
// staging's order; main's tree after the last merge is the tested tree, and the staging lands
// (merge-queue-spike arms b and c).
func TestMergeBotLandsDirectEachMemberPinnedToItsTestedHead(t *testing.T) {
	r, g := newLandingRig(t)
	r.step(t)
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

// No pull request merges, and no head gets merge-bot, before the staging's check passed.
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

// Main moved before the first merge by a push that is none of the bot's merges. The bot merges
// nothing, posts no success, and the landing ends without landing, so the group is tested again on
// the new main.
func TestMergeBotLandsDirectNothingOnceMainMoved(t *testing.T) {
	r, g := newLandingRig(t)
	g.pushMain()
	r.step(t)
	if len(g.merges()) != 0 || landed(t, r) || !strings.Contains(landingFailure(t, r), "main") {
		t.Fatalf("landing went on after main moved: merges=%v staging=%+v failure=%q logs=%s", g.merges(), r.first(t), landingFailure(t, r), r.logs.String())
	}
	for _, m := range r.group.Members {
		if c := g.check(m.Head); c == "success" {
			t.Fatalf("head %s holds merge-bot success after main moved", m.Head)
		}
	}
}

// Before its first merge the bot takes a main that moved to another commit holding the tree the
// staging was built on; it merges on that commit, and the group lands.
func TestMergeBotLandsDirectOnAMainThatMovedToTheBaseTree(t *testing.T) {
	r, g := newLandingRig(t)
	g.commits["same-tree"] = mergebot.Commit{Tree: "base-tree", Parents: []string{"base"}}
	g.main = "same-tree"
	r.step(t)
	if first := g.commits["squash-1-of-1"]; len(g.merges()) != len(r.group.Members) || !landed(t, r) || len(first.Parents) != 1 || first.Parents[0] != "same-tree" {
		t.Fatalf("main at the base tree: merges=%v staging=%+v failure=%q", g.merges(), r.first(t), landingFailure(t, r))
	}
}

// A staging whose landing stopped supplies no tested tree: the bot merges nothing more of it.
func TestMergeBotLandsDirectNothingFromADiscardedStaging(t *testing.T) {
	r, g := newLandingRig(t)
	if err := r.s.FailLanding(t.Context(), stagingRepo, r.first(t).ID, "stopped", nil); err != nil {
		t.Fatal(err)
	}
	holdNewStagings(r)
	r.step(t)
	r.step(t)
	if len(g.merges()) != 0 || landed(t, r) || r.first(t).EndedAt.IsZero() {
		t.Fatalf("a discarded staging landed: merges=%v staging=%+v", g.merges(), r.first(t))
	}
}

// Main moves between the bot's first and second merge: the first stays merged, no later member
// merges, and no unmerged head is left with merge-bot success.
func TestMergeBotLandsDirectStoppingWhenMainMovesBetweenMerges(t *testing.T) {
	r, g := newLandingRig(t)
	first := true
	g.onMerge = func() {
		if first {
			first = false
			g.commitN++
			sha := fmt.Sprintf("outside-%d", g.commitN)
			g.commits[sha] = mergebot.Commit{Tree: "outside", Parents: []string{g.main}}
			g.main = sha
		}
	}
	r.step(t)
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) || landed(t, r) || !strings.Contains(landingFailure(t, r), "main") {
		t.Fatalf("merges=%v staging=%+v failure=%q", got, r.first(t), landingFailure(t, r))
	}
	for _, m := range r.group.Members[1:] {
		if g.check(m.Head) == "success" {
			t.Fatalf("unmerged head %s holds merge-bot success", m.Head)
		}
	}
}

// A member's title is edited after its group passed, its head unchanged, so pr-title no longer
// passes at that head and GitHub refuses the member's merge. The bot posts merge-bot failure on it,
// stops the group and merges nothing more of it, so the rest go back for another test.
func TestMergeBotReadyStopsOnATitleEdit(t *testing.T) {
	r, g := newLandingRig(t)
	g.editTitle(2)
	r.step(t)
	holdNewStagings(r)
	r.step(t)
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge #2 head-2"}) {
		t.Fatalf("merges = %v, want #1 merged and #2's merge refused, nothing after", got)
	}
	if g.check("head-2") != "failure" || g.check("head-3") != "" || g.check("head-4") != "" {
		t.Fatalf("merge-bot: head-2 %q head-3 %q head-4 %q", g.check("head-2"), g.check("head-3"), g.check("head-4"))
	}
	var discarded bool
	if err := r.p.QueryRow(t.Context(), `select discarded_at is not null from merge_bot_stagings where repo=$1 and id=$2`, stagingRepo, r.first(t).ID).Scan(&discarded); err != nil {
		t.Fatal(err)
	}
	if landed(t, r) || !discarded || !strings.Contains(landingFailure(t, r), "pr-title") {
		t.Fatalf("the group was not stopped: staging=%+v discarded=%t failure=%q", r.first(t), discarded, landingFailure(t, r))
	}
}

func (g *landingGitHub) ReviewDecision(_ context.Context, _ string, number int, head string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.record("review decision #%d %s", number, head)
	return g.reviewDecisions[number], nil
}

func TestMergeBotLandsDirectExcludesOnlyAReviewRefusal(t *testing.T) {
	for _, row := range []struct {
		name, decision string
		excluded       bool
	}{
		{"review_required", "REVIEW_REQUIRED", true},
		{"changes_requested", "CHANGES_REQUESTED", true},
		{"unrelated_refusal", "APPROVED", false},
		{"undecided_refusal", "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, g := newLandingRig(t)
			g.reviewDecisions = map[int]string{1: row.decision}
			g.refuse[1] = "The pull request is blocked by the repository rules."
			r.step(t)
			if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) {
				t.Fatalf("merges = %v, want the refused merge of #1 alone", got)
			}
			if !slices.Contains(g.calls, "review decision #1 head-1") {
				t.Fatalf("no fresh review decision of the refused head: %v", g.calls)
			}
			m := r.group.Members[0]
			heads, err := r.s.ExcludedHeads(t.Context(), stagingRepo, r.group.Members)
			if err != nil || slices.Contains(heads[m.Number], m.Head) != row.excluded {
				t.Fatalf("excluded heads = %v (%v), want #1 excluded=%t", heads, err, row.excluded)
			}
			if !row.excluded {
				return
			}
			if _, err := r.p.Exec(t.Context(), `insert into merge_window_events
				(repo,number,head,kind,source,source_id,event_at,recorded_at)
				values($1,1,$2,'approved','github','after-refusal',clock_timestamp(),clock_timestamp())`,
				stagingRepo, m.Head); err != nil {
				t.Fatal(err)
			}
			heads, err = r.s.ExcludedHeads(t.Context(), stagingRepo, r.group.Members)
			if err != nil || slices.Contains(heads[m.Number], m.Head) {
				t.Fatalf("excluded heads after a new review = %v (%v), want #1 released", heads, err)
			}
		})
	}
}

func TestMergeBotLandsDirectExcludesAReviewRefusedStackLayer(t *testing.T) {
	r, g := newLandingRig(t, 2, 3)
	g.reviewDecisions = map[int]string{2: "REVIEW_REQUIRED", 3: "APPROVED"}
	g.pending = 1
	r.step(t)
	if len(g.requests) != 1 {
		t.Fatalf("stack merge requests = %v, want one pending request", g.requests)
	}
	for id := range g.requests {
		g.failRequest(id, "The pull request is blocked by the repository rules.")
	}
	r.step(t)
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge-async #3 head-3"}) ||
		g.check("head-2") != "failure" || g.check("head-3") != "failure" || r.first(t).EndedAt.IsZero() {
		t.Fatalf("stack refusal did not stop landing: merges %v, calls %v", got, g.calls)
	}
	heads, err := r.s.ExcludedHeads(t.Context(), stagingRepo, r.group.Members)
	if err != nil || len(heads) != 1 || !slices.Equal(heads[2], []string{"head-2"}) {
		t.Fatalf("excluded heads = %v (%v), want only #2 at head-2 after the stack refusal", heads, err)
	}
}

func TestMergeBotPostsOnlyWhereTheGroupProvesTheIssuesChecks(t *testing.T) {
	const block, label = "check-group-2", "//pkg:proved"
	for _, row := range []struct {
		name, report string
		reached      bool
		wantMerge    bool
	}{
		{"reached_failed", "failed", true, false},
		{"reached_missing", "missing", true, false},
		{"wrong_member", "wrong_member", true, false},
		{"wrong_head", "wrong_head", true, false},
		{"agent_recorded_not_group", "member_head", true, true},
		{"member_head_not_group", "member_head", true, false},
		{"all_proved_pass", "passed", true, true},
		{"not_selected", "wrong_member", false, true},
		{"empty_reached_set", "missing", false, true},
		{"target_only_in_universe", "missing", false, true},
		{"selection_missing", "missing", false, false},
		{"failed_member_excluded", "failed", true, false},
		{"failure_comment", "failed", true, false},
		{"other_members_restage", "failed", true, false},
		{"checks_before_first_merge", "failed", true, false},
		{"atomic_failure", "failed", true, false},
		{"group_only_not_due_at_head", "passed", true, true},
		{"wrong_staging_commit", "wrong_commit", true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, g := newLandingRig(t)
			st := r.first(t)
			push := st.Pushes[len(st.Pushes)-1]
			requireLegionVerification(r)
			issueKey := "ACME-2"
			if row.name == "failure_comment" || row.name == "selection_missing" {
				attachIssueTeller(t, r)
				issueKey = "TEST-1"
			}
			for i := range r.readiness.Snapshot.PullRequests {
				pr := &r.readiness.Snapshot.PullRequests[i]
				if pr.Number == 2 || row.name == "atomic_failure" && pr.Number == 3 || row.name == "selection_missing" {
					pr.Rank.HasIssue, pr.Rank.IssueKey = true, issueKey
				}
			}
			r.b.Results = func(_ context.Context, issue, head, _, _ string, number int, _ mergebot.SnapshotChecks) (mergebot.IssueResults, error) {
				if row.name == "selection_missing" && number != 2 {
					return mergebot.IssueResults{Read: true}, nil
				}
				if issue != issueKey || (number != 2 && !(row.name == "atomic_failure" && number == 3)) || head != fmt.Sprintf("head-%d", number) {
					return mergebot.IssueResults{}, fmt.Errorf("wrong issue read: %s #%d at %s", issue, number, head)
				}
				if row.name == "agent_recorded_not_group" {
					// The check was proved by an agent and names no CI target.
					return mergebot.IssueResults{Read: true}, nil
				}
				return mergebot.IssueResults{Read: true, GroupChecks: []mergebot.GroupTargetCheck{{Block: block, Target: label}}}, nil
			}
			members := make([]citarget.GroupMember, 0, len(st.Members))
			for _, m := range st.Members {
				members = append(members, citarget.GroupMember{Number: m.Number, Head: m.Head})
			}
			header := citarget.Header{Repository: stagingRepo, Commit: st.SHA, EventName: "push", Ref: "refs/heads/" + push.Ref,
				RunID: push.Run, RunAttempt: 1, CheckRunID: 9001, Job: "selection-report", Members: members}
			selected := []citarget.SelectedTarget{{Label: label, Selected: row.reached, Tags: []string{}}}
			if row.name == "empty_reached_set" {
				selected = selected[:0]
			}
			if row.name != "selection_missing" {
				if _, err := cireports.AppendSelection(t.Context(), r.p, "ACME", header, st.BaseSHA, selected); err != nil {
					t.Fatal(err)
				}
			}
			if row.report != "missing" {
				header.Job, header.CheckRunID, header.Unit, header.Invocation = "tests", 9002, "tests-1", "test"
				switch row.report {
				case "wrong_member":
					header.Members = append(slices.Clone(members[:1]), members[2:]...)
				case "wrong_head":
					header.Members = slices.Clone(members)
					header.Members[1].Head = "earlier-head-2"
				case "member_head":
					header.Commit, header.EventName, header.Members = "head-2", "pull_request", nil
				case "wrong_commit":
					header.Commit = "another-staging-commit"
				}
				status := "PASSED"
				if row.report == "failed" {
					status = "FAILED"
				}
				if _, err := cireports.AppendTarget(t.Context(), r.p, "ACME", citarget.Report{
					Header: header,
					Records: []citarget.Record{{
						ID:     citarget.ResultID{Label: label, Configuration: citarget.ConfigurationID{ID: "config"}, Run: 1, Shard: 1, Attempt: 1},
						Status: status, Execution: "executed",
					}},
					Summaries: []citarget.Summary{{Label: label, Configuration: "config", Status: status, Runs: 1, Shards: 1, Total: 1}},
				}); err != nil {
					t.Fatal(err)
				}
			}
			holdNewStagings(r)
			if row.name == "atomic_failure" {
				if _, err := r.p.Exec(t.Context(), `alter table merge_bot_staging_left add constraint planted_departure_failure check (number <> 3)`); err != nil {
					t.Fatal(err)
				}
				r.step(t)
				after := r.first(t)
				var revoked bool
				if err := r.p.QueryRow(t.Context(), `select discarded_at is not null from merge_bot_stagings where repo=$1 and id=$2`, stagingRepo, st.ID).Scan(&revoked); err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(r.logs.String(), "planted_departure_failure") {
					t.Fatalf("the second insert did not hit the planted failure: %s", r.logs.String())
				}
				if departures := recoveryLeft(t, r); len(departures) != 0 || landingFailure(t, r) != "" || !after.EndedAt.IsZero() ||
					after.Verdict != st.Verdict || revoked || len(g.posts()) != 0 || len(g.merges()) != 0 {
					t.Fatalf("partially committed failed landing: departures=%+v, staging=%+v, failure=%q, calls=%v",
						departures, after, landingFailure(t, r), g.calls)
				}
				if _, err := r.p.Exec(t.Context(), `alter table merge_bot_staging_left drop constraint planted_departure_failure`); err != nil {
					t.Fatal(err)
				}
			}
			r.step(t)
			if row.wantMerge {
				if len(g.merges()) != 4 || g.check("head-2") != "success" || !landed(t, r) {
					t.Fatalf("the group did not land: merges=%v checks=%v logs=%s", g.merges(), g.posts(), r.logs.String())
				}
				return
			}
			if len(g.merges()) != 0 || len(g.posts()) != 0 {
				t.Fatalf("the group posted or merged before all reached issue checks passed: merges=%v posts=%v", g.merges(), g.posts())
			}
			if row.name == "failed_member_excluded" || row.name == "failure_comment" || row.name == "other_members_restage" {
				left := recoveryLeft(t, r)
				if len(left) != 1 || left[0].Number != 2 || left[0].Reason != mergebot.LeftGroupCheckFailed || !strings.Contains(left[0].Test, block) {
					t.Fatalf("departures = %+v, want #2 alone and its check %s", left, block)
				}
				heads, err := r.s.ExcludedHeads(t.Context(), stagingRepo, r.group.Members)
				if err != nil || len(heads) != 1 || !slices.Contains(heads[2], "head-2") {
					t.Fatalf("excluded heads = %v (%v), want #2 at head-2 alone", heads, err)
				}
			}
			if row.name == "failure_comment" {
				// The next staging tick drains departures, even if no other staging can start.
				r.step(t)
				bodies := issueCommentBodies(t, r)
				if len(bodies) != 1 || !strings.Contains(bodies[0], "The merge bot holds this head until a new head.\nUnproved check:\n```\n"+block+"\n```") ||
					!strings.Contains(bodies[0], fmt.Sprintf("Run: https://github.com/%s/actions/runs/%d", stagingRepo, push.Run)) {
					t.Fatalf("failed check notice = %q; want exactly one comment for %s and run %d; logs: %s", bodies, block, push.Run, r.logs.String())
				}
			}
			if row.name == "selection_missing" {
				r.step(t)
				if stages := r.all(t); len(stages) != 1 || stages[0].EndedAt.IsZero() || len(g.merges()) != 0 || len(g.posts()) != 0 {
					t.Fatalf("missing selection did not cool down the same group: %d stagings, merges %v, posts %v", len(stages), g.merges(), g.posts())
				}
				cooldown, err := r.s.StagingCooldown(t.Context(), stagingRepo, st.Members)
				if err != nil || !cooldown.Active || cooldown.Until.Sub(r.first(t).EndedAt) != 30*time.Minute {
					t.Fatalf("missing selection cooldown = %+v (%v), want 30 minutes", cooldown, err)
				}
				if !strings.Contains(r.logs.String(), `level=ERROR msg="dispatch: merge bot: the staging run sent no selection report`) {
					t.Fatalf("the blocked landing did not log the missing selection as an error: %s", r.logs.String())
				}
				heads, err := r.s.ExcludedHeads(t.Context(), stagingRepo, st.Members)
				if err != nil || len(heads) != 0 || slices.ContainsFunc(recoveryLeft(t, r), func(left mergebot.StagingLeft) bool {
					return left.Reason == mergebot.LeftGroupCheckFailed
				}) {
					t.Fatalf("missing selection blamed a member: %v (%v)", heads, err)
				}
				bodies := issueCommentBodies(t, r)
				if len(bodies) != len(st.Members) {
					t.Fatalf("missing selection notices = %q; want one per member", bodies)
				}
				for _, body := range bodies {
					if !strings.Contains(body, "the staging run sent no selection report for this pull request") ||
						!strings.Contains(body, fmt.Sprintf("Run: https://github.com/%s/actions/runs/%d", stagingRepo, push.Run)) {
						t.Fatalf("missing selection notice does not explain the blocked run: %q", body)
					}
				}
			}
			if row.name == "atomic_failure" {
				left := recoveryLeft(t, r)
				if len(left) != 2 || left[0].Number != 2 || left[1].Number != 3 || !slices.Equal([]string{left[0].Reason, left[1].Reason},
					[]string{mergebot.LeftGroupCheckFailed, mergebot.LeftGroupCheckFailed}) || landingFailure(t, r) == "" || r.first(t).EndedAt.IsZero() {
					t.Fatalf("retry did not commit both departures and end the landing: departures=%+v, failure=%q", left, landingFailure(t, r))
				}
			}
			if row.name == "other_members_restage" {
				r.step(t)
				stages := r.all(t)
				if len(stages) != 2 || !slices.EqualFunc(stages[1].Members, append(slices.Clone(st.Members[:1]), st.Members[2:]...),
					func(x, y mergebot.Member) bool { return x.Number == y.Number && x.Head == y.Head }) {
					t.Fatalf("restaging = %+v, want the other three members once", stages)
				}
			}
		})
	}
}

// A merge already done counts as the bot's own when the pull request merged at the head its
// staging tested and main stands at that merge, on the commit the landing expected: GitHub applied
// a merge whose answer the bot lost, and the bot neither merges it again nor fails. A merge at
// another head, onto a parent other than the commit the bot read, or with main moved past it, is
// none of the bot's, and the landing ends.
func TestMergeBotLandsDirectCountingAMergeAlreadyDoneAsItsOwn(t *testing.T) {
	t.Run("answer lost", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.lose[1] = true
		r.step(t)
		r.step(t)
		want := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
		if got := g.merges(); !slices.Equal(got, want) || !landed(t, r) {
			t.Fatalf("lost answer: merges=%v want %v staging=%+v failure=%q logs=%s", got, want, r.first(t), landingFailure(t, r), r.logs.String())
		}
	})
	for _, tc := range []string{"merged at another head", "merged onto another parent", "main moved past the merge"} {
		t.Run(tc, func(t *testing.T) {
			r, g := newLandingRig(t)
			g.lose[1] = true
			r.step(t)
			switch tc {
			case "merged at another head":
				g.pulls[1].head = "pushed-before-the-merge"
			case "merged onto another parent":
				g.mu.Lock()
				g.commits["squash-1-of-1"] = mergebot.Commit{Tree: g.commits["squash-1-of-1"].Tree, Parents: []string{"another-parent"}}
				g.mu.Unlock()
			case "main moved past the merge":
				g.pushMain()
			}
			r.step(t)
			if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) || landed(t, r) || landingFailure(t, r) == "" {
				t.Fatalf("%s: merges=%v staging=%+v failure=%q", tc, got, r.first(t), landingFailure(t, r))
			}
		})
	}
}

// GitHub's auto-merge merges a pull request the moment the bot's merge-bot success passes on its
// head, so GitHub refuses the bot's own merge of it. That merge, at the tested head with main
// standing at it on the commit the landing expected, is the bot's own, and the group lands. Where
// main moved past it before the bot read it, it is none of the bot's, and the landing ends.
func TestMergeBotLandsDirectCountingAnAutoMergeOnItsPostAsItsOwn(t *testing.T) {
	t.Run("main at the auto-merge", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.autoMerge[2] = true
		r.step(t)
		want := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
		if got := g.merges(); !slices.Equal(got, want) || !landed(t, r) || !slices.Contains(g.calls, "auto-merge #2") {
			t.Fatalf("auto-merge: merges=%v want %v staging=%+v failure=%q calls=%v", got, want, r.first(t), landingFailure(t, r), g.calls)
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
		r.step(t)
		if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge #2 head-2"}) || landed(t, r) || landingFailure(t, r) == "" {
			t.Fatalf("auto-merge then a push: merges=%v staging=%+v failure=%q", got, r.first(t), landingFailure(t, r))
		}
	})
}

// After the last merge main's tree must be the tested tree; where it is not, the staging ends
// without landing and the bot says so (merge-queue-spike, arm c).
func TestMergeBotLandsDirectCheckingMainsTreeAfterTheLastMerge(t *testing.T) {
	r, g := newLandingRig(t)
	g.wrongTree = true
	r.step(t)
	if len(g.merges()) != len(r.group.Members) || landed(t, r) || !strings.Contains(r.logs.String(), "another-tree") {
		t.Fatalf("an untested tree on main landed: merges=%v staging=%+v logs=%s", g.merges(), r.first(t), r.logs.String())
	}
}

// A GitHub stack lands with one merge-async call on its top layer, squashed and pinned to the top
// layer's tested head, after merge-bot success on every layer and on no head of another unit
// (merge-queue-spike, arms a, f1 and f1b). GitHub answers pending first: the bot waits for the
// result before anything after the stack, and never merges a layer by itself.
func TestMergeBotLandsDirectAStackWithOneMergeAsyncOnTheTopLayer(t *testing.T) {
	r, g := newLandingRig(t, 2, 3)
	g.pending = 1
	r.step(t)
	want := []string{"read main", "post #1 head-1 success", "merge #1 head-1", "read main", "post #2 head-2 success", "post #3 head-3 success", "merge-async #3 head-3"}
	if !slices.Equal(g.calls, want) || landed(t, r) {
		t.Fatalf("first step calls =\n%s\nwant\n%s", strings.Join(g.calls, "\n"), strings.Join(want, "\n"))
	}
	r.step(t)
	r.step(t)
	wantMerges := []string{"merge #1 head-1", "merge-async #3 head-3", "merge #4 head-4"}
	if got := g.merges(); !slices.Equal(got, wantMerges) || !landed(t, r) {
		t.Fatalf("merges=%v want %v staging=%+v failure=%q calls=%v", got, wantMerges, r.first(t), landingFailure(t, r), g.calls)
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

// Print and off leave a landing as it is; stage ends it and merges nothing.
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

// A member whose head moved, that closed, or that merged outside the landing, and one no longer
// ready, ends the landing before the bot merges it or posts merge-bot on it.
func TestMergeBotLandsDirectRejectingChangedOrUnreadyMembersBeforeAnyMerge(t *testing.T) {
	for _, kind := range []string{"moved", "closed", "merged", "private-names"} {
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
			case "private-names":
				r.readiness.Snapshot.RequiredChecks = append(r.readiness.Snapshot.RequiredChecks, "private-names")
				r.readiness.Snapshot.PullRequests[0].SuccessfulChecks = []string{"ci-ok", "pr-title", "legion-verdict"}
			}
			r.step(t)
			if len(g.merges()) != 0 || g.check("head-1") == "success" || r.first(t).Verdict != mergebot.StagingNotReady {
				t.Fatalf("%s: merges=%v head-1 merge-bot=%q staging=%+v logs=%s", kind, g.merges(), g.check("head-1"), r.first(t), r.logs.String())
			}
		})
	}
}

// Drain starts no merge: a landing in flight merges nothing more and ends; a stack merge GitHub is
// running is waited for first.
func TestMergeBotDrainMergesNothingNew(t *testing.T) {
	t.Run("before any merge", func(t *testing.T) {
		r, g := newLandingRig(t)
		r.b.Modes[stagingRepo] = mergebot.ModeDrain
		r.step(t)
		if len(g.merges()) != 0 || r.first(t).EndedAt.IsZero() || landed(t, r) {
			t.Fatalf("drain: merges=%v staging=%+v", g.merges(), r.first(t))
		}
	})
	t.Run("a stack merge running", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3)
		g.pending = 2
		r.step(t)
		r.b.Modes[stagingRepo] = mergebot.ModeDrain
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
