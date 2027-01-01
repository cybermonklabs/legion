package groups_test

import (
	"fmt"
	"maps"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/tools/incremental/gotests/flags"
	"github.com/sjawhar/legion/tools/incremental/gotests/groups"
	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// startCase is a program and an edit of it. Its test prints what Says gives, and the edit has to change that.
type startCase struct{ before, after map[string]string }

// swapped is a program of one file in which start-up code gets to Value through an interface, which Go does not see as a dependency. The
// edit puts Value's declaration before that code. does is what the start-up code does there, and says is what the test prints.
func swapped(imports, value, does, says string) startCase {
	early, late := "var Early = reader(holder{}).read()\n\n", value+"\n\n"
	file := func(first, second string) map[string]string {
		return map[string]string{"c.go": "package c\n\n" + imports + "type reader interface{ read() any }\n\ntype holder struct{}\n\n" + first + second +
			"func (holder) read() any { " + does + " }\n\nfunc Says() any { return " + says + " }\n"}
	}
	return startCase{file(early, late), file(late, early)}
}

// with puts more at the end of the file.
func (c startCase) with(more string) startCase {
	c.before["c.go"] += more
	c.after["c.go"] += more
	return c
}

// packages is a program in which bb copies a variable of base when it starts, and cc sets that variable when it starts.
func packages(bb, idle string) map[string]string {
	return map[string]string{
		"base/base.go": "package base\n\nvar Set bool\n",
		"bb/bb.go":     "package bb\n\nimport (\n\t\"example.com/c/base\"\n" + bb + ")\n\nvar Saw = base.Set\n",
		"cc/cc.go":     "package cc\n\nimport \"example.com/c/base\"\n\nfunc init() { base.Set = true }\n",
		"zz/zz.go":     "package zz\n" + idle,
		"c.go":         "package c\n\nimport (\n\t\"example.com/c/bb\"\n\t_ \"example.com/c/cc\"\n\t_ \"example.com/c/zz\"\n)\n\nfunc Says() any { return bb.Saw }\n",
	}
}

// asksForItsFile is a program with two files. The function that the test calls stands in the one of that name.
func asksForItsFile(name string) map[string]string {
	files := map[string]string{"c.go": "package c\n", "d.go": "package c\n"}
	files[name] += "\nimport (\n\t\"path\"\n\t\"runtime\"\n)\n\nfunc Says() any {\n\t_, file, _, _ := runtime.Caller(0)\n\treturn path.Base(file)\n}\n"
	return files
}

const importsCC, importsZZ = "\t_ \"example.com/c/cc\"\n", "\t_ \"example.com/c/zz\"\n"

// startCases were each kept wrongly once.
var startCases = map[string]startCase{
	"new":                        swapped("", "var Value = new(int)", "return Value == nil", "Early"),
	"new in parentheses":         swapped("", "var Value = (new(int))", "return Value == nil", "Early"),
	"a map without a size":       swapped("", "var Value = make(map[string]int)", "return Value == nil", "Early"),
	"a channel without a size":   swapped("", "var Value = make(chan int)", "return Value == nil", "Early"),
	"a map literal":              swapped("", `var Value = map[string]int{"a": 1}`, "return Value == nil", "Early"),
	"a map literal of two names": swapped("", `var Value, Other = map[string]int{"a": 1}, 2`, "return Value == nil", "Early"),
	"a map in an array":          swapped("", "var Value = [1]map[int]int{{1: 1}}", "return Value[0] == nil", "Early"),
	"a map in a slice":           swapped("", "var Value = []map[int]int{{1: 1}}", "return Value[0] == nil", "Early"),
	"a map in a struct":          swapped("", "var Value = struct{ m map[int]int }{map[int]int{1: 1}}", "return Value.m == nil", "Early"),
	"a map behind a pointer":     swapped("", "var Value = &struct{ m map[int]int }{map[int]int{1: 1}}", "return Value.m == nil", "Early"),
	"a channel in a struct":      swapped("", "var Value = struct{ c chan int }{make(chan int)}", "return Value.c == nil", "Early"),
	"new in an array":            swapped("", "var Value = [1]*int{new(int)}", "return Value[0] == nil", "Early"),
	"new in a struct":            swapped("", "var Value = struct{ p *int }{new(int)}", "return Value.p == nil", "Early"),
	"a map that is written":      swapped("", `var Value = map[string]int{"a": 1}`, `Value = map[string]int{"a": 9}; return 0`, `Value["a"]`),
	"new that is written":        swapped("", "var Value = new(int)", "Value = new(int); *Value = 9; return 0", "*Value"),
	"a channel that is written":  swapped("", "var Value = make(chan int)", "Value = make(chan int, 3); return 0", "cap(Value)"),
	"a copy of a pointer":        swapped("", "var Value = new(int)", "return Value == Other", "Early").with("\nvar Other = Value\n"),
	"a copy of a map": swapped("import \"reflect\"\n\n", "var Value = make(map[string]int)",
		"return reflect.ValueOf(Value).Pointer() == reflect.ValueOf(Other).Pointer()", "Early").with("\nvar Other = Value\n"),
	"a channel of channels in a struct": swapped("", "var Value = struct{ c chan chan int }{make(chan chan int)}", "return Value.c == nil", "Early"),
	"a method of an embedded type": swapped("type inner struct{}\n\nfunc (inner) read() any { return Value == nil }\n\ntype outer struct{ inner }\n\n", "var Value = new(int)",
		"return reader(outer{}).read()", "Early"),
	"a map that another goroutine writes": swapped("", `var Value = map[string]int{"a": 1}`,
		`done := make(chan bool); go func() { Value = map[string]int{"a": 9}; done <- true }(); return <-done`, `Value["a"]`),
	"a call through reflect": swapped("import \"reflect\"\n\nfunc (holder) Get() bool { return Value == nil }\n\n", "var Value = new(int)",
		`return reflect.ValueOf(holder{}).MethodByName("Get").Call(nil)[0].Bool()`, "Early"),
	"a call through fmt": swapped("import \"fmt\"\n\nfunc (holder) String() string { return fmt.Sprint(Value == nil) }\n\n", "var Value = new(int)",
		"return fmt.Sprint(any(holder{}))", "Early"),
	// bb waits for zz only if zz has start-up code or imports some.
	"a package imports start-up code":                    {packages(importsZZ, ""), packages(importsZZ, "\nimport _ \"os\"\n")},
	"a package gets start-up code":                       {packages(importsZZ, "\nimport _ \"unsafe\"\n"), packages(importsZZ, "\nimport \"errors\"\n\nvar Err = errors.New(\"zz\")\n")},
	"a new import beside one of an idle package":         {packages(importsZZ, ""), packages(importsCC+importsZZ, "")},
	"an import goes away and one of an idle one is left": {packages(importsCC+importsZZ, ""), packages(importsZZ, "")},
	"a function that asks for its file moves":            {asksForItsFile("c.go"), asksForItsFile("d.go")},
}

// each does something for every key at the same time, a few at once.
func each[T any](all map[string]T, do func(name string, one T)) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, max(1, runtime.GOMAXPROCS(0)/2))
	for name, one := range all {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			do(name, one)
		})
	}
	wg.Wait()
}

