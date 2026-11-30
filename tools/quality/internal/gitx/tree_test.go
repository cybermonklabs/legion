package gitx

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/proc"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

// TestMain gives the package's execution trees a user cache of their own, so no test run leaves
// a tree in the real one.
func TestMain(m *testing.M) {
	cache, err := os.MkdirTemp("", "gitx-state-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Setenv("XDG_STATE_HOME", cache)
	code := m.Run()
	os.RemoveAll(cache)
	os.Exit(code)
}

// fixture is a bare origin, the seed clone whose pushes move origin's main (the target), and the
// caller: a clone of origin, the checkout a developer pushes from.
type fixture struct{ origin, seed, caller string }

// newFixture makes a fixture whose first commit holds files. The git commands a Tree runs read
// the global configuration hostileGlobal writes; the fixture's own commands read none.
func newFixture(t *testing.T, files map[string]string) fixture {
	t.Helper()
	hostileGlobal(t)
	seed := testgit.Init(t, files)
	root := t.TempDir()
	origin := filepath.Join(root, "origin.git")
	testgit.Git(t, root, "clone", "-q", "--bare", seed, origin)
	caller := filepath.Join(root, "caller")
	testgit.Git(t, root, "clone", "-q", origin, caller)
	return fixture{origin: origin, seed: seed, caller: caller}
}

// moveTarget commits files on the seed, pushes it to origin's main and returns the new tip.
func (f fixture) moveTarget(t *testing.T, files map[string]string) string {
	t.Helper()
	tip := testgit.Commit(t, f.seed, files, nil, "the target moves")
	testgit.Git(t, f.seed, "push", "-q", f.origin, "HEAD:refs/heads/main")
	return tip
}

// worktree adds a detached worktree of the caller named name and returns its directory.
func (f fixture) worktree(t *testing.T, name string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	testgit.Git(t, f.caller, "worktree", "add", "-q", "--detach", dir)
	return dir
}

// hostileGlobal points git's global configuration at a file that signs every commit with a
// program that fails, runs a failing hook for every event a Check could fire, and writes each
// checked-out line with CRLF: a Tree command that let any reach it would fail or change the tree.
func hostileGlobal(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	hooks := filepath.Join(dir, "hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"post-checkout", "reference-transaction", "pre-commit", "post-commit", "post-merge"} {
		hook := "#!/bin/sh\necho \"the user's $0 hook ran\" >&2\nexit 1\n"
		if err := os.WriteFile(filepath.Join(hooks, name), []byte(hook), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	config := filepath.Join(dir, "gitconfig")
	content := fmt.Sprintf("[commit]\n\tgpgsign = true\n[gpg]\n\tprogram = false\n[core]\n\thooksPath = %s\n\tautocrlf = true\n", hooks)
	if err := os.WriteFile(config, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", config)
}

func openTree(t *testing.T, caller string) *Tree {
	t.Helper()
	tree, err := OpenTree(context.Background(), caller)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := tree.Close(); err != nil {
			t.Error(err)
		}
	})
	return tree
}

func check(t *testing.T, tree *Tree, targetRef string) Checked {
	t.Helper()
	got, err := tree.Check(context.Background(), targetRef)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func fileIn(t *testing.T, dir, path string) string {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(path)))
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

func commonDir(t *testing.T, checkout string) string {
	t.Helper()
	return testgit.Git(t, checkout, "rev-parse", "--path-format=absolute", "--git-common-dir")
}

// treeHome is where a checkout's execution trees are: the user's state home, under the first 16
// hex digits of the SHA-256 of the checkout's absolute common directory.
func treeHome(t *testing.T, cache, checkout string) string {
	t.Helper()
	sum := sha256.Sum256([]byte(commonDir(t, checkout)))
	return filepath.Join(cache, "legion", "quality-prepush", hex.EncodeToString(sum[:])[:16])
}

func TestFixedTreeIsStableAcrossHeads(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "base\n"})
	cache := os.Getenv("XDG_STATE_HOME")
	tree := openTree(t, f.caller)
	wantDir := filepath.Join(treeHome(t, cache, f.caller), "main", "tree")
	if tree.Dir != wantDir || tree.Registration != "main" {
		t.Fatalf("Dir = %q, Registration = %q; want %q, main", tree.Dir, tree.Registration, wantDir)
	}
	// Outside the git directory, and with no path component Biome skips nested configurations
	// under (.git, .cache).
	if rel, err := filepath.Rel(commonDir(t, f.caller), tree.Dir); err == nil && !strings.HasPrefix(rel, "..") {
		t.Fatalf("the execution tree %s is inside the git directory", tree.Dir)
	}
	for _, part := range strings.Split(tree.Dir, string(filepath.Separator)) {
		if part == ".git" || part == ".cache" {
			t.Fatalf("the execution tree %s has a path component %s", tree.Dir, part)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(tree.Dir), "lock")); err != nil {
		t.Fatalf("no lock beside the tree: %v", err)
	}
	first := check(t, tree, "main")
	testgit.Commit(t, f.caller, map[string]string{"b.txt": "second head\n"}, nil, "second head")
	second := check(t, tree, "main")
	if first.Head == second.Head {
		t.Fatalf("both checks read HEAD %s; the fixture should have moved it", first.Head)
	}
	if tree.Dir != wantDir {
		t.Fatalf("Dir moved to %q", tree.Dir)
	}
	if got := fileIn(t, tree.Dir, "b.txt"); got != "second head\n" {
		t.Fatalf("the execution tree's b.txt = %q, want the second head's", got)
	}
	if err := tree.Close(); err != nil {
		t.Fatal(err)
	}
	// The same checkout opens the same tree again, and finds the merge it last checked there.
	again := openTree(t, f.caller)
	if again.Dir != wantDir {
		t.Fatalf("a second OpenTree gave Dir %q, want %q", again.Dir, wantDir)
	}
	if head := testgit.Git(t, again.Dir, "rev-parse", "HEAD"); head != second.Merge {
		t.Fatalf("the reopened tree is at %s, want the last merge %s", head, second.Merge)
	}

	other := openTree(t, f.worktree(t, "other"))
	wantOther := filepath.Join(treeHome(t, cache, f.caller), "worktrees", "other", "tree")
	if other.Dir != wantOther || other.Registration != filepath.Join("worktrees", "other") {
		t.Fatalf("the second worktree's Dir = %q, Registration = %q; want %q, worktrees/other", other.Dir, other.Registration, wantOther)
	}
	check(t, other, "main")
}

