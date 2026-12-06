package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// goFile writes a Go file as go-tagged-tests.test.sh's gofile does: the `//go:build` line when the
// constraint is not empty, a blank line, `package main`, a blank line, then each body line.
func goFile(t *testing.T, path, constraint string, body ...string) {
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

// TestTaggedTestsMatchesGoTaggedTests runs tagged-tests on the cases of
// .github/scripts/go-tagged-tests.test.sh, each fixture built as that harness builds it, and
// expects what that harness expects of go-tagged-tests.sh: the same line on standard output, or a
// refusal that prints nothing there and names the same thing on standard error. The harness's
// cases of the argument count become this command's own (a tag and at least one directory), and
// its case over this repository's tree is the plan's first run, which checks the filter of each
// configuration that names a tag against the script's output.
func TestTaggedTestsMatchesGoTaggedTests(t *testing.T) {
	type fixture func(t *testing.T, root string)
	cases := []struct {
		name    string
		files   fixture
		args    func(root string) []string // the arguments after tagged-tests
		status  int
		stdout  string   // the whole of standard output, newline aside
		stderr  []string // each a part of standard error
		noError bool     // standard error is empty
	}{
		{
			name: "the bare form, over several files",
			files: func(t *testing.T, root string) {
				goFile(t, filepath.Join(root, "alpha_test.go"), "demo",
					"func TestAlpha(t *testing.T) {}",
					"func TestBeta(t *testing.T) {}",
					"func (h *harness) TestMethodIsNoTest(t *testing.T) {}")
				goFile(t, filepath.Join(root, "gamma_test.go"), "  demo  ",
					"func TestGamma(t *testing.T) {}")
			},
			stdout:  "^(TestAlpha|TestBeta|TestGamma)$",
			noError: true,
		},
		{
			name: "the names come back sorted",
			files: func(t *testing.T, root string) {
				goFile(t, filepath.Join(root, "out_of_order_test.go"), "demo",
					"func TestZulu(t *testing.T) {}",
					"func TestAlpha(t *testing.T) {}",
					"func TestMike(t *testing.T) {}")
			},
			stdout: "^(TestAlpha|TestMike|TestZulu)$",
		},
		{
			name: "TestMain is excluded, and a name that only begins with it is not",
			files: func(t *testing.T, root string) {
				goFile(t, filepath.Join(root, "main_test.go"), "demo",
					"func TestMain(m *testing.M) {}",
					"func TestMainlineStaysIn(t *testing.T) {}")
			},
			stdout: "^(TestMainlineStaysIn)$",
		},
		{
			name: "go's own rule for what the name after Test may start with",
			files: func(t *testing.T, root string) {
				goFile(t, filepath.Join(root, "name_rule_test.go"), "demo",
					"func Test(t *testing.T) {}",
					"func Test_one(t *testing.T) {}",
					"func Testify(t *testing.T) {}",
					"func TestifyHelper(t *testing.T) {}")
			},
			stdout: "^(Test|Test_one)$",
		},
		{
			name: "a fuzz target and an example of a tagged file",
			files: func(t *testing.T, root string) {
				goFile(t, filepath.Join(root, "fuzz_test.go"), "demo",
					"func FuzzTheParser(f *testing.F) {}",
					"func ExampleTheClient() {}",
					"func TestThePlainTest(t *testing.T) {}")
			},
			stdout: "^(ExampleTheClient|FuzzTheParser|TestThePlainTest)$",
		},
		{
			name: "a non-test file carrying the tag contributes nothing",
			files: func(t *testing.T, root string) {
				goFile(t, filepath.Join(root, "image.go"), "demo", "func TestLookingButNotInATestFile(t *testing.T) {}")
				goFile(t, filepath.Join(root, "image_test.go"), "demo", "func TestFromTheTestFile(t *testing.T) {}")
			},
			stdout: "^(TestFromTheTestFile)$",
		},
		{
			name: "another tag, and no constraint at all, each contribute nothing",
			files: func(t *testing.T, root string) {
				goFile(t, filepath.Join(root, "other_test.go"), "othertag", "func TestOfAnotherTag(t *testing.T) {}")
				goFile(t, filepath.Join(root, "plain_test.go"), "", "func TestWithNoConstraint(t *testing.T) {}")
				goFile(t, filepath.Join(root, "wanted_test.go"), "demo", "func TestOfTheTag(t *testing.T) {}")
			},
			stdout: "^(TestOfTheTag)$",
		},
		{
			name: "a tag no file carries",
			files: func(t *testing.T, root string) {
				goFile(t, filepath.Join(root, "plain_test.go"), "", "func TestWithNoConstraint(t *testing.T) {}")
			},
			status: 1,
			stderr: []string{"no *_test.go file in '{root}' is constrained by '//go:build demo' alone"},
		},
		{
			name: "a tagged file that declares no test",
			files: func(t *testing.T, root string) {
				goFile(t, filepath.Join(root, "helpers_test.go"), "demo", "func newHarness(t *testing.T) {}")
			},
			status: 1,
			stderr: []string{"declare no Test, Fuzz or Example function"},
		},
		{
			name: "a constraint that merely begins with the tag is no refusal",
			files: func(t *testing.T, root string) {
				goFile(t, filepath.Join(root, "neighbour_test.go"), "demonstration", "func TestOfTheOtherTag(t *testing.T) {}")
				goFile(t, filepath.Join(root, "wanted_test.go"), "demo", "func TestOfTheTag(t *testing.T) {}")
			},
			stdout: "^(TestOfTheTag)$",
		},
		{
			name: "a subdirectory does not contribute",
			files: func(t *testing.T, root string) {
				goFile(t, filepath.Join(root, "top_test.go"), "demo", "func TestAtTheTop(t *testing.T) {}")
				goFile(t, filepath.Join(root, "sub", "deep_test.go"), "demo", "func TestInTheSubdirectory(t *testing.T) {}")
			},
			stdout: "^(TestAtTheTop)$",
		},
		{
			name:   "no arguments",
			args:   func(string) []string { return nil },
			status: 2,
			stderr: []string{"takes --tag and at least one target or directory"},
		},
		{
			name:   "a tag and no directory",
			args:   func(string) []string { return []string{"--tag", "demo"} },
			status: 2,
			stderr: []string{"takes --tag and at least one target or directory"},
		},
		{
			name:   "a directory that does not exist",
			args:   func(root string) []string { return []string{"--tag", "demo", filepath.Join(root, "no-such-directory")} },
			status: 1,
			stderr: []string{"'{root}/no-such-directory' is not a directory"},
		},
	}
	for i, shape := range []string{"demo && linux", "!demo", "demo || linux", "(demo || othertag) && linux"} {
		shape := shape
		cases = append(cases, struct {
			name    string
			files   fixture
			args    func(root string) []string
			status  int
			stdout  string
			stderr  []string
			noError bool
		}{
			name: "a constraint shape it refuses " + string(rune('1'+i)),
			files: func(t *testing.T, root string) {
				goFile(t, filepath.Join(root, "ok_test.go"), "demo", "func TestOfTheTag(t *testing.T) {}")
				goFile(t, filepath.Join(root, "compound_test.go"), shape, "func TestOfTheCompound(t *testing.T) {}")
			},
			status: 1,
			stderr: []string{"{root}/compound_test.go", "//go:build " + shape},
		})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			if c.files != nil {
				c.files(t, root)
			}
			args := []string{"--tag", "demo", root}
			if c.args != nil {
				args = c.args(root)
			}
			var stdout, stderr bytes.Buffer
			status := runWith(append([]string{"tagged-tests"}, args...), &stdout, &stderr, deps{})
			if status != c.status {
				t.Fatalf("exit %d, want %d; stderr: %s", status, c.status, stderr.String())
			}
			if c.status != 0 {
				if stdout.Len() != 0 {
					t.Errorf("a refusal printed %q on standard output, and must print nothing there", stdout.String())
				}
			} else if got := strings.TrimSuffix(stdout.String(), "\n"); got != c.stdout {
				t.Errorf("standard output %q, want %q", got, c.stdout)
			}
			for _, part := range c.stderr {
				part = strings.ReplaceAll(part, "{root}", root)
				if !strings.Contains(stderr.String(), part) {
					t.Errorf("standard error %q does not say %q", stderr.String(), part)
				}
			}
			if c.noError && stderr.Len() != 0 {
				t.Errorf("standard error %q, want nothing", stderr.String())
			}
		})
	}
}

