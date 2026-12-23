package run

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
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
	if want := map[string]time.Duration{census.Golangci: 9 * time.Minute}; !reflect.DeepEqual(env.Deadlines, want) {
		t.Fatalf("Deadlines %v, want %v: golangci-lint alone has a deadline of its own", env.Deadlines, want)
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
	got, err := env.Classes(side, []string{path})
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
	if _, err := env.Classes("middle", []string{"x"}); err == nil {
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
	path, headCopy, err := env.ConfigSource(".tool.json")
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

func TestClassesStopWhenTheReportIsCanceled(t *testing.T) {
	repo := testgit.Init(t, map[string]string{
		".gitattributes": "*.sh quality-class=shell\n",
		"cached.sh":      "echo cached\n",
		"unread.sh":      "echo unread\n",
	})
	rev := testgit.Git(t, repo, "rev-parse", "HEAD")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env, err := NewEnv(ctx, repo, rev, rev, t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if got := classOf(t, env, "head", "cached.sh"); got != "shell" {
		t.Fatalf("the class before cancellation = %q, want shell", got)
	}
	cancel()
	if got := classOf(t, env, "head", "cached.sh"); got != "shell" {
		t.Fatalf("the cached class after cancellation = %q, want shell", got)
	}
	got, err := env.Classes("head", []string{"unread.sh"})
	if err == nil || !strings.Contains(err.Error(), context.Canceled.Error()) {
		t.Fatalf("Classes after report cancellation = %v, %v; want a cancellation error", got, err)
	}
	if got != nil {
		t.Fatalf("Classes after report cancellation returned %v, want no classes", got)
	}
}

func TestConfigSourceStopsWhenTheReportIsCanceled(t *testing.T) {
	repo := testgit.Init(t, map[string]string{
		".cached.json": "{}\n",
		".unread.json": "{\"unread\": true}\n",
	})
	rev := testgit.Git(t, repo, "rev-parse", "HEAD")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env, err := NewEnv(ctx, repo, rev, rev, t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cached, cachedHead, err := env.ConfigSource(".cached.json")
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if path, headCopy, err := env.ConfigSource(".cached.json"); err != nil || path != cached || headCopy != cachedHead {
		t.Fatalf("the cached configuration after cancellation = %q, %v, %v; want %q, %v, nil", path, headCopy, err, cached, cachedHead)
	}
	path, headCopy, err := env.ConfigSource(".unread.json")
	if err == nil || !strings.Contains(err.Error(), context.Canceled.Error()) {
		t.Fatalf("ConfigSource after report cancellation = %q, %v, %v; want a cancellation error", path, headCopy, err)
	}
	if path != "" || headCopy {
		t.Fatalf("ConfigSource after report cancellation = %q, %v; want no configuration copy", path, headCopy)
	}
}

// TestNarrowedReadsStopWhenTheNarrowerContextEnds: the report narrows Env's reads to the job's
// deadline before the tools run. A read that starts after that narrower context ends fails at once,
// although the report's context is still live. (run.Execute names the narrower context's cause.)
func TestNarrowedReadsStopWhenTheNarrowerContextEnds(t *testing.T) {
	repo := testgit.Init(t, map[string]string{
		".gitattributes": "*.sh quality-class=shell\n",
		"unread.sh":      "echo unread\n",
		".unread.json":   "{}\n",
	})
	rev := testgit.Git(t, repo, "rev-parse", "HEAD")
	report, stopReport := context.WithCancel(context.Background())
	defer stopReport()
	env, err := NewEnv(report, repo, rev, rev, t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	job, endJob := context.WithCancel(report)
	env.Narrow(job)
	endJob()
	if classes, err := env.Classes("head", []string{"unread.sh"}); err == nil || len(classes) != 0 || !strings.Contains(err.Error(), context.Canceled.Error()) {
		t.Fatalf("Classes after the narrower context ended = %v, %v; want a cancellation error", classes, err)
	}
	if path, _, err := env.ConfigSource(".unread.json"); err == nil || path != "" || !strings.Contains(err.Error(), context.Canceled.Error()) {
		t.Fatalf("ConfigSource after the narrower context ended = %q, %v; want a cancellation error", path, err)
	}
	if report.Err() != nil {
		t.Fatal("the report's own context ended; the test must show the narrower one stops the read")
	}
}

func TestSelectionReadCancellationNamesTheReportCause(t *testing.T) {
	repo := testgit.Init(t, map[string]string{
		".gitattributes": "*.sh quality-class=shell\n",
		"a.sh":           "echo\n",
	})
	rev := testgit.Git(t, repo, "rev-parse", "HEAD")
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	env, err := NewEnv(ctx, repo, rev, rev, t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tool := shellTool()
	cause := errors.New("the job's deadline left no time for the quality report")
	cancel(cause)
	row := Execute(ctx, tool, env, []gitx.Change{{Status: 'M', Path: "a.sh"}})
	requireStatus(t, row, StatusFailed)
	if row.Reason != cause.Error() {
		t.Fatalf("selection failure = %q, want the report cause %q", row.Reason, cause.Error())
	}
	if len(tool.calls) != 0 {
		t.Fatalf("the tool was called after selection cancellation: %v", tool.calls)
	}
}

func TestConfigurationReadCancellationNamesTheReportCause(t *testing.T) {
	repo := testgit.Init(t, map[string]string{
		".gitattributes": yamlClass,
		".ryl.toml":      truthyOn,
		"a.yaml":         "a: 1\n",
	})
	rev := testgit.Git(t, repo, "rev-parse", "HEAD")
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	env, err := NewEnv(ctx, repo, rev, rev, t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tool := fakeRyl(t)
	changes := []gitx.Change{{Status: 'M', Path: "a.yaml"}}
	// Selection has already read these classes when the report reaches configuration.
	if _, _, _, err := Select(tool, env, changes); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("the job's deadline left no time for the quality report")
	cancel(cause)
	row := Execute(ctx, tool, env, changes)
	requireStatus(t, row, StatusFailed)
	if row.Reason != cause.Error() {
		t.Fatalf("configuration failure = %q, want the report cause %q", row.Reason, cause.Error())
	}
	if len(tool.calls) != 0 {
		t.Fatalf("the tool was called after configuration cancellation: %v", tool.calls)
	}
	path, headCopy, readErr := env.ConfigSource(".ryl.toml")
	if path != "" || headCopy || !errors.Is(readErr, context.Canceled) {
		t.Fatalf("ConfigSource = %q, %v, %v; want no copy and the Git cancellation error", path, headCopy, readErr)
	}
	if _, _, err := env.ConfigSource(".ryl.toml"); err != readErr {
		t.Fatalf("memoized configuration error = %v, want the same error %v", err, readErr)
	}
}

func TestFindingClassReadCancellationNamesTheReportCause(t *testing.T) {
	for _, side := range []string{"base", "head"} {
		t.Run(side, func(t *testing.T) {
			repo := testgit.Init(t, map[string]string{
				".gitattributes": "*.sh quality-class=shell\n",
				"a.sh":           "echo base\n",
				"unchanged.sh":   "echo unchanged\n",
			})
			base := testgit.Git(t, repo, "rev-parse", "HEAD")
			head := testgit.Commit(t, repo, map[string]string{"a.sh": "echo head\n"}, nil, "head")
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			reading := make(chan struct{})
			classify := func(readCtx context.Context, repo, source string, paths []string) (map[string]string, error) {
				if len(paths) == 1 && paths[0] == "unchanged.sh" {
					if readCtx != ctx || readCtx.Err() != nil {
						t.Error("uncached finding read did not start under the live memoized report context")
					}
					close(reading)
					<-readCtx.Done()
					return nil, readCtx.Err()
				}
				return census.ClassifyAt(readCtx, repo, source, paths)
			}
			env, err := newEnv(ctx, repo, base, head, t.TempDir(), t.TempDir(), classify)
			if err != nil {
				t.Fatal(err)
			}
			env.BaseRoot = repo
			tool := shellTool()
			tool.run = func(_ context.Context, _ Env, s Side, _ Plan) (Result, error) {
				res := Result{Version: "0.11.0", Inputs: len(s.Files)}
				if s.Name == side {
					res.Findings = []diag.Finding{{Tool: census.ShellCheck, Path: "unchanged.sh", Rule: "SC2086", Message: "finding outside the change"}}
				}
				return res, nil
			}
			done := make(chan Row, 1)
			finished := make(chan struct{})
			go func() {
				defer close(finished)
				done <- Execute(ctx, tool, env, []gitx.Change{{Status: 'M', Path: "a.sh"}})
			}()
			t.Cleanup(func() {
				cancel(nil)
				select {
				case <-finished:
				case <-time.After(10 * time.Second):
					t.Error("finding classification did not finish cancellation")
				}
			})
			select {
			case <-reading:
			case <-time.After(10 * time.Second):
				t.Fatal("the successful adapter's uncached finding was not classified")
			}
			cause := errors.New("the job's deadline left no time for the quality report")
			cancel(cause)
			select {
			case row := <-done:
				requireStatus(t, row, StatusFailed)
				if want := side + ": " + cause.Error(); row.Reason != want {
					t.Fatalf("finding classification failure = %q, want %q", row.Reason, want)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("finding classification ignored report cancellation")
			}
		})
	}
}

// The base side of a file tool with no base worktree reads each file's blob from the base commit
// (root's gitx.Blobs) on the report's context. A report that ends during that read names its own
// cause, not the error of the git process it stopped.
func TestBaseBlobReadCancellationNamesTheReportCause(t *testing.T) {
	if runtime.GOOS == "windows" || runtime.GOOS == "plan9" {
		t.Skip("the blocking Git wrapper requires a POSIX shell")
	}
	repo := testgit.Init(t, map[string]string{
		".gitattributes": "*.sh quality-class=shell\n",
		"a.sh":           "echo base\n",
	})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	head := testgit.Commit(t, repo, map[string]string{"a.sh": "echo head\n"}, nil, "head")
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	env, err := NewEnv(ctx, repo, base, head, t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	reading := filepath.Join(t.TempDir(), "reading")
	if output, err := exec.Command("mkfifo", reading).CombinedOutput(); err != nil {
		t.Fatalf("create Git readiness pipe: %v: %s", err, output)
	}
	ready, err := os.OpenFile(reading, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer ready.Close()
	if err := ready.SetReadDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
if [ "$3" = cat-file ] && [ "$4" = --batch ]; then
	printf x > "$QUALITY_TEST_BLOB_READING"
	exec sleep 60
fi
exec "$QUALITY_TEST_REAL_GIT" "$@"
`
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("QUALITY_TEST_REAL_GIT", realGit)
	t.Setenv("QUALITY_TEST_BLOB_READING", reading)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	tool := shellTool()
	done := make(chan Row, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		done <- Execute(ctx, tool, env, []gitx.Change{{Status: 'M', Path: "a.sh"}})
	}()
	t.Cleanup(func() {
		cancel(nil)
		// Join before t.Setenv restores PATH, so every git the row starts is the wrapper.
		select {
		case <-finished:
		case <-time.After(10 * time.Second):
			t.Error("the base blob read did not finish cancellation")
		}
	})
	// The wrapper acknowledges the actual cat-file request before waiting for cancellation.
	var signal [1]byte
	if _, err := io.ReadFull(ready, signal[:]); err != nil || signal[0] != 'x' {
		t.Fatalf("the base blob read did not acknowledge readiness: %v", err)
	}
	cause := errors.New("the job's deadline left no time for the quality report")
	cancel(cause)
	select {
	case row := <-done:
		requireStatus(t, row, StatusFailed)
		if want := "base: " + cause.Error(); row.Reason != want {
			t.Fatalf("base blob read failure = %q, want %q", row.Reason, want)
		}
		if tool.ran("base") || tool.ran("head") {
			t.Fatalf("the tool ran after the base blob read was cancelled: %v", tool.calls)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the base blob read ignored report cancellation")
	}
}
