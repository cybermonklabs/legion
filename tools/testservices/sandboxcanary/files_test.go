package sandboxcanary

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The package's directory from the root of the checkout and of the runfiles tree.
const pkg = "tools/testservices/sandboxcanary"

// The sandbox shows an action its declared inputs and the system paths CI's sandbox options mount
// (.github/actions/setup-bazel/sandbox.bazelrc), and nothing of the checkout or of Bazel's output
// base. A test that reads a file it does not declare has a result that a change to that file does
// not re-key, so the cache would serve a stale pass. The test reads its own BUILD.bazel, a declared
// file (go_test holds the package's all_files), first through its runfiles, which must read, and
// then through the checkout and through the output base, which must not.
func TestNoUndeclaredFileIsReadable(t *testing.T) {
	declared, err := os.ReadFile("BUILD.bazel")
	if err != nil {
		wd, _ := os.Getwd()
		t.Fatalf("read the declared BUILD.bazel in %s: %v: the probe cannot read what the target declares, so its refusals below would say nothing", wd, err)
	}
	if len(declared) == 0 {
		t.Fatal("the declared BUILD.bazel reads empty, so a read below that returns no bytes would say nothing")
	}

	checkouts := checkoutPaths(t)
	t.Logf("the checkout's paths to read: %q", checkouts)
	if len(checkouts) == 0 {
		t.Error("found no path of the checkout to read: GITHUB_WORKSPACE is unset and the declared BUILD.bazel links nowhere; pass --test_env=GITHUB_WORKSPACE=<the checkout> so the probe can tell whether the sandbox hides it")
	}
	for _, root := range checkouts {
		for _, file := range []string{filepath.Join(root, pkg, "BUILD.bazel"), filepath.Join(root, "MODULE.bazel")} {
			if _, err := os.ReadFile(file); err == nil {
				t.Errorf("read %s, a file of the checkout, by its absolute path: the sandbox shows the checkout, so a test can read a file it does not declare", file)
			}
		}
	}

	bases := outputBasePaths(t)
	t.Logf("the output base's paths to read: %q", bases)
	if len(bases) == 0 {
		t.Error("found no path of Bazel's output base to read (TEST_TMPDIR, the test's binary and the sandbox's root mount name none), so the probe cannot tell whether the sandbox hides it")
	}
	for _, base := range bases {
		if entries, err := os.ReadDir(base); err == nil {
			t.Errorf("listed %s, Bazel's output base, with %d entries: the sandbox shows the output base, so a test can read every action's inputs and outputs", base, len(entries))
		}
	}
}

// checkoutPaths names the checkout's root as the job gives it (GITHUB_WORKSPACE) and as the declared
// BUILD.bazel links to it: under a sandbox that links each input to its file, the link ends in the
// checkout; under one that copies or hard-links each input into the sandbox, it ends nowhere else.
func checkoutPaths(t *testing.T) []string {
	t.Helper()
	var roots []string
	if root := os.Getenv("GITHUB_WORKSPACE"); root != "" {
		roots = append(roots, root)
	}
	here, err := filepath.Abs("BUILD.bazel")
	if err != nil {
		t.Fatalf("absolute path of BUILD.bazel: %v", err)
	}
	resolved, err := filepath.EvalSymlinks(here)
	if err != nil {
		t.Fatalf("resolve the declared BUILD.bazel: %v", err)
	}
	if resolved != here {
		if root, ok := strings.CutSuffix(resolved, "/"+pkg+"/BUILD.bazel"); ok && root != "" {
			roots = append(roots, root)
		}
	}
	return unique(roots)
}

// outputBasePaths names Bazel's output base as the sandbox gives it away: under linux-sandbox the
// test's TEST_TMPDIR and its binary sit under the output base's sandbox and execroot directories;
// under the hermetic linux-sandbox both sit inside the sandbox's own root, and the root mount's
// source, in /proc/self/mountinfo, is the output base's sandbox directory.
func outputBasePaths(t *testing.T) []string {
	t.Helper()
	var bases []string
	if dir, _, ok := strings.Cut(os.Getenv("TEST_TMPDIR"), "/sandbox/"); ok && dir != "" {
		bases = append(bases, dir)
	}
	if binary, err := os.Executable(); err == nil {
		if dir, _, ok := strings.Cut(binary, "/execroot/"); ok && dir != "" {
			bases = append(bases, dir)
		}
	}
	if root := rootMountSource(t); root != "" {
		if dir, _, ok := strings.Cut(root, "/sandbox/"); ok && dir != "" {
			bases = append(bases, dir)
		}
	}
	return unique(bases)
}

// rootMountSource is the directory of its filesystem that is mounted at the test's /, the fourth
// field of that line of /proc/self/mountinfo: / where the test sees the host's whole filesystem.
func rootMountSource(t *testing.T) string {
	t.Helper()
	file, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		t.Logf("read /proc/self/mountinfo: %v", err)
		return ""
	}
	defer func() { _ = file.Close() }()
	root := ""
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		fields := strings.Fields(lines.Text())
		if len(fields) > 4 && fields[4] == "/" {
			root = fields[3]
		}
	}
	return root
}

func unique(paths []string) []string {
	var kept []string
	seen := map[string]bool{}
	for _, path := range paths {
		if !seen[path] {
			seen[path] = true
			kept = append(kept, path)
		}
	}
	return kept
}
