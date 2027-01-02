package main

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/tools/quality/internal/testgit"
)

func execute(args []string, stdout, stderr io.Writer) int {
	return executeContext(context.Background(), args, stdout, stderr)
}

func runQuality(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = execute(args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestCensusCommandExitsOneAndNamesTheUnknownValue(t *testing.T) {
	repo := testgit.Init(t, map[string]string{
		".gitattributes": ".gitattributes quality-class=config\n*.sh quality-class=shel\n",
		"x.sh":           "echo\n",
	})
	code, stdout, stderr := runQuality(t, "census", "--repo", repo)
	if code != 1 {
		t.Fatalf("exit %d, want 1; stdout %q, stderr %q", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "shel") || !strings.Contains(stderr, "x.sh") {
		t.Fatalf("stderr %q names neither the value shel nor its path x.sh", stderr)
	}
	if !strings.Contains(stdout, "tracked 2, unclassified 0, unknown 1") {
		t.Fatalf("stdout %q lacks the census line", stdout)
	}
}

func TestCensusCommandPrintsEachClassAndExitsZero(t *testing.T) {
	repo := testgit.Init(t, map[string]string{
		".gitattributes": ".gitattributes quality-class=config\n*.sh quality-class=shell\n",
		"x.sh":           "echo\n",
		"y.sh":           "echo\n",
	})
	code, stdout, stderr := runQuality(t, "census", "--repo", repo)
	if code != 0 {
		t.Fatalf("exit %d, want 0; stderr %q", code, stderr)
	}
	for _, want := range []string{"shell\t2\ttools: shellcheck\n", "config\t1\treason: ", "tracked 3, unclassified 0, unknown 0\n"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout %q lacks %q", stdout, want)
		}
	}
}

func TestRootCommandWithNoWordPrintsHelpAndExitsZero(t *testing.T) {
	code, stdout, stderr := runQuality(t)
	if code != 0 {
		t.Fatalf("exit %d, want 0; stderr %q", code, stderr)
	}
	if !strings.Contains(stdout, "census") {
		t.Fatalf("help %q does not list the census command", stdout)
	}
}

func TestUnknownWordExitsTwo(t *testing.T) {
	code, _, stderr := runQuality(t, "bogus")
	if code != 2 {
		t.Fatalf("exit %d, want 2; stderr %q", code, stderr)
	}
	if !strings.Contains(stderr, "bogus") {
		t.Fatalf("stderr %q does not name the unknown word", stderr)
	}
}

func TestUnknownFlagExitsTwo(t *testing.T) {
	code, _, stderr := runQuality(t, "census", "--nope")
	if code != 2 {
		t.Fatalf("exit %d, want 2; stderr %q", code, stderr)
	}
}

func TestExecuteContextExitsOneWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, args := range [][]string{{"--help"}, {"census", "--repo", t.TempDir()}} {
		var out, errOut bytes.Buffer
		code := executeContext(ctx, args, &out, &errOut)
		if code != 1 || !strings.Contains(errOut.String(), context.Canceled.Error()) {
			t.Fatalf("executeContext(%q) = %d, stderr %q; want exit 1 and context.Canceled", args, code, errOut.String())
		}
	}
}
