package groups_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/incremental/gotests/compiled"
	"github.com/sjawhar/legion/tools/incremental/gotests/flags"
	"github.com/sjawhar/legion/tools/incremental/gotests/groups"
	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

var files = map[string]string{
	"go.mod": "module example.com/m\n\ngo 1.26\n",
	"low/low.go": `package low

import "errors"

var ErrGone = errors.New("gone")
var Wrapped = []error{ErrGone}
var Unused = errors.New("unused")
var Count = register("low")

var names []string

func register(name string) int { names = append(names, name); return len(names) }

var current = errors.New("as written")
var Started = start()
var Copied = current

func start() int { current = errors.New("as started"); return 1 }

type texts interface{ text() string }
type holder struct{}

var Early = texts(holder{}).text()
var late = errors.New("late")

func (holder) text() string {
	if late == nil {
		return "not yet"
	}
	return late.Error()
}

type Kind int

const Limit = 3

func Small(n int) bool { return n < Limit }
func Never() string    { return "never" }
func (k Kind) Twice() Kind { return k * 2 }
`,
	"m.go": `package m

import (
	"fmt"

	"example.com/m/low"
)

var later = func() string { return "later" }

func init() {
	fmt.Sprint("start")
	if len(low.Wrapped) > 5 {
		spare()
	}
}

//go:noinline
func spare() string { return "spare" }

func Gone() error          { return low.Wrapped[0] }
func Show(k low.Kind) string { return shown(k) }
func shown(k low.Kind) string { return fmt.Sprint(k, box{1}) }
type box struct{ n int }
func Later() string        { return later() }
`,
	"m_test.go": `package m

import (
	"testing"

	"example.com/m/low"
)

func TestGone(t *testing.T)  { t.Log(Gone()) }
func TestShow(t *testing.T)  { t.Log(Show(low.Kind(2))) }
func TestSmall(t *testing.T) { t.Log(low.Small(2)) }
func TestLater(t *testing.T) { t.Log(Later()) }
func TestOrder(t *testing.T) { t.Log(low.Copied, low.Early) }
func TestFails(t *testing.T) { t.Error("fails") }
`,
}

func module(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	for name, text := range files {
		write(t, dir, name, text)
	}
	return dir
}

