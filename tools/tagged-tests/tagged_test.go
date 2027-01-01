package main

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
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
	if !slices.ContainsFunc(body, func(line string) bool { return strings.HasPrefix(line, "import ") }) {
		b.WriteString("import \"testing\"\n\n")
	}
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

func TestTaggedFilterNamesTheTestsThatTheTestMainOfRulesGoRuns(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	otherOS := "windows"
	if runtime.GOOS == otherOS {
		otherOS = "linux"
	}
	writeTaggedFile(t, filepath.Join(root, "pkg", "a_test.go"), "twobuild",
		"func TestActual(t *testing.T) {}",
		"const text = `",
		"func TestInARawString(t *testing.T) {}",
		"`",
		"/*",
		"func TestInAComment(t *testing.T) {}",
		"*/",
		"type helper struct{}",
		"func (helper) TestAMethod(t *testing.T) {}",
		"func TestTwoParameters(t *testing.T, n int) {}",
		"func TestAResult(t *testing.T) error { return nil }",
		"func TestAnotherType(m *testing.M) {}",
		"func TestMain(t *testing.T) {}",
		"func TestEmptyResults(t *testing.T) () {}",
		"func TestGeneric[P any](t *testing.T) {}",
		"func FuzzSeeds(f *testing.F) {}",
		"func FuzzOnT(t *testing.T) {}",
		"func ExampleWithoutOutput() {}",
		"func ExampleRuns() {",
		"	// Output: ran",
		"}",
		"func ExampleEmptyOutput() {",
		"	// Output:",
		"}",
		"func ExampleWithAParameter(t *testing.T) {}")
	writeTaggedFile(t, filepath.Join(root, "pkg", "alias_test.go"), "twobuild",
		`import harness "example.com/harness"`,
		"func TestThroughAnAlias(t *harness.T) {}")
	writeTaggedFile(t, filepath.Join(root, "pkg", "dot_test.go"), "twobuild",
		`import . "testing"`,
		"func TestDotted(t *T) {}",
		"func FuzzDotted(f *F) {}")
	writeTaggedFile(t, filepath.Join(root, "pkg", "other_"+otherOS+"_test.go"), "twobuild",
		"func TestOnAnotherSystem(t *testing.T) {}")
	writeTaggedFile(t, filepath.Join(root, "pkg", "_underscore_test.go"), "twobuild",
		"func TestInAFileGoIgnores(t *testing.T) {}")

	got, err := TaggedFilter(root, "twobuild", []string{"pkg"})
	if err != nil {
		t.Fatalf("TaggedFilter failed: %v", err)
	}
	if want := "^(ExampleEmptyOutput|ExampleRuns|FuzzSeeds|TestActual|TestMain|TestThroughAnAlias)$"; got != want {
		t.Fatalf("TaggedFilter = %q, want %q", got, want)
	}
	sequential, err := SequentialTests(root, "twobuild", "pkg")
	if err != nil {
		t.Fatalf("SequentialTests failed: %v", err)
	}
	if want := []string{"TestActual", "TestMain", "TestThroughAnAlias"}; !slices.Equal(sequential, want) {
		t.Fatalf("SequentialTests = %q, want %q", sequential, want)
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
		"func ExampleSecond() {",
		"	// Output: second",
		"}")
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

func TestSequentialTestsNameTheTagsTestsThatDoNotCallParallelOnTheirOwnT(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTaggedFile(t, filepath.Join(root, "pkg", "a_test.go"), "twobuild",
		`import ("os"; "testing")`,
		"type helper struct{}",
		"func (helper) Parallel() {}",
		"func TestMain(m *testing.M) {}",
		"func TestFirstStatement(t *testing.T) { t.Parallel() }",
		"func TestAfterAnotherStatement(t *testing.T) { t.Helper(); t.Parallel() }",
		`func TestReturnsFirstWhenLazy(t *testing.T) { if os.Getenv("DISPATCH_TEST_LAZY_TEMPLATES") == "1" { return }; t.Parallel() }`,
		"func TestDeferred(t *testing.T) { defer t.Parallel() }",
		"func TestInABranch(t *testing.T) { if true { t.Parallel() } }",
		"func TestInAClosureOverT(t *testing.T) { func() { t.Parallel() }() }",
		"func TestShadowedInAnIf(t *testing.T) { if t := (helper{}); true { t.Parallel() } }",
		"func TestInAClosureThatNeverRuns(t *testing.T) { _ = func() { t.Parallel() } }",
		"func TestNamedOtherwise(tb *testing.T) { tb.Parallel() }",
		"func TestNever(t *testing.T) {}",
		`func TestOnlyItsSubtests(t *testing.T) { t.Run("one", func(t *testing.T) { t.Parallel() }) }`,
		"func TestAnotherValue(t *testing.T) { var other *testing.T; other.Parallel() }",
		"func TestUnnamed(_ *testing.T) {}",
		"var shared *testing.T",
		"func TestUnnamedCallsParallelOnAnother(*testing.T) { shared.Parallel() }",
		"func FuzzSeeds(f *testing.F) {}",
		"func ExampleOutput() {",
		"	// Output: ran",
		"}")
	writeTaggedFile(t, filepath.Join(root, "pkg", "hooks_test.go"), "twobuild && testhooks",
		"func TestHooked(t *testing.T) {}")
	writeTaggedFile(t, filepath.Join(root, "pkg", "alias_test.go"), "twobuild",
		`import tt "testing"`,
		"func TestAliased(t *tt.T) { t.Parallel() }",
		"func TestAliasedNever(t *tt.T) {}")
	writeTaggedFile(t, filepath.Join(root, "pkg", "dot_test.go"), "twobuild",
		`import . "testing"`,
		"func TestDotted(t *T) { t.Parallel() }",
		"func TestDottedNever(t *T) {}")
	writeTaggedFile(t, filepath.Join(root, "pkg", "plain_test.go"), "",
		"func TestPlain(t *testing.T) {}")
	writeTaggedFile(t, filepath.Join(root, "pkg", "other_test.go"), "basebuild",
		"func TestOtherTag(t *testing.T) {}")

	got, err := SequentialTests(root, "twobuild", "pkg")
	if err != nil {
		t.Fatalf("SequentialTests failed: %v", err)
	}
	want := "TestAfterAnotherStatement TestAliasedNever TestAnotherValue TestDeferred TestHooked TestInABranch TestInAClosureOverT TestInAClosureThatNeverRuns TestNever TestOnlyItsSubtests TestReturnsFirstWhenLazy TestShadowedInAnIf TestUnnamed TestUnnamedCallsParallelOnAnother"
	if strings.Join(got, " ") != want {
		t.Fatalf("SequentialTests = %q, want %q", strings.Join(got, " "), want)
	}

	var stdout, stderr strings.Builder
	if code := run([]string{"--tag", "twobuild", "--sequential", filepath.Join(root, "pkg")}, &stdout, &stderr); code != 0 {
		t.Fatalf("run exited %d: %s", code, stderr.String())
	}
	if stdout.String() != strings.ReplaceAll(want, " ", "\n")+"\n" {
		t.Fatalf("run printed %q, want one name a line of %q", stdout.String(), want)
	}
}

func TestSequentialTestsRefuseAPackageWithoutTheTagsTests(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTaggedFile(t, filepath.Join(root, "untagged", "a_test.go"), "", "func TestPlain(t *testing.T) {}")
	if err := os.MkdirAll(filepath.Join(root, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"untagged", "empty"} {
		if got, err := SequentialTests(root, "twobuild", dir); err == nil {
			t.Fatalf("SequentialTests of %s = %q, want a refusal", dir, got)
		}
	}
}