// seer gives a function that builds a program, runs its one test in a process, and gives the program, the record and what the test said.
func seer(t *testing.T, dir, store, name string) func(map[string]string) (*groups.Program, *groups.Record, string) {
	w := &startWorld{dir: filepath.Join(dir, strings.ReplaceAll(name, " ", "-"), "c"), store: store}
	return func(files map[string]string) (*groups.Program, *groups.Record, string) {
		p, ran, says := seen(t, w, name, files)
		if p == nil {
			return nil, nil, ""
		}
		r, err := p.Record([]string{"TestSays"}, ran)
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		return p, r, says
	}
}

// seen builds and runs a program, and gives what its process said and what its test prints.
func seen(t *testing.T, w *startWorld, name string, files map[string]string) (*groups.Program, *flags.Said, string) {
	if files["go.mod"] == "" {
		files["go.mod"] = "module example.com/c\n\ngo 1.26\n"
	}
	if files["c_test.go"] == "" {
		files["c_test.go"] = "package c\n\nimport (\n\t\"fmt\"\n\t\"testing\"\n)\n\nfunc TestSays(t *testing.T) { fmt.Println(\"says\", Says()) }\n"
	}
	if err := w.write(files); err != nil {
		t.Errorf("%s: %v", name, err)
		return nil, nil, ""
	}
	p, tables, program, err := w.build()
	if err != nil {
		t.Errorf("%s: %v", name, err)
		return nil, nil, ""
	}
	says, at, err := w.sees(program, "TestSays")
	if err != nil {
		t.Errorf("%s: %v", name, err)
		return nil, nil, ""
	}
	ran, err := tables.Read(at)
	if err != nil {
		t.Errorf("%s: %v", name, err)
		return nil, nil, ""
	}
	return p, ran, says
}

func TestAProcessThatSeesAnotherStartRunsAgain(t *testing.T) {
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	dir, store := t.TempDir(), t.TempDir()
	each(startCases, func(name string, c startCase) {
		see := seer(t, dir, store, name)
		was, record, before := see(c.before)
		now, _, after := see(c.after)
		if was == nil || now == nil || record == nil {
			return
		}
		if before == after {
			t.Errorf("%s: the test says %q before and after, so it shows nothing", name, before)
		}
		if holds, _ := record.Holds(was, groups.Rule{}); !holds {
			t.Errorf("%s: the process runs again though nothing changed", name)
		}
		for _, rule := range []groups.Rule{{}, {StartByUse: true}} {
			if holds, _ := record.Holds(now, rule); holds {
				t.Errorf("%s: %+v keeps the process, and its test said %q and says %q", name, rule, before, after)
			}
		}
	})
}