func write(t *testing.T, dir, name, text string) {
	t.Helper()
	at := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(at, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func load(t *testing.T, dir string, o analysis.Options) (*analysis.Binary, *groups.Program) {
	t.Helper()
	b, err := analysis.Load(context.Background(), dir, ".", o)
	if err != nil {
		t.Fatal(err)
	}
	program, _, comes := buildSaid(t, dir, b, o.Race)
	started, err := groups.Started(program)
	if err != nil {
		t.Fatal(err)
	}
	p, err := groups.Of(b, started, comes)
	if err != nil {
		t.Fatal(err)
	}
	return b, p
}

// ready makes a directory for what a process says.
func ready(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := flags.Ready(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

// record runs these tests in one process of the program with flags, and gives its record.
func record(t *testing.T, dir string, b *analysis.Binary, p *groups.Program, race bool, tests ...string) *groups.Record {
	t.Helper()
	program, tables := build(t, dir, b, race)
	ran := ready(t)
	cmd := exec.Command(program, "-test.run=^("+strings.Join(tests, "|")+")$")
	cmd.Dir, cmd.Env = dir, append(os.Environ(), flags.DirVariable+"="+ran)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	all, err := tables.Read(ran)
	if err != nil {
		t.Fatal(err)
	}
	r, err := p.Record(tests, all)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func build(t *testing.T, dir string, b *analysis.Binary, race bool) (string, *flags.Tables) {
	t.Helper()
	program, tables, _ := buildSaid(t, dir, b, race)
	return program, tables
}

// left runs a go command with -work that builds a program of b, and gives what the compiler made of it.
func left(cmd *exec.Cmd, program string, b *analysis.Binary) (groups.Comes, error) {
	work, err := os.MkdirTemp("", "left")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(work) }()
	cmd.Env = append(cmd.Environ(), "GOTMPDIR="+work)
	if text, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("%w\n%s", err, text)
	}
	made, err := compiled.Left(work, program, groups.Own(b))
	if err != nil {
		return nil, err
	}
	if made == nil {
		return nil, errors.New("the go command left nothing of what it linked")
	}
	return func(home compiled.Home) (*compiled.Said, error) {
		said, err := made.Say(home)
		if err == nil && len(said.Unproven)+len(said.Strangers) > 0 {
			err = fmt.Errorf("the program does not have what the compiler left: unproven %q, strangers %q", said.Unproven, said.Strangers)
		}
		return said, err
	}, nil
}

// linked lets the tables know where the program has the bytes of what ran.
func linked(tables *flags.Tables, program string, b *analysis.Binary, comes groups.Comes) error {
	started, err := groups.Started(program)
	if err != nil {
		return err
	}
	p, err := groups.Of(b, started, comes)
	if err != nil {
		return err
	}
	return tables.Linked(program, p.Counters, p.Uncounted)
}

// buildSaid gives what the compiler made of it as well.
func buildSaid(t *testing.T, dir string, b *analysis.Binary, race bool) (string, *flags.Tables, groups.Comes) {
	t.Helper()
	out := t.TempDir()
	overlay, tables, err := flags.Write(out, b)
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(out, "m.test")
	args := append([]string{"test", "-c", "-vet=off", "-work", "-overlay=" + overlay, "-o", program}, tables.Compile("", dir)...)
	if race {
		args = append(args, "-race")
	}
	name, env := tables.Go()
	cmd := exec.Command(name, append(args, ".")...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), env...)
	comes, err := left(cmd, program, b)
	if err == nil {
		err = linked(tables, program, b, comes)
	}
	if err != nil {
		t.Fatal(err)
	}
	return program, tables, comes
}

func TestAProcessSaysWhatItRan(t *testing.T) {
	for _, race := range []bool{false, true} {
		dir := module(t)
		b, p := load(t, dir, analysis.Options{Race: race})
		r := record(t, dir, b, p, race, "TestGone", "TestLater")
		for id, want := range map[string]bool{
			"example.com/m.TestGone": true, "example.com/m.Gone": true, "example.com/m.TestLater": true, "example.com/m.Later": true,
			"example.com/m.later": true, "example.com/m.init#m.go#0": true, "example.com/m/low.register": true,
			"example.com/m.TestShow": false, "example.com/m.Show": false, "example.com/m/low.Small": false, "example.com/m/low.Never": false,
		} {
			if _, ok := r.Ran[id]; ok != want {
				t.Errorf("race %v: %s ran: %v, want %v", race, id, ok, want)
			}
		}
	}
}

// TestAProcessHoldsOnlyWhileNothingItRanMoved makes one change after the other to the same program.
func TestAProcessHoldsOnlyWhileNothingItRanMoved(t *testing.T) {
	dir := module(t)
	b, before := load(t, dir, analysis.Options{})
	gone := record(t, dir, b, before, false, "TestGone")
	rest := record(t, dir, b, before, false, "TestShow", "TestSmall", "TestLater")
	type holds struct{ gone, rest bool }
	neither, both := holds{}, holds{true, true}
	for _, c := range []struct {
		name, file, old, new string
		want                 holds
	}{
		{"nothing", "m.go", "package m", "package m // a comment", both},
		{"a function that one ran", "m.go", "return low.Wrapped[0]", "return nil", holds{false, true}},
		{"a function that none ran", "low/low.go", `return "never"`, `return "ever"`, both},
		// What the start names and did not run can only run once something that did run has changed.
		{"a function that the start names and does not run", "m.go", `return "spare"`, `return "other"`, both},
		{"that function, and what lets the start run it", "m.go", "> 5 {\n\t\tspare()\n\t}\n}\n\n//go:noinline\nfunc spare() string { return \"spare\" }", "> 0 {\n\t\tspare()\n\t}\n}\n\n//go:noinline\nfunc spare() string { return \"other\" }", neither},
		{"a constant behind a function", "low/low.go", "Limit = 3", "Limit = 1", holds{true, false}},
		{"a function literal in a variable", "m.go", `return "later"`, `return "now"`, holds{true, false}},
		{"a first value that one uses through another variable", "low/low.go", `New("gone")`, `New("lost")`, neither},
		{"a first value that none uses", "low/low.go", `New("unused")`, `New("still unused")`, both},
		{"a first value that calls our own code", "low/low.go", `register("low")`, `register("lower")`, neither},
		{"a first value that now has a side effect", "low/low.go", `= errors.New("unused")`, `= func() error { names = nil; return nil }()`, neither},
		{"another order of a variable and the code that writes what it copies", "low/low.go", "var Started = start()\nvar Copied = current", "var Copied = current\nvar Started = start()", neither},
		// The compiler gives late its value without any code, so Early finds it whatever the order.
		{"another order of a variable and the code that gets to it through an interface", "low/low.go", "var Early = texts(holder{}).text()\nvar late = errors.New(\"late\")", "var late = errors.New(\"late\")\nvar Early = texts(holder{}).text()", both},
		{"a new variable that needs no code to start", "low/low.go", "var ErrGone = errors.New(\"gone\")\n", "var ErrNew = errors.New(\"new\")\nvar ErrGone = errors.New(\"gone\")\n", both},
		{"an init function", "m.go", `Sprint("start")`, `Sprint("go")`, neither},
		{"a new init function", "m.go", "func Later()", "func init() { later = nil }\nfunc Later()", neither},
		{"a new variable without a name", "m.go", "func Later()", "var _ = Later()\n\nfunc Later()", neither},
		{"a new TestMain", "m_test.go", "func TestGone", "func TestMain(m *testing.M) { m.Run() }\nfunc TestGone", neither},
		{"a new method of a type", "low/low.go", "type Kind int", "type Kind int\n\nfunc (k Kind) String() string { return \"kind\" }", holds{true, false}},
		{"another name for a parameter", "low/low.go", "func register(name string) int { names = append(names, name)", "func register(word string) int { names = append(names, word)", both},
		{"another name for a function", "m.go", "return shown(k) }\nfunc shown(", "return said(k) }\nfunc said(", holds{true, false}},
		{"another name for a type", "m.go", "box{1}) }\ntype box", "crate{1}) }\ntype crate", holds{true, false}},
		{"another way to write a constant", "low/low.go", "Limit = 3", "Limit = 1 + 2", both},
		{"a function without a name before another one", "m.go", "var later = func", "var Other = func() int { return 1 }\nvar later = func", both},
		{"another type of the same size", "low/low.go", "type Kind int", "type Kind uint", holds{true, false}},
		{"another test", "m_test.go", "func TestGone", "func TestNew(t *testing.T) {}\nfunc TestGone", both},
		{"another use of a generic function of Go", "low/low.go", `return "never"`, `if _, ok := errors.AsType[interface{ error; Code() int }](ErrGone); ok { return "ever" }; return "never"`, both},
		{"a test that went away", "m_test.go", `func TestSmall(t *testing.T) { t.Log(low.Small(2)) }`, "", holds{true, false}},
		{"a package from outside that is new", "m.go", "\t\"fmt\"\n", "\t\"fmt\"\n\t_ \"expvar\"\n", neither},
		{"the version of the language", "go.mod", "go 1.26", "go 1.25", neither},
	} {
		if strings.Count(files[c.file], c.old) < 1 {
			t.Fatalf("%s: %s holds no %q", c.name, c.file, c.old)
		}
		write(t, dir, c.file, strings.Replace(files[c.file], c.old, c.new, 1))
		_, now := load(t, dir, analysis.Options{})
		if now.Unknown != "" {
			t.Fatalf("%s: %s", c.name, now.Unknown)
		}
		one, why := gone.Holds(now)
		other, whyOther := rest.Holds(now)
		if (holds{one, other}) != c.want {
			var moved []string
			for id, code := range before.Code {
				if now.Code[id] != code {
					moved = append(moved, id)
				}
			}
			slices.Sort(moved)
			t.Errorf("%s: %v (%s) and %v (%s), want %+v; the start is the same: %v; other code: %q", c.name, one, why, other, whyOther, c.want, before.Start == now.Start, moved)
		}
		write(t, dir, c.file, files[c.file])
	}
}

// The compiler lists an embedded file with its name and its length only, so here another text has the same of both.
func TestAnotherTextInAnEmbeddedFileRunsWhatReadsIt(t *testing.T) {
	dir := module(t)
	write(t, dir, "low/embedded.go", "package low\n\nimport _ \"embed\"\n\n//go:embed text.txt\nvar Text string\n\n//go:embed text.txt\nvar Raw []byte\n")
	write(t, dir, "low/text.txt", strings.Repeat("first text\n", 400))
	write(t, dir, "embedded_test.go", "package m\n\nimport (\n\t\"testing\"\n\n\t\"example.com/m/low\"\n)\n\nfunc TestText(t *testing.T) { t.Log(low.Text) }\nfunc TestRaw(t *testing.T)  { t.Log(string(low.Raw)) }\n")
	b, before := load(t, dir, analysis.Options{})
	text, raw := record(t, dir, b, before, false, "TestText"), record(t, dir, b, before, false, "TestRaw")
	gone := record(t, dir, b, before, false, "TestGone")
	for _, c := range []struct {
		name, text string
		reads      bool
	}{{"the same text", "first text\n", true}, {"another text", "other text\n", false}} {
		write(t, dir, "low/text.txt", strings.Repeat(c.text, 400))
		_, now := load(t, dir, analysis.Options{})
		if now.Unknown != "" {
			t.Fatalf("%s: %s", c.name, now.Unknown)
		}
		one, why := text.Holds(now)
		two, whyTwo := raw.Holds(now)
		rest, whyRest := gone.Holds(now)
		if one != c.reads || two != c.reads || !rest {
			t.Errorf("%s: the text is kept: %v (%s), the bytes: %v (%s), what reads neither: %v (%s)", c.name, one, why, two, whyTwo, rest, whyRest)
		}
	}
}

// The compiler names a function without a name by a number, so only the place where it begins says which declaration it is in. Here code of a.go is built
// into the one in b.go, and that begins at the line of the other.
func TestAFunctionWithoutANameStandsInItsOwnFile(t *testing.T) {
	dir := module(t)
	write(t, dir, "a.go", "package m\n\nfunc Double(s string) string { return s + s }\n")
	write(t, dir, "b.go", "package m\n\nvar loud = func(s string) string { return Double(s) + \"!\" }\n")
	write(t, dir, "ab_test.go", "package m\n\nimport \"testing\"\n\nfunc TestDouble(t *testing.T) { t.Log(Double(t.Name())) }\n\nfunc TestLoud(t *testing.T)   { t.Log(loud(t.Name())) }\n")
	b, before := load(t, dir, analysis.Options{})
	double, loud := record(t, dir, b, before, false, "TestDouble"), record(t, dir, b, before, false, "TestLoud")
	write(t, dir, "b.go", "package m\n\nvar loud = func(s string) string { return Double(s) + \"?\" }\n")
	_, now := load(t, dir, analysis.Options{})
	if holds, why := double.Holds(now); !holds {
		t.Errorf("the process that did not run what changed runs again: %s", why)
	}
	if holds, _ := loud.Holds(now); holds {
		t.Error("the process that ran what changed is kept")
	}
}

// TestTheRaceDetectorStillSeesARace checks that the flags order no two goroutines: two that race each run the same function first.
func TestTheRaceDetectorStillSeesARace(t *testing.T) {
	dir := module(t)
	write(t, dir, "m_test.go", `package m

import (
	"testing"
	"time"
)

var shared int

func add() { shared++ }

func TestRace(t *testing.T) {
	done := make(chan bool)
	go func() { add(); done <- true }()
	time.Sleep(50 * time.Millisecond)
	add()
	<-done
}
`)
	b, _ := load(t, dir, analysis.Options{Race: true})
	program, _ := build(t, dir, b, true)
	cmd := exec.Command(program)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), flags.DirVariable+"="+ready(t))
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "DATA RACE") {
		t.Fatalf("no race: %v\n%s", err, out)
	}
}

