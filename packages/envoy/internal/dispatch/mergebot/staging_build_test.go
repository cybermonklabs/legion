package mergebot_test

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

const stagingRef = "automation/merge-bot/019b0420-1234-7123-8123-123456789abc/"

type stagingBuildRig struct {
	o            *mergewindowtest.Origin
	work, gitDir string
	client       *conflicts.Client
	server       *httptest.Server
	req          conflicts.StageRequest
}

func newStagingBuildRig(t *testing.T) *stagingBuildRig {
	t.Helper()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	base := o.Commit(t, work, o.SHA("main"), "staging base", map[string]string{"a.txt": "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\n"})
	first := o.Commit(t, work, base, "first member, first commit", map[string]string{"a.txt": "ONE\ntwo\nthree\nfour\nfive\nsix\nseven\neight\n"})
	first = o.Commit(t, work, first, "first member, second commit", map[string]string{"first.txt": "first\n"})
	second := o.Commit(t, work, first, "second member", map[string]string{"a.txt": "ONE\ntwo\nthree\nfour\nfive\nsix\nseven\nEIGHT\n"})
	third := o.Commit(t, work, base, "third member", map[string]string{"b.txt": "third\n"})
	gitDir := t.TempDir()
	server := httptest.NewServer(conflicts.NewHandler(gitDir, o.URL(), 2))
	t.Cleanup(server.Close)
	return &stagingBuildRig{o: o, work: work, gitDir: gitDir, server: server,
		client: conflicts.NewClient(server.URL, server.Client()),
		req:    conflicts.StageRequest{Repo: "o/r", Base: base, Members: []conflicts.StageMember{{Number: 11, Head: first}, {Number: 12, Head: second, Below: first}, {Number: 13, Head: third}}}}
}

func (r *stagingBuildRig) stage(t *testing.T) conflicts.StageAnswer {
	t.Helper()
	ans, err := r.client.Stage(t.Context(), r.req)
	if err != nil {
		t.Fatal(err)
	}
	if ans.Conflict != nil || ans.Changed || ans.SHA == "" || ans.Tree == "" || ans.Method != conflicts.MethodVersion {
		t.Fatalf("staging build = %+v", ans)
	}
	return ans
}

func (r *stagingBuildRig) push(t *testing.T, ref string) conflicts.StageAnswer {
	t.Helper()
	built := r.stage(t)
	r.req.Push, r.req.Ref, r.req.ExpectSHA = true, ref, built.SHA
	defer func() { r.req.Push, r.req.Ref, r.req.ExpectSHA = false, "", "" }()
	ans := r.stage(t)
	if !ans.Pushed || ans.SHA != built.SHA || !slices.Equal(ans.Commits, built.Commits) {
		t.Fatalf("pushed staging = %+v, built %+v", ans, built)
	}
	r.o.Git(t, r.work, "fetch", "--quiet", "origin", "+refs/heads/"+ref+":refs/staged/"+ref)
	return ans
}

func (r *stagingBuildRig) refs(t *testing.T) string {
	t.Helper()
	return r.o.Git(t, r.work, "ls-remote", "--heads", "origin", "automation/merge-bot/*")
}

func (r *stagingBuildRig) assertNoRefs(t *testing.T) {
	t.Helper()
	if refs := r.refs(t); refs != "" {
		t.Fatalf("unexpected staging refs: %s", refs)
	}
}

func (r *stagingBuildRig) assertRef(t *testing.T, ref, sha string) {
	t.Helper()
	if got := r.o.Git(t, r.work, "ls-remote", "origin", "refs/heads/"+ref); got != sha+"\trefs/heads/"+ref {
		t.Fatalf("origin ref %s = %q, want %s", ref, got, sha)
	}
}

func (r *stagingBuildRig) oracleTrees(t *testing.T) []string {
	t.Helper()
	oracle := r.o.Clone(t)
	r.o.Git(t, oracle, "checkout", "--quiet", "--detach", r.req.Base)
	var trees []string
	for _, member := range r.req.Members {
		base := member.Below
		if base == "" {
			base = r.o.Git(t, r.work, "merge-base", r.req.Base, member.Head)
		}
		patch := r.gitInput(t, r.work, nil, "diff", "--binary", base, member.Head)
		r.gitInput(t, oracle, patch, "apply", "--index", "--3way", "--binary", "-")
		trees = append(trees, r.o.Git(t, oracle, "write-tree"))
	}
	return trees
}

func (r *stagingBuildRig) gitInput(t *testing.T, dir string, input []byte, args ...string) []byte {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir, cmd.Env, cmd.Stdin = dir, r.o.Environment(), bytes.NewReader(input)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return out
}

