package main

import (
	"context"
	"errors"
	"fmt"
	gobuild "go/build"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/incremental/gotests/marks"
	"github.com/sjawhar/legion/tools/testkeys/analysis"
)

// asking is a project whose tests ask the Go runtime where a call stands, in each way that code can come to it.
var asking = map[string]string{
	"first.go": `package project

import "runtime"

func Here() int { _, _, line, _ := runtime.Caller(0); return line }

// between

func Again() int { _, _, line, _ := runtime.Caller(0); return line }
`,
	"asks.go": `package project

import (
	"bytes"
	"io"
	"log"
	"log/slog"
	"reflect"
	"runtime"
	"testing"
)

func Value() int { f := runtime.Caller; _, _, line, _ := f(0); return line }

type caller interface{ where() int }

type frames struct{}

func (*frames) where() int {
	pcs := make([]uintptr, 1)
	runtime.Callers(1, pcs)
	f, _ := runtime.CallersFrames(pcs).Next()
	return f.Line
}

func Interface() int { return caller(&frames{}).where() }

func Logs() string {
	var to bytes.Buffer
	log.New(&to, "", log.Lshortfile).Print("x")
	return to.String()
}

func Slogs() string {
	var to bytes.Buffer
	slog.New(slog.NewTextHandler(&to, &slog.HandlerOptions{AddSource: true})).Info("x")
	return to.String()
}

func SlogsWithout() { slog.New(slog.NewTextHandler(io.Discard, nil)).Info("x") }

func Never() { panic("nobody runs this") }

func OfAnother() string { _, line := runtime.FuncForPC(reflect.ValueOf(Never).Pointer()).FileLine(reflect.ValueOf(Never).Pointer()); return string(rune(line)) }

func Inlined() int {
	pc := make([]uintptr, 1)
	inner(pc)
	_, line := runtime.FuncForPC(reflect.ValueOf(Inlined).Pointer()).FileLine(pc[0] - 1)
	return line
}

var literal = func() int { _, _, line, _ := runtime.Caller(0); return line }

func Literal() int { return literal() }

func Generic[T any](T) int { _, _, line, _ := runtime.Caller(0); return line }

func Elsewhere() int {
	line := make(chan int)
	go func() { _, _, l, _ := runtime.Caller(0); line <- l }()
	return <-line
}

func Helps(t testing.TB) { t.Helper(); t.Log("a message") }
`,
	"inner.go":   "package project\n\nimport \"runtime\"\n\nfunc inner(pc []uintptr) { runtime.Callers(1, pc) }\n",
	"sub/sub.go": "package sub\n\nimport \"runtime\"\n\nfunc Here() int { _, _, line, _ := runtime.Caller(0); return line }\n",
	"other.go":   "package project\n\nfunc Other() int { return 1 }\n",
	"used.go":    "package project\n\nfunc Used() int { return 1 }\n",
	"rest.go": `package project

import (
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"runtime/pprof"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

func Text() string { return string(debug.Stack()) }

func Profile() string { var to strings.Builder; pprof.Lookup("goroutine").WriteTo(&to, 1); return to.String() }

func Entry() uintptr { pc, _, _, _ := runtime.Caller(0); return pc - runtime.FuncForPC(pc).Entry() }

func FrameEntry() uintptr {
	pcs := make([]uintptr, 1)
	runtime.Callers(1, pcs)
	f, _ := runtime.CallersFrames(pcs).Next()
	return f.PC - f.Entry
}

func Amount() float64 { return testing.AllocsPerRun(1, func() {}) }

func Memory() uint64 { var m runtime.MemStats; runtime.ReadMemStats(&m); return m.Mallocs }

func Total() int { f := runtime.NumCPU; return f() }

func Mask() uint64 {
	var mask [16]uint64
	syscall.RawSyscall(syscall.SYS_SCHED_GETAFFINITY, 0, unsafe.Sizeof(mask), uintptr(unsafe.Pointer(&mask[0])))
	return mask[0]
}

func Limit() int { return runtime.GOMAXPROCS(0) }

func Program() error { return exec.Command("true").Run() }

func Child() (string, error) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelper$")
	cmd.Env = append(os.Environ(), "HELPER=1")
	out, err := cmd.CombinedOutput()
	return string(out), err
}
`,
	"places_test.go": `package project

import (
	"os"
	"testing"

	"example.com/project/sub"
)

func TestHere(t *testing.T)         { Here() }
func TestAgain(t *testing.T)        { Again() }
func TestValue(t *testing.T)        { Value() }
func TestInterface(t *testing.T)    { Interface() }
func TestLogs(t *testing.T)         { Logs() }
func TestSlogs(t *testing.T)        { Slogs() }
func TestSlogsWithout(t *testing.T) { SlogsWithout() }
func TestOfAnother(t *testing.T)    { OfAnother() }
func TestInlined(t *testing.T)      { Inlined() }
func TestLiteral(t *testing.T)      { Literal() }
func TestGeneric(t *testing.T)      { Generic(1); Generic("") }
func TestElsewhere(t *testing.T)    { Elsewhere() }
func TestSubtest(t *testing.T)      { t.Run("sub", func(t *testing.T) { Value() }) }
func TestSub(t *testing.T)          { sub.Here() }
func TestMessage(t *testing.T)      { Helps(t); Used() }
func TestQuiet(t *testing.T)        { Used() }
func TestText(t *testing.T)         { Text() }
func TestProfile(t *testing.T)      { Profile() }
func TestEntry(t *testing.T)        { Entry() }
func TestFrameEntry(t *testing.T)   { FrameEntry() }
func TestAmount(t *testing.T)       { Amount() }
func TestMemory(t *testing.T)       { Memory() }
func TestTotal(t *testing.T)        { Total() }
func TestMask(t *testing.T)         { Mask() }
func TestLimit(t *testing.T)        { Limit() }
func TestProgram(t *testing.T)      { if err := Program(); err != nil { t.Fatal(err) } }
func TestChild(t *testing.T)        { if out, err := Child(); err != nil { t.Fatal(out) } }
func TestHelper(t *testing.T)       { if os.Getenv("HELPER") != "" { Here() } }
`,
}

