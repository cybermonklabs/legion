package main

import (
	"archive/zip"
	"bytes"
	"cmp"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// An independent reader wrote these tests to break the plug-in, and most of them did. Each TestDoubt… holds one
// doubt, twice: "sees" makes an edit that the plug-in saw from the start, which shows that the project and the test
// here are sound, and "misses" makes the edit in doubt. After each edit a plain go test of that one test says what
// its result is now. So a failure that says WRONG KEEP is a test whose old result the engine would keep although
// it now gives another one.

// doubt is one project, one of its tests, and two edits that change that test's result.
type doubt struct {
	files map[string]string
	args  []string
	env   []string
	// make adds what is no plain file.
	make func(h *host)
	// test is the one whose result must not be kept.
	test string
	sees func(h *host)
	miss func(h *host)
	// engine says that the plug-in alone does not see the edit, but the engine that watches: a file or a variable that a
	// test uses. Where INCREMENTAL_ENGINE names the engine's program, each doubt runs under it. Without it these are
	// skipped, or fail where CI is set (program), and the others run under the stand-in host.
	engine bool
	// again says that the plug-in analyses this project in each build, so that no earlier answer is behind a keep.
	again bool
	// alone says what becomes of a doubt about another test of the process where each test has one of its own:
	// failsAlone, or unchangedAlone, or nothing where the edit changes the test alone as well.
	alone string
}

const (
	failsAlone     = "the test needs the other one, so it fails and is never kept"
	unchangedAlone = "what the other test does is nothing to this one"
)

const module = "module example.com/project\n\ngo 1.24\n"

// only gives a host whose project holds these files and no other.
func only(t *testing.T, files map[string]string) *host {
	t.Helper()
	h := newHost(t)
	h.root = t.TempDir()
	// Without a workspace, nothing above the project is behind the analysis. Other programs make files there.
	h.env = []string{"GOWORK=off"}
	h.write("go.mod", module)
	for name, text := range files {
		h.write(name, text)
	}
	return h
}

func (d doubt) run(t *testing.T) { d.runs(t, share{0, 1}) }

// runs runs the half that a test takes of a doubt whose two take too long for one.
func (d doubt) runs(t *testing.T, rows share) {
	t.Helper()
	for row, way := range []struct {
		name string
		edit func(*host)
	}{{"sees", d.sees}, {"misses", d.miss}} {
		if !rows.has(row) {
			continue
		}
		t.Run(way.name, func(t *testing.T) {
			h := only(t, d.files)
			h.args, h.env = append(h.args, d.args...), append(h.env, d.env...)
			if d.make != nil {
				d.make(h)
			}
			// kept says whether a build now keeps the test.
			kept := func() bool { return h.settle()[d.test] == "" }
			// Before the edit the engine must also need no new analysis, or it asks everything again and shows nothing.
			settled := kept
			if d.engine || os.Getenv("INCREMENTAL_ENGINE") != "" {
				engine, store := program(t), t.TempDir()
				kept = func() bool {
					held, _ := h.keptBy(engine, store, d.test)
					return held
				}
				settled = func() bool {
					held, analysed := h.keptBy(engine, store, d.test)
					return held && (analysed == 0 || d.again)
				}
			}
			held, rounds := false, 0
			for ; !held && rounds < 6; rounds++ {
				held = settled()
			}
			if d.alone == failsAlone {
				if now := h.goTest(d.test); held || now != "FAIL" {
					t.Errorf("a test that go test alone says %s of is kept: %t", now, held)
				}
				return
			}
			if !held {
				t.Fatalf("with no edit %s is never kept: %+v", d.test, h.records["example.com/project "+d.test].why)
			}
			if was := h.goTest(d.test); was != "PASS" {
				t.Fatalf("before the edit go test says %s of %s", was, d.test)
			}
			t.Logf("kept in build %d, so its record is of build %d", rounds, rounds-1)
			way.edit(h)
			held = kept()
			now := h.goTest(d.test)
			if now == "PASS" && d.alone == unchangedAlone {
				return
			}
			if now == "PASS" {
				t.Fatalf("this edit changes nothing for go test, so it shows nothing")
			}
			if held {
				t.Errorf("WRONG KEEP: go test said PASS of %s before the edit and says %s now, and the plug-in lets the engine keep it", d.test, now)
			}
		})
	}
}

// goTest gives the word of a plain go test for one test of the root package, or says that there is none.
func (h *host) goTest(test string) string {
	h.t.Helper()
	cmd := exec.Command("go", "test", "-count=1", "-vet=off", "-v", "-run", "^"+test+"$", cmp.Or(h.of, "."))
	cmd.Dir, cmd.Env = h.root, h.environ()
	out, _ := cmd.CombinedOutput()
	word := "nothing"
	for line := range strings.Lines(string(out)) {
		if strings.HasPrefix(line, "--- FAIL: "+test+" ") || strings.HasPrefix(line, "panic: test") {
			return "FAIL"
		}
		if strings.HasPrefix(line, "--- PASS: "+test+" ") {
			word = "PASS"
		}
	}
	if word == "nothing" {
		h.t.Logf("go test says no word of %s:\n%s", test, out)
	}
	return word
}

// keptBy says whether the engine's own program keeps this test, and how often the plug-in analysed the binary. Unlike host.engine it takes a failing test, or a
// tree that does not build, as an answer.
func (h *host) keptBy(engine, store, test string) (held bool, analysed int) {
	h.t.Helper()
	lines, said, err := h.try("run", engine, store)
	h.analysed = map[string]int{}
	for line := range strings.Lines(said) {
		if rest, ok := strings.CutPrefix(line, "gotests: analysed "); ok {
			name, _, _ := strings.Cut(rest, ":")
			h.analysed[name]++
			analysed++
		}
	}
	for _, line := range lines {
		// Such as "kept      example.com/project TestArea: seen by the engine".
		if words := strings.Fields(line); len(words) > 2 && words[0] == "kept" && words[2] == test+":" {
			return true, analysed
		}
	}
	if err != nil {
		h.t.Logf("the engine: %v\n%s%s", err, strings.Join(lines, "\n"), said)
	}
	return false, analysed
}

func editing(name, from, to string) func(*host) {
	return func(h *host) { h.edit(name, from, to) }
}

// replaced edits a file outside the project.
func replaced(t *testing.T, file, from, to string) {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil || strings.Count(string(data), from) != 1 {
		t.Fatalf("%s does not hold %q once: %v", file, from, err)
	}
	if err := os.WriteFile(file, []byte(strings.Replace(string(data), from, to, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// variable is what env gives this variable last.
func (h *host) variable(name string) (value string) {
	for _, one := range h.env {
		if is, ok := strings.CutPrefix(one, name+"="); ok {
			value = is
		}
	}
	return value
}

func writing(name, text string) func(*host) {
	return func(h *host) { h.write(name, text) }
}

// ---------------------------------------------------------------------------------------------------------------
// What one test leaves in the process for another.

// The first test to ask reads the file, and the second is given what it read. The second depends on the file.
func TestDoubtAFileThatAnotherTestReadForThisOne(t *testing.T) {
	doubt{
		files: map[string]string{
			"words.txt":     "one",
			"words.go":      "package project\n\nimport (\n\t\"os\"\n\t\"sync\"\n)\n\nvar (\n\tonce  sync.Once\n\twords string\n)\n\nfunc Words() string {\n\tonce.Do(load)\n\treturn words\n}\n\nfunc load() {\n\tdata, _ := os.ReadFile(\"words.txt\")\n\twords = string(data)\n}\n",
			"words_test.go": "package project\n\nimport \"testing\"\n\nfunc TestFirst(t *testing.T) { t.Log(Words()) }\n\nfunc TestSecond(t *testing.T) {\n\tif got := Words(); got != \"one\" {\n\t\tt.Fatal(got)\n\t}\n}\n",
		},
		test:   "TestSecond",
		engine: true,
		sees:   editing("words.go", "words = string(data)", "words = \"not \" + string(data)"),
		miss:   writing("words.txt", "two"),
	}.run(t)
}

// The same with a variable of the environment.
func TestDoubtAVariableThatAnotherTestReadForThisOne(t *testing.T) {
	doubt{
		files: map[string]string{
			"words.go":      "package project\n\nimport (\n\t\"os\"\n\t\"sync\"\n)\n\nvar (\n\tonce  sync.Once\n\twords string\n)\n\nfunc Words() string {\n\tonce.Do(load)\n\treturn words\n}\n\nfunc load() { words = os.Getenv(\"READER_WORDS\") }\n",
			"words_test.go": "package project\n\nimport \"testing\"\n\nfunc TestFirst(t *testing.T) { t.Log(Words()) }\n\nfunc TestSecond(t *testing.T) {\n\tif got := Words(); got != \"\" {\n\t\tt.Fatal(got)\n\t}\n}\n",
		},
		test:   "TestSecond",
		engine: true,
		sees:   editing("words.go", "words = os", "words = \"not \" + os"),
		miss:   func(h *host) { h.env = append(h.env, "READER_WORDS=two") },
	}.run(t)
}

// sync.OnceValue keeps its result in a closure and in no variable that anything writes.
func TestDoubtAValueThatSyncOnceValueKeeps(t *testing.T) {
	doubt{
		files: map[string]string{
			"words.go":      "package project\n\nimport \"sync\"\n\nvar words = sync.OnceValue(func() string { return compute() })\n\nfunc compute() string { return \"one\" }\n",
			"words_test.go": "package project\n\nimport \"testing\"\n\nfunc TestFirst(t *testing.T) { t.Log(words()) }\n\nfunc TestSecond(t *testing.T) {\n\tif got := words(); got != \"one\" {\n\t\tt.Fatal(got)\n\t}\n}\n",
		},
		test: "TestSecond",
		sees: editing("words.go", "return compute()", "return \"not \" + compute()"),
		miss: editing("words.go", "return \"one\"", "return \"two\""),
	}.run(t)
}

// A method call on a variable that holds a pointer is not taken for a write of that variable, and one on a
// variable that holds the value is.
func TestDoubtAPointerVariableThatAMethodFills(t *testing.T) {
	doubt{
		files: map[string]string{
			"table.go":      "package project\n\ntype Table struct{ word string }\n\nvar table = &Table{}\n\nfunc (t *Table) Word() string {\n\tif t.word == \"\" {\n\t\tt.word = compute()\n\t}\n\treturn t.word\n}\n\nfunc compute() string { return \"one\" }\n",
			"table_test.go": "package project\n\nimport \"testing\"\n\nfunc TestFirst(t *testing.T) { t.Log(table.Word()) }\n\nfunc TestSecond(t *testing.T) {\n\tif got := table.Word(); got != \"one\" {\n\t\tt.Fatal(got)\n\t}\n}\n",
		},
		test: "TestSecond",
		sees: editing("table.go", "return t.word", "return \"not \" + t.word"),
		miss: editing("table.go", "return \"one\"", "return \"two\""),
	}.run(t)
}

// The control of the test above: the same project with the value in the variable is seen.
func TestDoubtControlAValueVariableThatAMethodFillsIsSeen(t *testing.T) {
	h := only(t, map[string]string{
		"table.go":      "package project\n\ntype Table struct{ word string }\n\nvar table Table\n\nfunc (t *Table) Word() string {\n\tif t.word == \"\" {\n\t\tt.word = compute()\n\t}\n\treturn t.word\n}\n\nfunc compute() string { return \"one\" }\n",
		"table_test.go": "package project\n\nimport \"testing\"\n\nfunc TestFirst(t *testing.T) { t.Log(table.Word()) }\n\nfunc TestSecond(t *testing.T) {\n\tif got := table.Word(); got != \"one\" {\n\t\tt.Fatal(got)\n\t}\n}\n",
	})
	h.settle()
	h.edit("table.go", "return \"one\"", "return \"two\"")
	if ran := h.settle(); ran["TestSecond"] == "" {
		t.Errorf("only %v ran", ran)
	}
}

// A value that a test itself hands to such a variable.
func TestDoubtAValueThatAnotherTestHandsToAPointerVariable(t *testing.T) {
	doubt{
		files: map[string]string{
			"registry.go":      "package project\n\ntype Registry struct{ names []string }\n\nvar registry = &Registry{}\n\nfunc (r *Registry) Add(name string) { r.names = append(r.names, name) }\n\nfunc (r *Registry) Last() string {\n\tif len(r.names) == 0 {\n\t\treturn \"one\"\n\t}\n\treturn r.names[len(r.names)-1]\n}\n",
			"registry_test.go": "package project\n\nimport \"testing\"\n\nfunc TestFirst(t *testing.T) { registry.Add(\"one\") }\n\nfunc TestSecond(t *testing.T) {\n\tif got := registry.Last(); got != \"one\" {\n\t\tt.Fatal(got)\n\t}\n}\n",
		},
		alone: unchangedAlone,
		test:  "TestSecond",
		sees:  editing("registry.go", "return r.names[len(r.names)-1]", "return \"not \" + r.names[len(r.names)-1]"),
		miss:  editing("registry_test.go", "registry.Add(\"one\")", "registry.Add(\"two\")"),
	}.run(t)
}

// The writer takes no value, so what decides is that another test called it.
func TestDoubtASwitchThatAnotherTestTurnsOn(t *testing.T) {
	doubt{
		files: map[string]string{
			"on.go":      "package project\n\nvar on bool\n\nfunc Enable() { on = true }\n\nfunc On() bool { return on }\n",
			"on_test.go": "package project\n\nimport \"testing\"\n\nfunc TestFirst(t *testing.T) { Enable() }\n\nfunc TestSecond(t *testing.T) {\n\tif !On() {\n\t\tt.Fatal(\"it is off\")\n\t}\n}\n",
		},
		alone: failsAlone,
		test:  "TestSecond",
		sees:  editing("on.go", "on = true", "on = false"),
		miss:  editing("on_test.go", "{ Enable() }", "{}"),
	}.run(t)
}

// Nothing wrote the variable when the record was made, and after the edit another test does.
func TestDoubtASwitchThatAnotherTestStartsToTurnOn(t *testing.T) {
	doubt{
		files: map[string]string{
			"on.go":      "package project\n\nvar on bool\n\nfunc Enable() { on = true }\n\nfunc On() bool { return on }\n",
			"on_test.go": "package project\n\nimport \"testing\"\n\nfunc TestFirst(t *testing.T) { t.Log(\"nothing\") }\n\nfunc TestSecond(t *testing.T) {\n\tif On() {\n\t\tt.Fatal(\"it is on\")\n\t}\n}\n",
		},
		alone: unchangedAlone,
		test:  "TestSecond",
		sees:  editing("on.go", "return on", "return !on"),
		miss:  editing("on_test.go", "t.Log(\"nothing\")", "Enable()"),
	}.run(t)
}

// A function in a variable takes a value as a declared function does, and is not said to.
func TestDoubtAValueHandedToAFunctionInAVariable(t *testing.T) {
	doubt{
		files: map[string]string{
			"hook.go":      "package project\n\nvar hook = \"one\"\n\nvar Set = func(to string) { hook = to }\n\nfunc Hook() string { return hook }\n",
			"hook_test.go": "package project\n\nimport \"testing\"\n\nfunc TestFirst(t *testing.T) { Set(\"one\") }\n\nfunc TestSecond(t *testing.T) {\n\tif got := Hook(); got != \"one\" {\n\t\tt.Fatal(got)\n\t}\n}\n",
		},
		alone: unchangedAlone,
		test:  "TestSecond",
		sees:  editing("hook.go", "hook = to }", "hook = \"not \" + to }"),
		miss:  editing("hook_test.go", "Set(\"one\")", "Set(\"two\")"),
	}.run(t)
}

// The environment belongs to the process, and no variable of the project holds it.
func TestDoubtTheEnvironmentThatAnotherTestSets(t *testing.T) {
	doubt{
		files: map[string]string{
			"mode.go":      "package project\n\nimport \"os\"\n\nfunc Setup() { os.Setenv(\"READER_MODE\", \"one\") }\n\nfunc Mode() string { return os.Getenv(\"READER_MODE\") }\n",
			"mode_test.go": "package project\n\nimport \"testing\"\n\nfunc TestFirst(t *testing.T) { Setup() }\n\nfunc TestSecond(t *testing.T) {\n\tif got := Mode(); got != \"one\" {\n\t\tt.Fatal(got)\n\t}\n}\n",
		},
		alone: failsAlone,
		test:  "TestSecond",
		sees:  editing("mode.go", "return os", "return \"not \" + os"),
		miss:  editing("mode.go", "\"one\"", "\"two\""),
	}.run(t)
}

// A variable of the standard library is no variable of the analysis.
func aStateOfTheStandardLibraryThatAnotherTestSets(t *testing.T, rows share) {
	t.Helper()
	doubt{
		files: map[string]string{
			"prefix.go":      "package project\n\nimport \"log\"\n\nfunc Setup() { log.SetPrefix(\"one\") }\n\nfunc Prefix() string { return log.Prefix() }\n",
			"prefix_test.go": "package project\n\nimport \"testing\"\n\nfunc TestFirst(t *testing.T) { Setup() }\n\nfunc TestSecond(t *testing.T) {\n\tif got := Prefix(); got != \"one\" {\n\t\tt.Fatal(got)\n\t}\n}\n",
		},
		alone: failsAlone,
		test:  "TestSecond",
		sees:  editing("prefix.go", "return log", "return \"not \" + log"),
		miss:  editing("prefix.go", "\"one\"", "\"two\""),
	}.runs(t, rows)
}

func TestDoubtAStateOfTheStandardLibraryThatAnotherTestSetsSees(t *testing.T) {
	aStateOfTheStandardLibraryThatAnotherTestSets(t, share{0, 2})
}

func TestDoubtAStateOfTheStandardLibraryThatAnotherTestSetsMisses(t *testing.T) {
	aStateOfTheStandardLibraryThatAnotherTestSets(t, share{1, 2})
}

func TestDoubtTheDirectoryThatAnotherTestChangesTo(t *testing.T) {
	doubt{
		files: map[string]string{
			"a/x.txt":     "one",
			"b/x.txt":     "two",
			"dir.go":      "package project\n\nimport \"os\"\n\nfunc Setup() { os.Chdir(\"a\") }\n\nfunc Text() string {\n\tdata, _ := os.ReadFile(\"x.txt\")\n\treturn string(data)\n}\n",
			"dir_test.go": "package project\n\nimport \"testing\"\n\nfunc TestFirst(t *testing.T) { Setup() }\n\nfunc TestSecond(t *testing.T) {\n\tif got := Text(); got != \"one\" {\n\t\tt.Fatal(got)\n\t}\n}\n",
		},
		alone: failsAlone,
		test:  "TestSecond",
		sees:  writing("a/x.txt", "other"),
		miss:  editing("dir.go", "os.Chdir(\"a\")", "os.Chdir(\"b\")"),
	}.run(t)
}

// A file in the temporary directory of the process is left out of every record, because the process made it. But
// another test of the process did.
func TestDoubtATemporaryFileThatAnotherTestWrites(t *testing.T) {
	doubt{
		files: map[string]string{
			"temp.go":      "package project\n\nimport (\n\t\"os\"\n\t\"path/filepath\"\n)\n\nfunc Path() string { return filepath.Join(os.TempDir(), \"reader-shared.txt\") }\n\nfunc Setup() { os.WriteFile(Path(), []byte(\"one\"), 0o644) }\n\nfunc Text() string {\n\tdata, _ := os.ReadFile(Path())\n\treturn string(data)\n}\n",
			"temp_test.go": "package project\n\nimport \"testing\"\n\nfunc TestFirst(t *testing.T) { Setup() }\n\nfunc TestSecond(t *testing.T) {\n\tif got := Text(); got != \"one\" {\n\t\tt.Fatal(got)\n\t}\n}\n",
		},
		alone: failsAlone,
		test:  "TestSecond",
		sees:  editing("temp.go", "return string(data)", "return \"not \" + string(data)"),
		miss:  editing("temp.go", "[]byte(\"one\")", "[]byte(\"two\")"),
	}.run(t)
}

// A worker runs what it is handed under the label of the test that started it. While that test waits for its
// parallel part it is still open, so what the worker runs for another test is in its record and not in the other's.
// (Where the worker's loop is a literal of the variable's initializer, the hook cannot name its frame and gives all
// that the first test ran to every test, which hides this.)
func TestDoubtAWorkerThatAPausedTestStarted(t *testing.T) {
	doubt{
		files: map[string]string{
			"pool.go":      "package project\n\nimport \"sync\"\n\ntype Pool struct{ jobs chan func() }\n\nvar pool = sync.OnceValue(newPool)\n\nfunc newPool() *Pool {\n\tp := &Pool{jobs: make(chan func())}\n\tgo p.work()\n\treturn p\n}\n\nfunc (p *Pool) work() {\n\tfor job := range p.jobs {\n\t\tjob()\n\t}\n}\n\nfunc (p *Pool) Do(job func()) {\n\tdone := make(chan struct{})\n\tp.jobs <- func() { job(); close(done) }\n\t<-done\n}\n\nfunc Answer() int { return 42 }\n",
			"pool_test.go": "package project\n\nimport \"testing\"\n\nfunc TestFirst(t *testing.T) {\n\tpool().Do(func() {})\n\tt.Parallel()\n}\n\nfunc TestSecond(t *testing.T) {\n\tgot := 0\n\tpool().Do(func() { got = Answer() })\n\tif got != 42 {\n\t\tt.Fatal(got)\n\t}\n}\n",
		},
		test: "TestSecond",
		sees: editing("pool_test.go", "got = Answer()", "got = Answer() + 1"),
		miss: editing("pool.go", "return 42", "return 43"),
	}.run(t)
}

// ---------------------------------------------------------------------------------------------------------------
// One name, more than one run of it in a process.

func TestDoubtTwoPackagesOfABinaryWithATestOfOneName(t *testing.T) {
	doubt{
		files: map[string]string{
			"p.go":          "package project\n\nfunc Inner() int { return 1 }\n\nfunc Outer() int { return 1 }\n",
			"p_test.go":     "package project\n\nimport \"testing\"\n\nfunc TestSame(t *testing.T) {\n\tif Inner() != 1 {\n\t\tt.Fatal(Inner())\n\t}\n}\n",
			"p_out_test.go": "package project_test\n\nimport (\n\t\"testing\"\n\n\t\"example.com/project\"\n)\n\nfunc TestSame(t *testing.T) {\n\tif project.Outer() != 1 {\n\t\tt.Fatal(project.Outer())\n\t}\n}\n",
		},
		test: "TestSame",
		sees: editing("p.go", "Outer() int { return 1", "Outer() int { return 2"),
		miss: editing("p.go", "Inner() int { return 1", "Inner() int { return 2"),
	}.run(t)
}

// A second test of a name that is kept. Its package is in the binary before, since an import more would change the
// order of start-up.
func TestDoubtANewTestOfANameThatIsKept(t *testing.T) {
	doubt{
		files: map[string]string{
			"p.go":          "package project\n\nfunc Inner() int { return 1 }\n",
			"p_test.go":     "package project\n\nimport \"testing\"\n\nfunc TestSame(t *testing.T) {\n\tif Inner() != 1 {\n\t\tt.Fatal(Inner())\n\t}\n}\n",
			"p_out_test.go": "package project_test\n\nimport \"testing\"\n\nfunc TestOutside(t *testing.T) {}\n",
		},
		test: "TestSame",
		sees: editing("p.go", "return 1", "return 2"),
		miss: writing("p_more_test.go", "package project_test\n\nimport \"testing\"\n\nfunc TestSame(t *testing.T) { t.Fatal(\"no\") }\n"),
	}.run(t)
}

// The testing package allows a TestMain to run the tests more than once, "and now there are tests in the wild that
// call m.Run multiple times" (testing.go).
func TestDoubtATestMainThatRunsTheTestsTwice(t *testing.T) {
	doubt{
		files: map[string]string{
			"p.go":      "package project\n\nvar mode string\n\nfunc Alpha() int { return 1 }\n\nfunc Beta() int { return 1 }\n",
			"p_test.go": "package project\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) {\n\tmode = \"alpha\"\n\tcode := m.Run()\n\tmode = \"beta\"\n\tcode |= m.Run()\n\tos.Exit(code)\n}\n\nfunc TestModes(t *testing.T) {\n\tif mode == \"alpha\" && Alpha() != 1 || mode == \"beta\" && Beta() != 1 {\n\t\tt.Fatal(mode)\n\t}\n}\n",
		},
		test: "TestModes",
		sees: editing("p.go", "Beta() int { return 1", "Beta() int { return 2"),
		miss: editing("p.go", "Alpha() int { return 1", "Alpha() int { return 2"),
	}.run(t)
}

// ---------------------------------------------------------------------------------------------------------------
// What a declaration's answer leaves out, and a declaration that no record can name.

// A TestMain needs no os.Exit since Go 1.15, so a new one need not bring an import that would change the order of start-up.
// Nor does the variable here have a first value, because that order lists those that have one and that TestMain reaches.
func TestDoubtANewTestMain(t *testing.T) {
	doubt{
		files: map[string]string{
			"p.go":      "package project\n\nvar mode string\n\nfunc Mode() string { return mode }\n",
			"p_test.go": "package project\n\nimport \"testing\"\n\nfunc TestMode(t *testing.T) {\n\tif Mode() != \"\" {\n\t\tt.Fatal(Mode())\n\t}\n}\n",
		},
		test: "TestMode",
		sees: writing("init_test.go", "package project\n\nfunc init() { mode = \"two\" }\n"),
		miss: writing("main_test.go", "package project\n\nimport \"testing\"\n\nfunc TestMain(m *testing.M) {\n\tmode = \"two\"\n\tm.Run()\n}\n"),
	}.run(t)
}

// The answer of a type leaves out the variables that it mentions, and an array can take its length from one.
func TestDoubtATypeWhoseLengthIsThatOfAVariable(t *testing.T) {
	doubt{
		files: map[string]string{
			"p.go":      "package project\n\nvar names = [...]string{\"a\", \"b\"}\n\ntype Set [len(names)]bool\n\nfunc Size() int { return len(Set{}) }\n",
			"p_test.go": "package project\n\nimport \"testing\"\n\nfunc TestSize(t *testing.T) {\n\tif Size() != 2 {\n\t\tt.Fatal(Size())\n\t}\n}\n",
		},
		test: "TestSize",
		sees: editing("p.go", "[len(names)]bool", "[len(names) + 1]bool"),
		miss: editing("p.go", "\"a\", \"b\"", "\"a\", \"b\", \"c\""),
	}.run(t)
}

// A function with no mark is named only on the line of its package, and a process with no test writes that line only
// for a package of which it marked something.
func TestDoubtAnExampleThatRunsAFunctionWithNoMark(t *testing.T) {
	doubt{
		files: map[string]string{
			"p.go":         "package project\n",
			"fast/fast.go": "package fast\n\n//go:nosplit\nfunc Answer() int { return 42 }\n",
			"p_test.go":    "package project\n\nimport (\n\t\"fmt\"\n\n\t\"example.com/project/fast\"\n)\n\nfunc ExampleAnswer() {\n\tfmt.Println(fast.Answer())\n\t// Output: 42\n}\n",
		},
		test: "ExampleAnswer",
		sees: editing("p_test.go", "Output: 42", "Output: 43"),
		miss: editing("fast/fast.go", "return 42", "return 43"),
	}.run(t)
}

// ---------------------------------------------------------------------------------------------------------------
// What a process looked at.

// proxy makes a directory that serves one version of a module, and points the go command of h at it.
func (h *host) proxy(path, version string, files map[string]string) {
	h.t.Helper()
	dir := h.t.TempDir()
	at := filepath.Join(dir, filepath.FromSlash(path), "@v")
	if err := os.MkdirAll(at, 0o755); err != nil {
		h.t.Fatal(err)
	}
	var packed bytes.Buffer
	z := zip.NewWriter(&packed)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		w, err := z.Create(path + "@" + version + "/" + name)
		if err != nil {
			h.t.Fatal(err)
		}
		if _, err := w.Write([]byte(files[name])); err != nil {
			h.t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		h.t.Fatal(err)
	}
	for name, data := range map[string]string{
		"list": version + "\n", version + ".info": fmt.Sprintf("{\"Version\":%q}", version), version + ".mod": files["go.mod"], version + ".zip": packed.String(),
	} {
		if err := os.WriteFile(filepath.Join(at, name), []byte(data), 0o644); err != nil {
			h.t.Fatal(err)
		}
	}
	h.env = append(h.env, "GOPROXY=file://"+dir, "GOSUMDB=off", "GOFLAGS=-mod=mod -modcacherw", "GOWORK=off", "GOMODCACHE="+h.t.TempDir())
}

// Go starts the packages of a binary in the order of their names where their imports allow it, so a module such as
// github.com/… starts before the hook.
// A function without a body can hold no mark, so nothing says which test called it.
func TestDoubtAnotherFunctionOfTheRuntimeBehindAName(t *testing.T) {
	doubt{
		files: map[string]string{
			"p.go": "package project\n\nimport \"unsafe\"\n\n//go:linkname label runtime/pprof.runtime_getProfLabel\nfunc label() unsafe.Pointer\n\n//go:linkname put runtime/pprof.runtime_setProfLabel\nfunc put(unsafe.Pointer)\n\nfunc want() string { return \"yes no\" }\n",
			"p_test.go": `package project

import (
	"context"
	"runtime/pprof"
	"testing"
)

func TestLabel(t *testing.T) {
	pprof.Do(context.Background(), pprof.Labels("of", "the test"), func(context.Context) {
		mine := label()
		put(nil)
		after := label()
		put(mine)
		got := map[bool]string{true: "yes", false: "no"}
		if got := got[mine != nil] + " " + got[after != nil]; got != want() {
			t.Error(got)
		}
	})
}
`,
		},
		test: "TestLabel",
		sees: editing("p.go", `"yes no"`, `"no no"`),
		miss: editing("p.go", "put runtime/pprof.runtime_setProfLabel", "put runtime/pprof.runtime_getProfLabel"),
	}.run(t)
}

// Three functions of the runtime are known. With a fourth one nobody knows what a test can ask, so none is kept.
func TestAFourthFunctionOfTheRuntimeBehindANameKeepsNoTest(t *testing.T) {
	h := only(t, map[string]string{
		"p.go":      "package project\n\nimport \"unsafe\"\n\n//go:linkname label runtime/pprof.runtime_getProfLabel\nfunc label() unsafe.Pointer\n\n//go:linkname put runtime/pprof.runtime_setProfLabel\nfunc put(unsafe.Pointer)\n\ntype stack struct{ of []uintptr }\n\n//go:linkname stacks runtime.pprof_goroutineProfileWithLabels\nfunc stacks(p []stack, labels []unsafe.Pointer) (n int, ok bool)\n",
		"p_test.go": "package project\n\nimport \"testing\"\n\nfunc TestLabel(t *testing.T) { put(label()) }\n",
	})
	engine, store := program(t), t.TempDir()
	held := false
	for range 6 {
		if held, _ = h.keptBy(engine, store, "TestLabel"); held {
			break
		}
	}
	if !held {
		t.Fatal("with the three known ones the test is never kept")
	}
	h.write("fourth.go", "package project\n\nimport _ \"unsafe\"\n\n//go:linkname now runtime.nanotime\nfunc now() int64\n")
	for range 2 {
		lines, said, err := h.try("run", engine, store)
		if err != nil || !strings.HasPrefix(lines[0], "ran ") || !strings.Contains(said, "joins declarations by //go:linkname in fourth.go") {
			t.Errorf("with a fourth one: %v\n%s\n%s", err, strings.Join(lines, "\n"), said)
		}
	}
}

func TestDoubtAVariableThatAModuleReadsAsItStarts(t *testing.T) {
	doubt{
		files: map[string]string{
			"p_test.go": "package project\n\nimport (\n\t\"os\"\n\t\"testing\"\n\n\t\"example.com/early\"\n)\n\nfunc TestColor(t *testing.T) {\n\tif early.Color != \"\" || os.Getenv(\"READER_LATE\") != \"\" {\n\t\tt.Fatal(early.Color)\n\t}\n}\n",
		},
		make: func(h *host) {
			h.proxy("example.com/early", "v1.0.0", map[string]string{
				"go.mod":   "module example.com/early\n\ngo 1.24\n",
				"early.go": "package early\n\nimport \"os\"\n\nvar Color = os.Getenv(\"READER_EARLY\")\n",
			})
			h.write("go.mod", module+"\nrequire example.com/early v1.0.0\n")
		},
		test:   "TestColor",
		engine: true,
		sees:   func(h *host) { h.env = append(h.env, "READER_LATE=red") },
		miss:   func(h *host) { h.env = append(h.env, "READER_EARLY=red") },
	}.run(t)
}

func (h *host) remove(name string) {
	h.t.Helper()
	if err := os.Remove(filepath.Join(h.root, name)); err != nil {
		h.t.Fatal(err)
	}
}

// os.Lstat looks at the link, and the record names the file behind it.
func TestDoubtALinkThatBecomesAFile(t *testing.T) {
	doubt{
		files: map[string]string{
			"target.txt": "x",
			"p_test.go":  "package project\n\nimport (\n\t\"io/fs\"\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestIsALink(t *testing.T) {\n\tinfo, err := os.Lstat(\"link.txt\")\n\tif err != nil || info.Mode()&fs.ModeSymlink == 0 {\n\t\tt.Fatal(info, err)\n\t}\n}\n",
		},
		make: func(h *host) {
			if err := os.Symlink("target.txt", filepath.Join(h.root, "link.txt")); err != nil {
				h.t.Fatal(err)
			}
		},
		test:   "TestIsALink",
		engine: true,
		sees:   func(h *host) { h.remove("link.txt") },
		miss: func(h *host) {
			h.remove("link.txt")
			h.write("link.txt", "x")
		},
	}.run(t)
}

// ---------------------------------------------------------------------------------------------------------------
// What stands behind an analysis.

// A pattern of //go:embed looks in directories in which it has found nothing yet.
func TestDoubtAFileThatAnEmbedPatternFindsInAnotherDirectory(t *testing.T) {
	doubt{
		files: map[string]string{
			"data/a/x.txt":  "a",
			"data/b/README": "b",
			"p.go":          "package project\n\nimport \"embed\"\n\n//go:embed data/*/x.txt\nvar files embed.FS\n",
			"p_test.go":     "package project\n\nimport (\n\t\"io/fs\"\n\t\"testing\"\n)\n\nfunc TestFiles(t *testing.T) {\n\tif found, _ := fs.Glob(files, \"data/*/x.txt\"); len(found) != 1 {\n\t\tt.Fatal(found)\n\t}\n}\n",
		},
		test:   "TestFiles",
		engine: true,
		sees:   writing("data/c/x.txt", "c"),
		miss:   writing("data/b/x.txt", "b"),
	}.run(t)
}

// A go.mod in a directory with no package of its own takes the packages below it out of the module.
func TestDoubtAModuleThatBeginsBetweenAPackageAndItsRoot(t *testing.T) {
	doubt{
		files: map[string]string{
			"inner/deep/deep.go": "package deep\n\nfunc Answer() int { return 42 }\n",
			"p_test.go":          "package project\n\nimport (\n\t\"testing\"\n\n\t\"example.com/project/inner/deep\"\n)\n\nfunc TestAnswer(t *testing.T) { t.Log(deep.Answer()) }\n",
		},
		test:   "TestAnswer",
		engine: true,
		sees:   writing("inner/deep/go.mod", "module example.com/project/inner/deep\n\ngo 1.24\n"),
		miss:   writing("inner/go.mod", "module example.com/project/inner\n\ngo 1.24\n"),
	}.run(t)
}

// The version of a module, and of Go, says what is in it for as long as nobody edits it where it lies. go test sees such an edit.
// The go command does not look at a header in another directory than the package's, so it builds the package anew only where its cache
// does not have it.
func TestDoubtAHeaderOfAModuleThatSomebodyEditedInTheCache(t *testing.T) {
	needsCompiler(t)
	doubt{
		files: foreign,
		env:   []string{"CGO_ENABLED=1"},
		make: func(h *host) {
			h.env = append(h.env, "GOCACHE="+ownCache(h.t))
			h.proxy("example.com/foreign", "v1.0.0", map[string]string{
				"go.mod": "module example.com/foreign\n\ngo 1.24\n", "c/include/count.h": "#define COUNT 2\n",
				"foreign.go": "package foreign\n\n/*\n#cgo CFLAGS: -I${SRCDIR}/c/include\n#include <count.h>\nstatic int count(void) { return COUNT; }\n*/\nimport \"C\"\n\nfunc Count() int { return int(C.count()) }\n",
			})
			h.write("go.mod", module+"\nrequire example.com/foreign v1.0.0\n")
			h.goTest("TestForeign")
		},
		test: "TestForeign",
		sees: func(h *host) { h.edit("p_test.go", "want = 2", "want = 3") },
		miss: func(h *host) {
			file := filepath.Join(h.variable("GOMODCACHE"), "example.com/foreign@v1.0.0/c/include/count.h")
			if err := os.Chmod(file, 0o644); err != nil {
				h.t.Fatal(err)
			}
			replaced(h.t, file, "COUNT 2", "COUNT 1")
			asNew(h.t, h.variable("GOCACHE"))
		},
	}.run(t)
}

func TestDoubtAModuleThatSomebodyEditedInTheCache(t *testing.T) {
	doubt{
		files: map[string]string{
			"go.mod":    module + "\nrequire example.com/other v1.0.0\n",
			"p_test.go": "package project\n\nimport (\n\t\"testing\"\n\n\t\"example.com/other\"\n)\n\nfunc TestAnswer(t *testing.T) {\n\tif other.Answer() != 42 {\n\t\tt.Fatal()\n\t}\n}\n",
		},
		make: func(h *host) {
			h.proxy("example.com/other", "v1.0.0", map[string]string{
				"go.mod": "module example.com/other\n\ngo 1.24\n", "other.go": "package other\n\nfunc Answer() int { return 42 }\n",
			})
			h.goTest("TestAnswer")
		},
		test: "TestAnswer",
		sees: editing("p_test.go", "42", "43"),
		miss: func(h *host) {
			file := filepath.Join(h.variable("GOMODCACHE"), "example.com/other@v1.0.0/other.go")
			// The go command leaves no file there that its owner may write.
			if err := os.Chmod(file, 0o644); err != nil {
				h.t.Fatal(err)
			}
			replaced(h.t, file, "42", "43")
		},
	}.run(t)
}

// The go command compares it with go.sum, and then no test of the module runs any more.
func TestDoubtAGoModOfAModuleThatSomebodyEditedInTheCache(t *testing.T) {
	doubt{
		files: map[string]string{
			"go.mod":    module + "\nrequire example.com/other v1.0.0\n",
			"p_test.go": "package project\n\nimport (\n\t\"testing\"\n\n\t\"example.com/other\"\n)\n\nfunc TestAnswer(t *testing.T) {\n\tif other.Answer() != 42 {\n\t\tt.Fatal()\n\t}\n}\n",
		},
		make: func(h *host) {
			h.proxy("example.com/other", "v1.0.0", map[string]string{
				"go.mod": "module example.com/other\n\ngo 1.24\n", "other.go": "package other\n\nfunc Answer() int { return 42 }\n",
			})
			h.goTest("TestAnswer")
		},
		test: "TestAnswer",
		sees: editing("p_test.go", "42", "43"),
		miss: func(h *host) {
			file := filepath.Join(h.variable("GOMODCACHE"), "cache/download/example.com/other/@v/v1.0.0.mod")
			if err := os.Chmod(file, 0o644); err != nil {
				h.t.Fatal(err)
			}
			replaced(h.t, file, "go 1.24", "go 1.23")
		},
	}.run(t)
}

func TestDoubtAFileOfGosOwnTreeThatSomebodyEdited(t *testing.T) {
	doubt{
		files: map[string]string{
			"p_test.go": "package project\n\nimport (\n\t\"container/list\"\n\t\"testing\"\n)\n\nfunc TestLen(t *testing.T) {\n\tif list.New().Len() != 0 {\n\t\tt.Fatal()\n\t}\n}\n",
		},
		make: func(h *host) {
			out, err := exec.Command("go", "env", "GOROOT").Output()
			if err != nil {
				h.t.Fatal(err)
			}
			goroot, own := strings.TrimSpace(string(out)), h.t.TempDir()
			for _, name := range []string{"bin", "pkg", "src"} {
				if err := os.CopyFS(filepath.Join(own, name), os.DirFS(filepath.Join(goroot, name))); err != nil {
					h.t.Fatal(err)
				}
			}
			for _, name := range []string{"VERSION", "go.env"} {
				copied(h.t, filepath.Join(goroot, name), filepath.Join(own, name), "")
			}
			h.env = append(h.env, "GOROOT="+own, "PATH="+filepath.Join(own, "bin")+":"+os.Getenv("PATH"))
		},
		test: "TestLen",
		sees: editing("p_test.go", "!= 0", "!= 1"),
		miss: func(h *host) {
			replaced(h.t, filepath.Join(h.variable("GOROOT"), "src/container/list/list.go"), "return l.len", "return l.len + 1")
		},
	}.run(t)
}

// Once there is a vendor directory the go command takes each module from it, whatever is in it.
func TestDoubtAVendorDirectoryThatComesToBe(t *testing.T) {
	doubt{
		files: map[string]string{
			"go.mod":         module + "\nrequire example.com/other v1.0.0\n\nreplace example.com/other => ./other\n",
			"other/go.mod":   "module example.com/other\n\ngo 1.24\n",
			"other/other.go": "package other\n\nfunc Answer() int { return 42 }\n",
			"p_test.go":      "package project\n\nimport (\n\t\"testing\"\n\n\t\"example.com/other\"\n)\n\nfunc TestAnswer(t *testing.T) { t.Log(other.Answer()) }\n",
		},
		test:   "TestAnswer",
		engine: true,
		sees:   writing("vendor/modules.txt", "# nothing\n"),
		miss:   writing("vendor/README", "nothing\n"),
	}.run(t)
}

// go test does not compile the test files of a package that a test only imports, and yet it builds nothing where it can't take one of them in.
// So an edit there can take the result of the importer away, and no other edit there may start it.
func TestDoubtATestFileOfAnImportedPackage(t *testing.T) {
	const test, file, fine = "TestAnswer", "inner/deep/deep_test.go", "package deep\n\nimport \"testing\"\n\nfunc TestDeep(t *testing.T) { t.Log(Answer()) }\n"
	engine, store := program(t), t.TempDir()
	h := only(t, map[string]string{
		"inner/deep/deep.go": "package deep\n\nfunc Answer() int { return 42 }\n",
		file:                 fine,
		"p_test.go":          "package project\n\nimport (\n\t\"testing\"\n\n\t\"example.com/project/inner/deep\"\n)\n\nfunc TestAnswer(t *testing.T) { t.Log(deep.Answer()) }\n",
	})
	settled := func(t *testing.T, when string) {
		t.Helper()
		for range 6 {
			if held, analysed := h.keptBy(engine, store, test); held && analysed == 0 {
				return
			}
		}
		t.Fatalf("%s %s is never kept without an analysis", when, test)
	}
	settled(t, "with no edit")
	// deep has a test binary too, and an edit of its own test starts the analysis of that one.
	const refused, kept, unasked = "go refuses it", "kept", "kept without an analysis"
	for _, edit := range []struct{ name, want, file, text string }{
		{"empty", refused, file, ""},
		{"no Go", refused, file, "hello\n"},
		{"of another package", refused, file, "package other\n"},
		{"with an import that does not end", refused, file, "package deep\n\nimport \"\n"},
		{"with a constraint that does not end", refused, file, "//go:build (\n\n" + fine},
		{"with code of C", refused, file, "package deep\n\nimport \"C\"\n"},
		{"with an import that no package can have", refused, file, "package deep\n\nimport \"a b\"\n"},
		{"new and of another package", refused, "inner/deep/new_test.go", "package other\n"},
		{"with another body", unasked, file, strings.Replace(fine, "Answer()", "1", 1)},
		{"with a body that is no Go", unasked, file, strings.Replace(fine, "TestDeep(", "{", 1)},
		{"with an import that is not there", unasked, file, strings.Replace(fine, "import ", "import _ \"example.com/none\"\nimport ", 1)},
		{"with a pattern to embed that does not end", unasked, file, "package deep\n\nimport _ \"embed\"\n\n//go:embed \"x\nvar x string\n"},
		{"with a comment at its top", unasked, file, "// Words.\n\n" + fine},
		{"left out by a constraint", kept, file, "//go:build never\n\n" + fine},
		{"new", kept, "inner/deep/new_test.go", strings.Replace(fine, "TestDeep", "TestNew", 1)},
		{"gone", kept, file, "gone"},
	} {
		t.Run(edit.name, func(t *testing.T) {
			h.t = t
			if edit.text == "gone" {
				h.remove(edit.file)
			} else {
				h.write(edit.file, edit.text)
			}
			held, _ := h.keptBy(engine, store, test)
			analysed := h.analysed["example.com/project"]
			now := h.goTest(test)
			if (now == "PASS") != (edit.want != refused) {
				t.Fatalf("go test says %s of the importer, so this edit does not show what it is here for", now)
			}
			switch {
			case held && edit.want == refused:
				t.Errorf("WRONG KEEP: go test said PASS of %s before the edit and says %s now", test, now)
			case !held && edit.want != refused:
				t.Errorf("%s ran again for an edit that is nothing to it", test)
			case analysed > 0 && edit.want == unasked:
				t.Errorf("%d analyses for an edit that is nothing to the importer", analysed)
			case analysed == 0 && edit.want == kept:
				t.Error("no analysis of the importer, so nobody counts them here")
			}
			if edit.file != file {
				h.remove(edit.file)
			}
			h.write(file, fine)
			settled(t, "once the edit is taken back")
		})
	}
}

// The toolchain line of go.mod says which Go builds the test, and the analysis asks the one that is installed
// (golist.go sets GOTOOLCHAIN=local). The script stands for that other Go: it is this one with one more build tag, as a
// newer release has other code in the standard library.
func TestDoubtTheToolchainLineOfTheModule(t *testing.T) {
	doubt{
		files: map[string]string{
			"p.go":      "package project\n\nvar version = \"one\"\n\nfunc Version() string { return version }\n",
			"new.go":    "//go:build reader_newgo\n\npackage project\n\nfunc init() { version = \"two\" }\n",
			"p_test.go": "package project\n\nimport \"testing\"\n\nfunc TestVersion(t *testing.T) {\n\tif Version() != \"one\" {\n\t\tt.Fatal(Version())\n\t}\n}\n",
		},
		make: func(h *host) {
			anotherGo(h, "-tags=reader_newgo")
		},
		test: "TestVersion",
		sees: editing("p.go", "\"one\"", "\"two\""),
		miss: editing("go.mod", "go 1.24\n", "go 1.24\n\ntoolchain go1.99.0\n"),
	}.run(t)
}

// ---------------------------------------------------------------------------------------------------------------
// How a test ended.

// green settles until nothing fails, and says what a plain go test makes of the same tree.
func (h *host) green(test string) (rounds int, now string) {
	h.t.Helper()
	for rounds = 1; rounds < 5; rounds++ {
		h.settle()
		if !slices.ContainsFunc(slices.Collect(maps.Values(h.records)), func(k kept) bool { return k.ended != "done" }) {
			return rounds, h.goTest(test)
		}
	}
	return 0, h.goTest(test)
}

// Of two results under one name the last counts. The process then ends with 1, which is laid to another test.
func TestDoubtAFailureUnderANameThatAlsoPasses(t *testing.T) {
	files := map[string]string{
		"p.go":          "package project\n",
		"p_test.go":     "package project\n\nimport \"testing\"\n\nfunc TestSame(t *testing.T) { t.Fatal(\"no\") }\n\nfunc TestOther(t *testing.T) { t.Fatal(\"not yet\") }\n",
		"p_out_test.go": "package project_test\n\nimport \"testing\"\n\nfunc TestSame(t *testing.T) {}\n",
	}
	t.Run("sees", func(t *testing.T) {
		h := only(t, files)
		h.edit("p_test.go", "t.Fatal(\"not yet\")", "")
		if rounds, _ := h.green("TestSame"); rounds != 0 {
			t.Errorf("a failing test is green after %d rounds", rounds)
		}
	})
	t.Run("misses", func(t *testing.T) {
		h := only(t, files)
		h.settle()
		h.edit("p_test.go", "t.Fatal(\"not yet\")", "")
		if rounds, now := h.green("TestSame"); rounds != 0 && now != "PASS" {
			t.Errorf("WRONG KEEP: every record says done after %d more rounds, and go test says %s of TestSame: %+v", rounds, now, h.records["example.com/project TestSame"].ended)
		}
	})
}

// TestMain judges the process after its tests, and what it says is lost where some other test failed as well.
func TestDoubtWhatTestMainSaysAfterTheTests(t *testing.T) {
	files := map[string]string{
		"p.go":      "package project\n",
		"p_test.go": "package project\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nvar leaks int\n\nfunc TestMain(m *testing.M) {\n\tcode := m.Run()\n\tif code == 0 && leaks > 0 {\n\t\tcode = 1\n\t}\n\tos.Exit(code)\n}\n\nfunc TestLeaks(t *testing.T) { leaks++ }\n\nfunc TestOther(t *testing.T) { t.Fatal(\"not yet\") }\n",
	}
	goTest := func(h *host) error {
		cmd := exec.Command("go", "test", "-count=1", ".")
		cmd.Dir, cmd.Env = h.root, h.environ()
		return cmd.Run()
	}
	t.Run("sees", func(t *testing.T) {
		h := only(t, files)
		h.edit("p_test.go", "t.Fatal(\"not yet\")", "")
		if rounds, _ := h.green("TestLeaks"); rounds != 0 {
			t.Errorf("a package that go test fails is green after %d rounds", rounds)
		}
	})
	t.Run("misses", func(t *testing.T) {
		h := only(t, files)
		h.settle()
		h.edit("p_test.go", "t.Fatal(\"not yet\")", "")
		rounds, _ := h.green("TestLeaks")
		if err := goTest(h); rounds != 0 && err != nil {
			t.Errorf("WRONG KEEP: every record says done after %d more rounds, and go test ends with %v", rounds, err)
		}
	})
}

// Where tests share a process, an end with an error says nothing of the tests that passed.
func TestAPassInAProcessThatEndedWithAnErrorIsNotKept(t *testing.T) {
	h := only(t, map[string]string{
		"p.go":      "package project\n",
		"p_test.go": "package project\n\nimport \"testing\"\n\nfunc TestPasses(t *testing.T) {}\n\nfunc TestFails(t *testing.T) { t.Fatal(\"no\") }\n",
	})
	h.args = append(h.args, "-together")
	if ran := h.settle(); ran["TestPasses"] != "done" || ran["TestFails"] != "failed" {
		t.Fatalf("the first run says %v", ran)
	}
	if why := h.records["example.com/project TestPasses"].why; why == "" {
		t.Error("the record of the test that passed is complete")
	}
}

// In a shared process the end with an error is the end of all its tests, so it cannot say which name failed.
func TestAFailureStaysUnderANameThatPassesLaterInASharedProcess(t *testing.T) {
	h := only(t, map[string]string{
		"p.go":          "package project\n",
		"p_test.go":     "package project\n\nimport \"testing\"\n\nfunc TestSame(t *testing.T) { t.Fatal(\"no\") }\n\nfunc TestOther(t *testing.T) { t.Fatal(\"no\") }\n",
		"p_out_test.go": "package project_test\n\nimport \"testing\"\n\nfunc TestSame(t *testing.T) {}\n",
	})
	h.args = append(h.args, "-together")
	if ran := h.settle(); ran["TestSame"] != "failed" || ran["TestOther"] != "failed" {
		t.Errorf("the run says %v", ran)
	}
}

// ---------------------------------------------------------------------------------------------------------------
// What held. Each edit changes what one test sees, by a way that its own source does not show.

func doubtTheseEditsAreSeen(t *testing.T, rows share) {
	t.Helper()
	h := only(t, map[string]string{
		"kit/kit.go": "package kit\n\ntype Color int\n\nconst (\n\tRed Color = iota\n\tGreen\n\tBlue\n)\n\ntype Base struct{ n int }\n\ntype Box struct {\n\tBase\n\tLabel string `json:\"label\"`\n}\n\nfunc New() any { return Box{Label: \"x\"} }\n\n" +
			"type Inner struct{ A int32 }\n\ntype Outer struct{ In Inner }\n\nvar Limit = 1\n\nvar Twice = Limit * 2\n\nvar Table = map[string]int{\"a\": 1}\n\nvar Start = \"one\"\n\nvar Ptr = &Start\n\ntype Alias = Inner\n\nfunc Zero[T any]() (z T) { return z }\n\nconst Untyped = 7\n\n" +
			"func (b Base) Name() string { return \"base\" }\n\nfunc helper() string { return \"helper\" }\n\nvar Fn = helper\n\nfunc Done() string { return \"done\" }\n\nvar Order []string\n",
		"aa/aa.go": "package aa\n\nimport \"example.com/project/kit\"\n\nfunc init() { kit.Order = append(kit.Order, \"aa\") }\n",
		"bb/bb.go": "package bb\n\nimport \"example.com/project/kit\"\n\nfunc init() { kit.Order = append(kit.Order, \"bb\") }\n",
		"p.go":     "package project\n\nimport (\n\t_ \"example.com/project/aa\"\n\t_ \"example.com/project/bb\"\n)\n",
		"p_test.go": "package project\n\nimport (\n\t\"encoding/json\"\n\t\"fmt\"\n\t\"html/template\"\n\t\"io\"\n\t\"os\"\n\t\"testing\"\n\t\"unsafe\"\n\n\t\"example.com/project/kit\"\n)\n\n" +
			"func TestIota(t *testing.T) { t.Log(kit.Blue) }\n\nfunc TestStringer(t *testing.T) { t.Log(fmt.Sprint(kit.New())) }\n\nfunc TestTag(t *testing.T) { out, _ := json.Marshal(kit.New()); t.Log(string(out)) }\n\nfunc TestConstType(t *testing.T) { t.Logf(\"%T\", kit.Untyped) }\n\n" +
			"func TestSize(t *testing.T) { t.Log(unsafe.Sizeof(kit.Outer{})) }\n\nfunc TestAlias(t *testing.T) { t.Logf(\"%T\", kit.Alias{}) }\n\nfunc TestTwice(t *testing.T) { t.Log(kit.Twice) }\n\nfunc TestPointer(t *testing.T) { t.Log(*kit.Ptr) }\n\nfunc TestTable(t *testing.T) { t.Log(kit.Table[\"a\"]) }\n\n" +
			"func TestGeneric(t *testing.T) { t.Log(kit.Zero[kit.Outer]()) }\n\nfunc TestMethodValue(t *testing.T) { f := kit.Box{}.Name; t.Log(f()) }\n\nfunc TestTemplate(t *testing.T) { template.Must(template.New(\"\").Parse(\"{{.Name}}\")).Execute(io.Discard, kit.New()) }\n\nfunc TestFunctionVariable(t *testing.T) { t.Log(kit.Fn()) }\n\n" +
			"func TestCleanup(t *testing.T) { t.Cleanup(func() { kit.Done() }) }\n\nfunc TestOrder(t *testing.T) { t.Log(kit.Order) }\n\nfunc TestUniverse(t *testing.T) { t.Log(len(\"ab\")) }\n\nfunc TestPanic(t *testing.T) { defer func() { t.Log(recover() == nil) }(); panic(nil) }\n\n" +
			"func TestOwnSource(t *testing.T) { data, _ := os.ReadFile(\"kit/kit.go\"); t.Log(len(data)) }\n\nfunc FuzzSeeds(f *testing.F) { f.Fuzz(func(t *testing.T, n int) {}) }\n",
		"out_test.go": "package project_test\n\nimport (\n\t_ \"embed\"\n\t\"testing\"\n)\n\n//go:embed words.txt\nvar words string\n\nfunc TestEmbedded(t *testing.T) { t.Log(words) }\n",
		"words.txt":   "one",
	})
	engine, store := program(t), t.TempDir()
	settled := func(test string) bool {
		for range 6 {
			if held, analysed := h.keptBy(engine, store, test); held && analysed == 0 {
				return true
			}
		}
		return false
	}
	for row, one := range []struct {
		what, test string
		edit       func(*host)
	}{
		{"iota", "TestIota", editing("kit/kit.go", "= iota\n", "= iota + 1\n")},
		{"a promoted String method", "TestStringer", writing("kit/string.go", "package kit\n\nfunc (Base) String() string { return \"base\" }\n")},
		{"a struct tag", "TestTag", editing("kit/kit.go", "json:\"label\"", "json:\"name\"")},
		{"the type of a constant", "TestConstType", editing("kit/kit.go", "const Untyped = 7", "const Untyped int64 = 7")},
		{"a field two types down", "TestSize", editing("kit/kit.go", "A int32", "A int64")},
		{"what an alias names", "TestAlias", editing("kit/kit.go", "type Alias = Inner", "type Alias = Base")},
		{"a variable behind a variable", "TestTwice", editing("kit/kit.go", "var Limit = 1", "var Limit = 2")},
		{"a variable behind a pointer", "TestPointer", editing("kit/kit.go", "var Start = \"one\"", "var Start = \"two\"")},
		{"an entry of a map", "TestTable", editing("kit/kit.go", "{\"a\": 1}", "{\"a\": 2}")},
		{"a type argument", "TestGeneric", editing("kit/kit.go", "A int64", "A int16")},
		{"a promoted method that is a value", "TestMethodValue", editing("kit/kit.go", "return \"base\"", "return \"other\"")},
		{"a method that a template names", "TestTemplate", editing("kit/kit.go", "return \"other\"", "return \"third\"")},
		{"a function in a variable", "TestFunctionVariable", editing("kit/kit.go", "return \"helper\"", "return \"other\"")},
		{"what a cleanup runs", "TestCleanup", editing("kit/kit.go", "return \"done\"", "return \"over\"")},
		{"the order of start-up", "TestOrder", editing("aa/aa.go", "import \"example.com/project/kit\"", "import (\n\t_ \"example.com/project/bb\"\n\t\"example.com/project/kit\"\n)")},
		{"a name of the language", "TestUniverse", writing("len.go", "package project\n\nfunc len(x any) int { return 99 }\n")},
		{"a debug setting", "TestPanic", writing("debug_test.go", "//go:debug panicnil=1\n\npackage project\n")},
		{"a comment in a source that a test reads", "TestOwnSource", editing("kit/kit.go", "package kit\n", "package kit\n\n// A comment.\n")},
		{"a first seed of a fuzz target", "FuzzSeeds", writing("testdata/fuzz/FuzzSeeds/five", "go test fuzz v1\nint(5)\n")},
		{"another seed", "FuzzSeeds", writing("testdata/fuzz/FuzzSeeds/six", "go test fuzz v1\nint(6)\n")},
		{"an embedded file of the external test package", "TestEmbedded", writing("words.txt", "two")},
	} {
		if !rows.has(row) {
			one.edit(h) // Later ones edit what it left.
			continue
		}
		if !settled(one.test) {
			t.Errorf("before the edit to %s %s is never kept", one.what, one.test)
			continue
		}
		one.edit(h)
		if held, _ := h.keptBy(engine, store, one.test); held {
			t.Errorf("WRONG KEEP: %s is kept after an edit to %s", one.test, one.what)
		}
	}
}

func TestDoubtTheseEditsAreSeenFirst(t *testing.T) {
	doubtTheseEditsAreSeen(t, share{0, 5})
}

func TestDoubtTheseEditsAreSeenSecond(t *testing.T) {
	doubtTheseEditsAreSeen(t, share{1, 5})
}

func TestDoubtTheseEditsAreSeenThird(t *testing.T) {
	doubtTheseEditsAreSeen(t, share{2, 5})
}

func TestDoubtTheseEditsAreSeenFourth(t *testing.T) {
	doubtTheseEditsAreSeen(t, share{3, 5})
}

func TestDoubtTheseEditsAreSeenFifth(t *testing.T) {
	doubtTheseEditsAreSeen(t, share{4, 5})
}

// The standard library keeps what it read for the life of a process too, and there no variable of the project shows it.
func TestDoubtAVariableThatTheStandardLibraryReadsOnce(t *testing.T) {
	doubt{
		files: map[string]string{
			"proxy.go":      "package project\n\nimport \"net/http\"\n\nfunc Proxy() string {\n\tr, _ := http.NewRequest(\"GET\", \"http://example.com/\", nil)\n\tu, err := http.ProxyFromEnvironment(r)\n\tif u == nil || err != nil {\n\t\treturn \"none\"\n\t}\n\treturn u.String()\n}\n",
			"proxy_test.go": "package project\n\nimport \"testing\"\n\nfunc TestFirst(t *testing.T) { t.Log(Proxy()) }\n\nfunc TestSecond(t *testing.T) {\n\tif got := Proxy(); got != \"none\" {\n\t\tt.Fatal(got)\n\t}\n}\n",
		},
		make: func(h *host) {
			h.unset = []string{"HTTP_PROXY", "http_proxy", "NO_PROXY", "no_proxy", "REQUEST_METHOD"}
		},
		test:   "TestSecond",
		engine: true,
		sees:   editing("proxy.go", "return \"none\"", "return \"not one\""),
		miss:   func(h *host) { h.env = append(h.env, "HTTP_PROXY=http://127.0.0.1:1") },
	}.run(t)
}

// A program that a test starts and leaves can hold the test's standard output open, and the plug-in reads that to its end.
func TestDoubtAProgramThatATestLeavesRunning(t *testing.T) {
	h := only(t, map[string]string{
		"p.go":      "package project\n",
		"p_test.go": "package project\n\nimport (\n\t\"os\"\n\t\"os/exec\"\n\t\"testing\"\n)\n\nfunc TestStarts(t *testing.T) {\n\tcmd := exec.Command(\"sleep\", \"90\")\n\tcmd.Stdout = os.Stdout\n\tif err := cmd.Start(); err != nil {\n\t\tt.Fatal(err)\n\t}\n}\n",
	})
	h.args = append(h.args, "-timeout", "5s")
	began := time.Now()
	ran := h.settle()
	if took := time.Since(began); took > 60*time.Second {
		t.Errorf("with a limit of 5s the run took %s and says %v", took.Round(time.Second), ran)
	}
}

// go test waits a tenth of the time limit for the output, and so for a program that holds it for a while.
func TestAProgramThatHoldsTheOutputAsLongAsGoTestAllowsFailsNoTest(t *testing.T) {
	h := only(t, map[string]string{
		"p.go":      "package project\n",
		"p_test.go": "package project\n\nimport (\n\t\"os\"\n\t\"os/exec\"\n\t\"testing\"\n)\n\nfunc TestStarts(t *testing.T) {\n\tcmd := exec.Command(\"sleep\", \"8\")\n\tcmd.Stdout = os.Stdout\n\tif err := cmd.Start(); err != nil {\n\t\tt.Fatal(err)\n\t}\n}\n",
	})
	cmd := exec.Command("go", "test", "-count=1", "-vet=off", ".")
	cmd.Dir, cmd.Env = h.root, h.environ()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go test: %v\n%s", err, out)
	}
	if ended := h.settle()["TestStarts"]; ended != "done" {
		t.Errorf("the test ended as %q", ended)
	}
}

// anotherGo puts a go1.99.0 where the go command looks for the Go that a go.mod names. It is the installed one in a directory
// of its own, which it gives, and with these flags.
func anotherGo(h *host, flags string) (goroot string) {
	h.t.Helper()
	real, err := exec.LookPath("go")
	if err != nil {
		h.t.Fatal(err)
	}
	installed, err := exec.Command(real, "env", "GOROOT").Output()
	if err != nil {
		h.t.Fatal(err)
	}
	dir := h.t.TempDir()
	goroot = filepath.Join(dir, "goroot")
	if err := os.Symlink(strings.TrimSpace(string(installed)), goroot); err != nil {
		h.t.Fatal(err)
	}
	script := "#!/bin/sh\nunset GOTOOLCHAIN_INTERNAL_SWITCH_VERSION GOTOOLCHAIN_INTERNAL_SWITCH_COUNT\n" +
		"GOROOT='" + goroot + "' GOTOOLCHAIN=local GOFLAGS=\"$GOFLAGS " + flags + "\" exec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "go1.99.0"), []byte(script), 0o755); err != nil {
		h.t.Fatal(err)
	}
	h.env = append(h.env, "PATH="+os.Getenv("PATH")+":"+dir, "GOTOOLCHAIN=path")
	return goroot
}