// Each member lands on the staging as one commit, on the one before it, at the oracle's tree, with
// the subject `merge bot staging: <head> (#<number>)`. The head is the member's whole 40-hex head,
// not a prefix: the staging chain has one parent per commit, so its subjects are where a reader of
// the chain, the workflow main-bypass-check.yaml under legion#12457, finds which head each commit
// staged, and only the whole id names it exactly. The subject still ends with ` (#<number>)`,
// which merge-group-entries.sh reads.
func TestMergeBotStagingAppliesEachMemberAsOneCommitInOrder(t *testing.T) {
	t.Parallel()
	r := newStagingBuildRig(t)
	trees := r.oracleTrees(t)
	ans := r.push(t, stagingRef+"1")
	if len(ans.Commits) != 3 {
		t.Fatalf("commit count = %d, want 3", len(ans.Commits))
	}
	parent := r.req.Base
	for i, commit := range ans.Commits {
		if got := r.o.Git(t, r.work, "rev-parse", commit+"^{tree}"); got != trees[i] {
			t.Fatalf("tree(C%d) = %s, want oracle %s", i+1, got, trees[i])
		}
		if got := r.o.Git(t, r.work, "show", "-s", "--format=%P", commit); got != parent {
			t.Fatalf("parent(C%d) = %s, want %s", i+1, got, parent)
		}
		if len(r.req.Members[i].Head) != 40 {
			t.Fatalf("control: member %d's head %q is no 40-hex commit id", i+1, r.req.Members[i].Head)
		}
		want := fmt.Sprintf("merge bot staging: %s (#%d)", r.req.Members[i].Head, r.req.Members[i].Number)
		if got := r.o.Git(t, r.work, "show", "-s", "--format=%s", commit); got != want {
			t.Fatalf("subject(C%d) = %q, want %q", i+1, got, want)
		}
		parent = commit
	}
	if ans.SHA != parent || ans.Tree != trees[2] {
		t.Fatalf("final staging = %+v, want %s at tree %s", ans, parent, trees[2])
	}
}

func TestMergeBotStagingStacksALayerOnTheLayerBelow(t *testing.T) {
	t.Parallel()
	r := newStagingBuildRig(t)
	r.req.Members = r.req.Members[:2]
	r.req.Members[1].Below = r.req.Members[0].Head
	r.req.Members[1].Head = r.o.Commit(t, r.work, r.req.Members[0].Head, "upper layer reverts lower edit", map[string]string{"a.txt": "one\ntwo\nthree\nfour\nfive\nsix\nseven\nEIGHT\n"})
	ans := r.push(t, stagingRef+"1")
	if len(ans.Commits) != 2 {
		t.Fatalf("commit count = %d, want 2", len(ans.Commits))
	}
	got := r.o.Git(t, r.work, "diff", ans.Commits[0], ans.Commits[1])
	want := r.o.Git(t, r.work, "diff", r.req.Members[0].Head, r.req.Members[1].Head)
	if got != want {
		t.Fatalf("stacked layer diff:\n%s\nwant:\n%s", got, want)
	}
}

func TestMergeBotStagingIndependentAdjacentLineEditsNameTheConflict(t *testing.T) {
	t.Parallel()
	r := newStagingBuildRig(t)
	r.req.Members[1].Head = r.o.Commit(t, r.work, r.req.Base, "independent adjacent edit", map[string]string{"a.txt": "one\nTWO\nthree\nfour\nfive\nsix\nseven\neight\n"})
	r.req.Members[1].Below = ""
	r.req.Push, r.req.Ref, r.req.ExpectSHA = true, stagingRef+"1", r.req.Base
	ans, err := r.client.Stage(t.Context(), r.req)
	if err != nil {
		t.Fatal(err)
	}
	if ans.Conflict == nil || ans.Conflict.Number != 12 || !slices.Equal(ans.Conflict.Files, []string{"a.txt"}) || ans.SHA != "" || ans.Pushed {
		t.Fatalf("adjacent-line conflict = %+v", ans)
	}
	r.assertNoRefs(t)
}

func TestMergeBotStagingNamesTheConflictingMemberAndPushesNothing(t *testing.T) {
	t.Parallel()
	r := newStagingBuildRig(t)
	r.req.Members[1].Head = r.o.Commit(t, r.work, r.req.Base, "conflicting member", map[string]string{"a.txt": "different\ntwo\nthree\nfour\n"})
	r.req.Members[1].Below = ""
	r.req.Push, r.req.Ref, r.req.ExpectSHA = true, stagingRef+"1", r.req.Base
	ans, err := r.client.Stage(t.Context(), r.req)
	if err != nil {
		t.Fatal(err)
	}
	if ans.Conflict == nil || ans.Conflict.Number != 12 || !slices.Equal(ans.Conflict.Files, []string{"a.txt"}) || ans.Conflict.FileCount != 1 || ans.SHA != "" || ans.Pushed {
		t.Fatalf("conflicting staging = %+v", ans)
	}
	r.assertNoRefs(t)
}

