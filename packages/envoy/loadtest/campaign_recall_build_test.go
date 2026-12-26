package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCampaignBuildsTheRecallTestAtItsCommit(t *testing.T) {
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "")
	repo := t.TempDir()
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-c", "user.email=campaign@example.invalid", "-c", "user.name=campaign"}, args...)...)
		cmd.Dir = repo
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, b)
		}
		return strings.TrimSpace(string(b))
	}
	write := func(name, text string) {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(repo, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(message string) string {
		git("add", ".")
		git("commit", "-q", "-m", message)
		return git("rev-parse", "HEAD")
	}
	test := func(say string) string {
		return "package recall\n\nimport (\n\t\"fmt\"\n\t\"testing\"\n)\n\nfunc TestDepth(t *testing.T) { fmt.Println(\"" + say + "\", " + say[strings.LastIndex(say, " ")+1:] + ") }\n"
	}
	git("init", "-q")
	write("go.mod", "module example.invalid/recall\n\ngo 1.22\n")
	write("depth.go", "package recall\n\nconst depth = 1\n")
	write("depth_test.go", test("depth"))
	write("testdata/check/queries.txt", "q1\n")
	server := commit("depth 1")
	write("depth.go", "package recall\n\nconst depth = 2\n")
	write("depth_test.go", test("fixed depth"))
	write("testdata/check/more.txt", "q2\n")
	fixed := commit("the test fixed, the server's depth 2")
	write("depth.go", "package recall\n\nconst depth, depthTwo = 2, 2\n")
	write("depth_test.go", test("fixed depthTwo"))
	serverCode := commit("a test that needs the server's depthTwo")
	write("depth.go", "package recall\n\nconst depth = 3\n")
	files := []string{"depth_test.go", "testdata/check/"}
	run := func(from string) (string, error) {
		out := filepath.Join(t.TempDir(), "recall.test")
		if err := (podCampaignTools{}).BuildRecallTest(context.Background(), repo, server, from, files, "example.invalid/recall", runtime.GOARCH, filepath.Join(t.TempDir(), "build.lock"), out); err != nil {
			return "", err
		}
		b, err := exec.Command(out, "-test.run", "^TestDepth$", "-test.v").CombinedOutput()
		return string(b), err
	}
	if out, err := run(server); err != nil || !strings.Contains(out, "depth 1\n") {
		t.Errorf("the test built at %s printed %q (%v), want the commit's depth 1", server, out, err)
	}
	if out, err := run(fixed); err != nil || !strings.Contains(out, "fixed depth 1\n") {
		t.Errorf("the test from %s built at %s printed %q (%v), want the fixed test at the server commit's depth 1", fixed, server, out, err)
	}
	if _, err := run(serverCode); err == nil || !strings.Contains(err.Error(), "depthTwo") {
		t.Errorf("the test from %s, which needs the server's depthTwo, built at %s with %v, want it refused", serverCode, server, err)
	}
	if trees := git("worktree", "list"); strings.Count(trees, "\n") != 0 {
		t.Errorf("the builds left the worktrees %q", trees)
	}
	got, err := (podCampaignTools{}).RecallTestFiles(context.Background(), repo, fixed, files)
	want := map[string]string{}
	for name, text := range map[string]string{"depth_test.go": test("fixed depth"), "testdata/check/queries.txt": "q1\n", "testdata/check/more.txt": "q2\n"} {
		sum := sha256.Sum256([]byte(text))
		want[name] = hex.EncodeToString(sum[:])
	}
	if err != nil || !maps.Equal(got, want) {
		t.Errorf("the test's files at %s are %v (%v), want %v", fixed, got, err, want)
	}
	if _, err := (podCampaignTools{}).RecallTestFiles(context.Background(), repo, server, []string{"testdata/none/"}); err == nil || !strings.Contains(err.Error(), "testdata/none/") {
		t.Errorf("the test's files under a directory the commit holds none of were read with %v, want it refused naming it", err)
	}
}
