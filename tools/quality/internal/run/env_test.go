package run

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/gitx"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

func TestDefaultCache(t *testing.T) {
	for _, c := range []struct {
		name                       string
		quality, runner, xdg, home string
		want                       string
	}{
		{name: "QUALITY_CACHE first", quality: "/q", runner: "/r", xdg: "/x", home: "/h", want: "/q"},
		{name: "RUNNER_TEMP on a runner", runner: "/r", xdg: "/x", home: "/h", want: "/r/quality-cache"},
		{name: "XDG_CACHE_HOME", xdg: "/x", home: "/h", want: "/x/legion-quality"},
		{name: "the user's cache under HOME", home: "/h", want: "/h/.cache/legion-quality"},
		{name: "no directory at all", want: ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("QUALITY_CACHE", c.quality)
			t.Setenv("RUNNER_TEMP", c.runner)
			t.Setenv("XDG_CACHE_HOME", c.xdg)
			t.Setenv("HOME", c.home)
			if got := DefaultCache(); got != c.want {
				t.Fatalf("DefaultCache() = %q, want %q", got, c.want)
			}
		})
	}
}

func TestNewEnvResolvesTheRevisionsAndSetsTheDeadline(t *testing.T) {
	repo := testgit.Init(t, map[string]string{"a.sh": "echo\n"})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	head := testgit.Commit(t, repo, map[string]string{"a.sh": "echo 2\n"}, nil, "head")
	env, err := NewEnv(context.Background(), repo, "HEAD~1", "HEAD", t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if env.Base != base || env.Head != head {
		t.Fatalf("Base %q, Head %q; want the SHAs %q and %q", env.Base, env.Head, base, head)
	}
	if env.Repo != repo || env.HeadRoot != repo || env.BaseRoot != "" || env.Deadline != 6*time.Minute {
		t.Fatalf("Repo %q, HeadRoot %q, BaseRoot %q, Deadline %v; want %q twice, \"\" and 6m0s", env.Repo, env.HeadRoot, env.BaseRoot, env.Deadline, repo)
	}
	if _, err := NewEnv(context.Background(), repo, "no-such-branch", "HEAD", t.TempDir(), t.TempDir()); err == nil {
		t.Fatal("NewEnv of an unknown base returned no error")
	}
	if _, err := NewEnv(context.Background(), repo, "HEAD~1", "HEAD", t.TempDir(), ""); err == nil {
		t.Fatal("NewEnv with no cache directory returned no error")
	}
}

// classOf is env.Classes for one path.
func classOf(t *testing.T, env Env, side, path string) string {
	t.Helper()
	got, err := env.Classes(context.Background(), side, []string{path})
	if err != nil {
		t.Fatal(err)
	}
	return got[path]
}

func TestClassesReadEachSidesAttributes(t *testing.T) {
	repo := testgit.Init(t, map[string]string{".gitattributes": "x quality-class=shell\n", "x": "echo\n"})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	head := testgit.Commit(t, repo, map[string]string{".gitattributes": "x quality-class=sql\n"}, nil, "reclassify")
	env, err := NewEnv(context.Background(), repo, base, head, t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if got := classOf(t, env, "base", "x"); got != "shell" {
		t.Errorf("the base's class of x = %q, want shell", got)
	}
	if got := classOf(t, env, "head", "x"); got != "sql" {
		t.Errorf("the head's class of x = %q, want sql", got)
	}
	if _, err := env.Classes(context.Background(), "middle", []string{"x"}); err == nil {
		t.Error("Classes of a side that is neither base nor head returned no error")
	}
}

// TestHeadSideReadsTheHeadCommitNotTheWorkTree: on a workstation the checked-out tree need not be
// the head, so the head side's classes and configuration come from the head commit itself.
func TestHeadSideReadsTheHeadCommitNotTheWorkTree(t *testing.T) {
	repo := testgit.Init(t, map[string]string{".gitattributes": "x quality-class=shell\n", "x": "echo\n"})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	head := testgit.Commit(t, repo, map[string]string{".gitattributes": "x quality-class=sql\n", ".tool.json": "{\"head\": true}\n"}, nil, "reclassify")
	// The work tree is moved off the head: other attributes and another configuration copy.
	testgit.Write(t, repo, map[string]string{".gitattributes": "x quality-class=markdown\n", ".tool.json": "{\"worktree\": true}\n"})
	env, err := NewEnv(context.Background(), repo, base, head, t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if got := classOf(t, env, "head", "x"); got != "sql" {
		t.Errorf("the head's class of x = %q, want the head commit's sql, not the work tree's", got)
	}
	path, headCopy, err := env.ConfigSource(context.Background(), ".tool.json")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !headCopy || string(data) != "{\"head\": true}\n" {
		t.Errorf("the configuration the base lacks reads %q (head copy %v), want the head commit's copy", data, headCopy)
	}
}

func TestClassesAreReadInOneGitProcessPerBatch(t *testing.T) {
	files := map[string]string{".gitattributes": "*.sh quality-class=shell\n*.md quality-class=markdown\n"}
	head := map[string]string{}
	for _, p := range []string{"a.sh", "b.sh", "c.sh", "d.sh", "e.sh"} {
		files[p] = "echo base\n"
		head[p] = "echo head\n"
	}
	repo := testgit.Init(t, files)
	baseSHA := testgit.Git(t, repo, "rev-parse", "HEAD")
	headSHA := testgit.Commit(t, repo, head, nil, "head")
	// batch is one call of census.ClassifyAt: its source ("" is the work tree) and path count.
	type batch struct {
		source string
		paths  int
	}
	var mu sync.Mutex
	var batches []batch
	classify := func(ctx context.Context, repo, source string, paths []string) (map[string]string, error) {
		mu.Lock()
		batches = append(batches, batch{source, len(paths)})
		mu.Unlock()
		return census.ClassifyAt(ctx, repo, source, paths)
	}
	env, err := newEnv(context.Background(), repo, baseSHA, headSHA, t.TempDir(), t.TempDir(), classify)
	if err != nil {
		t.Fatal(err)
	}
	changes, err := gitx.Changes(context.Background(), repo, baseSHA, headSHA)
	if err != nil {
		t.Fatal(err)
	}
	tool := shellTool()
	tool.run = func(_ context.Context, _ Env, side Side, _ Plan) (Result, error) {
		res := Result{Version: "0.11.0", Inputs: len(side.Files)}
		for _, p := range append([]string{"README.md", "notes.md"}, side.Files...) {
			res.Findings = append(res.Findings, diag.Finding{Tool: "shellcheck", Rule: "SC2086", Path: p, Message: "m"})
		}
		return res, nil
	}
	row := Execute(context.Background(), tool, env, changes)
	requireStatus(t, row, StatusRan)
	// One batch of the five changed files at each side, then one of the two paths that only the
	// findings name at each side. Each side reads its own commit's attributes.
	want := []batch{{baseSHA, 5}, {headSHA, 5}, {baseSHA, 2}, {headSHA, 2}}
	if !reflect.DeepEqual(batches, want) {
		t.Fatalf("classify batches = %+v, want %+v", batches, want)
	}
	// A second tool over the same change asks git nothing more.
	before := len(batches)
	Execute(context.Background(), shellTool(), env, changes)
	if classOf(t, env, "head", "a.sh") != "shell" || len(batches) != before {
		t.Fatalf("a second pass ran classify %d more times, want 0", len(batches)-before)
	}
}

// blockedGitRead runs a real Git read against a FIFO. Before its context ends it must still be
// blocked; after the deadline it must return promptly. The fallback releases the FIFO even if a
// regression left git running without the caller's context.
func blockedGitRead(t *testing.T, fifo string, read func(context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- read(ctx) }()
	select {
	case err := <-done:
		if err == nil || ctx.Err() != context.DeadlineExceeded {
			t.Fatalf("Git read returned %v before its deadline, want a blocked read ended by cancellation", err)
		}
	case <-time.After(5 * time.Second):
		// RDWR opens without a peer and releases a reader waiting in open.
		fd, err := syscall.Open(fifo, syscall.O_RDWR|syscall.O_NONBLOCK, 0)
		if err == nil {
			_ = syscall.Close(fd)
		}
		select {
		case <-done:
		case <-time.After(time.Second):
		}
		t.Fatal("the blocked Git read did not stop promptly after its 1s deadline")
	}
}

func TestClassesCancellationStopsBlockedCheckAttr(t *testing.T) {
	repo := testgit.Init(t, map[string]string{".gitattributes": "x quality-class=shell\n", "x": "echo\n"})
	env, err := NewEnv(context.Background(), repo, "HEAD", "HEAD", t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if classOf(t, env, "base", "x") != "shell" {
		t.Fatal("the unblocked control did not classify x")
	}
	fifo := filepath.Join(repo, ".git", "info", "attributes")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	blockedGitRead(t, fifo, func(ctx context.Context) error {
		_, err := env.Classes(ctx, "head", []string{"x"})
		return err
	})
}

func TestConfigSourceCancellationStopsBlockedConfigurationRead(t *testing.T) {
	repo := testgit.Init(t, map[string]string{".tool.json": "{\"base\": true}\n"})
	env, err := NewEnv(context.Background(), repo, "HEAD", "HEAD", t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	control, err := NewEnv(context.Background(), repo, "HEAD", "HEAD", t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := control.ConfigSource(context.Background(), ".tool.json"); err != nil {
		t.Fatalf("the unblocked control: %v", err)
	}
	oid := testgit.Git(t, repo, "rev-parse", "HEAD:.tool.json")
	object := filepath.Join(repo, ".git", "objects", oid[:2], oid[2:])
	content, err := os.ReadFile(object)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(object); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(object, 0o600); err != nil {
		t.Fatal(err)
	}
	blockedGitRead(t, object, func(ctx context.Context) error {
		_, _, err := env.ConfigSource(ctx, ".tool.json")
		return err
	})
	if err := os.Remove(object); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(object, content, 0o444); err != nil {
		t.Fatal(err)
	}
	if _, _, err := env.ConfigSource(context.Background(), ".tool.json"); err != nil {
		t.Fatalf("a cancelled read was cached instead of reading the restored configuration: %v", err)
	}
}