func TestATestThatAsksWhereACallStandsRestsOnThatPlaceAlone(t *testing.T) {
	h := only(t, asking)
	if h.settle(); len(h.records) != 28 {
		t.Fatalf("%d of 28 tests ran", len(h.records))
	}
	again := func(want ...string) {
		t.Helper()
		var ran []string
		for test, word := range h.settle() {
			if ran = append(ran, test); word != "done" {
				t.Errorf("%s: %s", test, word)
			}
		}
		slices.Sort(ran)
		slices.Sort(want)
		if !slices.Equal(ran, want) {
			t.Errorf("ran   %v\nwant  %v", ran, want)
		}
	}
	again()
	// These see something of all that is in the binary, and TestChild starts it once more.
	whole := []string{"TestChild", "TestInlined", "TestText", "TestProfile", "TestEntry", "TestFrameEntry", "TestAmount", "TestMemory"}
	for _, edit := range []struct {
		name string
		make func(h *host)
		want []string
	}{
		{"a line more before each place of a file", editing("asks.go", "\nfunc Value()", "\n// A comment.\nfunc Value()"),
			[]string{"TestValue", "TestInterface", "TestLogs", "TestSlogs", "TestOfAnother", "TestLiteral", "TestGeneric", "TestElsewhere", "TestSubtest"}},
		{"a line more between two places", editing("first.go", "// between\n", "// between\n// them\n"), []string{"TestAgain"}},
		{"a line more before both", editing("first.go", "\nfunc Here()", "\n// A comment.\nfunc Here()"), []string{"TestHere", "TestAgain"}},
		{"a line more before a function that is built into its caller", editing("inner.go", "\nfunc inner(", "\n// A comment.\nfunc inner("), nil},
		{"a line more in another package", editing("sub/sub.go", "\nfunc Here()", "\n// A comment.\nfunc Here()"), []string{"TestSub"}},
		{"a line more where nobody asks", editing("used.go", "\nfunc Used()", "\n// A comment.\nfunc Used()"), nil},
		{"a line more before the tests", editing("places_test.go", "\nfunc TestHere(", "\n// A comment.\nfunc TestHere("), nil},
		{"a comment that moves nothing", editing("asks.go", "func Never() {", "func Never() { /* never */"), nil},
		{"code that nobody ran", editing("other.go", "return 1", "return 2"), nil},
	} {
		edit.make(h)
		want := slices.Clone(edit.want)
		if edit.name != "a comment that moves nothing" {
			want = append(want, whole...)
		}
		t.Log(edit.name)
		again(want...)
	}

	// Another checkout of the same commit: only a test that was given a path sees that, or one that started a program, which
	// can have been given one.
	before := h.root
	h.root = t.TempDir()
	if err := os.CopyFS(h.root, os.DirFS(before)); err != nil {
		t.Fatal(err)
	}
	t.Log("a checkout in another directory")
	again("TestHere", "TestAgain", "TestChild", "TestSub", "TestValue", "TestInterface", "TestLogs", "TestSlogs", "TestOfAnother", "TestInlined", "TestLiteral", "TestGeneric",
		"TestElsewhere", "TestSubtest", "TestText", "TestProfile", "TestEntry", "TestFrameEntry", "TestProgram")
}

