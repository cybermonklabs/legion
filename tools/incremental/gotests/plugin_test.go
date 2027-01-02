package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestMain is the plug-in itself where the engine starts this program.
func TestMain(m *testing.M) {
	if os.Getenv("GOTESTS_PLUGIN") != "" {
		main()
		return
	}
	os.Exit(m.Run())
}

// host is a small module, with a store for what the engine keeps of it.
type host struct {
	t           *testing.T
	root, store string
	args, env   []string
	// said is what the last run wrote.
	said string
	// pattern names the packages, and is that of the root where it is empty.
	pattern string
}

func newHost(t *testing.T, files map[string]string, args ...string) *host {
	t.Helper()
	if os.Getenv("INCREMENTAL_ENGINE") == "" {
		t.Skip("INCREMENTAL_ENGINE names no program of the engine")
	}
	h := &host{t: t, root: t.TempDir(), store: t.TempDir(), args: append([]string{"-size=1", "-keep=" + t.TempDir()}, args...), env: []string{"GOWORK=off", "WORD=one"}}
	for name, text := range files {
		h.write(name, text)
	}
	return h
}

func (h *host) write(name, text string) {
	h.t.Helper()
	at := filepath.Join(h.root, name)
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(at, []byte(text), 0o644); err != nil {
		h.t.Fatal(err)
	}
}

// pass returns once the clock of the file system has moved on by this much.
func (h *host) pass(span time.Duration) {
	h.t.Helper()
	clock, first := filepath.Join(h.t.TempDir(), "clock"), time.Time{}
	for {
		if err := os.WriteFile(clock, nil, 0o644); err != nil {
			h.t.Fatal(err)
		}
		at, err := changed(clock)
		if err != nil {
			h.t.Fatal(err)
		}
		if first.IsZero() {
			first = at
		}
		if at.Sub(first) >= span {
			return
		}
	}
}

// run lets the engine decide and run, and gives the units that ran. One that failed has "failed " before its name.
func (h *host) run() (ran []string) {
	h.t.Helper()
	h.pass(3 * tick) // the plug-in doubts a file that changed just before it began
	args := slices.Concat([]string{"run", "--store", h.store, "--root", h.root, "--", os.Args[0]}, h.args, []string{cmp.Or(h.pattern, ".")})
	cmd := exec.Command(os.Getenv("INCREMENTAL_ENGINE"), args...)
	cmd.Env = append(append(os.Environ(), "GOTESTS_PLUGIN=1"), h.env...)
	var said strings.Builder
	cmd.Stderr = &said
	out, err := cmd.Output()
	units := 0
	for line := range strings.Lines(string(out)) {
		how, rest, _ := strings.Cut(line, " ")
		unit, _, ok := strings.Cut(strings.TrimSpace(rest), ": ")
		if !ok || !slices.Contains([]string{"kept", "ran", "failed"}, how) {
			continue
		}
		units++
		unit, _, _ = strings.Cut(strings.ReplaceAll(unit, "example.com/", ""), " (")
		if how == "failed" {
			unit = "failed " + unit
		}
		if how != "kept" {
			ran = append(ran, unit)
		}
	}
	if units == 0 {
		h.t.Fatalf("the engine said nothing of any unit: %v\n%s%s", err, out, said.String())
	}
	h.said = string(out) + said.String()
	h.t.Log(h.said[:min(len(h.said), 64<<10)])
	slices.Sort(ran)
	return ran
}

func failed(units []string) (out []string) {
	for _, unit := range units {
		out = append(out, "failed "+unit)
	}
	return out
}

func (h *host) expect(what string, units ...string) {
	h.t.Helper()
	slices.Sort(units)
	if ran := h.run(); !slices.Equal(ran, units) {
		h.t.Errorf("after %s these ran: %q, want %q", what, ran, units)
	}
}

var project = map[string]string{
	"go.mod": "module example.com/m\n\ngo 1.26\n",
	"low/low.go": `package low

import "errors"

var ErrOne = errors.New("one")
var ErrTwo = errors.New("two")
var errUnused = errors.New("unused")

func One() error { return ErrOne }

// Spare stays a function of its own. Built into its caller, it would be a part of what that one runs, as Short is.
//
//go:noinline
func Spare() string { return ErrTwo.Error() }

func Short() string { return "short" }

func Never() string { return "never" }

var names = started("low")

func started(name string) []string { return append([]string(nil), name) }
`,
	// No test runs low.Spare, and it is in the program all the same.
	"m.go": `package m

import (
	"os"

	"example.com/m/low"
)

func One() string { return low.One().Error() }
func Two() string {
	if len(os.Args) > 99 {
		return low.Spare() + low.Short()
	}
	return "two"
}
`,
	"m_test.go": `package m

import (
	"os"
	"os/exec"
	"testing"
)

func TestOne(t *testing.T) {
	if One() != "one" {
		t.Fatal(One())
	}
}
func TestTwo(t *testing.T) { t.Log(Two()) }
func TestReads(t *testing.T) {
	if _, err := os.ReadFile("testdata/words.txt"); err != nil {
		t.Fatal(err)
	}
}
func TestLists(t *testing.T) {
	if _, err := os.ReadDir("testdata"); err != nil {
		t.Fatal(err)
	}
}
func TestVariable(t *testing.T) { t.Log(os.Getenv("WORD")) }
func TestStarts(t *testing.T) {
	if err := exec.Command("true").Run(); err != nil {
		t.Fatal(err)
	}
}
func TestSkips(t *testing.T) { t.Skip("not here") }
`,
	"testdata/words.txt": "one",
}

