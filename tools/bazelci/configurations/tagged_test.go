package configurations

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

func TestTaggedFilterReadsTheTagJoinedWithTheBaseTagAsTheTags(t *testing.T) {
	root := t.TempDir()
	writeTaggedFile(t, filepath.Join(root, "pkg", "joined", "bare_test.go"), "memory", "func TestOfTheBareTag(t *testing.T) {}")
	writeTaggedFile(t, filepath.Join(root, "pkg", "joined", "after_test.go"), "memory && testhooks", "func TestOfTheTagFirst(t *testing.T) {}")
	writeTaggedFile(t, filepath.Join(root, "pkg", "joined", "before_test.go"), "testhooks&&memory", "func TestOfTheBaseTagFirst(t *testing.T) {}")
	writeTaggedFile(t, filepath.Join(root, "pkg", "joined", "base_test.go"), "testhooks", "func TestOfTheBaseTagAlone(t *testing.T) {}")
	writeTaggedFile(t, filepath.Join(root, "pkg", "alone", "joined_test.go"), "testhooks && memory", "func TestOfTheJoinedLineAlone(t *testing.T) {}")

	got, err := TaggedFilter(root, "memory", []string{"//pkg/joined:joined_test", "//pkg/alone:alone_test"})
	if err != nil {
		t.Fatalf("TaggedFilter failed: %v", err)
	}
	if want := "^(TestOfTheBareTag|TestOfTheBaseTagFirst|TestOfTheTagFirst)$,^(TestOfTheJoinedLineAlone)$"; got != want {
		t.Fatalf("TaggedFilter = %q, want %q", got, want)
	}
}

func TestTaggedFilterRefusesOtherShapesThatJoinTheBaseTag(t *testing.T) {
	for _, shape := range []string{"memory || testhooks", "testhooks || memory", "!memory && testhooks",
		"memory && !testhooks", "memory && testhooks && linux", "(memory && testhooks)"} {
		root := t.TempDir()
		writeTaggedFile(t, filepath.Join(root, "pkg", "shape", "ok_test.go"), "memory", "func TestOK(t *testing.T) {}")
		writeTaggedFile(t, filepath.Join(root, "pkg", "shape", "bad_test.go"), shape, "func TestBad(t *testing.T) {}")
		if _, err := TaggedFilter(root, "memory", []string{"//pkg/shape:shape_test"}); err == nil || !strings.Contains(err.Error(), shape) {
			t.Fatalf("constraint %q = %v, want refusal naming constraint", shape, err)
		}
	}
	// The base tag asked for by name reads no joined line as its own.
	root := t.TempDir()
	writeTaggedFile(t, filepath.Join(root, "pkg", "base", "base_test.go"), "testhooks", "func TestOfTheBaseTagAlone(t *testing.T) {}")
	writeTaggedFile(t, filepath.Join(root, "pkg", "base", "joined_test.go"), "memory && testhooks", "func TestOfTheTag(t *testing.T) {}")
	if _, err := TaggedFilter(root, "testhooks", []string{"//pkg/base:base_test"}); err == nil || !strings.Contains(err.Error(), "memory && testhooks") {
		t.Fatalf("base tag = %v, want refusal naming the joined constraint", err)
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
