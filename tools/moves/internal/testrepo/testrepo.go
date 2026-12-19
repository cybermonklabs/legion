// Package testrepo makes the scratch git and jj checkouts the moves tests run in. Each lives in
// the test's own t.TempDir, and Isolate gives every git and jj command of the test, the code under
// test's included, a fixed identity and no configuration of the machine's or the user's, so a
// signing key, a hook, a merge driver or a jj revset alias of the machine never reaches a test.
package testrepo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
	"github.com/sjawhar/legion/tools/moves/internal/tsbridge"
)

// Isolate sets, for the rest of the test, the environment every git and jj command runs with:
// no system or global git configuration, a fixed git identity, and a jj configuration file of the
// test's own that holds only an identity. It uses t.Setenv, so a test that calls it cannot run in
// parallel with another.
func Isolate(t testing.TB) {
	t.Helper()
	config := filepath.Join(t.TempDir(), "jj.toml")
	if err := os.WriteFile(config, []byte("[user]\nname = \"moves test\"\nemail = \"moves@example.invalid\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{
		"GIT_CONFIG_NOSYSTEM": "1",
		"GIT_CONFIG_GLOBAL":   os.DevNull,
		"GIT_AUTHOR_NAME":     "moves test",
		"GIT_AUTHOR_EMAIL":    "moves@example.invalid",
		"GIT_COMMITTER_NAME":  "moves test",
		"GIT_COMMITTER_EMAIL": "moves@example.invalid",
		"JJ_CONFIG":           config,
	} {
		t.Setenv(name, value)
	}
}

// RequireJJ skips the test when jj is not on PATH, naming jj, and fails it instead on GitHub
// Actions, whose job installs jj for these tests: a skip there would be a green job with the jj
// half of the proof gone.
func RequireJJ(t testing.TB) {
	t.Helper()
	require(t, "jj", "jj is not on PATH, and on GitHub Actions the job installs it for this test", "jj is not on PATH: this test runs a jj checkout")
}

// RequireBun skips the test when bun is not on PATH, naming Bun, and fails it instead on GitHub
// Actions, whose job installs Bun for these tests: a skip there would be a green job with
// TypeScript's half of the proof gone. Under a Bazel target that declares the workspace's Bun
// install (the bun_checkout and source_tree tools publish it into LEGION_TEST_CHECKOUT), it gives
// the bridge that install's TypeScript (tsbridge.Provide), so the test reaches no npm registry.
func RequireBun(t testing.TB) {
	t.Helper()
	require(t, "bun", "bun is not on PATH, and on GitHub Actions the job installs Bun for this test", "bun is not on PATH: this test runs TypeScript in Bun")
	checkout := os.Getenv("LEGION_TEST_CHECKOUT")
	if checkout == "" {
		return
	}
	modules := filepath.Join(checkout, "node_modules")
	if _, err := os.Stat(modules); err != nil {
		return
	}
	if err := tsbridge.Provide(modules); err != nil {
		t.Fatal(err)
	}
}

// require skips the test with the message skip when program is not on PATH, and fails it with
// the message fail instead on GitHub Actions.
func require(t testing.TB, program, fail, skip string) {
	t.Helper()
	if _, err := exec.LookPath(program); err == nil {
		return
	}
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Fatal(fail)
	}
	t.Skip(skip)
}

// Bridge requires Bun (RequireBun) and returns a context whose bridge every tsbridge.Acquire
// under it shares, stopped when the test ends: one Bun process for the test and its subtests.
func Bridge(t *testing.T) context.Context {
	t.Helper()
	RequireBun(t)
	ctx, stop := tsbridge.With(context.Background())
	t.Cleanup(func() {
		if err := stop(); err != nil {
			t.Error(err)
		}
	})
	return ctx
}

