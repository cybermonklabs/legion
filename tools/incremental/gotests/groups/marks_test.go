package groups_test

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/incremental/gotests/compiled"
	"github.com/sjawhar/legion/tools/incremental/gotests/flags"
	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// choices has functions around the cost at which the compiler stops to build them into their callers, and a test that sees what it chose.
var choices = map[string]string{
	"low/low.go": `package low

// Sum is generic, so the compiler makes its code in the package that calls it.
func Sum[T int | float64](all []T) (sum T) {
	for _, one := range all {
		sum += one
	}
	return sum
}

// Most costs 73 of the 80 that a function may cost to be built into its callers.
func Most(a, b, c, d int) int {
	if a > b && a > c && a > d {
		return a*2 + b*3 + c
	}
	if b > c && b > d {
		return b*2 + c*3 + d
	}
	return c*2 + d*3 + a - b + c*d - a*b + c%3
}

func Outer(n int) int { return inner(n) + 1 }
func inner(n int) int { return n * 7 }

type Pair struct{ A, B [64]byte }

func New(a byte) *Pair { p := Pair{}; p.A[0] = a; return &p }
func (p *Pair) First() byte { return p.A[0] }
`,
	"m.go": `package m

import "example.com/m/low"

// Route returns what serves everything below a prefix.
func Route(prefix string) func(string) string {
	return func(path string) string {
		return prefix + "/" + path
	}
}

func Each(n int, do func(int)) {
	for i := range n {
		do(i)
	}
}

func First(a byte) byte { return low.New(a).First() }
func All(n int) int     { sum := 0; Each(n, func(i int) { sum += low.Most(i, 2, 3, 4) }); return sum + low.Sum([]int{n}) + low.Outer(n) }
`,
	"m_test.go": `package m

import (
	"reflect"
	"runtime"
	"sync"
	"testing"

	"example.com/m/low"
)

func TestSays(t *testing.T) {
	t.Run("handler", func(t *testing.T) {
		handler := Route("/api")
		println("says", runtime.FuncForPC(reflect.ValueOf(handler).Pointer()).Name(), handler("users"))
	})
	println("says", int(testing.AllocsPerRun(10, func() { First(3) })), All(3))
}

// Two goroutines run the same functions, those of another package and a generic one among them, and share nothing else.
func TestTogether(t *testing.T) {
	var all sync.WaitGroup
	for range 4 {
		all.Go(func() {
			for range 1000 {
				Route("/api")("users")
				All(3)
				First(3)
				low.Sum([]float64{1, 2})
			}
		})
	}
	all.Wait()
}
`,
}

// decided gives what the compiler said of each function of the module with -m=2, without the columns: a store stands before the rest of its line.
func decided(t *testing.T, cmd *exec.Cmd) []string {
	t.Helper()
	// The compiler says it again each time only in a cache of its own.
	cmd.Env = append(cmd.Environ(), "GOCACHE="+t.TempDir())
	text, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	var all []string
	for _, one := range regexp.MustCompile(`(?m)^(?:\S*/)?([\w.-]+\.go):(\d+):\d+: ((?:can|cannot) inline .*|inlining call to .*)$`).FindAllStringSubmatch(string(text), -1) {
		// Behind "as:" stands the body, which has the store in it.
		said, _, _ := strings.Cut(one[3], " as: ")
		all = append(all, one[1]+":"+one[2]+" "+said)
	}
	slices.Sort(all)
	return all
}

// TestTheCompilerDecidesAsWithoutMarks compares what the compiler builds into callers with our stores and without them, with the cost of each function.
// As a control, the stores that are no counters to it change that.
func TestTheCompilerDecidesAsWithoutMarks(t *testing.T) {
	for _, race := range []bool{false, true} {
		dir := module(t)
		for name, text := range choices {
			write(t, dir, name, text)
		}
		b, _ := load(t, dir, analysis.Options{Race: race})
		overlay, tables, err := flags.Write(t.TempDir(), b)
		if err != nil {
			t.Fatal(err)
		}
		name, env := tables.Go()
		with := func(program, flag, more string) []string {
			args := []string{"test", "-c", "-vet=off", "-o", filepath.Join(t.TempDir(), "m.test"), flag}
			if race {
				args = append(args, "-race")
			}
			if more != "" {
				args = append(args, more)
			}
			cmd := exec.Command(program, append(args, ".")...)
			cmd.Dir = dir
			if program != "go" {
				cmd.Env = append(cmd.Environ(), env...)
			}
			return decided(t, cmd)
		}
		free := ""
		for _, flag := range tables.Compile("", dir) {
			if strings.Contains(flag, "-coveragecfg=") {
				free = flag + " -m=2"
			}
		}
		if free == "" {
			t.Fatalf("the compiler hears of no counters: %q", tables.Compile("", dir))
		}
		plain := with("go", "-gcflags=example.com/m/...=-m=2", "")
		if len(plain) < 10 {
			t.Fatalf("the compiler said only %q", plain)
		}
		if got := with(name, free, "-overlay="+overlay); !slices.Equal(got, plain) {
			t.Errorf("race %v: with our stores\n%s\nand without them\n%s", race, strings.Join(got, "\n"), strings.Join(plain, "\n"))
		}
		if got := with(name, "-gcflags=example.com/m/...=-m=2", "-overlay="+overlay); slices.Equal(got, plain) {
			t.Error("stores that are no counters change nothing either, so this test sees nothing")
		}
	}
}