// A state home under .cache or .git is refused: Biome, run in a tree there, reads no nested
// biome.json (packages/claude-envoy's lint then fails on its own clean files).
func TestTreeUnderCacheOrGitIsRefused(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "base\n"})
	for _, name := range []string{".cache", ".git"} {
		t.Setenv("XDG_STATE_HOME", filepath.Join(t.TempDir(), name, "state"))
		_, err := OpenTree(context.Background(), f.caller)
		if err == nil || !strings.Contains(err.Error(), "path component "+name) {
			t.Errorf("a state home under %s: OpenTree = %v, want a refusal naming it", name, err)
		}
	}
}

// A check can be held to one commit of the target, as a CI run is to the base its merge was built
// on: a newer target tip is not taken.
func TestCheckCommitHoldsTheTarget(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "base\n"})
	first := f.moveTarget(t, map[string]string{"t1.txt": "1\n"})
	f.moveTarget(t, map[string]string{"t2.txt": "2\n"})
	tree := openTree(t, f.caller)
	checked, err := tree.CheckCommit(context.Background(), "main", first)
	if err != nil {
		t.Fatal(err)
	}
	if checked.Target != first {
		t.Fatalf("target %s, want the held commit %s", checked.Target, first)
	}
	if parent := testgit.Git(t, tree.Dir, "rev-parse", "HEAD^1"); parent != first {
		t.Fatalf("the merge's first parent is %s, want %s", parent, first)
	}
	if _, err := os.Stat(filepath.Join(tree.Dir, "t2.txt")); err == nil {
		t.Fatal("the newer target tip's file is in the checked tree")
	}
	if _, err := tree.CheckCommit(context.Background(), "main", strings.Repeat("0", 40)); err == nil {
		t.Fatal("a commit origin does not hold is accepted")
	}
}

