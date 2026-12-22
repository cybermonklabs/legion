package replay

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

var (
	since = time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	until = time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
)

func day(n int) time.Time { return since.Add(time.Duration(n)*24*time.Hour + time.Hour) }

// repoWithWindow makes a repository whose first commit lies before the window and holds base,
// then one commit inside the window for each element of changes, dated a day apart. The
// repository's work tree then holds census as its .gitattributes, uncommitted, as the head's.
func repoWithWindow(t *testing.T, base map[string]string, census string, changes ...map[string]string) string {
	t.Helper()
	repo := t.TempDir()
	testgit.Git(t, repo, "init", "-q", "-b", "main")
	testgit.CommitAt(t, repo, base, nil, "start", since.Add(-48*time.Hour))
	for i, files := range changes {
		testgit.CommitAt(t, repo, files, nil, "change "+string(rune('a'+i))+" (#"+string(rune('1'+i))+"00)", day(i))
	}
	testgit.Write(t, repo, map[string]string{".gitattributes": census})
	return repo
}

func replayIn(t *testing.T, repo string, stops []string, sc ShellCheck) (Result, string, error) {
	t.Helper()
	var out bytes.Buffer
	census, err := os.ReadFile(filepath.Join(repo, ".gitattributes"))
	if err != nil {
		t.Fatal(err)
	}
	res, err := Run(context.Background(), Options{
		Repo: repo, Ref: "main", Since: since, Until: until, Stops: stops,
		Census: census, ShellCheck: sc, Temp: t.TempDir(), Out: &out,
	})
	return res, out.String(), err
}

// TestSmallFilesRunInBatchesAndALargeFileAlone: the stop runs ShellCheck as the error gate
// does: up to 32 files to a call, each call one container that runs one process per file
// (tools.ShellCheck), and a file of 400 KiB or more in a call of its own that starts only once
// every other call has returned. No call's findings or error is lost.
func TestSmallFilesRunInBatchesAndALargeFileAlone(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{"big.sh": strings.Repeat("#", 409600)}
	for i := range 40 {
		files[fmt.Sprintf("%02d.sh", i)] = "echo\n"
	}
	testgit.Write(t, dir, files)
	var names []string
	for p := range files {
		names = append(names, p)
	}
	slices.Sort(names)
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		returned := 0
		var sizes, returnedBeforeBig []int
		release := make(chan struct{})
		check := func(_ context.Context, _ string, batch []string) ([]diag.Finding, error) {
			big := slices.Contains(batch, "big.sh")
			mu.Lock()
			sizes = append(sizes, len(batch))
			if big {
				returnedBeforeBig = append(returnedBeforeBig, returned)
				if len(batch) != 1 {
					t.Errorf("big.sh ran in the call %v, want a call of its own", batch)
				}
			}
			mu.Unlock()
			if !big {
				<-release
			}
			mu.Lock()
			returned++
			mu.Unlock()
			if slices.Contains(batch, "39.sh") {
				return nil, errors.New("planted: shellcheck exited 137")
			}
			return []diag.Finding{{Path: batch[0]}}, nil
		}
		type result struct {
			findings []diag.Finding
			err      error
		}
		done := make(chan result, 1)
		go func() {
			found, err := inBatches(t.Context(), check, dir, names)
			done <- result{found, err}
		}()
		synctest.Wait()
		started := slices.Clone(sizes)
		slices.Sort(started)
		if !slices.Equal(started, []int{8, 32}) {
			t.Errorf("calls before releasing the small batches = %v, want only the two small batches", started)
		}
		close(release)
		out := <-done
		slices.Sort(sizes)
		if !slices.Equal(sizes, []int{1, 8, 32}) {
			t.Errorf("call sizes %v, want 32 and 8 small files and big.sh alone", sizes)
		}
		if !slices.Equal(returnedBeforeBig, []int{2}) {
			t.Errorf("big.sh's call started when %v other calls had returned, want both small calls (2)", returnedBeforeBig)
		}
		if len(out.findings) != 2 || out.err == nil || !strings.Contains(out.err.Error(), "planted: shellcheck exited 137") {
			t.Fatalf("found %d findings, err %v; want the two clean calls' findings and the planted error", len(out.findings), out.err)
		}
	})
}

func noShellCheck(context.Context, string, []string) ([]diag.Finding, error) {
	panic("the census stop alone runs no ShellCheck")
}

func TestReplayCountsAnAddedPathWithNoClass(t *testing.T) {
	repo := repoWithWindow(t, map[string]string{"README.md": "r\n"},
		"*.md quality-class=markdown\n*.go quality-class=go\n",
		map[string]string{"x/y.go": "package y\n"},
		map[string]string{"planted/unclassified.qrk": "q\n", "docs/a.md": "a\n"},
	)
	res, out, err := replayIn(t, repo, []string{"census"}, noShellCheck)
	if err != nil {
		t.Fatal(err)
	}
	if res.Commits != 2 || res.AddedPaths != 3 {
		t.Fatalf("read %d commits and %d added paths, want 2 and 3", res.Commits, res.AddedPaths)
	}
	if len(res.CensusRefused) != 1 || res.CensusRefused[0].PullRequest != 200 || !slices.Equal(res.CensusRefused[0].Paths, []string{"planted/unclassified.qrk"}) {
		t.Fatalf("census refused %+v, want #200 with planted/unclassified.qrk", res.CensusRefused)
	}
	if !strings.Contains(out, "#200") || !strings.Contains(out, "planted/unclassified.qrk") {
		t.Fatalf("output %q names neither #200 nor its path", out)
	}
}

