package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// Under Bazel the binary and the live test inventory are runfiles that the target's env names by
// their rlocationpath; outside it the test builds ci-size once, or takes CI_SIZE_TEST_BINARY, a
// variable of its own so that a shell's CI_SIZE never makes it test an old build, and reads the
// inventory from the checkout.
const (
	binaryEnv    = "CI_SIZE_TEST_BINARY"
	binaryRunEnv = "CI_SIZE_BINARY_RLOCATION"
	inventoryEnv = "TEST_INVENTORY_RLOCATION"
)

var ciSize string

func TestMain(m *testing.M) {
	var cleanup func() error
	var err error
	ciSize, cleanup, err = binary()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := m.Run()
	if err := cleanup(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		code = 1
	}
	os.Exit(code)
}

func binary() (string, func() error, error) {
	if srcdir := os.Getenv("TEST_SRCDIR"); srcdir != "" {
		rel := os.Getenv(binaryRunEnv)
		if rel == "" {
			return "", nil, fmt.Errorf("%s is unset under Bazel: the target holds //tools/bazelci/cmd/ci-size in its data and names its rlocationpath there", binaryRunEnv)
		}
		return filepath.Join(srcdir, rel), func() error { return nil }, nil
	}
	if given := os.Getenv(binaryEnv); given != "" {
		return given, func() error { return nil }, nil
	}
	dir, err := os.MkdirTemp("", "ci-size-test")
	if err != nil {
		return "", nil, err
	}
	out := filepath.Join(dir, "ci-size")
	build := exec.Command("go", "build", "-o", out, ".")
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		return "", nil, errors.Join(fmt.Errorf("go build of ci-size: %w", err), os.RemoveAll(dir))
	}
	return out, func() error { return os.RemoveAll(dir) }, nil
}

func liveInventory(t *testing.T) []byte {
	t.Helper()
	path := ""
	if srcdir := os.Getenv("TEST_SRCDIR"); srcdir != "" {
		rel := os.Getenv(inventoryEnv)
		if rel == "" {
			t.Fatalf("%s is unset under Bazel: the target holds //bazel:test-inventory.sh in its data and names its rlocationpath there", inventoryEnv)
		}
		path = filepath.Join(srcdir, rel)
	} else {
		_, here, _, _ := runtime.Caller(0)
		path = filepath.Join(filepath.Dir(here), "..", "..", "..", "..", "bazel", "test-inventory.sh")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the live test inventory: %v", err)
	}
	return data
}

// TestCases runs each case of testdata/cases/<group>/<case> as a subtest of its group.
func TestCases(t *testing.T) {
	for _, group := range []string{"count", "conditions", "jobs", "programs", "invocations", "captured", "report", "graph"} {
		t.Run(group, func(t *testing.T) {
			dir := filepath.Join("testdata", "cases", group)
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) == 0 {
				t.Fatalf("group %s holds no case: %v", group, err)
			}
			for _, entry := range entries {
				t.Run(entry.Name(), func(t *testing.T) { runCase(t, filepath.Join(dir, entry.Name())) })
			}
		})
	}
}

// caseEnv is the environment of every git and ci-size child: no inherited GIT_* variable, which in
// a Legion pod names another repository and outranks the working directory, no CI_SIZE_GRAPH, and
// no user or system configuration.
func caseEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "GIT_") || strings.HasPrefix(kv, "CI_SIZE_GRAPH=") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=case", "GIT_AUTHOR_EMAIL=case@example.com",
		"GIT_COMMITTER_NAME=case", "GIT_COMMITTER_EMAIL=case@example.com")
}

func caseGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = caseEnv()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