func TestTheEngineRunsWhatUsedAChange(t *testing.T) {
	const made = "program m"
	all := []string{"m TestOne", "m TestTwo", "m TestReads", "m TestLists", "m TestVariable", "m TestStarts", "m TestSkips", made}
	h := newHost(t, project)
	h.expect("nothing was there", all...)
	h.expect("no edit")
	for _, c := range []struct {
		name, file, old, new string
		ran                  []string
	}{
		// Nobody hears what a program does that a test started, so that test rests on the built program, which holds line numbers.
		{"a comment", "m.go", "func Two", "// Two is two.\nfunc Two", []string{made, "m TestStarts"}},
		{"a function that the linker leaves out", "low/low.go", `return "never"`, `return "not once"`, []string{made}},
		{"a function", "m.go", `return "two"`, `return "deux"`, []string{made, "m TestTwo", "m TestStarts"}},
		{"a function that now fails", "low/low.go", "return ErrOne", "return ErrTwo", []string{made, "failed m TestOne", "m TestStarts"}},
		{"a first value that a function sets", "low/low.go", `started("low")`, `started("lower")`, all},
		{"a first value that needs no code, of a variable that no test uses", "low/low.go", `New("two")`, `New("2")`, []string{made, "m TestStarts"}},
		{"a function that no test uses", "low/low.go", `return ErrTwo.Error()`, `return ErrTwo.Error() + "."`, []string{made, "m TestStarts"}},
		{"a function that no test uses, and that stands in the code of one that a test ran", "low/low.go", `return "short"`, `return "shorter"`, []string{made, "m TestTwo", "m TestStarts"}},
		{"a start-up variable that the linker leaves out", "low/low.go", `New("unused")`, `New("not used")`, []string{made}},
		{"a file", "testdata/words.txt", "one", "two", []string{"m TestReads"}},
		{"another name for a test", "m_test.go", "func TestTwo", "func TestDeux", []string{made, "m TestDeux", "m TestStarts"}},
		{"a program that no longer compiles", "m.go", `return "two"`, `return 2`, failed([]string{made})},
	} {
		text := project[c.file]
		if strings.Count(text, c.old) != 1 {
			t.Fatalf("%s: %q is %d times in %s", c.name, c.old, strings.Count(text, c.old), c.file)
		}
		h.write(c.file, strings.Replace(text, c.old, c.new, 1))
		h.expect(c.name, c.ran...)
		h.write(c.file, text)
		h.expect("the edit was taken back: " + c.name)
	}
	h.write("testdata/more.txt", "more")
	h.expect("a new file in a directory", "m TestLists")
	h.write("low/low_test.go", "package low\n\nfunc helper() {}\n")
	h.expect("a new test file of a package that the program imports", made)
	h.write("low/low_test.go", "package low\n\nfunc helper() { helper() }\n")
	h.expect("an edit of that file")
	h.env = append(h.env, "WORD=two")
	h.expect("another value of a variable", "m TestVariable")
}

// TestANameWithALineEndIsAskedFor has a test that reads a file whose name holds a line's end. The engine is asked for it, so the process
// holds until the file changes. A name with a byte that no name of the file that holds what was asked for can carry counts as lost.
func TestANameWithALineEndIsAskedFor(t *testing.T) {
	h := newHost(t, map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.26\n",
		"m_test.go": `package m

import (
	"os"
	"testing"
)

func TestLineEnd(t *testing.T) {
	if _, err := os.ReadFile("testdata/a\nb"); err != nil {
		t.Fatal(err)
	}
}
func TestOdd(t *testing.T) { t.Log(os.ReadFile("testdata/a\xffb")) }
`,
		"testdata/a\nb": "one",
	})
	h.expect("nothing was there", "program m", "m TestLineEnd", "m TestOdd")
	h.expect("no edit", "m TestOdd")
	h.write("testdata/a\nb", "two")
	h.expect("the file with a line's end in its name", "m TestLineEnd", "m TestOdd")
}

// lookingAt is a module whose test looks at so many names below testdata, each so many times.
func lookingAt(test, names, times string) map[string]string {
	program := strings.NewReplacer("TEST", test, "NAMES", names, "TIMES", times, "DIR", "testdata/"+strings.Repeat("a", 200))
	return map[string]string{
		"go.mod":       "module example.com/m\n\ngo 1.26\n",
		"testdata/one": "one",
		"m_test.go": program.Replace(`package m

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TEST(t *testing.T) {
	dir, err := filepath.Abs("DIR")
	if err != nil {
		t.Fatal(err)
	}
	for range TIMES {
		for i := range NAMES {
			os.Stat(filepath.Join(dir, strconv.Itoa(i)))
		}
	}
}
`),
	}
}

// TestANameThatAProcessLooksAtAgainIsWrittenOnce has a test that looks at 20,000 names, 32 times each. The file that holds what a process
// asked for has room for each name once, not for each look, so the test holds until one of those names is there.
func TestANameThatAProcessLooksAtAgainIsWrittenOnce(t *testing.T) {
	h := newHost(t, lookingAt("TestMany", "20000", "32"))
	h.expect("nothing was there", "program m", "m TestMany")
	h.expect("no edit")
	h.write("testdata/"+strings.Repeat("a", 200)+"/17", "one")
	h.expect("one of the names is there", "m TestMany")
}

// TestAProcessThatAsksForMoreThanTheFileHoldsRunsAgain has a test that looks at 300,000 names, each once. The file that holds what a process
// asked for has no room for all of them, so the test runs in each run.
func TestAProcessThatAsksForMoreThanTheFileHoldsRunsAgain(t *testing.T) {
	h := newHost(t, lookingAt("TestTooMany", "300000", "1"))
	h.expect("nothing was there", "program m", "m TestTooMany")
	h.expect("no edit", "m TestTooMany")
	if !strings.Contains(h.said, "more than the file for that holds") {
		t.Errorf("the engine gives another reason:\n%s", h.said)
	}
}