func TestConcurrentCallerRunsShareOneLock(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "base\n"})
	first, err := OpenTree(context.Background(), f.caller)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Close() })

	opened := make(chan error, 1)
	go func() {
		second, err := OpenTree(context.Background(), f.caller)
		if err == nil {
			err = second.Close()
		}
		opened <- err
	}()
	select {
	case err := <-opened:
		t.Fatalf("a second OpenTree of the same checkout returned (%v) while the first held the lock", err)
	case <-time.After(300 * time.Millisecond):
	}

	// Another worktree of the same clone has a lock of its own.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	other, err := OpenTree(ctx, f.worktree(t, "other"))
	if err != nil {
		t.Fatalf("another worktree waited on the first worktree's lock: %v", err)
	}
	if err := other.Close(); err != nil {
		t.Fatal(err)
	}

	// A run whose context ends while it waits names the run that holds the lock.
	short, cancelShort := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancelShort()
	if _, err := OpenTree(short, f.caller); err == nil || !strings.Contains(err.Error(), "pid "+strconv.Itoa(os.Getpid())) {
		t.Fatalf("OpenTree with an ended context = %v, want an error naming the holder's pid %d", err, os.Getpid())
	}

	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-opened:
		if err != nil {
			t.Fatalf("the waiting OpenTree failed once the first closed: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the waiting OpenTree did not open within 10s of the first's Close")
	}
}

func TestMergeTreeNotHeadIsChecked(t *testing.T) {
	f := newFixture(t, map[string]string{"target.txt": "old\n", "head.txt": "old\n"})
	base := testgit.Git(t, f.caller, "rev-parse", "HEAD")
	target := f.moveTarget(t, map[string]string{"target.txt": "the target moved\n"})
	head := testgit.Commit(t, f.caller, map[string]string{"head.txt": "the head's edit\n"}, nil, "head")
	tree := openTree(t, f.caller)
	got := check(t, tree, "main")
	if got.Head != head || got.TargetRef != "main" || got.Target != target || got.MergeBase != base {
		t.Fatalf("Check = %+v; want Head %s, TargetRef main, Target %s, MergeBase %s", got, head, target, base)
	}
	for rev, want := range map[string]string{got.Merge + "^1": target, got.Merge + "^2": head, got.Merge + "^{tree}": got.TreeID, "HEAD": got.Merge} {
		if sha := testgit.Git(t, tree.Dir, "rev-parse", rev); sha != want {
			t.Errorf("%s in the execution tree = %s, want %s", rev, sha, want)
		}
	}
	if headTree := testgit.Git(t, f.caller, "rev-parse", "HEAD^{tree}"); got.TreeID == headTree {
		t.Fatalf("the checked tree is HEAD's own tree %s, although the target moved", headTree)
	}
	if file := fileIn(t, tree.Dir, "target.txt"); file != "the target moved\n" {
		t.Errorf("the execution tree's target.txt = %q, want the target's", file)
	}
	if file := fileIn(t, tree.Dir, "head.txt"); file != "the head's edit\n" {
		t.Errorf("the execution tree's head.txt = %q, want the head's", file)
	}
	if file := fileIn(t, f.caller, "target.txt"); file != "old\n" {
		t.Errorf("the caller's target.txt = %q: the check changed the caller's tree", file)
	}
}

func TestTargetMovementChangesCheckedTree(t *testing.T) {
	f := newFixture(t, map[string]string{"target.txt": "old\n", "head.txt": "old\n"})
	testgit.Commit(t, f.caller, map[string]string{"head.txt": "the head's edit\n"}, nil, "head")
	tree := openTree(t, f.caller)
	first := check(t, tree, "main")
	moved := f.moveTarget(t, map[string]string{"target.txt": "the target moved\n"})
	second := check(t, tree, "main")
	if second.Target != moved || second.Target == first.Target {
		t.Fatalf("the second check's target = %s, want the moved tip %s (the first's was %s)", second.Target, moved, first.Target)
	}
	if second.Head != first.Head {
		t.Fatalf("HEAD moved from %s to %s; the fixture moved only the target", first.Head, second.Head)
	}
	if second.Merge == first.Merge || second.TreeID == first.TreeID {
		t.Fatalf("the merge (%s, then %s) or its tree (%s, then %s) did not change when the target moved", first.Merge, second.Merge, first.TreeID, second.TreeID)
	}
	if file := fileIn(t, tree.Dir, "target.txt"); file != "the target moved\n" {
		t.Fatalf("the execution tree's target.txt = %q, want the moved target's", file)
	}
}