// TestTaggedTestsJoinsEachTargetsDirectory: the filter of several targets is each directory's
// alternation in the order given, joined by commas, as the tag jobs joined the script's output for
// several packages; a directory named twice counts once, and a target whose directory holds no
// *_test.go file (a job's step files) adds nothing.
func TestTaggedTestsJoinsEachTargetsDirectory(t *testing.T) {
	root := t.TempDir()
	goFile(t, filepath.Join(root, "pkg", "one", "tag_test.go"), "demo", "func TestOne(t *testing.T) {}")
	goFile(t, filepath.Join(root, "pkg", "two", "tag_test.go"), "demo", "func TestTwo(t *testing.T) {}")
	if err := os.MkdirAll(filepath.Join(root, "ci", "jobs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "ci", "jobs", "BUILD.bazel"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	status := runWith([]string{"tagged-tests", "--root", root, "--tag", "demo", "//pkg/two:two_test", "//ci/jobs:two_steps", "//pkg/one:one_test", "pkg/two"}, &stdout, &stderr, deps{})
	if status != 0 {
		t.Fatalf("exit %d: %s", status, stderr.String())
	}
	if got, want := stdout.String(), "^(TestTwo)$,^(TestOne)$\n"; got != want {
		t.Errorf("standard output %q, want %q", got, want)
	}
	for _, refused := range []string{"//pkg/...", "-//pkg/one:one_test", "@other//pkg:t"} {
		stdout.Reset()
		stderr.Reset()
		if status := runWith([]string{"tagged-tests", "--root", root, "--tag", "demo", "--", refused}, &stdout, &stderr, deps{}); status != 1 || stdout.Len() != 0 {
			t.Errorf("%s: exit %d, standard output %q; want a refusal", refused, status, stdout.String())
		}
	}
}
