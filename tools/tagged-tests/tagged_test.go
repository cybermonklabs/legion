package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTaggedFile(t *testing.T, path, constraint string, body ...string) {
	t.Helper()
	var b strings.Builder
	if constraint != "" {
		b.WriteString("//go:build " + constraint + "\n\n")
	}
	b.WriteString("package main\n\n")
	for _, line := range body {
		b.WriteString(line + "\n")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestTaggedFilterSelectsBareTagTestsAcrossDirectories(t *testing.T) {
	root := t.TempDir()
	writeTaggedFile(t, filepath.Join(root, "pkg", "one", "a_test.go"), "multiprocess",
		"func TestMain(m *testing.M) {}",
		"func TestZulu(t *testing.T) {}",
		"func TestAlpha(t *testing.T) {}",
		"func Testify(t *testing.T) {}")
	writeTaggedFile(t, filepath.Join(root, "pkg", "one", "plain_test.go"), "",
		"func TestPlain(t *testing.T) {}")
	writeTaggedFile(t, filepath.Join(root, "pkg", "two", "b_test.go"), "multiprocess",
		"func FuzzSecond(f *testing.F) {}",
		"func ExampleSecond() {}")
	if err := os.MkdirAll(filepath.Join(root, "pkg", "notests"), 0o755); err != nil {
		t.Fatal(err)
	}

	got, err := TaggedFilter(root, "multiprocess", []string{"//pkg/two:two_test", "//pkg/notests:steps", "//pkg/one:one_test", "pkg/two"})
	if err != nil {
		t.Fatalf("TaggedFilter failed: %v", err)
	}
	if want := "^(ExampleSecond|FuzzSecond)$,^(TestAlpha|TestZulu)$"; got != want {
		t.Fatalf("TaggedFilter = %q, want %q", got, want)
	}
}

func TestTaggedFilterReadsTheTagWithTesthooksAsTheTag(t *testing.T) {
	root := t.TempDir()
	writeTaggedFile(t, filepath.Join(root, "pkg", "edge", "edge_test.go"), "natslive",
		"func TestBare(t *testing.T) {}")
	writeTaggedFile(t, filepath.Join(root, "pkg", "edge", "edge_hooks_test.go"), "natslive && testhooks",
		"func TestHooked(t *testing.T) {}")
	writeTaggedFile(t, filepath.Join(root, "pkg", "edge", "hooks_test.go"), "testhooks",
		"func TestOnlyHooks(t *testing.T) {}")
	writeTaggedFile(t, filepath.Join(root, "pkg", "hooksonly", "only_hooks_test.go"), "natslive && testhooks",
		"func TestOnlyTwin(t *testing.T) {}")

	got, err := TaggedFilter(root, "natslive", []string{"//pkg/edge:edge_test", "//pkg/hooksonly:hooksonly_test"})
	if err != nil {
		t.Fatalf("TaggedFilter failed: %v", err)
	}
	if want := "^(TestBare|TestHooked)$,^(TestOnlyTwin)$"; got != want {
		t.Fatalf("TaggedFilter = %q, want %q", got, want)
	}

	writeTaggedFile(t, filepath.Join(root, "pkg", "other", "other_test.go"), "natslive && linux && testhooks",
		"func TestOther(t *testing.T) {}")
	if _, err := TaggedFilter(root, "natslive", []string{"//pkg/other:other_test"}); err == nil || !strings.Contains(err.Error(), "natslive && linux && testhooks") {
		t.Fatalf("another conjunction with testhooks = %v, want refusal naming the constraint", err)
	}
}

func TestTaggedFilterRefusesCompoundConstraintsAndUnsupportedPatterns(t *testing.T) {
	root := t.TempDir()
	writeTaggedFile(t, filepath.Join(root, "pkg", "compound", "ok_test.go"), "multiprocess", "func TestOK(t *testing.T) {}")
	writeTaggedFile(t, filepath.Join(root, "pkg", "compound", "bad_test.go"), "multiprocess && linux", "func TestBad(t *testing.T) {}")
	if _, err := TaggedFilter(root, "multiprocess", []string{"//pkg/compound:compound_test"}); err == nil || !strings.Contains(err.Error(), "multiprocess && linux") {
		t.Fatalf("compound constraint = %v, want refusal naming constraint", err)
	}
	for _, pattern := range []string{"-//pkg/compound:compound_test", "//pkg/...", "@other//pkg:t"} {
		if _, err := TaggedFilter(root, "multiprocess", []string{pattern}); err == nil {
			t.Fatalf("pattern %q was not refused", pattern)
		}
	}
}

func TestTaggedFilterLeavesOutTheTestsTheNegatedTagCompilesOut(t *testing.T) {
	tmp := filepath.Join(os.TempDir(), "off_test.go-!multiprocess")
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", tmp)
	root := t.TempDir()
	writeTaggedFile(t, filepath.Join(root, "pkg", "both", "on_test.go"), "multiprocess", "func TestOn(t *testing.T) {}")
	writeTaggedFile(t, filepath.Join(root, "pkg", "both", "off_test.go"), "!multiprocess", "func TestOff(t *testing.T) {}")
	got, err := TaggedFilter(root, "multiprocess", []string{"//pkg/both:both_test"})
	if err != nil {
		t.Fatalf("TaggedFilter failed: %v", err)
	}
	if want := "^(TestOn)$"; got != want {
		t.Fatalf("TaggedFilter = %q, want %q", got, want)
	}

	offonly := filepath.Join(root, "pkg", "offonly")
	writeTaggedFile(t, filepath.Join(offonly, "off_test.go"), "!multiprocess", "func TestOff(t *testing.T) {}")
	_, err = TaggedFilter(root, "multiprocess", []string{"//pkg/offonly:offonly_test"})
	if err == nil || !strings.Contains(err.Error(), offonly) {
		t.Fatalf("a package whose only test file negates the tag = %v, want a refusal that names %s", err, offonly)
	}
	if rest := strings.ReplaceAll(err.Error(), offonly, ""); strings.Contains(rest, "off_test.go") || strings.Contains(rest, "!multiprocess") {
		t.Fatalf("a package whose only test file negates the tag = %v, want a refusal of %s itself, not of off_test.go or its constraint", err, offonly)
	}
}