func TestMergeConflictIsIncomplete(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "base\n", "keep.txt": "keep\n"})
	tree := openTree(t, f.caller)
	before := check(t, tree, "main")
	f.moveTarget(t, map[string]string{"a.txt": "the target's side\n"})
	testgit.Commit(t, f.caller, map[string]string{"a.txt": "the head's side\n"}, nil, "head")
	_, err := tree.Check(context.Background(), "main")
	var conflict *ConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("Check of a conflicting head and target = %v, want a *ConflictError", err)
	}
	if !reflect.DeepEqual(conflict.Paths, []string{"a.txt"}) || !strings.Contains(err.Error(), "a.txt") {
		t.Fatalf("the conflict names %q (%v), want a.txt", conflict.Paths, err)
	}
	if head := testgit.Git(t, tree.Dir, "rev-parse", "HEAD"); head != before.Merge {
		t.Fatalf("the execution tree moved to %s on a conflict; it was at %s", head, before.Merge)
	}
	if file := fileIn(t, tree.Dir, "a.txt"); file != "base\n" {
		t.Fatalf("the execution tree's a.txt = %q after a conflict, want the earlier merge's", file)
	}
}

func TestDeterministicMergeForSameInputs(t *testing.T) {
	f := newFixture(t, map[string]string{"target.txt": "old\n", "head.txt": "old\n"})
	f.moveTarget(t, map[string]string{"target.txt": "the target moved\n"})
	testgit.Commit(t, f.caller, map[string]string{"head.txt": "the head's edit\n"}, nil, "head")
	tree := openTree(t, f.caller)
	first := check(t, tree, "main")
	// A second's pause would change a merge commit dated by the clock.
	time.Sleep(1100 * time.Millisecond)
	second := check(t, tree, "main")
	if first.Merge != second.Merge {
		t.Fatalf("the same target and head gave merges %s and %s", first.Merge, second.Merge)
	}
	// Another execution tree, at the same head, builds the same merge.
	other := openTree(t, f.worktree(t, "other"))
	if third := check(t, other, "main"); third.Merge != first.Merge {
		t.Fatalf("another worktree at the same head built %s, want %s", third.Merge, first.Merge)
	}
}

func TestExecutionFetchNeverTouchesCaller(t *testing.T) {
	f := newFixture(t, map[string]string{"target.txt": "old\n"})
	target := f.moveTarget(t, map[string]string{"target.txt": "the target moved\n"})
	tree := openTree(t, f.caller)
	first := check(t, tree, "main")
	if url := testgit.Git(t, tree.Dir, "config", "--get", "remote.origin.url"); url != f.origin {
		t.Fatalf("the execution repository's origin is %q, want the caller's %q", url, f.origin)
	}

	callerGitDir := filepath.Join(f.caller, ".git")
	refs := testgit.Git(t, f.caller, "for-each-ref")
	head := testgit.Git(t, f.caller, "rev-parse", "HEAD")
	config := fileIn(t, callerGitDir, "config")
	// A CI step that runs in the execution tree fetches one commit deep.
	testgit.Git(t, tree.Dir, "fetch", "-q", "--depth=1", "origin", target)
	if shallow := testgit.Git(t, tree.Dir, "rev-parse", "--is-shallow-repository"); shallow != "true" {
		t.Fatalf("the step's fetch left the execution repository shallow = %s; the fixture should make it shallow", shallow)
	}
	if _, err := os.Stat(filepath.Join(callerGitDir, "shallow")); !os.IsNotExist(err) {
		t.Fatalf("the caller has a shallow file after a fetch in the execution tree: %v", err)
	}
	if shallow := testgit.Git(t, f.caller, "rev-parse", "--is-shallow-repository"); shallow != "false" {
		t.Fatalf("the caller is shallow (%s) after a fetch in the execution tree", shallow)
	}
	if got := testgit.Git(t, f.caller, "for-each-ref"); got != refs {
		t.Fatalf("the caller's refs changed:\n%s\nwant:\n%s", got, refs)
	}
	if got := testgit.Git(t, f.caller, "rev-parse", "HEAD"); got != head {
		t.Fatalf("the caller's HEAD moved to %s from %s", got, head)
	}
	if got := fileIn(t, callerGitDir, "config"); got != config {
		t.Fatalf("the caller's config changed:\n%s\nwant:\n%s", got, config)
	}
	if status := testgit.Git(t, f.caller, "status", "--porcelain"); status != "" {
		t.Fatalf("the caller's tree changed:\n%s", status)
	}
	// The next check reads the whole history, although the step left the execution repository
	// shallow at the target's tip.
	if again := check(t, tree, "main"); again.Merge != first.Merge || again.MergeBase != first.MergeBase {
		t.Fatalf("the check after the step's shallow fetch = %+v, want %+v", again, first)
	}
}