// TestAProgramSaysTheSameAsWithoutMarks runs a test that prints what the compiler chose, in our program and in that of go test.
func TestAProgramSaysTheSameAsWithoutMarks(t *testing.T) {
	dir := module(t)
	for name, text := range choices {
		write(t, dir, name, text)
	}
	said := func(cmd *exec.Cmd) (says []string) {
		t.Helper()
		cmd.Dir = dir
		cmd.Env = append(cmd.Environ(), flags.DirVariable+"="+ready(t))
		text, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, text)
		}
		for line := range strings.Lines(string(text)) {
			if strings.HasPrefix(line, "says ") {
				says = append(says, line)
			}
		}
		return says
	}
	b, _ := load(t, dir, analysis.Options{})
	program, _ := build(t, dir, b, false)
	ours, plain := said(exec.Command(program, "-test.run=^TestSays$")), said(exec.Command("go", "test", "-count=1", "-v", "-run=^TestSays$", "."))
	if len(plain) != 2 || !slices.Equal(ours, plain) {
		t.Errorf("our program says %q, and go test %q", ours, plain)
	}
}

// TestTheRaceDetectorSeesNoStoreOfOurs runs the same functions in several goroutines. That a race of the program is still seen has a test of its own.
func TestTheRaceDetectorSeesNoStoreOfOurs(t *testing.T) {
	dir := module(t)
	for name, text := range choices {
		write(t, dir, name, text)
	}
	b, p := load(t, dir, analysis.Options{Race: true})
	r := record(t, dir, b, p, true, "TestTogether")
	for _, id := range []string{"example.com/m.Route", "example.com/m/low.New"} {
		if _, ran := r.Ran[id]; !ran {
			t.Errorf("%s ran, and the record does not have it", id)
		}
	}
	// A test can start its own program without the variable that says where to record. Then nothing is recorded, and the stores are there all the same.
	program, _ := build(t, dir, b, true)
	cmd := exec.Command(program, "-test.run=^TestTogether$", "-test.v")
	cmd.Dir = dir
	cmd.Env = slices.DeleteFunc(os.Environ(), func(one string) bool { return strings.HasPrefix(one, flags.DirVariable+"=") })
	if text, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(text), "--- PASS: TestTogether") {
		t.Errorf("where nothing is recorded the program ends with %v:\n%.1500s", err, text)
	}
}

// TestTheFlagsForTheCompilerFromGOFLAGSStillCount builds with flags that name our packages in several ways. Each time the compiler has to hear of them
// and of our counters. With -l it builds nothing into callers, so the program has functions that it has otherwise built into all of them: the same ones
// as the program that go test builds with these flags.
func TestTheFlagsForTheCompilerFromGOFLAGSStillCount(t *testing.T) {
	type alone struct{ low, tested bool }
	aloneIn := func(program string) alone {
		names, err := exec.Command("go", "tool", "nm", program).Output()
		if err != nil {
			t.Fatal(err)
		}
		return alone{strings.Contains(string(names), " example.com/m/low.inner\n"), strings.Contains(string(names), " example.com/m.Each\n")}
	}
	seen := map[alone]bool{}
	for _, given := range []string{"", "-gcflags=all=-l", "-gcflags=example.com/m/low=-l", "-gcflags=example.com/...=-l", "-gcflags=./low=-l",
		"-gcflags=./...=-l", "-gcflags=-l", "-gcflags=all=-l -gcflags=./low=-e"} {
		dir := module(t)
		for name, text := range choices {
			write(t, dir, name, text)
		}
		b, _ := load(t, dir, analysis.Options{})
		out := t.TempDir()
		overlay, tables, err := flags.Write(out, b)
		if err != nil {
			t.Fatal(err)
		}
		program := filepath.Join(out, "m.test")
		name, env := tables.Go()
		cmd := exec.Command(name, append([]string{"test", "-c", "-vet=off", "-work", "-overlay=" + overlay, "-o", program}, append(tables.Compile(given, dir), ".")...)...)
		cmd.Dir, cmd.Env = dir, append(os.Environ(), env...)
		comes, err := left(cmd, program, b)
		if err == nil {
			err = linked(tables, program, b, comes)
		}
		if err != nil {
			t.Errorf("%s: %v", given, err)
			continue
		}
		plain := filepath.Join(out, "plain.test")
		cmd = exec.Command("go", "test", "-c", "-vet=off", "-o", plain, ".")
		cmd.Dir, cmd.Env = dir, append(os.Environ(), "GOFLAGS="+given)
		if text, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", given, err, text)
		}
		got, want := aloneIn(program), aloneIn(plain)
		if got != want {
			t.Errorf("%s: the program has functions of low and of the package under test on their own: %v, and that of go test %v", given, got, want)
		}
		seen[want] = true
	}
	if len(seen) != 4 {
		t.Errorf("the flags give only %v, so this test does not see what each of them does", seen)
	}
}