// TestAKilledProcessHasSaidWhatItRan kills a process in the middle of a test.
func TestAKilledProcessHasSaidWhatItRan(t *testing.T) {
	dir := module(t)
	write(t, dir, "m_test.go", "package m\n\nimport (\n\t\"testing\"\n\t\"time\"\n)\n\nfunc TestHangs(t *testing.T) { Gone(); println(\"ran\"); time.Sleep(time.Hour) }\n")
	b, _ := load(t, dir, analysis.Options{})
	program, tables := build(t, dir, b, false)
	ran := ready(t)
	cmd := exec.Command(program)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), flags.DirVariable+"="+ran)
	said, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop := time.AfterFunc(time.Minute, func() { _ = cmd.Process.Kill() })
	if _, err := said.Read(make([]byte, 4)); err != nil {
		t.Fatal(err)
	}
	stop.Stop()
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	all, err := tables.Read(ran)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(all.Ran, "example.com/m.Gone") {
		t.Errorf("the process says that it ran %v", all)
	}
}

// TestCopiesServeUntilTheirSourcesChange writes the copies of a program three times into one directory, the last time after an edit.
func TestCopiesServeUntilTheirSourcesChange(t *testing.T) {
	dir, out := module(t), t.TempDir()
	type copied struct {
		at   time.Time
		text string
	}
	look := func() (map[string]copied, *flags.Tables) {
		t.Helper()
		b, err := analysis.Load(context.Background(), dir, ".", analysis.Options{})
		if err != nil {
			t.Fatal(err)
		}
		_, tables, err := flags.Write(out, b)
		if err != nil {
			t.Fatal(err)
		}
		all := map[string]copied{}
		names, err := filepath.Glob(filepath.Join(out, "*", "low.go"))
		for _, name := range names {
			info, failed := os.Stat(name)
			text, more := os.ReadFile(name)
			if err = errors.Join(err, failed, more); err != nil {
				break
			}
			all[name] = copied{info.ModTime(), string(text)}
		}
		if err != nil || len(all) != 1 {
			t.Fatalf("low.go has the copies %v: %v", names, err)
		}
		return all, tables
	}
	first, tables := look()
	again, same := look()
	if !reflect.DeepEqual(first, again) || !reflect.DeepEqual(tables, same) {
		t.Errorf("without an edit the copies are others: %v and %v, %v and %v", first, again, tables, same)
	}
	// The go command keeps one compiled package of Go's own for all, and it holds the name of the directory.
	at := out
	out = t.TempDir()
	if _, elsewhere := look(); tables.Root == "" || elsewhere.Root != tables.Root {
		t.Errorf("the programs of one Go know it as %q and %q", tables.Root, elsewhere.Root)
	}
	out = at
	write(t, dir, "low/low.go", strings.Replace(files["low/low.go"], `"as written"`, `"as edited"`, 1))
	last, _ := look()
	for name, one := range last {
		if _, old := first[name]; old || !strings.Contains(one.text, `"as edited"`) {
			t.Errorf("after an edit the copy is still %s", name)
		}
	}
}