func copyTree(t *testing.T, from, to string) {
	t.Helper()
	err := filepath.WalkDir(from, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, path)
		target := filepath.Join(to, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
	if err != nil {
		t.Fatalf("copying %s: %v", from, err)
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func readLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// runCase builds the case's repository and runs ci-size in it:
//   - tree/ is copied and committed; the optional `inventory` file adds its lines to EXCLUDED of a
//     copy of the live bazel/test-inventory.sh placed at bazel/test-inventory.sh, and the optional
//     `module` file makes MODULE.bazel, which no case tree may hold, from its text;
//   - `modes` lines are `<mode> <path>`: 100755 sets the executable bit, 120000 makes the file a
//     symlink to the text it holds, and 160000 records the path as a submodule;
//   - staged/ is copied over and added after the commit, edited/ copied over and not added;
//   - graph.jsonl is copied with the commit's tree written into a record that names none, and
//     graph-as-is.jsonl is copied unchanged; `<case>/graph.jsonl` and `<case>/graph-as-is.jsonl`
//     in `args` and `env` name the copies, and `<decoy>` names another repository;
//   - `args` holds one argument a line, `env` NAME=value lines for the ci-size run alone, where
//     `<tmp>` names a temporary directory of the case's own;
//   - each `node-module` line names a package that the test makes at `<tmp>/node_modules/<name>`
//     (a package.json and an index.js), since no case tree can hold a node_modules directory;
//   - an `unwritable-stdout` file gives ci-size a standard output that refuses each write: a file
//     open for reading alone;
//   - `want` is `exit N` and then the standard output expected; the optional `stderr` file holds
//     text that the standard error must contain, so a refusal is told by its reason and not by
//     its exit status alone.
func runCase(t *testing.T, dir string) {
	repo := filepath.Join(t.TempDir(), "repo")
	copyTree(t, filepath.Join(dir, "tree"), repo)
	writeGenerated(t, dir, repo)
	if lines := readLines(t, filepath.Join(dir, "inventory")); lines != nil || exists(filepath.Join(dir, "inventory")) {
		live := string(liveInventory(t))
		marker := "\nEXCLUDED='\n"
		at := strings.Index(live, marker)
		if at < 0 {
			t.Fatal("the live bazel/test-inventory.sh holds no EXCLUDED='")
		}
		added := ""
		for _, line := range lines {
			added += line + "\n"
		}
		live = live[:at+len(marker)] + added + live[at+len(marker):]
		if err := os.MkdirAll(filepath.Join(repo, "bazel"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, "bazel", "test-inventory.sh"), []byte(live), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if module, err := os.ReadFile(filepath.Join(dir, "module")); err == nil {
		if err := os.WriteFile(filepath.Join(repo, "MODULE.bazel"), module, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	caseGit(t, repo, "init", "-q", "-b", "main")
	var submodules []string
	for _, line := range readLines(t, filepath.Join(dir, "modes")) {
		mode, path, _ := strings.Cut(line, " ")
		full := filepath.Join(repo, path)
		switch mode {
		case "100755":
			if err := os.Chmod(full, 0o755); err != nil {
				t.Fatal(err)
			}
		case "120000":
			target, err := os.ReadFile(full)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(full); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(strings.TrimSpace(string(target)), full); err != nil {
				t.Fatal(err)
			}
		case "160000":
			if err := os.Remove(full); err != nil {
				t.Fatal(err)
			}
			submodules = append(submodules, path)
		default:
			t.Fatalf("modes: unknown mode %q", mode)
		}
	}
	caseGit(t, repo, "add", "-A")
	for _, path := range submodules {
		caseGit(t, repo, "update-index", "--add", "--cacheinfo", "160000,1111111111111111111111111111111111111111,"+path)
	}
	caseGit(t, repo, "commit", "-q", "-m", "case")
	if staged := filepath.Join(dir, "staged"); exists(staged) {
		copyTree(t, staged, repo)
		caseGit(t, repo, "add", "-A")
	}
	if edited := filepath.Join(dir, "edited"); exists(edited) {
		copyTree(t, edited, repo)
	}
	tree := caseGit(t, repo, "rev-parse", "HEAD^{tree}")
	scratch := t.TempDir()
	replace := map[string]string{}
	if data, err := os.ReadFile(filepath.Join(dir, "graph.jsonl")); err == nil {
		first, rest, _ := strings.Cut(string(data), "\n")
		if !strings.Contains(first, `"tree"`) {
			first = strings.Replace(first, `{"type":"TREE",`, `{"type":"TREE","tree":"`+tree+`",`, 1)
		}
		copied := filepath.Join(scratch, "graph.jsonl")
		if err := os.WriteFile(copied, []byte(first+"\n"+rest), 0o644); err != nil {
			t.Fatal(err)
		}
		replace["<case>/graph.jsonl"] = copied
	}
	if data, err := os.ReadFile(filepath.Join(dir, "graph-as-is.jsonl")); err == nil {
		copied := filepath.Join(scratch, "graph-as-is.jsonl")
		if err := os.WriteFile(copied, data, 0o644); err != nil {
			t.Fatal(err)
		}
		replace["<case>/graph-as-is.jsonl"] = copied
	}
	if exists(filepath.Join(dir, "decoy")) {
		decoy := filepath.Join(scratch, "decoy")
		copyTree(t, filepath.Join(dir, "decoy"), decoy)
		caseGit(t, decoy, "init", "-q", "-b", "main")
		caseGit(t, decoy, "add", "-A")
		caseGit(t, decoy, "commit", "-q", "-m", "decoy")
		replace["<decoy>"] = decoy
	}
	tmp := t.TempDir()
	replace["<tmp>"] = tmp
	for _, name := range readLines(t, filepath.Join(dir, "node-module")) {
		pkg := filepath.Join(tmp, "node_modules", filepath.FromSlash(name))
		if err := os.MkdirAll(pkg, 0o755); err != nil {
			t.Fatal(err)
		}
		files := map[string]string{"package.json": `{"name": "` + name + `", "main": "index.js"}` + "\n", "index.js": "export const outside = true;\n"}
		for file, text := range files {
			if err := os.WriteFile(filepath.Join(pkg, file), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	expand := func(s string) string {
		for from, to := range replace {
			s = strings.ReplaceAll(s, from, to)
		}
		return s
	}
	var args []string
	for _, line := range readLines(t, filepath.Join(dir, "args")) {
		args = append(args, expand(line))
	}
	cmd := exec.Command(ciSize, args...)
	cmd.Dir = repo
	cmd.Env = caseEnv()
	for _, line := range readLines(t, filepath.Join(dir, "env")) {
		cmd.Env = append(cmd.Env, expand(line))
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if exists(filepath.Join(dir, "unwritable-stdout")) {
		readOnly, err := os.Open(os.DevNull)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := readOnly.Close(); err != nil {
				t.Error(err)
			}
		})
		cmd.Stdout = readOnly
	}
	status := 0
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatalf("ci-size did not run: %v", err)
		}
		status = exit.ExitCode()
	}
	wantText, err := os.ReadFile(filepath.Join(dir, "want"))
	if err != nil {
		t.Fatal(err)
	}
	head, want, _ := strings.Cut(string(wantText), "\n")
	wantStatus, err := strconv.Atoi(strings.TrimPrefix(head, "exit "))
	if err != nil {
		t.Fatalf("want's first line is %q, not `exit N`", head)
	}
	got, gotErr := stdout.String(), stderr.String()
	if tmp := regexp.QuoteMeta(scratch); tmp != "" {
		got = regexp.MustCompile(tmp).ReplaceAllString(got, "<scratch>")
		gotErr = regexp.MustCompile(tmp).ReplaceAllString(gotErr, "<scratch>")
	}
	if got != want || status != wantStatus {
		t.Errorf("ci-size %s exited %d, want %d\n--- got\n%s--- want\n%s--- stderr\n%s", strings.Join(args, " "), status, wantStatus, got, want, gotErr)
	}
	if wantErr, err := os.ReadFile(filepath.Join(dir, "stderr")); err == nil && !strings.Contains(gotErr, strings.TrimSpace(string(wantErr))) {
		t.Errorf("ci-size %s wrote to stderr\n%s--- want it to contain\n%s", strings.Join(args, " "), gotErr, wantErr)
	}
}