// TestAProcessWithoutAFileForWhatItRanSaysSo takes all names that the process can give its file.
func TestAProcessWithoutAFileForWhatItRanSaysSo(t *testing.T) {
	dir := module(t)
	b, _ := load(t, dir, analysis.Options{})
	program, tables := build(t, dir, b, false)
	for letters, whole := range map[string]bool{"a b c": true, "a b c d e f g h i j k l m n o p q r s t u v w x y z": false} {
		ran := ready(t)
		cmd := exec.Command("sh", "-c", `for c in `+letters+`; do : >"$LEGION_RAN_DIR/ran-$$-$c"; done; exec "$0" -test.run='^TestSmall$'`, program)
		cmd.Dir, cmd.Env = dir, append(os.Environ(), flags.DirVariable+"="+ran)
		if text, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, text)
		}
		if said, err := tables.Read(ran); (err == nil) != whole || whole && !slices.Contains(said.Ran, "example.com/m/low.Small") {
			t.Errorf("with the files %s there: %v, %v", letters, said, err)
		}
	}
}

// TestTablesThatDoNotKnowTheBytesRefuseEachRecord leaves out what the proof says, a part of it, or changes it. The linker gives no names to counters, so
// a look that finds none has to be an error, and not a program in which nothing ran.
func TestTablesThatDoNotKnowTheBytesRefuseEachRecord(t *testing.T) {
	dir := module(t)
	b, p := load(t, dir, analysis.Options{})
	program, tables := build(t, dir, b, false)
	ran := ready(t)
	cmd := exec.Command(program, "-test.run=^TestSmall$")
	cmd.Dir, cmd.Env = dir, append(os.Environ(), flags.DirVariable+"="+ran)
	if text, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	if _, err := tables.Read(ran); err != nil || len(p.Counters) < 2 {
		t.Fatalf("with all %d counters: %v", len(p.Counters), err)
	}
	const low = "example.com/m/low.__legionRan"
	without, nowhere, moved, longer, more := maps.Clone(p.Counters), map[string]compiled.Counter{}, maps.Clone(p.Counters), maps.Clone(p.Counters), maps.Clone(p.Counters)
	delete(without, low)
	for name, one := range p.Counters {
		nowhere[name] = compiled.Counter{Size: one.Size}
	}
	moved[low] = compiled.Counter{At: p.Counters[low].At + 1<<30, Size: p.Counters[low].Size}
	longer[low] = compiled.Counter{At: p.Counters[low].At, Size: p.Counters[low].Size + 1}
	more["example.com/m/other.__legionRan"] = compiled.Counter{At: p.Counters[low].At, Size: 1}
	for name, counters := range map[string]map[string]compiled.Counter{"none": nil, "one missing": without, "none with an address": nowhere, "one elsewhere": moved,
		"one longer": longer, "one that nobody made": more} {
		err := tables.Linked(program, counters, "")
		if said, read := tables.Read(ran); read == nil {
			t.Errorf("with %s the record says that %v ran (%v)", name, said.Ran, err)
		}
		if name != "one elsewhere" && err == nil {
			t.Errorf("with %s the tables say that they know all", name)
		}
	}
	if err := tables.Linked(program, p.Counters, "nobody looked"); err == nil {
		t.Error("where the proof says that it does not know, the tables say that they do")
	}
}

// TestAProgramWithGosOwnCoverageStillBuilds imports the package whose function the compiler calls in each package main that has counters.
func TestAProgramWithGosOwnCoverageStillBuilds(t *testing.T) {
	dir := module(t)
	write(t, dir, "m_test.go", "package m\n\nimport (\n\t\"runtime/coverage\"\n\t\"testing\"\n)\n\nfunc TestCovers(t *testing.T) { Gone(); t.Log(coverage.ClearCounters()) }\n")
	b, p := load(t, dir, analysis.Options{})
	if r := record(t, dir, b, p, false, "TestCovers"); r.Ran["example.com/m.Gone"] == "" {
		t.Errorf("the record holds %v", r.Ran)
	}
}