func TestMergeBotStagingBuildsWithoutPushing(t *testing.T) {
	t.Parallel()
	r := newStagingBuildRig(t)
	if ans := r.stage(t); ans.Pushed {
		t.Fatal("build-only request pushed")
	}
	r.assertNoRefs(t)
}

func TestMergeBotStagingAppliesIndependentMembers(t *testing.T) {
	t.Parallel()
	r := newStagingBuildRig(t)
	r.req.Members = []conflicts.StageMember{r.req.Members[0], r.req.Members[2]}
	trees := r.oracleTrees(t)
	ans := r.push(t, stagingRef+"1")
	if len(ans.Commits) != 2 {
		t.Fatalf("commit count = %d, want 2", len(ans.Commits))
	}
	for i, commit := range ans.Commits {
		if got := r.o.Git(t, r.work, "rev-parse", commit+"^{tree}"); got != trees[i] {
			t.Fatalf("tree(C%d) = %s, want %s", i+1, got, trees[i])
		}
	}
}

// TestMergeBotStagingStacksAGroupOnAStagedCommitAfterARestart: a second group staged on the first
// group's staged commit, by a worker restarted on the same volume, reads that commit from the ref
// the first staging pushed: the worker's clone never held it, and the restarted worker keeps none
// of the first worker's memory. The second group's commit sits on the first group's, and holds
// both groups' files.
func TestMergeBotStagingStacksAGroupOnAStagedCommitAfterARestart(t *testing.T) {
	t.Parallel()
	r := newStagingBuildRig(t)
	first := r.push(t, stagingRef+"1")
	r.server.Close()
	restarted := httptest.NewServer(conflicts.NewHandler(r.gitDir, r.o.URL(), 2))
	t.Cleanup(restarted.Close)
	r.server, r.client = restarted, conflicts.NewClient(restarted.URL, restarted.Client())
	fourth := r.o.Commit(t, r.work, r.req.Base, "fourth member", map[string]string{"c.txt": "fourth\n"})
	r.req.Base, r.req.Members = first.SHA, []conflicts.StageMember{{Number: 14, Head: fourth}}
	second := r.push(t, stagingRef+"2")
	if len(second.Commits) != 1 {
		t.Fatalf("commit count = %d, want 1", len(second.Commits))
	}
	commit := second.Commits[0]
	if got := r.o.Git(t, r.work, "show", "-s", "--format=%P", commit); got != first.SHA {
		t.Fatalf("parent of the second group's commit = %s, want the first group's staged commit %s", got, first.SHA)
	}
	for _, file := range []string{"a.txt", "b.txt", "first.txt"} {
		if got, want := r.o.Git(t, r.work, "show", commit+":"+file), r.o.Git(t, r.work, "show", first.SHA+":"+file); got != want {
			t.Fatalf("%s in the second group's commit = %q, want the first group's %q", file, got, want)
		}
	}
	if got := r.o.Git(t, r.work, "show", commit+":c.txt"); got != "fourth" {
		t.Fatalf("c.txt in the second group's commit = %q, want the fourth member's", got)
	}
}

func TestMergeBotStagingPushesTheChainToItsTwoLevelRef(t *testing.T) {
	t.Parallel()
	r := newStagingBuildRig(t)
	built := r.stage(t)
	r.req.Push, r.req.Ref, r.req.ExpectSHA = true, stagingRef+"1", built.SHA
	ans := r.stage(t)
	if !ans.Pushed || ans.SHA != built.SHA {
		t.Fatalf("pushed staging = %+v, built %+v", ans, built)
	}
	r.assertRef(t, r.req.Ref, ans.SHA)
}

func TestMergeBotStagingBuildsTheSameCommitForTheNextRef(t *testing.T) {
	t.Parallel()
	r := newStagingBuildRig(t)
	built := r.stage(t)
	r.req.Push, r.req.Ref, r.req.ExpectSHA = true, stagingRef+"1", built.SHA
	for _, n := range []string{"1", "1", "2"} {
		r.req.Ref = stagingRef + n
		ans := r.stage(t)
		if !ans.Pushed || ans.SHA != built.SHA || !slices.Equal(ans.Commits, built.Commits) {
			t.Fatalf("resend or restart %s = %+v, want %+v", n, ans, built)
		}
		r.assertRef(t, r.req.Ref, built.SHA)
	}
	r.assertRef(t, stagingRef+"1", built.SHA)
}

