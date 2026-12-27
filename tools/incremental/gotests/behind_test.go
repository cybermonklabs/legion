package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/incremental/gotests/marks"
)

// These tests are about what stands behind an answer and is no file of the test binary's own packages, and
// about an edit while the plug-in works.

func program(t *testing.T) string {
	t.Helper()
	engine := os.Getenv("INCREMENTAL_ENGINE")
	if engine == "" {
		t.Skip("INCREMENTAL_ENGINE names no program")
	}
	return engine
}

// kept runs the engine until it needs no new analysis. Only then does an edit that it does not see show here: before,
// each run asks everything again, and no missing entry in the list of what stands behind an analysis matters.
func (h *host) kept(engine, store string) {
	h.t.Helper()
	for range 5 {
		if ran, analysed := h.engine(engine, store); len(ran) == 0 && analysed == 0 {
			return
		}
	}
	h.t.Fatal("the engine keeps no analysis with no edit, so this test would show nothing")
}

// A module of the workspace that no package of the binary comes from can still decide the version of one
// that is in it.
func TestTheEngineAsksAgainWhereAnotherModuleOfTheWorkspaceChanged(t *testing.T) {
	engine := program(t)
	h := newHost(t)
	h.unset = []string{"GOFLAGS", "GOWORK"}
	h.edit("go.mod", "go 1.24\n", "go 1.24\n\nrequire example.com/x v1.0.0\n")
	h.write("go.work", "go 1.24\n\nuse (\n\t.\n\t./other\n)\n\nreplace (\n\texample.com/x v1.0.0 => ./x1\n\texample.com/x v1.1.0 => ./x2\n)\n")
	h.write("other/go.mod", "module example.com/other\n\ngo 1.24\n\nrequire example.com/x v1.0.0\n")
	for dir, name := range map[string]string{"x1": "one", "x2": "two"} {
		h.write(dir+"/go.mod", "module example.com/x\n\ngo 1.24\n")
		h.write(dir+"/x.go", "package x\n\nfunc Name() string { return \""+name+"\" }\n")
	}
	h.write("x_test.go", "package project\n\nimport (\n\t\"testing\"\n\n\t\"example.com/x\"\n)\n\nfunc TestVersion(t *testing.T) { t.Log(x.Name()) }\n")
	h.edit("project_test.go", `func TestSkips(t *testing.T) { t.Skip("not today") }`, "")
	store := t.TempDir()
	h.kept(engine, store)
	h.edit("other/go.mod", "v1.0.0", "v1.1.0")
	if ran, _ := h.engine(engine, store); !slices.Contains(ran, "TestVersion") {
		t.Errorf("another module now asks for a newer version of what a test uses, and only %v ran", ran)
	}
}