// A test that knows where the project is can look there from another checkout too. The others are kept there.
func TestInAnotherCheckoutOnlyATestRunsThatKnowsWhereTheProjectIs(t *testing.T) {
	link := filepath.Join(t.TempDir(), "link")
	h := only(t, map[string]string{
		"data.txt": "one",
		"p_test.go": "package project\n\nimport (\n\t\"os\"\n\t\"os/exec\"\n\t\"path/filepath\"\n\t\"syscall\"\n\t\"testing\"\n)\n\n" +
			"func read(t *testing.T, name string) string {\n\tdata, err := os.ReadFile(name)\n\tif err != nil {\n\t\tt.Fatal(err)\n\t}\n\treturn string(data)\n}\n\n" +
			"func TestPlain(t *testing.T) { read(t, \"data.txt\") }\n\n" +
			"func TestTemporary(t *testing.T) {\n\tname := filepath.Join(t.TempDir(), \"x\")\n\tif err := os.WriteFile(name, nil, 0o600); err != nil {\n\t\tt.Fatal(err)\n\t}\n\tread(t, name)\n}\n\n" +
			"func TestTold(t *testing.T) { read(t, read(t, \"where.txt\")) }\n\n" +
			"func TestLinked(t *testing.T) { read(t, read(t, \"link.txt\")) }\n\n" +
			"func TestGone(t *testing.T) {\n\tif _, err := os.Stat(read(t, \"where.txt\") + \"/no/such\"); err == nil {\n\t\tt.Fatal()\n\t}\n}\n\n" +
			"func open(t *testing.T, name string) {\n\tfd, err := syscall.Open(name, syscall.O_RDONLY, 0)\n\tif err != nil {\n\t\tt.Fatal(err)\n\t}\n\tsyscall.Close(fd)\n}\n\n" +
			"func link(t *testing.T, name string) {\n\tif err := os.Link(name, filepath.Join(t.TempDir(), \"x\")); err != nil {\n\t\tt.Fatal(err)\n\t}\n}\n\n" +
			"func TestPlainSyscall(t *testing.T) { open(t, \"data.txt\") }\n\n" +
			"func TestPlainLink(t *testing.T) { link(t, \"data.txt\") }\n\n" +
			"func TestToldSyscall(t *testing.T) { open(t, read(t, \"where.txt\")) }\n\n" +
			"func TestToldLink(t *testing.T) { link(t, read(t, \"where.txt\")) }\n\n" +
			"func TestToldProgram(t *testing.T) {\n\tif err := exec.Command(\"cat\", read(t, \"where.txt\")).Run(); err != nil {\n\t\tt.Fatal(err)\n\t}\n}\n\n" +
			"func TestAsks(t *testing.T) {\n\tif _, err := os.Getwd(); err != nil {\n\t\tt.Fatal(err)\n\t}\n}\n\n" +
			"func TestVariable(t *testing.T) {\n\tif os.Getenv(\"PWD\") == \"\" {\n\t\tt.Fatal()\n\t}\n}\n",
	})
	if err := os.Symlink(h.root, link); err != nil {
		t.Fatal(err)
	}
	h.write("where.txt", filepath.Join(h.root, "data.txt"))
	h.write("link.txt", filepath.Join(link, "data.txt"))
	h.settle()
	if ran := h.settle(); len(ran) != 0 {
		t.Fatalf("with no edit %v ran", ran)
	}
	before := h.root
	h.root = t.TempDir()
	if err := os.CopyFS(h.root, os.DirFS(before)); err != nil {
		t.Fatal(err)
	}
	ran := slices.Sorted(maps.Keys(h.settle()))
	if want := []string{"TestAsks", "TestGone", "TestLinked", "TestTold", "TestToldLink", "TestToldProgram", "TestToldSyscall", "TestVariable"}; !slices.Equal(ran, want) {
		t.Errorf("in another checkout %v ran, want %v", ran, want)
	}
}

// C of the project or of a module can open any path, and tells nobody.
func TestInAnotherCheckoutATestWithCInItsBinaryRuns(t *testing.T) {
	needsCompiler(t)
	h := only(t, foreign)
	h.env = append(h.env, "CGO_ENABLED=1")
	withC("static int count(void) { return 2; }\n")(h)
	h.settle()
	if ran := h.settle(); len(ran) != 0 {
		t.Fatalf("with no edit %v ran", ran)
	}
	before := h.root
	h.root = t.TempDir()
	if err := os.CopyFS(h.root, os.DirFS(before)); err != nil {
		t.Fatal(err)
	}
	if ran := h.settle(); len(ran) != 1 || ran["TestForeign"] == "" {
		t.Errorf("in another checkout %v ran, want TestForeign", ran)
	}
}

// Bytes that a program hands to the kernel itself, as golang.org/x/sys does, can hold a whole path too. Nobody can tell which
// test of a process that was, so in another checkout all of them run.
func TestInAnotherCheckoutEachRunsWhoseProcessGaveTheKernelAWholePathItself(t *testing.T) {
	for _, way := range []struct {
		name, path string
		args, want []string
	}{
		{"whole", "/", nil, []string{"TestRaw"}},
		{"whole, one process", "/", []string{"-together"}, []string{"TestPlain", "TestRaw"}},
		{"relative", ".", []string{"-together"}, nil},
	} {
		t.Run(way.name, func(t *testing.T) {
			h := only(t, map[string]string{"data.txt": "one", "p_test.go": fmt.Sprintf(`package project

import (
	"os"
	"syscall"
	"testing"
	"unsafe"
)

func TestPlain(t *testing.T) {
	if _, err := os.ReadFile("data.txt"); err != nil {
		t.Fatal(err)
	}
}

func TestRaw(t *testing.T) {
	path, here := []byte("%s\x00"), -100
	fd, _, err := syscall.Syscall6(syscall.SYS_OPENAT, uintptr(here), uintptr(unsafe.Pointer(&path[0])), 0, 0, 0, 0)
	if err != 0 {
		t.Fatal(err)
	}
	syscall.Close(int(fd))
}
`, way.path)})
			h.args = append(h.args, way.args...)
			h.settle()
			if ran := h.settle(); len(ran) != 0 {
				t.Fatalf("with no edit %v ran", ran)
			}
			before := h.root
			h.root = t.TempDir()
			if err := os.CopyFS(h.root, os.DirFS(before)); err != nil {
				t.Fatal(err)
			}
			if ran := slices.Sorted(maps.Keys(h.settle())); !slices.Equal(ran, way.want) {
				t.Errorf("in another checkout %v ran, want %v", ran, way.want)
			}
		})
	}
}