// TestAProcessThatStartsItsOwnProgramWithOtherVariablesIsHeard has a test that starts its own program with variables that say nothing of
// where to write: by its name, by a link, as /proc/self/exe and by a name from another directory. That program writes there all the same, and
// sees only the variables that it was given, as another program does.
func TestAProcessThatStartsItsOwnProgramWithOtherVariablesIsHeard(t *testing.T) {
	h := newHost(t, map[string]string{
		"go.mod":         "module example.com/m\n\ngo 1.26\n",
		"testdata/child": "one",
		"m_test.go": `package m

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	if os.Getenv("CHILD") == "1" {
		if _, err := os.ReadFile(os.Args[1]); err != nil {
			os.Exit(3)
		}
		os.Stdout.WriteString(strings.Join(os.Environ(), "\n") + "\n")
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestStarts(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	file, err := filepath.Abs("testdata/child")
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(self, link); err != nil {
		t.Fatal(err)
	}
	for _, start := range []struct{ name, dir string }{{self, ""}, {link, ""}, {"/proc/self/exe", ""}, {"./link", filepath.Dir(link)}, {"/usr/bin/env", ""}} {
		cmd := exec.Command(start.name, file)
		if start.name == "/usr/bin/env" {
			cmd = exec.Command(start.name)
		}
		cmd.Dir, cmd.Env = start.dir, []string{"CHILD=1"}
		if out, err := cmd.Output(); err != nil || string(out) != "CHILD=1\n" {
			t.Errorf("%s in %q: %v, %q", start.name, start.dir, err, out)
		}
	}
}
`,
	})
	h.expect("nothing was there", "program m", "m TestStarts")
	h.expect("no edit")
	h.write("testdata/child", "two")
	h.expect("a file that only the children read", "m TestStarts")
}

// TestANameThatIsTooLongHolds has a test that looks for a file by a name longer than a directory can hold. The system says so each time, and
// the test holds.
func TestANameThatIsTooLongHolds(t *testing.T) {
	h := newHost(t, map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.26\n",
		"m_test.go": `package m

import (
	"errors"
	"os"
	"strings"
	"syscall"
	"testing"
)

func TestLong(t *testing.T) {
	if _, err := os.Stat(strings.Repeat("x", 300)); !errors.Is(err, syscall.ENAMETOOLONG) {
		t.Fatal(err)
	}
}
`,
	})
	h.expect("nothing was there", "program m", "m TestLong")
	h.expect("no edit")
}

// madeIn is a module whose test makes a directory of a random name below a base, writes a file into it, reads that and removes it all, as a
// temporary directory of its own.
func madeIn(base string) map[string]string {
	return map[string]string{
		"go.mod":          "module example.com/m\n\ngo 1.26\n",
		".cache/made/one": "one",
		"m_test.go": strings.ReplaceAll(`package m

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMade(t *testing.T) {
	base, err := filepath.Abs("BASE")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(base, "lg")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "in"), []byte("in"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(filepath.Join(dir, "in")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
}
`, "BASE", base),
	}
}

// TestADirectoryThatAProcessMadeAndRemovedHolds has a test that makes a directory of a random name below the project and removes it again.
// Nothing was there when it first looked, so the test holds.
func TestADirectoryThatAProcessMadeAndRemovedHolds(t *testing.T) {
	h := newHost(t, madeIn(".cache/made"))
	h.expect("nothing was there", "program m", "m TestMade")
	h.expect("no edit")
}

// TestADirectoryThatAProcessMadeAndRemovedInTmpHolds is the same below /tmp.
func TestADirectoryThatAProcessMadeAndRemovedInTmpHolds(t *testing.T) {
	h := newHost(t, madeIn("/tmp"))
	h.expect("nothing was there", "program m", "m TestMade")
	h.expect("no edit")
}

// TestAFileThatAProcessRemovedAndLookedForAgainRuns has a test that reads a file, removes it and looks for it again. What it got first was the
// file, so once that is gone it runs again. There it finds nothing at its first look, and then it holds.
func TestAFileThatAProcessRemovedAndLookedForAgainRuns(t *testing.T) {
	h := newHost(t, map[string]string{
		"go.mod":         "module example.com/m\n\ngo 1.26\n",
		"testdata/again": "again",
		"m_test.go": `package m

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAgain(t *testing.T) {
	name, err := filepath.Abs("testdata/again")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(name); err != nil {
		return
	}
	if err := os.Remove(name); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(name); err == nil {
		t.Fatal("it is still there")
	}
}
`,
	})
	h.expect("nothing was there", "program m", "m TestAgain")
	h.expect("the file that it read is gone", "m TestAgain")
	h.expect("no edit")
}

func TestAProgramThatEndsBeforeItsFirstTest(t *testing.T) {
	h := newHost(t, project)
	h.run()
	h.expect("no edit")
	h.write("low/low.go", strings.Replace(project["low/low.go"], `"errors"`, "(\n\t\"errors\"\n\t\"os\"\n)", 1)+"\nfunc init() { os.Exit(3) }\n")
	h.expect("a program that ends before its first test", "program m", "failed m TestOne", "failed m TestTwo", "failed m TestReads", "failed m TestLists", "failed m TestVariable", "failed m TestStarts", "failed m TestSkips")
}