// Go looks for a workspace in each directory above, up to the first that it finds.
func TestTheAnalysisNamesEachPlaceWhereAWorkspaceIsLookedFor(t *testing.T) {
	root := project(t)
	t.Setenv("GOWORK", "")
	t.Setenv("GOFLAGS", "")
	above := question{kind: "file", of: filepath.Join(filepath.Dir(root), "go.work")}
	names := func() bool {
		t.Helper()
		a, err := analyse(t.Context(), root, ".", "", flags{})
		if err != nil {
			t.Fatal(err)
		}
		return slices.Contains(a.rests, above)
	}
	if !names() {
		t.Errorf("%s is not behind the analysis, and one there would change it", above.of)
	}
	if err := os.WriteFile(filepath.Join(root, "go.work"), []byte("go 1.24\n\nuse .\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if names() {
		t.Errorf("%s is behind the analysis, and go does not look there", above.of)
	}
}

// The go command finds the file of its settings through a variable that go env does not list.
func TestTheEngineAsksAgainWhereTheGoCommandReadsOtherSettings(t *testing.T) {
	engine := program(t)
	h := newHost(t)
	h.write("shape/special.go", "//go:build special\n\npackage shape\n\nvar Loaded = make([]int, len(\"x\"))\n")
	config := t.TempDir()
	settings := filepath.Join(config, "with", "go", "env")
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte("GOFLAGS=-tags=special\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A variable counts before the settings file, so the process must not hold one of its own.
	h.unset = []string{"GOFLAGS", "GOENV"}
	h.env = []string{"GOWORK=off", "XDG_CONFIG_HOME=" + filepath.Join(config, "without")}
	h.edit("project_test.go", `func TestSkips(t *testing.T) { t.Skip("not today") }`, "")
	store := t.TempDir()
	h.kept(engine, store)
	h.env = []string{"GOWORK=off", "XDG_CONFIG_HOME=" + filepath.Join(config, "with")}
	if ran, _ := h.engine(engine, store); !slices.Contains(ran, "TestArea") {
		t.Errorf("the settings file now brings a file into the binary, and only %v ran", ran)
	}
}

// A plug-in lives for a whole build, and somebody can edit a file at any time in it.
func TestALongLivedPluginReadsTheTreeAgain(t *testing.T) {
	h := newHost(t)
	c := h.start()
	const asker = "example.com/project"
	area := own(kindCode, "example.com/project/shape.(Square).Area")
	before, _ := c.ask(asker, area)
	if again, _ := c.ask(asker, area); before[0] == "null" || before[0] == "false" || again[0] != before[0] {
		t.Fatalf("with no edit the answer is %s and then %s", before[0], again[0])
	}
	h.edit("shape/shape.go", "return s.Side * s.Side", "return s.Side * s.Side * 1")
	if after, _ := c.ask(asker, area); after[0] == before[0] {
		t.Errorf("the answer is still %s after an edit", after[0])
	}
}

// The plug-in reads the sources, asks the go command for its settings a second time, and then takes the time
// of each file. This go command changes a source just before it answers that second question.
func TestAnEditDuringTheAnalysisIsSeenByTheNextRequest(t *testing.T) {
	h := newHost(t)
	goes, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(h.root, "shape", "shape.go")
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	h.write("edited.txt", strings.Replace(string(data), "return s.Side * s.Side", "return s.Side * s.Side * 1", 1))
	script := fmt.Sprintf("#!/bin/sh\nif [ \"$1 $2\" = 'env -json' ] && ! mkdir '%[1]s/first' 2>/dev/null && mkdir '%[1]s/second' 2>/dev/null; then cat '%[2]s' > '%[3]s'; fi\nexec '%[4]s' \"$@\"\n",
		dir, filepath.Join(h.root, "edited.txt"), source, goes)
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	h.env = []string{"PATH=" + dir + ":" + os.Getenv("PATH")}
	c := h.start()
	const asker = "example.com/project"
	area := own(kindCode, "example.com/project/shape.(Square).Area")
	before, _ := c.ask(asker, area)
	if now, err := os.ReadFile(source); err != nil || string(now) == string(data) {
		t.Fatalf("the source was not edited during the analysis: %v", err)
	}
	if after, _ := c.ask(asker, area); after[0] == before[0] {
		t.Errorf("the answer after the edit is still %s", after[0])
	}
}

// The marks are of the sources that the rewriter read, and the answers of those that the analysis read.
func TestAnEditWhileTheBinaryIsBuiltLeavesNoCompleteRecord(t *testing.T) {
	h := newHost(t)
	rewriter := h.args[1]
	h.args[1] = filepath.Join(t.TempDir(), "rewrite")
	source := filepath.Join(h.root, "shape", "shape.go")
	script := fmt.Sprintf("#!/bin/sh\nif mkdir '%s.once' 2>/dev/null; then echo 'func Late() {}' >> '%s'; fi\nexec '%s' \"$@\"\n", h.args[1], source, rewriter)
	if err := os.WriteFile(h.args[1], []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	h.settle()
	if len(h.records) == 0 {
		t.Fatal("nothing ran")
	}
	for name, r := range h.records {
		if r.why == "" {
			t.Errorf("the record of %s is complete", name)
		}
	}
	h.settle()
	complete := 0
	for _, r := range h.records {
		if r.why == "" {
			complete++
		}
	}
	if complete == 0 {
		t.Error("no record is complete once nobody edits a file")
	}
}

// Another rewriter marks other code, and a record made on somebody's word is worth nothing without it.
func TestTheVersionChangesWithWhatMakesARecord(t *testing.T) {
	h := newHost(t)
	versions := map[string]string{}
	add := func(what string) {
		t.Helper()
		v := h.start().version
		if other, ok := versions[v]; ok || v == "" {
			t.Errorf("%s has the version %q of %s", what, v, other)
		}
		versions[v] = what
	}
	add("the plug-in")
	h.args = append(h.args, "-together")
	add("-together")
	h.args = slices.DeleteFunc(h.args, func(a string) bool { return a == "-watched" })
	add("the same with no word of a watcher")
	other := filepath.Join(t.TempDir(), "rewrite")
	if err := os.WriteFile(other, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	h.args[1] = other
	add("another rewriter")
}

// A ".." after a link leads to the parent of what the link names, and not to where the text says.
func TestAPathThroughALinkNamesTheFileThatWasRead(t *testing.T) {
	h := newHost(t)
	h.write("far/deep/x", "x")
	h.write("far/said.txt", "one")
	h.write("said.txt", "another file")
	if err := os.Symlink(filepath.Join("far", "deep"), filepath.Join(h.root, "link")); err != nil {
		t.Fatal(err)
	}
	h.write("link_test.go", "package project\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestThroughALink(t *testing.T) {\n\tdata, err := os.ReadFile(\"link/../said.txt\")\n\tif err != nil {\n\t\tt.Fatal(err)\n\t}\n\tt.Log(string(data))\n}\n")
	h.settle()
	h.settle()
	if ran := h.settle(); ran["TestThroughALink"] != "" {
		t.Fatalf("with no edit %v ran", ran)
	}
	h.write("said.txt", "still another file")
	if ran := h.settle(); ran["TestThroughALink"] != "" {
		t.Errorf("a file that the test did not read changed, and %v ran", ran)
	}
	h.write("far/said.txt", "two")
	if ran := h.settle(); ran["TestThroughALink"] == "" {
		t.Errorf("the file that the test read changed, and only %v ran", ran)
	}
}

// The answer for the names of a repository's files rests on what git reads them from, so whatever changes
// the answer changes one of those files.
func TestTheNamesOfARepositoryRestOnWhatGitReads(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("there is no git here")
	}
	root := project(t)
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if none := names(t.Context(), root); none.Complete == true {
		t.Errorf("outside a repository the answer is complete: %v", none)
	}
	git("init", "-q")
	git("add", ".")
	behind := func(answer full) (contents string) {
		t.Helper()
		if answer.Complete != true {
			t.Fatalf("in a repository the answer is not complete: %v", answer)
		}
		for _, q := range answer.RestsOn {
			if q.kind == "file" {
				data, _ := os.ReadFile(q.of)
				contents += fmt.Sprintf("%s %x\n", q.of, sha256.Sum256(data))
			}
		}
		return contents
	}
	before := names(t.Context(), root)
	was := behind(before)
	if again := names(t.Context(), root); again.Answer != before.Answer || behind(again) != was {
		t.Errorf("with no edit the answer is %v and then %v", before, again)
	}
	if err := os.WriteFile(filepath.Join(root, "new.h"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "new.h")
	after := names(t.Context(), root)
	if after.Answer == before.Answer {
		t.Error("a new file of the repository does not change the answer")
	}
	if behind(after) == was {
		t.Error("the answer changed, and no file that it rests on did")
	}
}

// A process reads such a value once, and the marks and the looks of that are the first test's alone.
func TestAValueThatIsMadeOnceCountsForEachTestThatIsGivenIt(t *testing.T) {
	h := newHost(t)
	h.args = append(h.args, "-together")
	h.env = []string{"PROJECT_ROOT=" + h.root}
	h.write("said.txt", "one")
	h.write("once_test.go", "package project\n\nimport (\n\t\"testing\"\n\n\t\"example.com/project/once\"\n)\n\nfunc TestOnceFirst(t *testing.T) { t.Log(once.Said()) }\n\nfunc TestOnceSecond(t *testing.T) { t.Log(once.Said()) }\n")
	expect := func(what string, want bool) {
		t.Helper()
		ran := h.settle()
		for _, test := range []string{"TestOnceFirst", "TestOnceSecond"} {
			if got := ran[test] != ""; got != want {
				t.Errorf("after %s: %s ran: %t, want %t", what, test, got, want)
			}
		}
	}
	h.settle()
	h.settle()
	expect("no edit", false)
	h.edit("once/once.go", `return "said " + string(data)`, `return "it said " + string(data)`)
	expect("an edit to the function that makes the value", true)
	h.settle()
	expect("no further edit", false)
	h.write("said.txt", "two")
	expect("an edit to the file that it is made from", true)
}

// Here Go's own test logger reports to the hook, also what the hook does itself. A file that the hook makes
// is no look of a test, and the hook must not wait for a lock that it holds.
func TestTheRecordersOwnFileIsInNoRecord(t *testing.T) {
	h := newHost(t)
	dir := t.TempDir()
	binary := filepath.Join(dir, "recorded.test")
	t.Chdir(h.root)
	if err := prepare([]string{"-rewrite", h.args[1], "-binary", binary, "-analysis", filepath.Join(dir, "analysis"), "."}); err != nil {
		t.Fatal(err)
	}
	for name, given := range map[string]string{"absolute": filepath.Join(dir, "absolute"), "relative": "relative"} {
		t.Run(name, func(t *testing.T) {
			at := given
			if name == "relative" {
				at = filepath.Join(h.root, given)
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, binary, "-test.run=^TestArea$", "-test.count=1")
			cmd.Dir, cmd.Env = h.root, append(os.Environ(), "LEGION_RECORD_RAW="+given, "LEGION_RECORD_WHOLE=1")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("the recorded binary: %v\n%s", err, out)
			}
			processes, err := marks.ReadDir(at)
			if err != nil || len(processes) != 1 || len(processes[0].Tests) != 3 {
				t.Fatalf("the marks are %+v: %v", processes, err)
			}
			looks := processes[0].SharedSeen
			for _, one := range processes[0].Tests {
				looks = append(looks, one.Seen...)
			}
			for _, one := range looks {
				if strings.HasPrefix(at+"/", strings.TrimSuffix(one[1], "/")+"/") || strings.HasPrefix(one[1], at+"/") {
					t.Errorf("the record holds the hook's own look %q", one)
				}
			}
		})
	}
}

// A process that asks how much memory it took asks for no input. Its cgroup is one.
func TestWhatAProcessReadsOfItselfIsNoInput(t *testing.T) {
	h := newHost(t)
	h.write("self_test.go", `package project

import (
	"fmt"
	"os"
	"testing"
)

func read(t *testing.T, name string) {
	if _, err := os.ReadFile(name); err != nil {
		t.Skip(err)
	}
}

func TestOwnTime(t *testing.T) {
	read(t, "/proc/self/statm")
	read(t, fmt.Sprintf("/proc/%d/stat", os.Getpid()))
}

func TestOwnGroup(t *testing.T) { read(t, "/proc/self/cgroup") }
`)
	h.settle()
	h.settle()
	for test, want := range map[string]int{"TestOwnTime": 0, "TestOwnGroup": 1} {
		record, ok := h.records["example.com/project "+test]
		if !ok || record.why == "it skipped itself" {
			t.Skip("there is no /proc here")
		}
		found := 0
		for q := range record.facts {
			if strings.HasPrefix(q.of, "/proc/") {
				found++
			}
		}
		if found != want {
			t.Errorf("the record of %s names %d files below /proc, want %d: %v", test, found, want, record.facts)
		}
	}
}

// Many programs share the directory for temporary files, and what they do there is nothing to a test that only makes a
// directory of its own in it and asks where that is.
func TestATestThatResolvesItsTemporaryDirectoryIsKept(t *testing.T) {
	h := only(t, map[string]string{
		"p.go":      "package project\n",
		"p_test.go": "package project\n\nimport (\n\t\"os\"\n\t\"path/filepath\"\n\t\"testing\"\n)\n\nfunc TestResolves(t *testing.T) {\n\tdir, err := filepath.EvalSymlinks(t.TempDir())\n\tif err != nil {\n\t\tt.Fatal(err)\n\t}\n\tif _, err := os.Stat(filepath.Dir(filepath.Dir(dir))); err != nil {\n\t\tt.Fatal(err)\n\t}\n}\n",
	})
	temporary := t.TempDir()
	h.env = append(h.env, "TMPDIR="+temporary)
	h.settle()
	if err := os.WriteFile(filepath.Join(temporary, "another program's"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if ran := h.settle(); len(ran) != 0 {
		t.Errorf("another program made a file in the directory for temporary files, and %v ran", ran)
	}
}
