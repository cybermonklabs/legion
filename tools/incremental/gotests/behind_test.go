package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/incremental/gotests/marks"
	"github.com/sjawhar/legion/tools/testkeys/analysis"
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
	store := t.TempDir()
	h.kept(engine, store)
	h.env = []string{"GOWORK=off", "XDG_CONFIG_HOME=" + filepath.Join(config, "with")}
	if ran, _ := h.engine(engine, store); !slices.Contains(ran, "TestArea") {
		t.Errorf("the settings file now brings a file into the binary, and only %v ran", ran)
	}
	// The variable itself runs each test once, whatever the analysis rests on. An analysis from before it shows only now.
	h.kept(engine, store)
	h.edit("shape/special.go", `len("x")`, `len("xy")`)
	if ran, _ := h.engine(engine, store); !slices.Contains(ran, "TestArea") {
		t.Errorf("after an edit to what the file that came in does at the start only %v ran", ran)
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

// One request can hold an old question and the list of units, in either order. A source can also change just after the engine
// found that a value still holds, which it then hands over.
func TestAllAnswersOfOneRequestAreOfOneLook(t *testing.T) {
	const asker = "example.com/project"
	area, list := own(kindCode, "example.com/project/shape.(Square).Area"), question{kind: "units"}
	binary, packages := own(kindBinary, asker), own(kindPackages, "./...")
	for name, order := range map[string][]question{"the old question first": {area, list}, "the units first": {list, area}} {
		for _, stale := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, handed an old value: %t", name, stale), func(t *testing.T) {
				h := newHost(t)
				c := h.start()
				answers := func(held map[question]json.RawMessage) (of string, more bool) {
					texts, _ := c.askWith(asker, held, order...)
					units := texts[slices.Index(order, list)]
					return texts[slices.Index(order, area)], strings.Contains(units, "TestMore")
				}
				before, more := answers(map[question]json.RawMessage{})
				if before == "null" || before == "false" || more {
					t.Fatalf("before the edit the answer is %s, and TestMore is there: %t", before, more)
				}
				held := map[question]json.RawMessage{}
				if stale {
					_, values := c.ask(asker, packages, binary)
					held[packages], held[binary] = values[0], values[1]
				}
				h.edit("shape/shape.go", "return s.Side * s.Side", "return s.Side * s.Side * 1")
				h.write("more_test.go", "package project\n\nimport \"testing\"\n\nfunc TestMore(t *testing.T) {}\n")
				if after, more := answers(held); after == before || !more {
					t.Errorf("after the edit the old question has a new answer: %t, and the units hold the new test: %t", after != before, more)
				}
			})
		}
	}
}