// TestATestThatTheProgramLeavesOutHolds has a TestMain that leaves out a test which only another one starts.
func TestATestThatTheProgramLeavesOutHolds(t *testing.T) {
	files := map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.26\n",
		"m_test.go": `package m

import (
	"flag"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	flag.Parse()
	if err := flag.Set("test.skip", "^("+os.Getenv("LEAVES")+")$"); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

func TestChild(t *testing.T) { t.Fatal("only another test may start this one") }

func TestParent(t *testing.T) {}
`,
	}
	h := newHost(t, files)
	h.env = append(h.env, "LEAVES=TestChild")
	h.expect("nothing was there", "program m", "m TestChild", "m TestParent")
	if strings.Contains(h.said, "only while its program is the same file") {
		t.Error("nobody knows what the process ran")
	}
	h.expect("no edit")
	if !strings.Contains(h.said, "1 of 1 not started, because the program leaves them out") {
		t.Error("nobody says that the program left a test out")
	}
	h.env = append(h.env, "LEAVES=TestNobody")
	h.expect("a list without the test", "failed m TestChild", "m TestParent")
	h.env = append(h.env, "LEAVES=TestChild|TestParent")
	h.expect("a list with both", "m TestChild", "m TestParent")
	h.expect("no edit, once more")
	h.write("m_test.go", files["m_test.go"]+"\nfunc TestAnother(t *testing.T) { t.Log(1) }\n")
	h.expect("another test, which changes the program", "program m", "m TestAnother")
	h.write("m_test.go", strings.Replace(files["m_test.go"], `"^("`, `"^(TestX|"`, 1))
	h.expect("an edit of TestMain", "program m", "m TestChild", "m TestParent")
	h.write("m_test.go", strings.Replace(files["m_test.go"], "	flag.Parse()\n", "	flag.Parse()\n	os.Exit(0)\n", 1))
	h.expect("a program that ends well before its first test", "program m", "failed m TestChild", "failed m TestParent")
}

func TestWhatTheMakerRanCountsForAll(t *testing.T) {
	files := map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.26\n",
		"m.go": `package m

import "os"

// Made gives what the first process made and the others find.
func Made(at string) string {
	if text, err := os.ReadFile(at); err == nil {
		return string(text)
	}
	return build(at)
}

func build(at string) string {
	_ = os.WriteFile(at, []byte("made"), 0o644)
	return "made"
}

func Other() {}
`,
		"m_test.go": `package m

import "testing"

func TestMakes(t *testing.T) { t.Log(Made("/dev/shm/PLACE")) }
func TestUses(t *testing.T)  { t.Log(Made("/dev/shm/PLACE")) }
func TestOther(t *testing.T) { Other() }
`,
	}
	place := filepath.Base(t.TempDir()) + "-made"
	files["m_test.go"] = strings.ReplaceAll(files["m_test.go"], "PLACE", place)
	t.Cleanup(func() { _ = os.Remove("/dev/shm/" + place) })
	h := newHost(t, files, "-maker=example.com/m=TestMakes,example.com/m.build", "-where=/dev/shm/"+place)
	h.run()
	h.expect("no edit")
	_ = os.Remove("/dev/shm/" + place)
	h.write("m.go", strings.ReplaceAll(files["m.go"], `"made"`, `"made anew"`))
	h.expect("an edit of what only the maker ran", "program m", "maker m", "m TestUses", "m TestOther")
	h.expect("no edit, once more")
	// What is there already was made by nobody knows what, so the maker and all others rest on the program as a whole.
	h.write("m.go", strings.ReplaceAll(files["m.go"], `"made"`, `"made once more"`))
	h.expect("an edit while the thing is there", "program m", "maker m", "m TestUses", "m TestOther")
	h.expect("no edit, where the maker made nothing")
	h.write("m.go", strings.Replace(strings.ReplaceAll(files["m.go"], `"made"`, `"made once more"`), "Other() {}", `Other() { println("other") }`, 1))
	h.expect("an edit of what one test ran, where nobody knows what made the thing", "program m", "maker m", "m TestUses", "m TestOther")
}

