package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTestFile(t *testing.T, path, constraint string, funcs ...string) {
	t.Helper()
	var b strings.Builder
	if constraint != "" {
		b.WriteString("//go:build " + constraint + "\n\n")
	}
	b.WriteString("package pkg\n\nimport \"testing\"\n\n")
	for _, name := range funcs {
		b.WriteString("func " + name + "(t *testing.T) {}\n")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func runTaggedTests(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	status := run(args, &stdout, &stderr)
	return status, stdout.String(), stderr.String()
}

func TestPrintsThePatternOfTheTagsTestsAlone(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "smoke_test.go"), "smoke", "TestZulu", "TestAlpha", "TestMain")
	writeTestFile(t, filepath.Join(dir, "more_test.go"), "smoke", "TestMiddle")
	writeTestFile(t, filepath.Join(dir, "plain_test.go"), "", "TestPlain")
	writeTestFile(t, filepath.Join(dir, "other_test.go"), "pulumilive", "TestOther")

	status, stdout, stderr := runTaggedTests(t, "--tag", "smoke", dir)
	if status != 0 {
		t.Fatalf("status = %d, stderr %q", status, stderr)
	}
	if want := "^(TestAlpha|TestMiddle|TestZulu)$\n"; stdout != want {
		t.Fatalf("stdout = %q, want %q", stdout, want)
	}
}

func TestReadsTheDirectoryFromTheWorkingDirectory(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "packages", "x", "x_test.go"), "smoke", "TestX")
	t.Chdir(root)

	status, stdout, stderr := runTaggedTests(t, "-tag=smoke", "packages/x")
	if status != 0 || stdout != "^(TestX)$\n" {
		t.Fatalf("status %d, stdout %q, stderr %q; want 0 and the pattern of TestX", status, stdout, stderr)
	}
}

func TestRefusesWhatTaggedFilterRefuses(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"the tag in a compound constraint": {"ok_test.go": "smoke", "bad_test.go": "smoke && linux"},
		"no test constrained by the tag":   {"plain_test.go": "", "other_test.go": "pulumilive"},
		"no test file at all":              {},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			for file, constraint := range files {
				writeTestFile(t, filepath.Join(dir, file), constraint, "Test_"+strings.TrimSuffix(file, "_test.go"))
			}
			status, stdout, stderr := runTaggedTests(t, "--tag", "smoke", dir)
			if status != 1 {
				t.Fatalf("status = %d, want 1 (stderr %q)", status, stderr)
			}
			if stdout != "" {
				t.Fatalf("stdout = %q, want nothing", stdout)
			}
			if !strings.HasPrefix(stderr, "tagged-tests: ") || !strings.Contains(stderr, "smoke") {
				t.Fatalf("stderr = %q, want the refusal naming the tag", stderr)
			}
		})
	}
}

func TestRefusesACompoundConstraintByName(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "ok_test.go"), "smoke", "TestOK")
	writeTestFile(t, filepath.Join(dir, "bad_test.go"), "smoke && linux", "TestBad")

	status, _, stderr := runTaggedTests(t, "--tag", "smoke", dir)
	if status != 1 || !strings.Contains(stderr, "smoke && linux") || !strings.Contains(stderr, "bad_test.go") {
		t.Fatalf("status %d, stderr %q; want 1 naming bad_test.go and its constraint", status, stderr)
	}
}

func TestRefusesAWrongUsage(t *testing.T) {
	dir := t.TempDir()
	for name, args := range map[string][]string{
		"no tag":          {dir},
		"no directory":    {"--tag", "smoke"},
		"two directories": {"--tag", "smoke", dir, dir},
		"an unknown flag": {"--tags", "smoke", dir},
		"an empty tag":    {"--tag", "", dir},
	} {
		t.Run(name, func(t *testing.T) {
			status, stdout, stderr := runTaggedTests(t, args...)
			if status != 2 || stdout != "" || !strings.Contains(stderr, usage) {
				t.Fatalf("status %d, stdout %q, stderr %q; want 2 and the usage", status, stdout, stderr)
			}
		})
	}
}