func TestCallerHeadMovementIsSeen(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "base\n"})
	tree := openTree(t, f.caller)
	got := check(t, tree, "main")
	moved := testgit.Commit(t, f.caller, map[string]string{"a.txt": "moved\n"}, nil, "the caller moves")
	head, err := tree.CallerHead(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if head != moved || head == got.Head {
		t.Fatalf("CallerHead = %s, want the new commit %s (the check read %s)", head, moved, got.Head)
	}
}

// A git hook, such as pre-push, runs its commands with GIT_DIR and GIT_WORK_TREE naming the
// caller: a git command that kept them would check the merge out in the caller.
func TestCheckFromAGitHookLeavesTheCaller(t *testing.T) {
	f := newFixture(t, map[string]string{"target.txt": "old\n"})
	f.moveTarget(t, map[string]string{"target.txt": "the target moved\n"})
	head := testgit.Git(t, f.caller, "rev-parse", "HEAD")
	var dir string
	t.Run("in a hook's environment", func(t *testing.T) {
		t.Setenv("GIT_DIR", filepath.Join(f.caller, ".git"))
		t.Setenv("GIT_WORK_TREE", f.caller)
		t.Setenv("GIT_INDEX_FILE", filepath.Join(f.caller, ".git", "index"))
		tree := openTree(t, f.caller)
		check(t, tree, "main")
		dir = tree.Dir
	})
	if got := testgit.Git(t, f.caller, "rev-parse", "HEAD"); got != head {
		t.Fatalf("the caller's HEAD moved to %s from %s", got, head)
	}
	if status := testgit.Git(t, f.caller, "status", "--porcelain"); status != "" {
		t.Fatalf("the caller's tree changed:\n%s", status)
	}
	if file := fileIn(t, dir, "target.txt"); file != "the target moved\n" {
		t.Fatalf("the execution tree's target.txt = %q, want the target's", file)
	}
}

func TestCheckAfterCloseIsRefused(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "base\n"})
	tree, err := OpenTree(context.Background(), f.caller)
	if err != nil {
		t.Fatal(err)
	}
	if err := tree.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := tree.Check(context.Background(), "main"); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("Check after Close = %v, want an error saying the tree is closed", err)
	}
}

// A run that died left the process groups it recorded beside the tree's lock: the next OpenTree
// of the checkout ends them before anything checks the tree.
func TestOpenTreeEndsTheGroupsARunLeft(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "base\n"})
	tree := openTree(t, f.caller)
	token, err := tree.StartRun()
	if err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(), RunTokenEnv+"="+token)
	left, err := proc.RunCommand(context.Background(), proc.Command{ID: "left", Shell: "bash", Body: "sleep 60 &\n", Env: env})
	if err != nil || !proc.GroupAlive(left.PID) {
		t.Fatalf("no group was left running: %+v, %v", left, err)
	}
	t.Cleanup(func() { proc.EndGroup(left.PID) })
	if err := tree.RecordGroup(left.PID); err != nil {
		t.Fatal(err)
	}
	if err := tree.Close(); err != nil {
		t.Fatal(err)
	}
	again := openTree(t, f.caller)
	deadline := time.Now().Add(15 * time.Second)
	for proc.GroupAlive(left.PID) {
		if time.Now().After(deadline) {
			t.Fatal("the group the earlier run left still runs after OpenTree")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if raw, err := os.ReadFile(again.GroupsFile()); err != nil || strings.TrimSpace(string(raw)) != "" {
		t.Fatalf("the groups file still holds %q, %v", raw, err)
	}
}

// A recorded process group that no longer holds the run's own processes (its number reused by
// another program) is left alone, and a run that ended normally leaves nothing to end.
func TestOpenTreeLeavesAGroupItDidNotStart(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "base\n"})
	tree := openTree(t, f.caller)
	if _, err := tree.StartRun(); err != nil {
		t.Fatal(err)
	}
	// A group of another program, which holds no token of this run, under a recorded number.
	other, err := proc.RunCommand(context.Background(), proc.Command{ID: "other", Shell: "bash", Body: "sleep 60 &\n"})
	if err != nil || !proc.GroupAlive(other.PID) {
		t.Fatalf("no unrelated group: %+v, %v", other, err)
	}
	t.Cleanup(func() { proc.EndGroup(other.PID) })
	if err := tree.RecordGroup(other.PID); err != nil {
		t.Fatal(err)
	}
	if err := tree.Close(); err != nil {
		t.Fatal(err)
	}
	again := openTree(t, f.caller)
	time.Sleep(200 * time.Millisecond)
	if !proc.GroupAlive(other.PID) {
		t.Fatal("OpenTree ended a group that holds no process of the earlier run")
	}
	// A run that ended normally cleared its groups.
	if _, err := again.StartRun(); err != nil {
		t.Fatal(err)
	}
	if err := again.RecordGroup(other.PID); err != nil {
		t.Fatal(err)
	}
	if err := again.EndRun(); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(again.GroupsFile()); strings.Contains(string(raw), strconv.Itoa(other.PID)) {
		t.Fatalf("a run that ended normally left %q in the groups file", raw)
	}
}