func (h *host) asks(test string, q question) bool {
	_, is := h.records["example.com/project "+test].facts[q]
	return is
}

func TestOnlyATestThatCanSeeTheProcessorsOfTheMachineAsksForThem(t *testing.T) {
	h := only(t, asking)
	h.settle()
	for name := range maps.Keys(h.records) {
		_, test, _ := strings.Cut(name, " ")
		want := slices.Contains([]string{"TestTotal", "TestMask", "TestProgram", "TestChild"}, test)
		if got := h.asks(test, own(kindTotal, "")); got != want {
			t.Errorf("%s asks for the processors of the machine: %t, want %t", test, got, want)
		}
		if !h.asks(test, own(kindProcessors, "")) {
			t.Errorf("%s does not ask for the processors that Go uses", test)
		}
	}
}

// An init function has a number for a name, and each test of the binary depends on what it was given.
func TestAPlaceThatAPackageAskedForAsItStarted(t *testing.T) {
	const asks = "package project\n\nimport \"runtime\"\n\nvar Name string\n\nfunc init() { pc, _, _, _ := runtime.Caller(0); Name = runtime.FuncForPC(pc).Name() }\n"
	for name, edit := range map[string]func(*host){
		"a line more":                      editing("b.go", "\nfunc init()", "\n\nfunc init()"),
		"an empty init function before it": editing("a.go", "package project\n", "package project\n\nfunc init() {}\n"),
	} {
		h := only(t, map[string]string{"a.go": "package project\n", "b.go": asks, "p_test.go": "package project\n\nimport \"testing\"\n\nfunc TestName(t *testing.T) { t.Log(Name) }\n"})
		h.settle()
		if ran := h.settle(); len(ran) != 0 {
			t.Fatalf("with no edit %v ran", ran)
		}
		edit(h)
		if ran := h.settle(); len(ran) != 1 {
			t.Errorf("%s: %v ran, want TestName", name, ran)
		}
	}
}

// A runtime that nobody has read can have other ways to say the same.
func TestWithAGoThatIsNotKnownNoTestIsKept(t *testing.T) {
	h := only(t, map[string]string{"p_test.go": "package project\n\nimport \"testing\"\n\nfunc TestP(t *testing.T) {}\n"})
	goes, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = env ]; then '%s' \"$@\" | sed 's/\"GOVERSION\": \"go1\\.[0-9.]*\"/\"GOVERSION\": \"go1.99.1\"/'; else exec '%s' \"$@\"; fi\n", goes, goes)
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	real := h.env
	h.env = append(slices.Clone(real), "PATH="+dir+":"+os.Getenv("PATH"))
	if said, err := exec.Command(filepath.Join(dir, "go"), "env", "-json").Output(); err != nil || !strings.Contains(string(said), `"GOVERSION": "go1.99.1"`) {
		t.Fatalf("this go command does not say that it is another one: %v", err)
	}
	for range 3 {
		if ran := h.settle(); ran["TestP"] != "done" {
			t.Fatalf("with a Go that is not known %v ran", ran)
		}
	}
	h.env = real
	h.settle()
	if ran := h.settle(); len(ran) != 0 {
		t.Errorf("the control: with this Go %v ran again", ran)
	}
	goroot, err := exec.Command(goes, "env", "GOROOT").Output()
	if err != nil {
		t.Fatal(err)
	}
	for version, known := range map[string]bool{"go1.27": true, "go1.27.3": true, "go1.28.0": false, "go1.27.3 X:arenas": false, "go1.27rc1": false, "devel go1.28-abc": false, "": false} {
		if got := unknownGo(strings.TrimSpace(string(goroot)), version) == ""; got != known {
			t.Errorf("%q is known: %t, want %t", version, got, known)
		}
	}
}