// TestARecordHoldsWhatRanUnderLimits runs a test that can open no file any more, one whose child does the work, and one without variables.
func TestARecordHoldsWhatRanUnderLimits(t *testing.T) {
	dir := module(t)
	write(t, dir, "m_test.go", `package m

import (
	"os"
	"os/exec"
	"syscall"
	"testing"

	"example.com/m/low"
)

func TestUsesAllFiles(t *testing.T) {
	limit := syscall.Rlimit{Cur: 3, Max: 3}
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &limit); err != nil {
		t.Fatal(err)
	}
	t.Log(low.Small(2))
}

func TestStartsItself(t *testing.T) {
	if os.Getenv("CHILD") != "" {
		t.Log(low.Small(2))
		return
	}
	os.Setenv("CHILD", "1")
	if err := exec.Command(os.Args[0], "-test.run=^TestStartsItself$").Run(); err != nil {
		t.Fatal(err)
	}
}

func TestForgetsItsVariables(t *testing.T) {
	os.Clearenv()
	t.Log(low.Small(2))
}
`)
	// None of the package's functions may run before the test does, so that the record shows what the test ran.
	quiet := strings.NewReplacer(`register("low")`, `errors.New("low")`, "var Started = start()", "var Started = 1", "texts(holder{}).text()", `"not yet"`)
	write(t, dir, "low/low.go", quiet.Replace(files["low/low.go"]))
	b, _ := load(t, dir, analysis.Options{})
	program, tables := build(t, dir, b, false)
	for _, test := range []string{"TestUsesAllFiles", "TestStartsItself", "TestForgetsItsVariables"} {
		ran := ready(t)
		cmd := exec.Command(program, "-test.run=^"+test+"$")
		cmd.Dir, cmd.Env = dir, append(os.Environ(), flags.DirVariable+"="+ran)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", test, err, out)
		}
		all, err := tables.Read(ran)
		if err != nil {
			t.Errorf("%s: %v", test, err)
		} else if !slices.Contains(all.Ran, "example.com/m/low.Small") {
			t.Errorf("%s ran %v", test, all)
		}
	}
	if all, err := tables.Read(ready(t)); err == nil {
		t.Errorf("no process ran, and the record holds %v", all)
	}
}
