package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/tools/testkeys/analysis"
)

// standIn puts a shell program of this name before all others on the path. It gives the directory that the program has as $here.
func standIn(t *testing.T, name, script string) string {
	t.Helper()
	here := t.TempDir()
	text := fmt.Sprintf("#!/bin/sh\nhere='%s'\n%s", here, script)
	if err := os.WriteFile(filepath.Join(here, name), []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", here+string(filepath.ListSeparator)+os.Getenv("PATH"))
	return here
}

// tree writes these files into a new directory.
func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, text := range files {
		if err := put(filepath.Join(root, name), text); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

const passes = "import \"testing\"\n\nfunc TestPasses(t *testing.T) {}\n"

// In a large repository git takes seconds to say what changed, and the plug-in lists the packages in each run.
func TestTheListOfPackagesAsksGitNothing(t *testing.T) {
	root := tree(t, map[string]string{
		"go.mod":                "module example.com/project\n\ngo 1.24\n",
		"program/main.go":       "package main\n\nfunc main() {}\n",
		"program/main_test.go":  "package main\n\n" + passes,
		"library/one.go":        "package library\n",
		"library/one_test.go":   "package library\n\n" + passes,
		"untested/untested.go":  "package untested\n",
		".git/HEAD":             "ref: refs/heads/main\n",
		".git/objects/.nothing": "",
		".git/refs/.nothing":    "",
	})
	t.Setenv("GOFLAGS", "-buildvcs=auto")
	asked := filepath.Join(standIn(t, "git", "echo \"$*\" >> \"$here/asked\"\n"), "asked")

	// The same list without the plug-in's flag: this go command does ask, and the stand-in hears it.
	list := exec.Command("go", "list", "-f", "{{.ImportPath}}", "./...")
	list.Dir = root
	out, listed := list.CombinedOutput()
	if _, err := os.Stat(asked); err != nil {
		t.Fatalf("UNKNOWN: go list asks git nothing here, so this test can't tell: %v\n%s", listed, out)
	}
	if err := os.Remove(asked); err != nil {
		t.Fatal(err)
	}

	p := &plugin{root: root, patterns: []string{"./..."}}
	all, err := p.list(t.Context())
	var got []string
	for _, one := range all {
		got = append(got, one.Name+" "+strings.Join(one.Tests, " "))
	}
	if want := []string{"example.com/project/library TestPasses", "example.com/project/program TestPasses"}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("the packages with tests are %q (%v), want %q", got, err, want)
	}
	if said, err := os.ReadFile(asked); err == nil {
		t.Errorf("the list of the packages asked git:\n%s", said)
	}
}

// The tests come from the test files alone, and the analysis finds them by their types. Each name that only one of them has would be a test
// that never runs, or one that the engine asks for and that is not there.
func TestTheListHasTheTestsThatTheAnalysisFinds(t *testing.T) {
	t.Parallel()
	root := tree(t, map[string]string{
		"go.mod":      "module example.com/project\n\ngo 1.24\n",
		"p.go":        "package project\n\nimport \"testing\"\n\nfunc TestInNoTestFile(*testing.T) {}\n",
		"tag_test.go": "//go:build never\n\npackage project\n\n" + passes,
		"p_test.go": `package project

import (
	"fmt"
	. "testing"
)

type suite struct{}

func (suite) TestOfAType(t *T) {}

func Test(t *T) {}

func TestOne(t *T) {}

func Test1(t *T) {}

func TestÜber(t *T) {}

func Testing(t *T) {}

func TestMain(m *M) { m.Run() }

func TestNoName(*T) {}

func FuzzOne(f *F) {}

func BenchmarkOne(b *B) {}

func helper(t *T) {}

func ExampleOne() {
	fmt.Println("one")
	// Output: one
}

func ExampleEmpty() {
	// Output:
}

func ExampleSilent() { fmt.Println("nobody runs this one") }
`,
		"x_test.go": `package project_test

import (
	"fmt"
	of "testing"
)

func TestOne(t *of.T) {}

func TestOutside(t *of.T) {}

func Example() {
	fmt.Println("b")
	fmt.Println("a")
	// Unordered output:
	// a
	// b
}
`,
	})
	p := &plugin{root: root, patterns: []string{"."}}
	all, err := p.list(t.Context())
	if err != nil || len(all) != 1 {
		t.Fatalf("the list is %v (%v)", all, err)
	}
	want := []string{"Example", "ExampleEmpty", "ExampleOne", "FuzzOne", "Test", "Test1", "TestNoName", "TestOne", "TestOutside", "TestÜber"}
	if !slices.Equal(all[0].Tests, want) {
		t.Errorf("the list has %q, want %q", all[0].Tests, want)
	}
	b, err := analysis.Load(t.Context(), root, ".", analysis.Options{Store: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(b.Tests, want) {
		t.Errorf("the analysis has %q, want %q", b.Tests, want)
	}
}

// Each package that go test refuses has to fail here too, and none of them may end the list. Where no test of it is known, one name
// stands for the package.
func TestTheListHasEachPackageThatTheGoCommandRefuses(t *testing.T) {
	t.Parallel()
	root := tree(t, map[string]string{
		"go.mod":           "module example.com/project\n\ngo 1.24\n",
		"embeds/p.go":      "package embeds\n\nimport _ \"embed\"\n\n//go:embed nothing.txt\nvar text string\n",
		"embeds/p_test.go": "package embeds\n\n" + passes,
		"fine/p_test.go":   "package fine\n\n" + passes,
		"half/p_test.go":   "package half\n\n" + passes + "\nfunc {\n",
		"never/p.go":       "//go:build never\n\npackage never\n",
		"no/p_test.go":     "package no\n\nfunc {\n",
		"none/p.go":        "This is no Go.\n",
		"two/p.go":         "package other\n",
		"two/p_test.go":    "package two\n\n" + passes,
		"untested/p.go":    "package untested\n",
	})
	p := &plugin{root: root, patterns: []string{"./...", "./nowhere"}}
	all, err := p.list(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, one := range all {
		got[one.Name] = strings.Join(one.Tests, " ")
	}
	want := map[string]string{"./nowhere": setupFailed}
	for name, tests := range map[string]string{"embeds": "TestPasses", "fine": "TestPasses", "half": "TestPasses", "no": setupFailed, "none": setupFailed, "two": "TestPasses"} {
		want["example.com/project/"+name] = tests
	}
	if !maps.Equal(got, want) {
		t.Errorf("the list has %q, want %q", got, want)
	}
}

// A look at a package is mostly go commands that wait for files, so the looks that one request needs go beside each other. Here the
// looks at two packages each wait until the other one has begun. The first look of all goes alone, since it finds out what the others
// share, so it is over before.
func TestPackagesAreLookedAtBesideEachOther(t *testing.T) {
	goCommand, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"go.mod": "module example.com/project\n\ngo 1.24\n"}
	var names []string
	for _, name := range []string{"first", "second", "third"} {
		files[name+"/one.go"], files[name+"/one_test.go"] = "package "+name+"\n", "package "+name+"\n\n"+passes
		names = append(names, "example.com/project/"+name)
	}
	root, keep := tree(t, files), t.TempDir()
	proven(t, keep)
	here := standIn(t, "go", `
for last; do :; done
wait_for() {
	: > "$here/$1.began"
	tries=0
	while [ ! -e "$here/$2.began" ]; do
		tries=$((tries + 1))
		if [ $tries -gt 200 ]; then : > "$here/$1.alone"; return; fi
		sleep 0.05
	done
}
case "$last" in
*/second) wait_for second third ;;
*/third) wait_for third second ;;
esac
exec '`+goCommand+`' "$@"
`)
	p := &plugin{root: root, keep: keep, last: map[string]*analysed{}, looking: map[string]*sync.Mutex{}, analysing: make(chan struct{}, 2)}
	a := answering{plugin: p, ctx: context.Background(), got: map[string]*analysed{}}
	if _, err := a.get(names[0]); err != nil {
		t.Fatal(err)
	}
	if err := a.getAll(names[1:]); err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(a.got)); !slices.Equal(got, names) {
		t.Fatalf("looked at %q, want %q", got, names)
	}
	for i, name := range []string{"second", "third"} {
		if _, err := os.Stat(filepath.Join(here, name+".began")); err != nil {
			t.Errorf("UNKNOWN: no go command named %s last, so this test can't tell", names[i+1])
		}
		if _, err := os.Stat(filepath.Join(here, name+".alone")); err == nil {
			t.Errorf("the look at %s waited 10 s for the other one to begin", names[i+1])
		}
	}
}