func TestMergeBotStagingRefusesAnUnexpectedSHA(t *testing.T) {
	t.Parallel()
	r := newStagingBuildRig(t)
	r.req.Push, r.req.Ref, r.req.ExpectSHA = true, stagingRef+"1", r.req.Base
	ans, err := r.client.Stage(t.Context(), r.req)
	if err != nil {
		t.Fatal(err)
	}
	if !ans.Changed || ans.Pushed || ans.SHA == "" || ans.SHA == r.req.ExpectSHA {
		t.Fatalf("unexpected-SHA answer = %+v", ans)
	}
	r.assertNoRefs(t)
}

func TestMergeBotStagingNeverMovesARef(t *testing.T) {
	t.Parallel()
	for _, ancestor := range []bool{false, true} {
		t.Run(fmt.Sprintf("ancestor=%t", ancestor), func(t *testing.T) {
			r := newStagingBuildRig(t)
			other := r.req.Members[2].Head
			if ancestor {
				other = r.req.Base
			}
			r.o.Git(t, r.work, "push", "origin", other+":refs/heads/"+stagingRef+"1")
			built := r.stage(t)
			r.req.Push, r.req.Ref, r.req.ExpectSHA = true, stagingRef+"1", built.SHA
			if _, err := r.client.Stage(t.Context(), r.req); err == nil {
				t.Fatal("existing ref was moved")
			}
			r.assertRef(t, r.req.Ref, other)
		})
	}
}

func TestMergeBotStagingRefusesARefOutsideItsPrefix(t *testing.T) {
	t.Parallel()
	r := newStagingBuildRig(t)
	before := r.o.Git(t, r.work, "ls-remote", "origin")
	for _, ref := range []string{"main", "automation/merge-bot/x/1", strings.TrimSuffix(stagingRef, "/"), stagingRef + "0", stagingRef + "01", strings.ToUpper(stagingRef) + "1", "refs/heads/" + stagingRef + "1", ""} {
		req := r.req
		req.Push, req.Ref, req.ExpectSHA = true, ref, req.Base
		body := fmt.Sprintf(`{"repo":%q,"base":%q,"members":[{"number":11,"head":%q}],"push":true,"ref":%q,"expect_sha":%q}`, req.Repo, req.Base, req.Members[0].Head, req.Ref, req.ExpectSHA)
		res, err := r.server.Client().Post(r.server.URL+"/v1/staging", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusBadRequest {
			t.Fatalf("ref %q: status %d, want 400: %s", ref, res.StatusCode, data)
		}
	}
	if entries, err := os.ReadDir(r.gitDir); err != nil || len(entries) != 0 {
		t.Fatalf("invalid refs ran git: %v, %v", entries, err)
	}
	if after := r.o.Git(t, r.work, "ls-remote", "origin"); after != before {
		t.Fatalf("invalid refs changed origin:\n%s", after)
	}
}

func TestMergeBotStagingDeletesOnlyItsRefs(t *testing.T) {
	t.Parallel()
	r := newStagingBuildRig(t)
	built := r.stage(t)
	r.req.Push, r.req.ExpectSHA = true, built.SHA
	for _, n := range []string{"1", "2"} {
		r.req.Ref = stagingRef + n
		r.stage(t)
	}
	req := conflicts.DeleteRefsRequest{Repo: "o/r", Refs: []string{stagingRef + "1", "main", stagingRef + "2"}}
	if err := r.client.DeleteStagingRefs(t.Context(), req); err == nil || !strings.Contains(err.Error(), "400") {
		t.Fatalf("mixed ref delete = %v, want 400", err)
	}
	r.assertRef(t, stagingRef+"1", built.SHA)
	r.assertRef(t, stagingRef+"2", built.SHA)
	req.Refs = []string{stagingRef + "1", stagingRef + "2"}
	for range 2 {
		if err := r.client.DeleteStagingRefs(t.Context(), req); err != nil {
			t.Fatal(err)
		}
		r.assertNoRefs(t)
	}
	r.o.Git(t, r.work, "push", "origin", r.req.Base+":refs/heads/"+stagingRef+"1")
	fresh := httptest.NewServer(conflicts.NewHandler(t.TempDir(), r.o.URL(), 2))
	defer fresh.Close()
	if err := conflicts.NewClient(fresh.URL, fresh.Client()).DeleteStagingRefs(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	r.assertNoRefs(t)
}
