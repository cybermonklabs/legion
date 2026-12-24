//go:build headadds

package headadds

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func baseCommit(t *testing.T, root string) string {
	t.Helper()
	rev := os.Getenv("LEGION_BASE_SHA")
	if rev == "" {
		t.Fatal("LEGION_BASE_SHA is unset: set it to the commit the head is compared with, the merge base of HEAD and the pull request's base branch (git merge-base HEAD origin/<base branch>)")
	}
	full, err := git(root, "rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
	if err != nil {
		t.Fatalf("LEGION_BASE_SHA, %s, names no commit of the checkout %s: %v", rev, root, err)
	}
	return full
}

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

func baseSource(t *testing.T, root, sha, dir string) string {
	t.Helper()
	started := time.Now()
	source := filepath.Join(dir, "src")
	if err := os.Mkdir(source, 0o755); err != nil {
		t.Fatal(err)
	}
	archive := exec.Command("bash", "-o", "pipefail", "-c", `git archive "$1" | tar -xf - -C "$2"`, "archive", sha, source)
	archive.Dir = root
	if out, err := archive.CombinedOutput(); err != nil {
		t.Fatalf("archive the base %s: %v\n%s", sha, err, out)
	}
	t.Logf("the base %s: archived into %s in %s", sha, source, time.Since(started).Round(time.Second))
	return source
}

func baseBinary(t *testing.T, source, dir string, p program) string {
	t.Helper()
	started := time.Now()
	binary := filepath.Join(dir, path.Base(p.pkg))
	build(t, filepath.Join(source, p.module), p.pkg, binary)
	buildSiblings(t, filepath.Join(source, p.module), p, binary)
	t.Logf("%s at the base: built in %s", p.name, time.Since(started).Round(time.Second))
	return binary
}

func headBinary(t *testing.T, root string, p program) string {
	t.Helper()
	started := time.Now()
	binary := filepath.Join(t.TempDir(), path.Base(p.pkg))
	build(t, filepath.Join(root, p.module), p.pkg, binary)
	buildSiblings(t, filepath.Join(root, p.module), p, binary)
	t.Logf("%s at the head: built in %s", p.name, time.Since(started).Round(time.Second))
	return binary
}

func buildSiblings(t *testing.T, module string, p program, binary string) {
	t.Helper()
	for _, pkg := range p.siblings {
		build(t, module, pkg, filepath.Join(filepath.Dir(binary), path.Base(pkg)))
	}
}

func build(t *testing.T, module, pkg, binary string) {
	t.Helper()
	cmd := exec.Command("go", "build", "-trimpath", "-o", binary, pkg)
	cmd.Dir = module
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build -trimpath %s in %s: %v\n%s", pkg, module, err, out)
	}
}