// On a server that lives on, what the others copy is there already in most runs. Then they rest on the run that made it.
func TestAThingThatIsThereAlreadyCountsAsWhatMadeIt(t *testing.T) {
	place := "/dev/shm/" + filepath.Base(t.TempDir()) + "-made"
	source := `package m

import "os"

// Made gives what the first process made and the others find.
func Made(at string) string {
	if text, err := os.ReadFile(at); err == nil {
		return string(text)
	}
	return build(at)
}

// build stays a function of its own. Built into Made, it would be a part of what TestUses runs, whoever made the thing.
//
//go:noinline
func build(at string) string {
	_ = os.WriteFile(at, []byte("made"), 0o644)
	return "made"
}

func Other() {}
`
	tests := `package m

import "testing"

func TestMakes(t *testing.T) { t.Log("the maker", Made("` + place + `")) }
func TestUses(t *testing.T)  { t.Log("the user", Made("` + place + `")) }
func TestOther(t *testing.T) { Other() }
`
	gone := func() { _ = os.Remove(place) }
	t.Cleanup(gone)
	h := newHost(t, map[string]string{"go.mod": "module example.com/m\n\ngo 1.26\n", "m.go": source, "m_test.go": tests},
		"-maker=example.com/m=TestMakes,example.com/m.build", "-where="+place, "-made=stat -c '%i %z' "+place+" 2>/dev/null || true")
	edit := func(file string, text *string, old, by string) {
		t.Helper()
		if strings.Count(*text, old) == 0 {
			t.Fatalf("%s holds no %q", file, old)
		}
		*text = strings.ReplaceAll(*text, old, by)
		h.write(file, *text)
	}
	h.run()
	h.expect("no edit")
	edit("m_test.go", &tests, "the maker", "the first")
	h.expect("an edit of the maker's own test, which made the thing before", "program m", "maker m")
	h.expect("no edit, where the maker found the thing")
	edit("m.go", &source, "Other() {}", `Other() { println("other") }`)
	h.expect("an edit of what one test ran", "program m", "m TestOther")
	edit("m.go", &source, `"made"`, `"made anew"`)
	h.expect("an edit of what makes the thing, which is there as it was", "program m")
	gone()
	h.expect("the thing is gone, and what makes it is another code", "maker m", "m TestUses", "m TestOther")
	h.expect("no edit, where the maker made the thing again")
	gone()
	h.expect("the thing is gone, and what makes it is the same code")
	edit("m_test.go", &tests, "the user", "the second")
	h.expect("an edit of a test that now makes the thing itself", "program m", "m TestUses")
	edit("m_test.go", &tests, "the first", "the maker")
	h.expect("an edit of the maker's own test, where another test made the thing", "program m", "maker m")
	gone()
	if err := os.WriteFile(place, []byte("made by somebody"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.expect("somebody else made the thing", "maker m", "m TestUses", "m TestOther")
	h.expect("no edit, where nobody knows what made the thing")
	edit("m.go", &source, `println("other")`, `println("another")`)
	h.expect("an edit of what one test ran, where nobody knows what made the thing", "program m", "maker m", "m TestUses", "m TestOther")
}

func TestWhatTheMakerOfAnotherPackageRanCounts(t *testing.T) {
	place := "/dev/shm/" + filepath.Base(t.TempDir()) + "-made"
	t.Cleanup(func() { _ = os.Remove(place) })
	files := map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.26\n",
		"lib/lib.go": `package lib

import "os"

// Made gives what the first process made and the others find.
func Made(at string) string {
	if text, err := os.ReadFile(at); err == nil {
		return string(text)
	}
	return build(at)
}

func build(at string) string {
	_ = os.WriteFile(at, []byte("made"), 0o644)
	return "made"
}
`,
		"first/first_test.go": `package first

import (
	"testing"

	"example.com/m/lib"
)

func TestMakes(t *testing.T) { t.Log(lib.Made("` + place + `")) }
func TestAlone(t *testing.T) {}
`,
		"uses/a/a_test.go": `package a

import (
	"testing"

	"example.com/m/lib"
)

func TestUses(t *testing.T) { t.Log(lib.Made("` + place + `")) }
`,
		"plain/plain_test.go": `package plain

import "testing"

func TestPlain(t *testing.T) {}
`,
	}
	h := newHost(t, files, "-maker=example.com/m/uses/...=example.com/m/first:TestMakes,example.com/m/lib.build", "-where="+place)
	h.pattern = "./..."
	h.run()
	h.expect("no edit")
	_ = os.Remove(place)
	h.write("lib/lib.go", strings.ReplaceAll(files["lib/lib.go"], `"made"`, `"made anew"`))
	h.expect("an edit of what only the maker ran", unitUntested, "program m/first", "program m/uses/a", "maker m/first", "m/uses/a TestUses")
	h.expect("no edit, once more")
}

// TestAllThatAProcessUsesCountsFromItsFirstStatementToItsLast has a package for each way to use something outside of the tests themselves. The
// list that package testing keeps of files and variables begins with the first test and ends with the last one.
func TestAllThatAProcessUsesCountsFromItsFirstStatementToItsLast(t *testing.T) {
	const says = "\n\nfunc TestSays(t *testing.T) { t.Log(text) }\n"
	sources := map[string]string{
		"before": `import ("os"; "testing")

var text string

func TestMain(m *testing.M) {
	word, err := os.ReadFile("word.txt")
	if err != nil {
		panic(err)
	}
	text = string(word)
	os.Exit(m.Run())
}` + says,
		"after": `import ("os"; "testing")

func TestMain(m *testing.M) {
	code := m.Run()
	if word, err := os.ReadFile("word.txt"); err != nil || string(word) != "one" {
		code = 1
	}
	os.Exit(code)
}

func TestSays(t *testing.T) {}
`,
		"initreads":  "import (\"os\"; \"testing\")\n\nvar text string\n\nfunc init() {\n\tword, _ := os.ReadFile(\"word.txt\")\n\ttext = string(word)\n}" + says,
		"firstvalue": "import (\"os\"; \"testing\")\n\nvar word, _ = os.ReadFile(\"word.txt\")\nvar text = string(word)" + says,
		"lists":      "import (\"fmt\"; \"os\"; \"testing\")\n\nvar text string\n\nfunc init() {\n\tall, _ := os.ReadDir(\"dir\")\n\ttext = fmt.Sprint(len(all))\n}" + says,
		"link":       "import (\"os\"; \"testing\")\n\nvar text, _ = os.Readlink(\"link\")" + says,
		"moved": `import ("os"; "testing")

func TestMain(m *testing.M) {
	if err := os.Chdir("dir"); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

func TestSays(t *testing.T) {
	word, err := os.ReadFile("deep.txt")
	t.Log(string(word), err)
}
`,
		// Two dots behind a link lead out of the directory to which it leads.
		"behind": `import ("os"; "testing")

func TestSays(t *testing.T) {
	word, _ := os.ReadFile("out/../word.txt")
	err := os.Chdir("out")
	deep, _ := os.ReadFile("../deep.txt")
	t.Log(string(word), string(deep), err)
}
`,
		"bysyscall": `import ("syscall"; "testing")

var text string

func init() {
	word := make([]byte, 9)
	if file, err := syscall.Open("word.txt", syscall.O_RDONLY, 0); err == nil {
		n, _ := syscall.Read(file, word)
		text = string(word[:n])
	}
}` + says,
		"movedbysyscall": `import ("os"; "syscall"; "testing")

func TestSays(t *testing.T) {
	err := syscall.Chdir("dir")
	word, _ := os.ReadFile("deep.txt")
	t.Log(string(word), err, syscall.Chdir("no such directory"))
	if _, err := os.Stat("word.txt"); err == nil {
		t.Fatal("it is not in that directory")
	}
}
`,
		"variable":  "import (\"os\"; \"testing\")\n\nvar text = os.Getenv(\"WORD\")" + says,
		"variable2": "import (\"syscall\"; \"testing\")\n\nvar text, _ = syscall.Getenv(\"WORD\")" + says,
		"starts":    "import (\"os/exec\"; \"testing\")\n\nvar word, _ = exec.Command(\"echo\", \"one\").Output()\nvar text = string(word)" + says,
	}
	files := map[string]string{"go.mod": "module example.com/m\n\ngo 1.26\n"}
	all := []string{}
	for name, source := range sources {
		files[name+"/x_test.go"] = "package " + name + "\n\n" + source
		files[name+"/word.txt"] = "one"
		files[name+"/dir/deep.txt"] = "one"
		all = append(all, "m/"+name+" TestSays")
	}
	h := newHost(t, files)
	h.pattern = "./..."
	link := func(to string) {
		name := filepath.Join(h.root, "link", "link")
		if err := errors.Join(os.RemoveAll(name), os.Symlink(to, name)); err != nil {
			t.Fatal(err)
		}
	}
	link("one")
	for _, dir := range []string{"far/a", "further/a"} {
		h.write(dir+"/b.txt", "")
		h.write(dir+"/../word.txt", "one")
		h.write(dir+"/../deep.txt", "one")
	}
	behind := func(to string) {
		name := filepath.Join(h.root, "behind", "out")
		if err := errors.Join(os.RemoveAll(name), os.Symlink(to, name)); err != nil {
			t.Fatal(err)
		}
	}
	behind("../far/a")
	h.run()
	h.expect("no edit")
	for _, name := range []string{"before", "after", "initreads", "firstvalue", "bysyscall", "starts"} {
		unit := "m/" + name + " TestSays"
		h.write(name+"/word.txt", "two")
		switch name {
		case "after":
			h.expect("an edit of a file that TestMain reads after the tests", "failed "+unit)
			h.write(name+"/word.txt", "one")
			h.expect("that edit was taken back")
		case "starts":
			h.expect("an edit of a file that nobody reads")
		default:
			h.expect("an edit of a file that "+name+" reads", unit)
		}
	}
	h.write("lists/dir/more.txt", "")
	h.expect("a new file in a directory that an init function lists", "m/lists TestSays")
	link("two")
	h.expect("a link that leads to another place", "m/link TestSays")
	for _, name := range []string{"word.txt", "deep.txt"} {
		h.write("far/"+name, "two")
		h.expect("an edit of "+name+" beside the directory to which a link leads", "m/behind TestSays")
	}
	h.write("further/deep.txt", "three")
	behind("../further/a")
	h.expect("that link leads to another directory", "m/behind TestSays")
	for _, name := range []string{"moved", "movedbysyscall"} {
		// The go command lists the directory of a package, so the program is looked at again, and its process is not.
		h.write(name+"/deep.txt", "two")
		h.expect("a file in the directory where the process began", "program m/"+name)
		h.write(name+"/dir/deep.txt", "two")
		h.expect("an edit of a file in the directory to which the process went", "m/"+name+" TestSays")
	}
	// Nobody hears what a started program uses, so its process rests on the built program, which holds line numbers.
	for _, name := range []string{"before", "starts"} {
		h.write(name+"/x_test.go", strings.Replace(files[name+"/x_test.go"], "\nfunc TestSays", "\n// A comment.\nfunc TestSays", 1))
	}
	h.expect("a comment", "program m/before", "program m/starts", "m/starts TestSays")
	h.env = append(h.env, "WORD=two")
	h.expect("another value of a variable", "m/variable TestSays", "m/variable2 TestSays")
	h.env = append(h.env, "GOGC=50")
	h.expect("another value of a variable by which the runtime goes", all...)
}

// TestWhatTheCompilerDecidesCountsForTheFunctionInWhichItStands changes a function that no test runs, so that the compiler puts a variable of its
// caller on the heap.
func TestWhatTheCompilerDecidesCountsForTheFunctionInWhichItStands(t *testing.T) {
	code := func(report, more string) string {
		return `package m

var kept *int

//go:noinline
func report(p *int) { ` + report + ` }

//go:noinline
func work(n int) int {
	x := n * 2
	if n > 1000 {
		report(&x)
	}
	return x
}
` + more + `
func other(n int) int {
	if n > 1000 {
		report(new(int))
	}
	return n
}
`
	}
	h := newHost(t, map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.26\n",
		"m.go":   code("println(*p)", ""),
		"m_test.go": `package m

import "testing"

func TestAllocates(t *testing.T) { t.Log(testing.AllocsPerRun(10, func() { work(3) }), kept == nil) }
func TestOther(t *testing.T)     { t.Log("other") }
`,
	})
	h.run()
	h.expectTests("nothing")
	h.write("m.go", code("println(*p + 1)", "// Two more\n// lines.\n"))
	h.expectTests("another text in code that did not run")
	h.write("m.go", code("kept = p", ""))
	h.expectTests("a function that keeps what it gets", "m TestAllocates")
}