// A caller that is a blobless partial clone, as a fresh agent checkout often is, is checked too:
// the execution repository fetches the blobs the caller never fetched from the same origin.
func TestCheckWorksOnAPartialClone(t *testing.T) {
	hostileGlobal(t)
	// big.txt changes on both sides, apart: the merge reads the merge base's blob of it, which a
	// blobless clone that checked out the target and then the head never fetched.
	base := "a\nb\nc\nd\ne\nf\ng\n"
	seed := testgit.Init(t, map[string]string{"big.txt": base})
	root := t.TempDir()
	origin := filepath.Join(root, "origin.git")
	testgit.Git(t, root, "clone", "-q", "--bare", seed, origin)
	testgit.Git(t, origin, "config", "uploadpack.allowFilter", "true")
	testgit.Git(t, origin, "config", "uploadpack.allowAnySHA1InWant", "true")
	testgit.Git(t, seed, "switch", "-q", "-c", "feat")
	head := testgit.Commit(t, seed, map[string]string{"big.txt": strings.Replace(base, "a\n", "A\n", 1)}, nil, "the change")
	testgit.Git(t, seed, "push", "-q", origin, "feat")
	testgit.Git(t, seed, "switch", "-q", "main")
	tip := testgit.Commit(t, seed, map[string]string{"big.txt": strings.Replace(base, "g\n", "G\n", 1)}, nil, "the target moves")
	testgit.Git(t, seed, "push", "-q", origin, "HEAD:refs/heads/main")
	caller := filepath.Join(root, "caller")
	testgit.Git(t, root, "clone", "-q", "--filter=blob:none", "file://"+origin, caller)
	testgit.Git(t, caller, "fetch", "-q", "origin", head)
	testgit.Git(t, caller, "checkout", "-q", "-B", "feat", head)
	tree := openTree(t, caller)
	checked, err := tree.Check(context.Background(), "main")
	if err != nil {
		t.Fatalf("Check of a partial clone: %v", err)
	}
	if checked.Target != tip {
		t.Fatalf("target %s, want %s", checked.Target, tip)
	}
	got, err := os.ReadFile(filepath.Join(tree.Dir, "big.txt"))
	if want := "A\nb\nc\nd\ne\nf\nG\n"; err != nil || string(got) != want {
		t.Fatalf("the checked tree's big.txt is %q, %v; want %q", got, err, want)
	}
}

// The checked merge reads neither the user's git configuration nor what a step wrote into the
// execution repository's: a file of the merge has the bytes GitHub's merge gives it.
func TestTheMergeReadsNoUserOrStepConfig(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "base\n"})
	tree := openTree(t, f.caller)
	check(t, tree, "main")
	if raw, err := os.ReadFile(filepath.Join(tree.Dir, "a.txt")); err != nil || string(raw) != "base\n" {
		t.Fatalf("a.txt holds %q, %v under the user's core.autocrlf; want %q", raw, err, "base\n")
	}
	// A step of the run sets the execution repository's own configuration.
	testgit.Git(t, tree.Dir, "config", "core.autocrlf", "true")
	if err := tree.Close(); err != nil {
		t.Fatal(err)
	}
	f.moveTarget(t, map[string]string{"a.txt": "moved\n"})
	again := openTree(t, f.caller)
	check(t, again, "main")
	if raw, err := os.ReadFile(filepath.Join(again.Dir, "a.txt")); err != nil || string(raw) != "moved\n" {
		t.Fatalf("a.txt holds %q, %v after a step set core.autocrlf in the tree; want %q", raw, err, "moved\n")
	}
}