// A patch release has the version of a Go that is known, and can have another runtime all the same.
func TestWithOneLineOfTheRuntimeChangedNoTestIsKept(t *testing.T) {
	h := only(t, map[string]string{"p_test.go": "package project\n\nimport \"testing\"\n\nfunc TestP(t *testing.T) {}\n"})
	goes, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	installed, err := exec.Command(goes, "env", "GOROOT").Output()
	if err != nil {
		t.Fatal(err)
	}
	// A Go of its own, whose files are links to those of the installed one.
	goroot := t.TempDir()
	link := func(dir, but string) {
		entries, err := os.ReadDir(filepath.Join(strings.TrimSpace(string(installed)), dir))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(goroot, dir), 0o755); err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if e.Name() == but {
				continue
			}
			if err := os.Symlink(filepath.Join(strings.TrimSpace(string(installed)), dir, e.Name()), filepath.Join(goroot, dir, e.Name())); err != nil {
				t.Fatal(err)
			}
		}
	}
	link("", "src")
	link("src", "runtime")
	link("src/runtime", "")
	h.env = append(h.env, "GOROOT="+goroot, "GOTOOLCHAIN=local")
	h.settle()
	if ran := h.settle(); len(ran) != 0 {
		t.Fatalf("the control: with the same files in another place %v ran again", ran)
	}
	t.Setenv("GOROOT", goroot)
	t.Setenv("GOTOOLCHAIN", "local")
	t.Setenv("GOWORK", "off")
	aged(t, h.root)
	before, err := settled(t.Context(), h.root, "example.com/project", t.TempDir(), flags{})
	if err != nil {
		t.Fatal(err)
	}
	if !before.holds(t.Context(), h.root) {
		t.Fatal("the control: the analysis does not hold with no edit")
	}
	symtab := filepath.Join(goroot, "src", "runtime", "symtab.go")
	text, err := os.ReadFile(symtab)
	if err != nil {
		t.Fatal(err)
	}
	const line = "\n	f := findfunc(pc)\n	if !f.valid() {\n		return nil\n	}\n"
	if strings.Count(string(text), "func FuncForPC(pc uintptr) *Func {"+line) != 1 {
		t.Fatal("FuncForPC is not what this test knows")
	}
	changed := strings.Replace(string(text), "func FuncForPC(pc uintptr) *Func {"+line, "func FuncForPC(pc uintptr) *Func {"+line+"	_ = pc\n", 1)
	if err := errors.Join(os.Remove(symtab), os.WriteFile(symtab, []byte(changed), 0o644)); err != nil {
		t.Fatal(err)
	}
	if before.holds(t.Context(), h.root) {
		t.Error("an analysis from before the change still holds")
	}
	for range 2 {
		if ran := h.settle(); ran["TestP"] != "done" {
			t.Fatalf("with another FuncForPC %v ran", ran)
		}
	}
	if why := unknownGo(goroot, "go1.27.3"); !strings.Contains(why, "runtime/symtab.go") {
		t.Errorf("it says %q, and not which file it does not know", why)
	}
}

func (h *host) removeAll(name string) {
	h.t.Helper()
	if err := os.RemoveAll(filepath.Join(h.root, name)); err != nil {
		h.t.Fatal(err)
	}
}

// The runtime asks the kernel for the processors of the machine as each program starts, and no test rests on that. So whatever
// uses the number has to be read, and a file that uses it belongs on the list.
func TestEachFileOfTheRuntimeThatUsesTheProcessorsOfTheMachineIsKnown(t *testing.T) {
	goroot, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(strings.TrimSpace(string(goroot)), "src")
	listed := map[string]bool{}
	for file := range knownSums() {
		listed[file] = true
	}
	pkg, err := gobuild.ImportDir(filepath.Join(src, "runtime"), 0)
	if err != nil {
		t.Fatal(err)
	}
	uses := 0
	for _, name := range slices.Concat(pkg.GoFiles, pkg.SFiles) {
		text, err := os.ReadFile(filepath.Join(src, "runtime", name))
		if err != nil {
			t.Fatal(err)
		}
		if !regexp.MustCompile(`\b(numCPUStartup|getCPUCount)\b`).Match(text) {
			continue
		}
		uses++
		if !listed["runtime/"+name] {
			t.Errorf("runtime/%s uses the number of processors, and asked/go1.27.txt does not name it", name)
		}
	}
	if uses == 0 {
		t.Fatal("no file of the runtime uses the number: it has another name in this Go")
	}
}

