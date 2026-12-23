package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

const (
	binaryEnv    = "CI_SIZE_TEST_BINARY"
	binaryRunEnv = "CI_SIZE_BINARY_RLOCATION"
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

// TestCases runs each case of testdata/cases/<group>/<case> as a subtest of its group.
func TestCases(t *testing.T) {
	for _, group := range []string{"conditions", "jobs", "invocations", "captured", "report", "graph"} {
		t.Run(group, func(t *testing.T) {
			t.Parallel()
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

func runCase(t *testing.T, dir string) {
	repo := filepath.Join(t.TempDir(), "repo")
	copyTree(t, filepath.Join(dir, "tree"), repo)
	if module, err := os.ReadFile(filepath.Join(dir, "module")); err == nil {
		if err := os.WriteFile(filepath.Join(repo, "MODULE.bazel"), module, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tree := ""
	if exists(filepath.Join(dir, "plain")) {
		for _, git := range []string{"modes", "staged", "edited", "graph.jsonl"} {
			if exists(filepath.Join(dir, git)) {
				t.Fatalf("a plain case has no git work tree, so it holds no %s", git)
			}
		}
	} else {
		tree = commitCase(t, dir, repo)
	}
	scratch := t.TempDir()
	got, gotErr, status, args := runCiSize(t, dir, repo, tree, scratch)
	wantText, err := os.ReadFile(filepath.Join(dir, "want"))
	if err != nil {
		t.Fatal(err)
	}
	head, want, _ := strings.Cut(string(wantText), "\n")
	wantStatus, err := strconv.Atoi(strings.TrimPrefix(head, "exit "))
	if err != nil {
		t.Fatalf("want's first line is %q, not `exit N`", head)
	}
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

func commitCase(t *testing.T, dir, repo string) string {
	t.Helper()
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
	return caseGit(t, repo, "rev-parse", "HEAD^{tree}")
}

func runCiSize(t *testing.T, dir, repo, tree, scratch string) (string, string, int, []string) {
	t.Helper()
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
	return stdout.String(), stderr.String(), status, args
}