// TestTheFlagsMoveNoPackage compares the program with flags to the one that go test builds. With a package that waits for nothing, such as
// bb here, the flags' own package would show if it had start-up code or imported some.
func TestTheFlagsMoveNoPackage(t *testing.T) {
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	w := &startWorld{dir: filepath.Join(t.TempDir(), "c"), store: t.TempDir()}
	files := packages("", "\nimport _ \"os\"\n\nfunc init() {}\n")
	files["go.mod"] = "module example.com/c\n\ngo 1.26\n"
	files["bb/bb.go"] += "\nvar Count = count()\n\nfunc count() int { return len(names) }\n\nvar names = map[int]int{1: 1}\n"
	files["aa/aa.go"] = "package aa\n\nimport \"fmt\"\n\nvar Text = fmt.Sprint(1)\n"
	files["c_test.go"] = "package c\n\nimport (\n\t\"testing\"\n\n\t_ \"example.com/c/aa\"\n)\n\nfunc TestSays(t *testing.T) { t.Log(Says()) }\n"
	if err := w.write(files); err != nil {
		t.Fatal(err)
	}
	_, _, program, err := w.build()
	if err != nil {
		t.Fatal(err)
	}
	flagged, err := groups.Started(program)
	if err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(t.TempDir(), "plain.test")
	cmd := exec.Command("go", "test", "-c", "-vet=off", "-o", plain, ".")
	cmd.Dir = w.dir
	if text, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	want, err := groups.Started(plain)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(flagged, want) {
		t.Errorf("with flags the packages start as\n%v\nand without them as\n%v", flagged, want)
	}
	at := func(path string) int { return slices.Index(want, "example.com/c/"+path) }
	if at("bb") < 0 || at("aa") < at("bb") || at("cc") < at("bb") || at("base") >= 0 {
		t.Errorf("the packages start as %v, so the comparison shows less than it should", want)
	}
}

// TestTheProgramSaysWhichFirstValuesNeedStartUpCode builds a package for each form of a first value that runs no code of ours, and asks the
// linker's list if the compiler made start-up code for it.
func TestTheProgramSaysWhichFirstValuesNeedStartUpCode(t *testing.T) {
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	forms := map[string]bool{
		"1 + 2": false, `"a" + "b"`: false, "T(nil)": false, "(*S)(nil)": false, "any(1)": false, "any(nil)": false, `[]byte("x")`: false, `T2("x")`: false, `any("x")`: false, "error(nil)": false,
		"f": false, "func() int { return f() }": false, "S{A: 1, F: f}": false, "&S{1, f, nil}": false, "[]*S{{A: 1}, {F: f}}": false, "[...]int{3: 1}": false, "[]any{1, &S{}, f}": false,
		"map[string]int(nil)": false, "[]rune(nil)": false, "struct{ B []byte }{[]byte(\"x\")}": false, "&struct{ B []byte }{[]byte(\"x\")}": false, "[]string{\"a\", \"b\"}": false,
		"new(S)": true, "make(map[string]int)": true, "make(chan int)": true, `[]rune("x")`: false, `T3("x")`: false, `map[any]int{1: 1, "a": 2}`: true, "map[string]int{}": true,
		"[]map[int]int{{1: 1}}": true, "&struct{ M map[int]int }{map[int]int{1: 1}}": true, "S{F: f, M: make(map[int]int)}": true, "[1]*int{new(int)}": true, "[]any{new(int)}": true,
	}
	dir := t.TempDir()
	write(t, dir, "go.mod", "module example.com/f\n\ngo 1.26\n")
	imports, prints, of := "", "", map[string]string{}
	for i, form := range slices.Sorted(maps.Keys(forms)) {
		name := fmt.Sprintf("p%02d", i)
		of["example.com/f/"+name] = form
		write(t, dir, filepath.Join(name, "p.go"), "package "+name+"\n\ntype (\n\tT []int\n\tT2 []byte\n\tT3 []rune\n\tS struct {\n\t\tA int\n\t\tF func() int\n\t\tM map[int]int\n\t}\n)\n\nfunc f() int { return 1 }\n\nvar Value = "+form+"\n")
		imports += "\t\"example.com/f/" + name + "\"\n"
		prints += "\tfmt.Println(" + name + ".Value)\n"
	}
	write(t, dir, "f_test.go", "package f\n\nimport (\n\t\"fmt\"\n\t\"testing\"\n\n"+imports+")\n\nfunc TestPrints(t *testing.T) {\n"+prints+"}\n")
	b, err := analysis.Load(t.Context(), dir, ".", analysis.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if b.Unknown != "" {
		t.Fatal(b.Unknown)
	}
	program, _ := build(t, dir, b, false)
	started, err := groups.Started(program)
	if err != nil {
		t.Fatal(err)
	}
	says := map[string]bool{}
	for _, u := range b.Uses {
		if u.Starts {
			path, _, _ := strings.Cut(u.ID, ".Value")
			says[path] = true
		}
	}
	for path, form := range of {
		if real := slices.Contains(started, path); real != forms[form] || says[path] != forms[form] {
			t.Errorf("var Value = %s: the program has start-up code for it: %v, the analysis says %v, want %v", form, real, says[path], forms[form])
		}
	}
}
