package mergebot_test

import (
	"bytes"
	"net/http/httptest"
	"os/exec"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// chainOracle is the tree after each of heads' changes, applied one after another onto start in a
// plain index: each change is its head's diff from where it leaves start's history. work holds
// every staging commit under refs/chain/.
func chainOracle(t *testing.T, o *mergewindowtest.Origin, work, start string, heads []string) []string {
	t.Helper()
	oracle := o.Clone(t)
	o.Git(t, oracle, "fetch", "--quiet", work, "+refs/chain/*:refs/chain/*")
	o.Git(t, oracle, "checkout", "--quiet", "--detach", start)
	var trees []string
	for _, head := range heads {
		patch := gitOutput(t, o, work, nil, "diff", "--binary", o.Git(t, work, "merge-base", start, head), head)
		gitOutput(t, o, oracle, patch, "apply", "--index", "--3way", "--binary", "-")
		trees = append(trees, o.Git(t, oracle, "write-tree"))
	}
	return trees
}

func gitOutput(t *testing.T, o *mergewindowtest.Origin, dir string, input []byte, args ...string) []byte {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir, cmd.Env, cmd.Stdin = dir, o.Environment(), bytes.NewReader(input)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return out
}

// requireChainBuild fails t unless s is one squash commit for each of heads, in order, on base, each
// commit's tree the oracle's tree after that member's change.
func requireChainBuild(t *testing.T, o *mergewindowtest.Origin, work, base string, s mergebot.Staging, heads []string) {
	t.Helper()
	o.Git(t, work, "fetch", "--quiet", "origin", "+refs/heads/"+s.Pushes[0].Ref+":refs/chain/"+s.ID.String())
	trees := chainOracle(t, o, work, base, heads)
	if len(s.Commits) != len(heads) || s.SHA != s.Commits[len(s.Commits)-1] {
		t.Fatalf("staging %s = %d commits ending at %s; want one for each of %d members", s.ID, len(s.Commits), s.SHA, len(heads))
	}
	parent := base
	for i, commit := range s.Commits {
		if got := o.Git(t, work, "show", "-s", "--format=%P", commit); got != parent {
			t.Fatalf("staging %s commit %d has parent %s, want %s", s.ID, i+1, got, parent)
		}
		if got := o.Git(t, work, "rev-parse", commit+"^{tree}"); got != trees[i] {
			t.Fatalf("staging %s commit %d has tree %s, want the oracle's %s after #%d", s.ID, i+1, got, trees[i], s.Members[i].Number)
		}
		parent = commit
	}
	if s.Tree != trees[len(trees)-1] {
		t.Fatalf("staging %s records tree %s, want %s", s.ID, s.Tree, trees[len(trees)-1])
	}
}

// At depth 2 the bot builds group A on the newest main and, while A's CI has not finished, group B
// on A's exact staging commit: each staging is one squash commit for each member, in admission
// order, and its tree is those changes applied one after another onto its own base.
func TestMergeBotStagingBuildsAFollowerOnTheStagingCommitOfTheGroupAhead(t *testing.T) {
	r := newStagingRig(t)
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	const lines = "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\n"
	base := o.Commit(t, work, o.SHA("main"), "chain base", map[string]string{"a.txt": lines})
	heads := []string{
		o.Commit(t, work, base, "#11", map[string]string{"a.txt": "ONE\ntwo\nthree\nfour\nfive\nsix\nseven\neight\n"}),
		o.Commit(t, work, base, "#12", map[string]string{"b.txt": "twelve\n"}),
		o.Commit(t, work, base, "#13", map[string]string{"a.txt": "one\ntwo\nthree\nfour\nfive\nsix\nseven\nEIGHT\n"}),
		o.Commit(t, work, base, "#14", map[string]string{"c.txt": "fourteen\n"}),
	}
	server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), o.URL(), 2))
	t.Cleanup(server.Close)
	const repo = "o/r"
	r.b.Builder = conflicts.NewClient(server.URL, server.Client())
	r.b.Modes = mergebot.Modes{repo: mergebot.ModeStage}
	r.b.ChainDepths = mergebot.ChainDepths{repo: 2}
	r.g.noRuns = true // A's push starts no run the bot can read: its CI stays unfinished.
	r.group.Repo, r.group.BaseSHA = repo, base
	r.group.Members = []mergebot.Member{{Number: 11, Head: heads[0]}, {Number: 12, Head: heads[1]}}
	r.recordGroup(t)
	mergebot.StagingStepForTest(t.Context(), r.b, repo)
	r.group.Members = []mergebot.Member{{Number: 13, Head: heads[2]}, {Number: 14, Head: heads[3]}}
	r.recordGroup(t)
	mergebot.StagingStepForTest(t.Context(), r.b, repo)
	chain, _, err := r.s.InFlightStagings(t.Context(), repo)
	if err != nil || len(chain) != 2 {
		t.Fatalf("in flight = %+v, %v; want A and its follower; %s", chain, err, r.logs.String())
	}
	a, b := chain[0], chain[1]
	if len(a.Pushes) != 1 || a.Pushes[0].SentAt.IsZero() || a.Pushes[0].Run != 0 || !a.Pushes[0].CompletedAt.IsZero() || a.Verdict != "" {
		t.Fatalf("A's CI was not unfinished while B was built: %+v", a)
	}
	if b.Ahead != a.ID || b.BaseSHA != a.SHA || len(b.Pushes) != 1 || b.Pushes[0].SentAt.IsZero() {
		t.Fatalf("B = %+v; want it built and pushed on A's staging commit %s", b, a.SHA)
	}
	requireChainBuild(t, o, work, base, a, heads[:2])
	requireChainBuild(t, o, work, a.SHA, b, heads[2:])
}