func TestReplayKeepsALiteralLineWithNoSlash(t *testing.T) {
	census := "go.mod quality-class=go-module\nCODEOWNERS quality-class=config\nlean-toolchain quality-class=lean\n"
	repo := repoWithWindow(t, map[string]string{"README": "r\n"}, census,
		map[string]string{"scripts/x/go.mod": "module x\n", "CODEOWNERS": "* @a\n", "a/lean-toolchain": "v4\n"},
	)
	res, _, err := replayIn(t, repo, []string{"census"}, noShellCheck)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.CensusRefused) != 0 {
		t.Fatalf("census refused %+v, want none: a literal line with no slash matches at any depth", res.CensusRefused)
	}
}

func TestReplayDropsASinglePathLineAddedInTheWindow(t *testing.T) {
	census := "*.md quality-class=markdown\n.github/scripts/ci-reads-convert quality-class=python\n"
	repo := repoWithWindow(t, map[string]string{"README.md": "r\n"}, census,
		map[string]string{".github/scripts/ci-reads-convert": "#!/usr/bin/env python3\n"},
	)
	res, _, err := replayIn(t, repo, []string{"census"}, noShellCheck)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.CensusRefused) != 1 || res.CensusRefused[0].Paths[0] != ".github/scripts/ci-reads-convert" {
		t.Fatalf("census refused %+v, want the path its own line names, since that line did not exist at the start", res.CensusRefused)
	}
}

func TestStartCensusKeepsGlobsAndLiteralsAndDropsAbsentPaths(t *testing.T) {
	head := "# a comment\n\n**/bin/* quality-class=shell\ngo.mod quality-class=go-module\na/kept quality-class=shell\na/gone quality-class=shell\n/b/rooted quality-class=text\nc/[x] quality-class=text\n"
	got := string(StartCensus([]byte(head), func(p string) bool { return p == "a/kept" }))
	want := "# a comment\n\n**/bin/* quality-class=shell\ngo.mod quality-class=go-module\na/kept quality-class=shell\nc/[x] quality-class=text\n"
	if got != want {
		t.Fatalf("StartCensus =\n%s\nwant\n%s", got, want)
	}
}

func TestReplaySplitsNewAndPresentShellCheckErrors(t *testing.T) {
	repo := repoWithWindow(t, map[string]string{"old.sh": "#!/bin/sh\nOLD\n"}, "*.sh quality-class=shell\n",
		map[string]string{"old.sh": "#!/bin/sh\nOLD\nNEW\n", "new.sh": "#!/bin/sh\nNEW\n"},
		map[string]string{"README": "no shell file\n"},
	)
	// A stand-in ShellCheck: one SC1087 for each line that reads OLD or NEW, on the copy it reads.
	fake := func(_ context.Context, dir string, files []string) ([]diag.Finding, error) {
		var found []diag.Finding
		for _, f := range files {
			data, err := os.ReadFile(filepath.Join(dir, f))
			if err != nil {
				return nil, err
			}
			for i, line := range strings.Split(string(data), "\n") {
				if line == "OLD" || line == "NEW" {
					found = append(found, diag.Finding{Tool: "shellcheck", Rule: "SC1087", Path: f, Line: i + 1, Message: "braces"})
				}
			}
		}
		return found, nil
	}
	res, out, err := replayIn(t, repo, []string{"shellcheck"}, fake)
	if err != nil {
		t.Fatal(err)
	}
	if res.ShellFiles != 2 {
		t.Fatalf("checked %d shell files, want 2", res.ShellFiles)
	}
	if len(res.ShellCheckRefused) != 1 || res.ShellCheckRefused[0].PullRequest != 100 {
		t.Fatalf("ShellCheck refused %+v, want #100 alone", res.ShellCheckRefused)
	}
	r := res.ShellCheckRefused[0]
	if r.New != 2 || r.Present != 1 {
		t.Fatalf("#100: %d new and %d present, want 2 new (new.sh:2, old.sh:3) and 1 present (old.sh:2)", r.New, r.Present)
	}
	if !strings.Contains(out, "new.sh:2 SC1087") || !strings.Contains(out, "old.sh:3 SC1087") || strings.Contains(out, "old.sh:2 ") {
		t.Fatalf("output %q does not list exactly the new errors", out)
	}
}

func TestReplayWithNoCommitIsUnknown(t *testing.T) {
	repo := repoWithWindow(t, map[string]string{"README.md": "r\n"}, "*.md quality-class=markdown\n")
	_, _, err := replayIn(t, repo, []string{"census", "shellcheck"}, noShellCheck)
	if err == nil || !strings.Contains(err.Error(), "UNKNOWN") {
		t.Fatalf("err = %v, want UNKNOWN", err)
	}
}

func TestReplayRefusesAHistoryThatDoesNotReachTheStart(t *testing.T) {
	src := repoWithWindow(t, map[string]string{"README.md": "r\n"}, "*.md quality-class=markdown\n",
		map[string]string{"a.md": "a\n"})
	shallow := t.TempDir()
	testgit.Git(t, shallow, "clone", "-q", "--depth=1", "--branch", "main", "file://"+src, ".")
	testgit.Write(t, shallow, map[string]string{".gitattributes": "*.md quality-class=markdown\n"})
	_, _, err := replayIn(t, shallow, []string{"census"}, noShellCheck)
	if err == nil || !strings.Contains(err.Error(), "shallow") {
		t.Fatalf("err = %v, want a refusal naming the shallow history", err)
	}
}