// Each function of Go that is changed says so, and a way to it that is not on the list shows here as well.
func TestEachWayToAskTheRuntimeIsTold(t *testing.T) {
	ways := map[string]struct{ code, of string }{
		"Stack":            {"runtime.Stack(make([]byte, 99), true)", kindWhole},
		"DebugStack":       {"debug.Stack()", kindWhole},
		"PrintStack":       {"debug.PrintStack()", kindWhole},
		"GoroutineProfile": {"runtime.GoroutineProfile(make([]runtime.StackRecord, 99))", kindWhole},
		"Goroutines":       {`pprof.Lookup("goroutine").WriteTo(io.Discard, 0)`, kindWhole},
		"GoroutineText":    {`pprof.Lookup("goroutine").WriteTo(io.Discard, 2)`, kindWhole},
		"GoroutineLeaks":   {`pprof.Lookup("goroutineleak").WriteTo(io.Discard, 0)`, kindWhole},
		"ThreadProfile":    {"runtime.ThreadCreateProfile(make([]runtime.StackRecord, 99))", kindWhole},
		"Threads":          {`pprof.Lookup("threadcreate").WriteTo(io.Discard, 0)`, kindWhole},
		"HeapDump":         {`f, _ := os.Open(os.DevNull); debug.WriteHeapDump(f.Fd())`, kindWhole},
		"FuncEntry":        {"_ = runtime.FuncForPC(reflect.ValueOf(os.Open).Pointer()).Entry()", kindWhole},
		"MemProfile":       {"runtime.MemProfile(nil, true)", kindWhole},
		"Heap":             {`pprof.Lookup("heap").WriteTo(io.Discard, 0)`, kindWhole},
		"BlockProfile":     {"runtime.BlockProfile(nil)", kindWhole},
		"Block":            {`pprof.Lookup("block").WriteTo(io.Discard, 0)`, kindWhole},
		"MutexProfile":     {"runtime.MutexProfile(nil)", kindWhole},
		"Mutex":            {`pprof.Lookup("mutex").WriteTo(io.Discard, 0)`, kindWhole},
		"MemStats":         {"runtime.ReadMemStats(&runtime.MemStats{})", kindWhole},
		"GCStats":          {"debug.ReadGCStats(&debug.GCStats{})", kindWhole},
		"Metrics":          {`metrics.Read([]metrics.Sample{{Name: "/gc/heap/allocs:bytes"}})`, kindWhole},
		"CPUProfile":       {"pprof.StartCPUProfile(io.Discard); pprof.StopCPUProfile()", kindWhole},
		"Trace":            {"trace.Start(io.Discard); trace.Stop()", kindWhole},
		"Allocations":      {"testing.AllocsPerRun(1, func() {})", kindWhole},
		"NumCPU":           {"runtime.NumCPU()", kindTotal},
		"Affinity":         {"syscall.Syscall(syscall.SYS_SCHED_GETAFFINITY, 0, 128, uintptr(unsafe.Pointer(&[128]byte{})))", kindTotal},
		"RawAffinity":      {"syscall.RawSyscall6(syscall.SYS_SCHED_GETAFFINITY, 0, 128, uintptr(unsafe.Pointer(&[128]byte{})), 0, 0, 0)", kindTotal},
		"Command":          {`exec.Command("true").Run()`, kindTotal},
		"StartProcess":     {`p, _ := os.StartProcess("/bin/true", nil, &os.ProcAttr{}); p.Wait()`, kindTotal},
		"ForkExec":         {`pid, _ := syscall.ForkExec("/bin/true", nil, nil); syscall.Wait4(pid, nil, 0, nil)`, kindTotal},
		"Exec":             {`syscall.Exec("/no/such/program", nil, nil)`, kindTotal},
		"Caller":           {"runtime.Caller(0)", kindPaths},
		"Frames":           {"runtime.CallersFrames([]uintptr{reflect.ValueOf(os.Open).Pointer() + 1}).Next()", kindPaths},
		"FileLine":         {"f := runtime.FuncForPC(reflect.ValueOf(os.Open).Pointer()); f.FileLine(f.Entry())", kindPaths},
		"Name":             {"runtime.FuncForPC(reflect.ValueOf(os.Open).Pointer()).Name()", kindPaths},
		"Collection":       {"runtime.GC(); runtime.Gosched(); runtime.NumGoroutine(); runtime.Version(); runtime.GOMAXPROCS(0)", ""},
		"Callers":          {"runtime.Callers(0, make([]uintptr, 9))", ""},
		"Log":              {`t.Log("x"); t.Helper(); t.Setenv("X", "y"); t.TempDir()`, ""},
		"Files":            {`os.ReadFile("p_test.go"); os.Getwd(); os.Hostname()`, ""},
	}
	source := "package project\n\nimport (\n"
	for _, name := range []string{"io", "os", "os/exec", "reflect", "runtime", "runtime/debug", "runtime/metrics", "runtime/pprof", "runtime/trace", "syscall", "testing", "unsafe"} {
		source += fmt.Sprintf("\t%q\n", name)
	}
	source += ")\n"
	for name, way := range ways {
		source += "\nfunc Test" + name + "(t *testing.T) { " + way.code + " }\n"
	}
	h := only(t, map[string]string{"p_test.go": source})
	h.settle()
	if len(h.records) != len(ways) {
		t.Fatalf("%d of %d tests ran", len(h.records), len(ways))
	}
	const binary = "example.com/project"
	for name, way := range ways {
		for _, q := range []question{own(kindWhole, binary), own(kindTotal, ""), own(kindPaths, binary)} {
			got := h.asks("Test"+name, q)
			// Who asks for a stack or for an entry can be given a place on the way. A dump of the heap also holds the processors of
			// the machine.
			want := q.of == way.of || q.of == kindTotal && name == "HeapDump"
			if got != want && !(q.of == kindPaths && way.of == kindWhole) && !(q.of == kindWhole && name == "FileLine") {
				t.Errorf("%s, which is %s, asks for %s: %t, want %t", name, way.code, q.of, got, want)
			}
		}
	}

	// The places in a stack can make a test rest on the whole binary too, and would hide a function that says nothing.
	dir := t.TempDir()
	recorded := filepath.Join(dir, "recorded.test")
	t.Chdir(h.root)
	if err := prepare([]string{"-rewrite", h.args[1], "-binary", recorded, "-analysis", filepath.Join(dir, "analysis"), "."}); err != nil {
		t.Fatal(err)
	}
	for name, way := range ways {
		if way.of != kindWhole {
			continue
		}
		raw := filepath.Join(dir, name)
		cmd := exec.Command(recorded, "-test.count=1", "-test.run=^Test"+name+"$")
		cmd.Env = append(os.Environ(), "LEGION_RECORD_RAW="+raw, "LEGION_RECORD_WHOLE=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
		processes, err := marks.ReadDir(raw)
		if err != nil {
			t.Fatal(err)
		}
		var said []string
		for _, p := range processes {
			for _, test := range p.Tests {
				for _, look := range test.Seen {
					said = append(said, look[0])
				}
			}
		}
		if !slices.Contains(said, "text") && !slices.Contains(said, "amount") {
			t.Errorf("%s, which is %s, shows only %v", name, way.code, slices.Compact(slices.Sorted(slices.Values(said))))
		}
	}
}

// go.mod can name another Go than the installed one. What is changed of the runtime has to be of the Go that builds the test.
func TestTheGoThatTheModuleNamesGetsTheChangedRuntime(t *testing.T) {
	h := only(t, map[string]string{"p_test.go": "package project\n\nimport (\n\t\"runtime\"\n\t\"testing\"\n)\n\nfunc TestP(t *testing.T) { runtime.Caller(0) }\n"})
	h.edit("go.mod", "go 1.24\n", "go 1.24\n\ntoolchain go1.99.0\n")
	goroot := anotherGo(h, "")
	if ran := h.settle(); ran["TestP"] != "done" {
		t.Fatalf("%v ran", ran)
	}
	if !h.asks("TestP", own(kindPaths, "example.com/project")) {
		t.Error("the runtime did not say that the test asked for a place")
	}
	c := h.start()
	texts, _ := c.ask("example.com/project", own(kindPaths, "example.com/project"))
	if !strings.Contains(texts[0], goroot) {
		t.Errorf("the paths are %s, and %s is not among them", texts[0], goroot)
	}
}

// What an analysis leaves out can decide what the next one finds, so a change there has to end it.
func TestTheAnalysisRestsOnTheFilesThatItLeftOut(t *testing.T) {
	const test = "package project\n\nimport \"testing\"\n\nfunc TestP(t *testing.T) {}\n"
	more := "package project\n\nimport \"testing\"\n\nfunc TestMore(t *testing.T) {}\n"
	for name, c := range map[string]struct {
		before func(h *host)
		edit   func(h *host)
		// refused says that the analysis gives no answer before the edit.
		refused bool
	}{
		"half a file":                    {writing("more_test.go", more[:60]), writing("more_test.go", more), true},
		"half a word that opens a file":  {writing("more_test.go", "pack"), writing("more_test.go", more), true},
		"a file that a condition leaves": {writing("more_test.go", "//go:build never\n\n"+more), writing("more_test.go", more), false},
		"a file that nobody may read": {func(h *host) {
			h.write("more_test.go", more)
			if err := os.Chmod(filepath.Join(h.root, "more_test.go"), 0); err != nil {
				h.t.Fatal(err)
			}
			if _, err := os.ReadFile(filepath.Join(h.root, "more_test.go")); err == nil {
				h.t.Skip("this user may read each file")
			}
		}, func(h *host) {
			if err := os.Chmod(filepath.Join(h.root, "more_test.go"), 0o644); err != nil {
				h.t.Fatal(err)
			}
		}, true},
		"a link that leads nowhere": {func(h *host) {
			if err := os.Symlink("there", filepath.Join(h.root, "more_test.go")); err != nil {
				h.t.Fatal(err)
			}
		}, writing("there", more), true},
		"a link to a directory": {func(h *host) {
			h.write("there/x", "")
			if err := os.Symlink("there", filepath.Join(h.root, "more_test.go")); err != nil {
				h.t.Fatal(err)
			}
		}, func(h *host) {
			h.removeAll("there")
			h.write("there", more)
		}, false},
		"a directory with the name of a file": {writing("more_test.go/x", ""), func(h *host) {
			h.removeAll("more_test.go")
			h.write("more_test.go", more)
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			h := only(t, map[string]string{"p_test.go": test})
			t.Setenv("GOWORK", "off")
			c.before(h)
			keep := t.TempDir()
			was, err := settled(context.Background(), h.root, "example.com/project", keep, flags{})
			if c.refused {
				if err == nil && (was.complete == true || was.Unknown == "") {
					t.Fatalf("a complete answer before the edit: %v", was.Tests)
				}
			} else if err != nil || !was.holds(context.Background(), h.root) || len(was.Tests) != 1 {
				t.Fatalf("no answer before the edit: %v", err)
			}
			c.edit(h)
			if !c.refused && was.holds(context.Background(), h.root) {
				t.Error("the answer from before the edit still holds")
			}
			now, err := settled(context.Background(), h.root, "example.com/project", keep, flags{})
			if err != nil || len(now.Tests) != 2 {
				t.Errorf("after the edit: %v", err)
			}
		})
	}
}

// Nothing in the tree changes when a disk is no longer full.
func TestACompilerThatFailedOnceIsAskedAgain(t *testing.T) {
	h := only(t, map[string]string{"p_test.go": "package project\n\nimport \"testing\"\n\nfunc TestP(t *testing.T) {}\n"})
	goes, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script := fmt.Sprintf("#!/bin/sh\nif [ \"$2 $3\" = '-test -export' ]; then echo 'no space left on device' >&2; exit 1; fi\nexec '%s' \"$@\"\n", goes)
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOWORK", "off")
	aged(t, h.root)
	path := os.Getenv("PATH")
	for _, way := range []struct {
		path     string
		complete bool
	}{{dir + ":" + path, false}, {path, true}} {
		t.Setenv("PATH", way.path)
		b, err := settled(context.Background(), h.root, "example.com/project", t.TempDir(), flags{})
		if err != nil {
			t.Fatal(err)
		}
		if (b.complete == true) != way.complete || (b.Unknown == "") != way.complete {
			t.Errorf("the answer is complete: %v, and unknown: %q", b.complete, b.Unknown)
		}
		if !b.holds(context.Background(), h.root) {
			t.Error("the same process would analyse it again")
		}
	}
}

func TestWhichDeclarationsStandAtAPlace(t *testing.T) {
	place := func(file string, from, to int) *analysis.Place {
		return &analysis.Place{File: file, From: from, To: to}
	}
	b := &analysis.Binary{
		Dirs:  map[string]string{"m/p": "/tree/p", "m/p_test": "/tree/p", "m/q_test": "/tree/q"},
		Paths: "/tree\n/go\n/mod",
		Uses: []analysis.Use{{ID: "m/p.A", Place: place("m/p/a.go", 3, 5)}, {ID: "m/p.B", Place: place("m/p/a.go", 5, 9)}, {ID: "m/p_test.C", Place: place("m/p_test/c_test.go", 1, 2)},
			{ID: "m/p.D", Place: place("/gen/d.y", 7, 7)}, {ID: "m/p.E", Place: place("m/p/a.go", 0, 0)}, {ID: "m/q_test.F", Place: place("m/q_test/f_test.go", 4, 4)}, {ID: "m/p.T"}},
	}
	for at, want := range map[string]string{
		"/tree/p/a.go:3":               "A true",
		"/tree/p/a.go:5":               "AB true",
		"/tree/p/c_test.go:2":          "C true",
		"m/p/a.go:4":                   "A true",
		"m/p/c_test.go:1":              "C true",
		"m/q/f_test.go:4":              "F true",
		"/gen/d.y:7":                   "D true",
		"/tree/p/a.go:99":              " false", // a declaration that stands in two files
		"/tree/p/new.go:3":             " false",
		"/gen/d.y:8":                   " false",
		"/other/x.go:1":                " false",
		"_testmain.go:50":              " false",
		"/go/src/net/http/server.go:7": " true",
		"/mod/example.com/x@v1/x.go:7": " true",
		"net/http/server.go:7":         " true",
		"<autogenerated>:1":            " true",
		":0":                           " true",
		"/tree/p/a.go":                 " false",
	} {
		ids, known := standingIn(b).find(at)
		got := ""
		for _, i := range ids {
			got += b.Uses[i].ID[strings.LastIndexByte(b.Uses[i].ID, '.')+1:]
		}
		if got += fmt.Sprint(" ", known); got != want {
			t.Errorf("at %s stand %q, want %q", at, got, want)
		}
	}
}

func TestAModuleThatReadsTheEntryOfAFrameIsFound(t *testing.T) {
	const frame, field = "func F(f runtime.Frame) uintptr { return f.PC }\n", "func G() { x.Entry = 1 }\n"
	for name, c := range map[string]struct {
		files    []string
		own, std bool
		want     bool
	}{
		"both in one file": {files: []string{frame + field}, want: true},
		"one in each":      {files: []string{frame, field}, want: true},
		"a frame alone":    {files: []string{frame}},
		"a field alone":    {files: []string{field, "x.Entries = 2\n"}},
		"in the project":   {files: []string{frame + field}, own: true},
		"in Go's own":      {files: []string{frame + field}, std: true},
	} {
		dir := t.TempDir()
		p := &analysis.Package{Path: "x", Dir: dir, Own: c.own, Std: c.std}
		for i, text := range c.files {
			p.GoFiles = append(p.GoFiles, filepath.Join(dir, fmt.Sprint(i, ".go")))
			if err := os.WriteFile(p.GoFiles[i], []byte("package x\n\n"+text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		for range 2 {
			got, err := readsEntry([]*analysis.Package{p})
			if err != nil || (got == "x") != c.want {
				t.Errorf("%s: %q, %v, want it found: %t", name, got, err, c.want)
			}
		}
	}
}

func TestWithTrimmedPathsAPlaceIsFoundToo(t *testing.T) {
	h := only(t, map[string]string{"first.go": asking["first.go"], "sub/sub.go": asking["sub/sub.go"],
		"p_test.go": "package project\n\nimport (\n\t\"testing\"\n\n\t\"example.com/project/sub\"\n)\n\nfunc TestHere(t *testing.T) { Here() }\n\nfunc TestSub(t *testing.T) { sub.Here() }\n"})
	h.env = append(h.env, "GOFLAGS=-trimpath")
	h.settle()
	h.edit("first.go", "\nfunc Here()", "\n\nfunc Here()")
	if ran := h.settle(); len(ran) != 1 || ran["TestHere"] == "" {
		t.Errorf("%v ran, want TestHere", ran)
	}
}
