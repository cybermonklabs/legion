package headadds

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// baseBranch is the branch this pull request is stacked on: the base is its merge base with HEAD
// where LEGION_BASE_SHA names none.
const baseBranch = "origin/legion/INFRA-8516"

// baseCommit is the commit the head is compared with, as a full commit name of the checkout at
// root: LEGION_BASE_SHA where set, else the merge base of HEAD and baseBranch. A checkout that
// names neither fails the test: a comparison with no base proves nothing.
func baseCommit(t *testing.T, root string) string {
	t.Helper()
	rev := os.Getenv("LEGION_BASE_SHA")
	if rev == "" {
		merged, err := git(root, "merge-base", "HEAD", baseBranch)
		if err != nil {
			t.Fatalf("no base to compare the head with: LEGION_BASE_SHA is unset, and the merge base of HEAD and %s could not be read: %v", baseBranch, err)
		}
		rev = merged
	}
	full, err := git(root, "rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
	if err != nil {
		t.Fatalf("the base %s names no commit of the checkout %s: %v", rev, root, err)
	}
	return full
}

// git runs git with args in dir and answers its trimmed standard output.
func git(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

// baseBinary is p built at the base, sha, once for each base commit: the source is the base's
// archive and the binary a fixed path under $TMPDIR, which every later run of the test reuses.
// Each is moved into place whole, so a run that stopped part way leaves nothing a later run takes
// for done.
func baseBinary(t *testing.T, root, sha string, p program) string {
	t.Helper()
	dir := filepath.Join(os.TempDir(), "headadds-base-"+sha)
	binary := filepath.Join(dir, p.name)
	if _, err := os.Stat(binary); err == nil {
		t.Logf("%s at the base %s: %s, built by an earlier run", p.name, sha, binary)
		return binary
	}
	started := time.Now()
	source := baseSource(t, root, sha, dir)
	build(t, filepath.Join(source, p.module), p.pkg, binary)
	t.Logf("%s at the base %s: built into %s in %s", p.name, sha, binary, time.Since(started).Round(time.Second))
	return binary
}

// baseSource is the base's tree, sha, archived into dir once for each base commit.
func baseSource(t *testing.T, root, sha, dir string) string {
	t.Helper()
	source := filepath.Join(dir, "src")
	if _, err := os.Stat(source); err == nil {
		return source
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	partial, err := os.MkdirTemp(dir, "src-")
	if err != nil {
		t.Fatal(err)
	}
	archive := exec.Command("bash", "-o", "pipefail", "-c", `git archive "$1" | tar -xf - -C "$2"`, "archive", sha, partial)
	archive.Dir = root
	if out, err := archive.CombinedOutput(); err != nil {
		_ = os.RemoveAll(partial)
		t.Fatalf("archive the base %s: %v\n%s", sha, err, out)
	}
	// A run beside this one may have moved its own archive into place first.
	if err := os.Rename(partial, source); err != nil {
		_ = os.RemoveAll(partial)
		if _, statErr := os.Stat(source); statErr != nil {
			t.Fatalf("move the base's archive into %s: %v", source, err)
		}
	}
	return source
}

// headBinary is p built from the checkout at root, as the head is: the working copy, with any
// change it holds.
func headBinary(t *testing.T, root string, p program) string {
	t.Helper()
	started := time.Now()
	binary := filepath.Join(t.TempDir(), p.name)
	build(t, filepath.Join(root, p.module), p.pkg, binary)
	t.Logf("%s at the head: built in %s", p.name, time.Since(started).Round(time.Second))
	return binary
}

// build runs go build -trimpath of pkg in module, into a file of this process's beside binary that
// it then renames to binary.
func build(t *testing.T, module, pkg, binary string) {
	t.Helper()
	partial := binary + ".partial-" + strconv.Itoa(os.Getpid())
	cmd := exec.Command("go", "build", "-trimpath", "-o", partial, pkg)
	cmd.Dir = module
	if out, err := cmd.CombinedOutput(); err != nil {
		_ = os.Remove(partial)
		t.Fatalf("go build -trimpath %s in %s: %v\n%s", pkg, module, err, out)
	}
	if err := os.Rename(partial, binary); err != nil {
		t.Fatal(err)
	}
}