func TestWhatOnlySaysWhereSomethingIsStartsNothing(t *testing.T) {
	outside := t.TempDir()
	here, there := filepath.Join(outside, "hosts"), filepath.Join(outside, "words")
	h := newHost(t, map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.26\n",
		"m_test.go": `package m

import ("os"; "testing")

func TestReads(t *testing.T) {
	for _, name := range []string{"HERE", "THERE"} {
		if _, err := os.ReadFile(os.Getenv(name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Log(os.Getenv("PORT"))
}
`,
	}, "-where=PORT,"+here)
	h.env = append(h.env, "HERE="+here, "THERE="+there, "PORT=1")
	for _, name := range []string{here, there} {
		if err := os.WriteFile(name, []byte("one"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	h.run()
	h.env = append(h.env, "PORT=2")
	if err := os.WriteFile(here, []byte("another"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.expect("another port and another machine")
	if err := os.WriteFile(there, []byte("another"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.expect("another file outside of the project", "m TestReads")
	// A record that lacks a name holds only as long as the project still leaves the name out.
	h.args[2] = "-where=" + here
	h.expect("a variable that counts again", "m TestReads")
	if want := "-where leaves out " + here + ", which 1 of the processes that ran asked for"; !strings.Contains(h.said, want) {
		t.Errorf("the run does not say %q:\n%s", want, h.said)
	}
}

// TestWhatTheSystemSaysOfItselfCounts reads below /proc. The kernel makes another uuid for each reader, so that one stands for a setting that somebody
// changed. What nobody can compare is kept only while the program is the same file, as go test keeps it.
func TestWhatTheSystemSaysOfItselfCounts(t *testing.T) {
	h := newHost(t, map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.26\n",
		"m_test.go": `package m

import ("net"; "os"; "testing")

func read(t *testing.T, name string) {
	if _, err := os.ReadFile(name); err != nil {
		t.Fatal(err)
	}
}

func TestItself(t *testing.T)         { read(t, "/proc/self/stat") }
func TestSetting(t *testing.T)        { read(t, "/proc/sys/kernel/osrelease") }
func TestChangedSetting(t *testing.T) { read(t, "/proc/sys/kernel/random/uuid") }
func TestConnections(t *testing.T)    { read(t, "/proc/net/tcp") }
func TestOwnNetwork(t *testing.T)     { read(t, "/proc/self/net/tcp") }
func TestUptime(t *testing.T)         { read(t, "/proc/uptime") }
func TestProcessors(t *testing.T)     { read(t, "/proc/cpuinfo") }
func TestLooks(t *testing.T) {
	if _, err := os.Stat("/proc/uptime"); err != nil {
		t.Fatal(err)
	}
}
func TestListens(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
}
`,
		"else_test.go": elseSays("one"),
	})
	h.run()
	h.expect("no edit", "m TestChangedSetting")
	if want := "kept as go test does, with something that nobody knows, 3: it read what says something else each time: /proc/net/tcp, /proc/self/net/tcp, /proc/uptime"; !strings.Contains(h.said, want) {
		t.Errorf("the run does not say %q", want)
	}
	h.write("else_test.go", elseSays("two"))
	h.expect("an edit of another test", "program m", "m TestElse", "m TestChangedSetting", "m TestConnections", "m TestOwnNetwork", "m TestUptime")
	if says := fmt.Sprint(saysNow("/proc/cpuinfo")); !strings.Contains(says, ": ") {
		t.Errorf("of the processors only this counts: %s", says)
	}
}

// TestAResultThatTheMachineChangedIsNotKept changes what two tests see, and no file of the project: somebody listens on a port, and writes a file
// into the memory that all processes share. Both tests fail from then on. The file is known to be another one. Of the table of connections nobody
// knows that, and go test keeps that result, so it stands until the program is another file.
func TestAResultThatTheMachineChangedIsNotKept(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := l.Addr().String()
	l.Close()
	shared := "/dev/shm/" + filepath.Base(t.TempDir()) + "-shared"
	t.Cleanup(func() { _ = os.Remove(shared) })
	if err := os.WriteFile(shared, []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	h := newHost(t, map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.26\n",
		"m_test.go": fmt.Sprintf(`package m

import ("os"; "strings"; "testing")

func read(t *testing.T, name string) string {
	text, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

func TestNobodyListens(t *testing.T) {
	if strings.Contains(read(t, "/proc/net/tcp"), ":%04X 00000000:0000 0A") {
		t.Fatal("somebody listens")
	}
}

func TestShared(t *testing.T) {
	if text := read(t, %q); text != "one" {
		t.Fatal(text)
	}
}
`, l.Addr().(*net.TCPAddr).Port, shared),
		"else_test.go": elseSays("one"),
	})
	if ran := h.run(); !slices.Contains(ran, "m TestNobodyListens") || !slices.Contains(ran, "m TestShared") {
		t.Fatalf("at first these ran: %q", ran)
	}
	if l, err = net.Listen("tcp4", address); err != nil {
		t.Fatal("somebody else took the port, so this says nothing: ", err)
	}
	defer l.Close()
	if err := os.WriteFile(shared, []byte("two"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.expect("a listener and another text, which only the machine has", "failed m TestShared")
	h.write("else_test.go", elseSays("two"))
	h.expect("an edit of another test", "program m", "failed m TestNobodyListens", "failed m TestShared", "m TestElse")
}

func TestTwoDotsBehindALinkLeadOutOfTheDirectoryToWhichItLeads(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.MkdirAll(filepath.Join(dir, "a/b/c"), 0o755), os.Symlink("a/b", filepath.Join(dir, "near")), os.Symlink(filepath.Join(dir, "near/c"), filepath.Join(dir, "a/far")),
		os.Symlink("self", filepath.Join(dir, "self"))); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string][]string{
		"a/./b//x":      {"a/b/x"},
		"a/b/../x":      {"a/x", "a/b"},
		"near/x":        {"near/x"},
		"near/../x":     {"a/x", "near", "a/b"},
		"a/../near/c/x": {"near/c/x", "a"},
		"a/far/../x":    {"a/b/x", "a/far", "near", "a/b/c"},
		"none/../x":     {"x", "none"},
	} {
		at, by, _ := straight(dir+"/"+name, nil)
		got := []string{at}
		for i, one := range append(got, by...) {
			if one, err = filepath.Rel(dir, one); err != nil {
				t.Fatal(err)
			}
			got = append(got[:i], one)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	// A link to itself leads nowhere, and this ends all the same.
	straight(dir+"/self/../x", nil)
}

// A person reads which changed code a kept test can reach without having run it, and from which commit its result is. Here that is a function that the
// compiler does not build into the one that calls it: else the changed code is code of a function that ran.
func TestAKeptProcessNamesTheChangedCodeThatItDidNotRun(t *testing.T) {
	const source = `package m

func Maybe(often bool) string {
	if often {
		return "often"
	}
	return rare()
}

//go:noinline
func rare() string { return "rare" }

func Other() string { return "other" }
`
	says := filepath.Join(t.TempDir(), "says.json")
	h := newHost(t, map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.26\n",
		"m.go":   source,
		"m_test.go": `package m

import "testing"

func TestMaybe(t *testing.T) { t.Log(Maybe(true)) }
func TestOther(t *testing.T) { t.Log(Other()) }
`,
	}, "-says="+says)
	// written is what the last run wrote for a program.
	written := func() (out map[string]said) {
		data, err := os.ReadFile(says)
		if err = errors.Join(err, json.Unmarshal(data, &out)); err != nil {
			t.Error(err)
		}
		return out
	}
	git := func(args ...string) string {
		out, err := exec.Command("git", append([]string{"-C", h.root, "-c", "user.name=a", "-c", "user.email=a@example.com"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %q: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("add", "-A")
	git("commit", "-q", "-m", "one")
	h.run()
	if strings.Contains(h.said, "did not run in") {
		t.Errorf("nothing was kept, and it says something of a kept process")
	}
	first := git("rev-parse", "--short=12", "HEAD")
	ran := map[string]said{"example.com/m TestMaybe": {Tests: []string{"TestMaybe"}, Commit: first}, "example.com/m TestOther": {Tests: []string{"TestOther"}, Commit: first}}
	if got := written(); !reflect.DeepEqual(got, ran) {
		t.Errorf("of two processes that ran it writes %+v, want %+v", got, ran)
	}
	h.write("m.go", strings.Replace(source, `"rare"`, `"seldom"`, 1))
	want := "gotests: kept example.com/m TestMaybe from its run at " + git("rev-parse", "--short=12", "HEAD") + ", and since then this changed that its tests can reach and that did not run in it: example.com/m.rare\n"
	for _, when := range []string{"after the edit", "with no edit more"} {
		h.run()
		if !strings.Contains(h.said, want) || strings.Contains(h.said, "kept example.com/m TestOther from") {
			t.Errorf("%s it does not say %q, and nothing else", when, want)
		}
		if !strings.Contains(h.said, "of 2 kept processes, 1 have changed code behind them") {
			t.Errorf("%s it does not count them", when)
		}
		kept := maps.Clone(ran)
		kept["example.com/m TestMaybe"] = said{Tests: []string{"TestMaybe"}, Commit: first, Gap: []string{"example.com/m.rare"}}
		if got := written(); !reflect.DeepEqual(got, kept) {
			t.Errorf("%s it writes %+v, want %+v", when, got, kept)
		}
	}
	if err := os.RemoveAll(filepath.Join(h.args[1][len("-keep="):], "notes")); err != nil {
		t.Fatal(err)
	}
	h.write("m.go", strings.Replace(source, `"rare"`, `"once"`, 1))
	h.run()
	if !strings.Contains(h.said, "of 2 kept processes, 0 have changed code behind them that did not run in them, and of 2 nobody here knows it") {
		t.Error("without notes it does not say that nobody knows")
	}
	for unit, s := range written() {
		if s.Unknown == "" || s.Commit != "" || len(s.Gap) > 0 {
			t.Errorf("without notes it writes of %s %+v, and not that nobody knows", unit, s)
		}
	}
}

// TestAsManyProgramsRunAtOnceAsThereAreProcessors has a test for each processor, and each of them waits until all others are there.
func TestAsManyProgramsRunAtOnceAsThereAreProcessors(t *testing.T) {
	n := runtime.GOMAXPROCS(0)
	if n < 2 {
		t.Skip("with one processor nothing runs side by side")
	}
	code := `package m

import ("os"; "testing"; "time")

func meet(t *testing.T) {
	at := os.Getenv("MEET")
	if err := os.WriteFile(at+"/"+t.Name(), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for began := time.Now(); time.Since(began) < 20*time.Second; time.Sleep(10*time.Millisecond) {
		if all, err := os.ReadDir(at); err != nil || len(all) == ` + fmt.Sprint(n) + ` {
			return
		}
	}
	t.Fatal("the others did not come")
}
`
	for i := range n {
		code += fmt.Sprintf("func Test%03d(t *testing.T) { meet(t) }\n", i)
	}
	h := newHost(t, map[string]string{"go.mod": "module example.com/m\n\ngo 1.26\n", "m_test.go": code})
	h.env = append(h.env, "MEET="+t.TempDir())
	ran := h.run()
	if len(ran) != n+1 {
		t.Errorf("%d units ran, want the program and %d tests", len(ran), n)
	}
	for _, unit := range ran {
		if strings.HasPrefix(unit, "failed ") {
			t.Errorf("%s: fewer than %d ran at once", unit, n)
		}
	}
}

// TestATestThatPrintsWithoutEndShowsBeginAndEnd prints more than anybody reads, and then fails.
func TestATestThatPrintsWithoutEndShowsBeginAndEnd(t *testing.T) {
	h := newHost(t, map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.26\n",
		"m_test.go": `package m

import ("bytes"; "fmt"; "os"; "testing")

func TestLoud(t *testing.T) {
	fmt.Println("the begin of it")
	for range 64 {
		os.Stdout.Write(bytes.Repeat([]byte("x"), 1<<20))
	}
	t.Fatal("the end of it")
}
`,
	})
	if ran := h.run(); len(ran) != 2 || !slices.ContainsFunc(ran, func(unit string) bool { return strings.HasPrefix(unit, "failed ") }) {
		t.Errorf("these ran: %q", ran)
	}
	for _, part := range []string{"the begin of it", "bytes that the tests printed are left out here", "the end of it"} {
		if !strings.Contains(h.said, part) {
			t.Errorf("nobody says %q", part)
		}
	}
	if len(h.said) > 8<<20 {
		t.Errorf("it says %d bytes", len(h.said))
	}
}