// The plug-in asks the go command for its settings twice before it reads the sources, and once more before it takes the time
// of each file. This go command changes a source just before it answers that third question.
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
	// The plug-in compiles the packages right after it analysed them.
	script := fmt.Sprintf("#!/bin/sh\nif [ \"$1 $2 $3\" = 'list -test -export' ] && mkdir '%[1]s/compiled' 2>/dev/null; then cat '%[2]s' > '%[3]s'; fi\nexec '%[4]s' \"$@\"\n",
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
	other := filepath.Join(t.TempDir(), "rewrite")
	if err := os.WriteFile(other, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	h.args[1] = other
	add("another rewriter")
}

// Where an analysis looked through the names of a repository's files, a new file there can change it.
func TestAnAnalysisThatSearchedTheRepositoryRestsOnItsNames(t *testing.T) {
	root := project(t)
	for _, searched := range []string{"", root} {
		rests, _, err := restsOn(t.Context(), root, &analysis.Binary{Repository: searched}, map[string]string{})
		if err != nil {
			t.Fatal(err)
		}
		if got := slices.Contains(rests, own(kindNames, root)); got != (searched != "") {
			t.Errorf("it searched %q, and the names of the files are behind it: %t", searched, got)
		}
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

func TestASettingOfGoMayBeEmpty(t *testing.T) {
	h := only(t, map[string]string{"p_test.go": "package project\n\nimport \"testing\"\n\nfunc TestP(t *testing.T) {}\n"})
	h.env = append(h.env, "GOFLAGS=")
	if ran := h.settle(); ran["TestP"] != "done" {
		t.Fatalf("%v ran", ran)
	}
	if ran := h.settle(); len(ran) != 0 {
		t.Errorf("with no edit %v ran", ran)
	}
}

// aged gives each file the time of an hour ago, and waits until the time at which that was done is past as well: the
// analysis trusts no file that was changed just before it.
func aged(t *testing.T, root string) {
	t.Helper()
	err := filepath.WalkDir(root, func(name string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		then := time.Now().Add(-time.Hour)
		return os.Chtimes(name, then, then)
	})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * tick)
}

// Whoever asks git for the state of the tree makes a lock file in .git, and the go command does so for the version that it
// writes into a program. That is no edit, or no analysis would ever hold.
func TestAskingGitForTheStateOfTheTreeIsNoEdit(t *testing.T) {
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
	// git writes its index again for as long as a file is no older than the index.
	aged(t, root)
	git("init", "-q")
	git("add", ".")
	git("-c", "user.name=a", "-c", "user.email=a@example.com", "commit", "-qm", "all")
	git("status")
	a := &analysed{rests: []question{own(kindNames, root)}}
	a.stamps = stamps(t.Context(), root, a.rests)
	git("status")
	if !a.holds(t.Context(), root) {
		t.Error("git status counts as an edit")
	}
	if refused, err := compiles(t.Context(), root, ".", flags{}, nil); refused != nil || err != nil {
		t.Fatal(refused, err)
	}
	if !a.holds(t.Context(), root) {
		t.Error("the look whether the binary compiles counts as an edit")
	}
	if err := os.WriteFile(filepath.Join(root, "new.h"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "new.h")
	if a.holds(t.Context(), root) {
		t.Error("a new file of the repository counts as no edit")
	}
}

// From an empty build cache, the look whether the binary compiles and the build of the recorded one compile each package of others once
// between them. Our own are compiled in each, as they are and rewritten.
func TestTheBuildTakesWhatTheLookCompiled(t *testing.T) {
	h := only(t, map[string]string{
		"p.go":       "package project\n\nimport \"example.com/project/own\"\n\nfunc Answer() string { return own.Text }\n",
		"own/own.go": "package own\n\nimport \"strings\"\n\nvar Text = strings.ToLower(\"ONE\")\n",
		"p_test.go":  "package project\n\nimport \"testing\"\n\nfunc TestAnswer(t *testing.T) {\n\tif Answer() != \"one\" {\n\t\tt.Fatal(Answer())\n\t}\n}\n",
	})
	dir := t.TempDir()
	starts, log := filepath.Join(dir, "starts"), filepath.Join(dir, "log")
	// The go command starts each program of its own through this one.
	text := "#!/bin/sh\ncase \"$1 $*\" in */compile\\ *\\ -p\\ *) rest=${*#* -p }; echo \"${rest%% *}\" >> " + log + ";; esac\nexec \"$@\"\n"
	if err := os.WriteFile(starts, []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "-toolexec="+starts)
	t.Setenv("GOCACHE", filepath.Join(dir, "cache"))
	compiled := func() []string {
		t.Helper()
		said, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(log); err != nil {
			t.Fatal(err)
		}
		return strings.Fields(string(said))
	}
	a, err := analyse(t.Context(), h.root, "example.com/project", h.args[3], flags{})
	if err != nil {
		t.Fatal(err)
	}
	look := compiled()
	if _, err := build(t.Context(), a, h.args[1], h.root, t.TempDir(), flags{}); err != nil {
		t.Fatal(err)
	}
	var twice []string
	for _, name := range compiled() {
		if slices.Contains(look, name) {
			twice = append(twice, name)
		}
	}
	slices.Sort(twice)
	t.Logf("the look compiled %d packages; %s", len(look), a.Unknown)
	if want := []string{"example.com/project", "example.com/project/own", "main"}; !slices.Contains(look, "runtime") || !slices.Equal(twice, want) {
		t.Errorf("both compiled %v, want %v; the look compiled %v", twice, want, look)
	}
}

// go test keeps a result by the log that the test binary writes of what the test looked at. The log of a recorded binary is that
// of the plain one, and what the hook does itself is not in it.
func TestTheLogForGoTestIsThatOfThePlainBinary(t *testing.T) {
	h := only(t, map[string]string{
		"data.txt":  "one",
		"p_test.go": "package project\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestLooks(t *testing.T) {\n\tif _, err := os.ReadFile(\"data.txt\"); err != nil {\n\t\tt.Fatal(err)\n\t}\n\tif _, err := os.Stat(\"none\"); err == nil || os.Getenv(\"HOME\") == \"\" {\n\t\tt.Fatal(err)\n\t}\n\tif err := os.Chdir(\"..\"); err != nil {\n\t\tt.Fatal(err)\n\t}\n}\n",
	})
	dir := t.TempDir()
	recorded, plain := filepath.Join(dir, "recorded.test"), filepath.Join(dir, "plain.test")
	t.Chdir(h.root)
	t.Setenv("GOWORK", "off")
	if err := prepare([]string{"-rewrite", h.args[1], "-binary", recorded, "-analysis", filepath.Join(dir, "analysis"), "."}); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("go", "test", "-c", "-o", plain, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	log := func(binary, marks string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		file := filepath.Join(t.TempDir(), "log")
		cmd := exec.CommandContext(ctx, binary, "-test.count=1", "-test.testlogfile="+file)
		cmd.Env = append(os.Environ(), hookVariables+"RAW="+marks, hookVariables+"WHOLE=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", binary, err, out)
		}
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	want := log(plain, "")
	for _, line := range []string{"open data.txt\n", "stat none\n", "getenv HOME\n", "chdir " + filepath.Dir(h.root) + "\n"} {
		if !strings.Contains(want, line) {
			t.Fatalf("UNKNOWN: the plain binary's log does not say %q:\n%s", line, want)
		}
	}
	raw := filepath.Join(dir, "marks")
	if got := log(recorded, raw); got != want {
		t.Errorf("the log of the recorded binary is\n%swant\n%s", got, want)
	}
	if processes, err := marks.ReadDir(raw); err != nil || len(processes) != 1 || len(processes[0].Tests) != 1 {
		t.Errorf("the marks are %+v: %v", processes, err)
	}
}

// The tests of the package that the hook is a copy of start their own binary with the variables of that package, and read what it
// writes. The copy in that binary has variables of its own, so it writes nothing there.
func TestTheVariablesOfTheHooksPackageSayNothingToItsCopy(t *testing.T) {
	h := only(t, map[string]string{"p_test.go": `package project

import (
	"os"
	"os/exec"
	"testing"
)

func TestInner(t *testing.T) {}

func TestStartsItself(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestInner$")
	cmd.Env = append(os.Environ(), "LEGION_RECORD_RAW="+dir, "LEGION_RECORD_WHOLE=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatalf("the copy wrote %v: %v", files, err)
	}
}
`})
	if ran := h.settle(); ran["TestInner"] != "done" || ran["TestStartsItself"] != "done" {
		t.Errorf("%v ran", ran)
	}
}