// Git runs git in dir and returns its standard output with the trailing newline removed. A
// failure fails the test, naming the command and its standard error.
func Git(t testing.TB, dir string, args ...string) string {
	t.Helper()
	out, err := Try(dir, "git", args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// JJ runs jj in dir as Git runs git.
func JJ(t testing.TB, dir string, args ...string) string {
	t.Helper()
	out, err := Try(dir, "jj", args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Try runs a program in dir and returns its standard output with the trailing newline removed,
// or an error naming the command, its exit and its standard error.
func Try(dir, program string, args ...string) (string, error) {
	cmd := exec.Command(program, args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return strings.TrimRight(stdout.String(), "\n"), errors.New(program + " " + strings.Join(args, " ") + ": " + err.Error() + ": " + strings.TrimSpace(stderr.String()))
	}
	return strings.TrimRight(stdout.String(), "\n"), nil
}

// Init makes a git repository in a new temporary directory on branch main, writes files
// (repository-relative slash paths to their contents) and commits them. It returns the
// repository's directory.
func Init(t testing.TB, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	Git(t, dir, "init", "-q", "-b", "main")
	Commit(t, dir, files, nil, "base")
	return dir
}

// Commit writes files, removes the paths of remove, and commits every change of the work tree.
// It returns the new commit's SHA.
func Commit(t testing.TB, dir string, files map[string]string, remove []string, message string) string {
	t.Helper()
	Write(t, dir, files)
	for _, p := range remove {
		if err := os.RemoveAll(filepath.Join(dir, filepath.FromSlash(p))); err != nil {
			t.Fatal(err)
		}
	}
	Git(t, dir, "add", "-A")
	Git(t, dir, "commit", "-q", "--allow-empty", "--no-verify", "-m", message)
	return Git(t, dir, "rev-parse", "HEAD")
}

// Write writes files into the work tree without committing them.
func Write(t testing.TB, dir string, files map[string]string) {
	t.Helper()
	for p, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// Read returns the content of a work tree file, failing the test where it cannot be read.
func Read(t testing.TB, dir, p string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p)))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// Show returns the content of path at rev, read through git in dir.
func Show(t testing.TB, dir, rev, p string) string {
	t.Helper()
	return Git(t, dir, "show", rev+":"+p)
}

// Paths lists every file path the tree of rev holds, in git's order.
func Paths(t testing.TB, dir, rev string) []string {
	t.Helper()
	out := Git(t, dir, "ls-tree", "-r", "--name-only", "--full-tree", rev)
	if out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

// MoveCommit commits on parent the move m as a move pull request makes it, with legion-carry
// apply: m applied to parent's tree, with m's registry directory and its manifest.json added. It
// returns the commit, which no ref names.
func MoveCommit(t testing.TB, r *gitx.Repo, parent string, m manifest.Manifest) string {
	t.Helper()
	ctx := context.Background()
	tree := MoveTree(t, r, parent+"^{tree}", m)
	commit, err := r.CommitTree(ctx, nil, tree, []string{parent}, "move "+m.ID+"\n")
	if err != nil {
		t.Fatal(err)
	}
	return commit
}

// MoveTree is tree with m applied and m's registry directory added.
func MoveTree(t testing.TB, r *gitx.Repo, tree string, m manifest.Manifest) string {
	t.Helper()
	ctx := context.Background()
	moved, err := transform.Apply(ctx, r, tree, m)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	blob, err := r.HashBlob(ctx, append(data, '\n'))
	if err != nil {
		t.Fatal(err)
	}
	out, err := r.EditTree(ctx, moved, []gitx.Edit{{Path: manifest.RegistryDir + "/" + m.ID + "/manifest.json", Mode: "100644", OID: blob}})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// LegionCarryEnv names the legion-carry command Bazel built, by the runfiles path its target's env
// gives it ($(rlocationpath //tools/moves/cmd/legion-carry)), so under Bazel a test runs that binary
// from its runfiles and builds nothing with the host go.
const LegionCarryEnv = "LEGION_CARRY_BINARY"

// LegionCarry is the legion-carry command a test runs, in a directory that holds it alone, so a
// test can put that directory first on PATH. Under Bazel (TEST_SRCDIR set) it is the binary
// LegionCarryEnv names, and a target that names none fails the test by name rather than build the
// command. Outside Bazel it builds the command with go from src, the command's package directory
// relative to the test's own.
func LegionCarry(t testing.TB, src string) string {
	t.Helper()
	if srcdir := os.Getenv("TEST_SRCDIR"); srcdir != "" {
		runfile := os.Getenv(LegionCarryEnv)
		if runfile == "" {
			t.Fatalf("%s is unset under Bazel: the target holds //tools/moves/cmd/legion-carry in its data and names its rlocationpath in %s", LegionCarryEnv, LegionCarryEnv)
		}
		return filepath.Join(srcdir, runfile)
	}
	bin := filepath.Join(t.TempDir(), "legion-carry")
	build := exec.Command("go", "build", "-buildvcs=false", "-o", bin, src)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build %s: %v\n%s", src, err, out)
	}
	return bin
}
