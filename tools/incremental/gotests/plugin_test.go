package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/testwait"
)

// TestMain runs the plug-in itself where the test below starts this binary as one.
func TestMain(m *testing.M) {
	// gcc starts this program with "parent" (compiler.go), and whichever test asked it to is no plug-in.
	if os.Getenv("GOTESTS_PLUGIN") != "" || len(os.Args) > 1 && os.Args[1] == "parent" {
		main()
		os.Exit(0)
	}
	os.Exit(testwait.Run(m))
}

// host stands in for the engine: it holds one record for each unit and compares answers, as the
// contract says, with no layer and no store. It sees nothing of what a test does, so it shows what the plug-in alone says
// of the test binary. Where a file or a variable matters, a test uses the engine's own program (lines).
type host struct {
	t     *testing.T
	root  string
	env   []string
	unset []string
	// withheld is a variable that the plug-in does not get from the engine, and blind a run that nobody watches.
	withheld string
	blind    bool
	// forced is a run in which every test runs, whatever its records say.
	forced bool
	// rewriter is the program of the first arguments, where a prepared binary has taken their place.
	rewriter string
	args     []string
	records  map[string]kept
	// of is the package that a plain go test is given, where that is not the one at the root.
	of    string
	cache string
}

func openPlaces(dir string) {
	in, _ := os.ReadDir(dir)
	for _, one := range in {
		name := filepath.Join(dir, one.Name())
		if one.Name() == "gotests" || strings.HasPrefix(one.Name(), "gotests-") || filepath.Base(dir) == "gotests" {
			_ = os.Chmod(name, 0o700)
		}
		if one.Name() == "gotests" {
			openPlaces(name)
		}
	}
}

type kept struct {
	ended string
	facts map[question]string
	why   string
	// parts says that the plug-in named files that the unit used only in part.
	parts bool
}

type talk struct {
	t       *testing.T
	cmd     *exec.Cmd
	in      io.WriteCloser
	out     *json.Decoder
	version string
	// facts are numbered from the start of the plug-in on.
	facts []numbered
}

type numbered struct {
	question question
	answer   string
}

func (h *host) start() *talk {
	cmd := exec.Command(os.Args[0], h.args...)
	cmd.Dir = h.root
	cmd.Env = append(h.environ(), "GOTESTS_PLUGIN=1")
	in, err := cmd.StdinPipe()
	if err != nil {
		h.t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		h.t.Fatal(err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		h.t.Fatal(err)
	}
	c := &talk{t: h.t, cmd: cmd, in: in, out: json.NewDecoder(bufio.NewReader(out))}
	h.t.Cleanup(func() {
		_ = in.Close()
		_ = cmd.Wait()
		if h.t.Failed() {
			h.t.Log(stderr.String())
		}
	})
	hello := c.next()
	var said struct{ Version string }
	if hello["plugin"] == nil || json.Unmarshal(hello["plugin"], &said) != nil {
		h.t.Fatalf("the first line is %v", hello)
	}
	c.version = said.Version
	return c
}

func (c *talk) next() map[string]json.RawMessage {
	c.t.Helper()
	var raw json.RawMessage
	if err := c.out.Decode(&raw); err != nil {
		c.t.Fatalf("the plug-in said no more: %v", err)
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return map[string]json.RawMessage{strings.Trim(string(raw), `"`): raw}
	}
	if why := m["failed"]; why != nil {
		c.t.Fatalf("the plug-in cannot: %s", why)
	}
	return m
}

func (c *talk) say(what any) {
	c.t.Helper()
	if err := json.NewEncoder(c.in).Encode(what); err != nil {
		c.t.Fatal(err)
	}
}

// ask gives each answer as a text, and its value where it has one. It finds the values that the plug-in
// says it needs first, and keeps none of them for another call.
func (c *talk) ask(asker string, questions ...question) (texts []string, values []json.RawMessage) {
	c.t.Helper()
	return c.askWith(asker, map[question]json.RawMessage{}, questions...)
}

func (c *talk) askWith(asker string, held map[question]json.RawMessage, questions ...question) (texts []string, values []json.RawMessage) {
	c.t.Helper()
	for {
		given := []map[string]any{}
		for q, v := range held {
			given = append(given, map[string]any{"question": q, "value": v})
		}
		c.say(map[string]any{"answer": map[string]any{"asker": asker, "questions": questions, "values": given}})
		var answers []json.RawMessage
		if err := json.Unmarshal(c.next()["answers"], &answers); err != nil || len(answers) != len(questions) {
			c.t.Fatalf("%d questions have %d answers: %v", len(questions), len(answers), err)
		}
		var needed []question
		waits := false
		texts, values = nil, nil
		for _, a := range answers {
			var f struct {
				Answer json.RawMessage `json:"answer"`
				Value  json.RawMessage `json:"value"`
				First  []question      `json:"first"`
			}
			_ = json.Unmarshal(a, &f)
			for _, q := range f.First {
				waits = true
				if _, ok := held[q]; !ok && !slices.Contains(needed, q) {
					needed = append(needed, q)
				}
			}
			switch {
			case f.Value != nil:
				a = f.Value
			case f.Answer != nil:
				a = f.Answer
			}
			texts, values = append(texts, string(a)), append(values, f.Value)
		}
		if !waits {
			return texts, values
		}
		if len(needed) == 0 {
			c.t.Fatalf("the plug-in was handed all that it asked for, and still cannot answer %v", questions)
		}
		_, found := c.askWith(asker, map[question]json.RawMessage{}, needed...)
		for i, q := range needed {
			held[q] = found[i]
		}
	}
}

// environ is what the plug-in's process is given: of this one's variables those that the go command needs, without those
// of unset, and env. The rest stays here: a session's environment can hold a password, and a store keeps what a test read.
// The user's cache is the host's own, and the go command's build cache stays where it is without that.
func (h *host) environ() []string {
	kept := slices.DeleteFunc(os.Environ(), func(e string) bool {
		name, _, _ := strings.Cut(e, "=")
		return name != "PATH" && !slices.Contains(given, name) || slices.Contains(h.unset, name) || name == "XDG_CACHE_HOME"
	})
	if _, set := os.LookupEnv("GOCACHE"); !set && !slices.Contains(h.unset, "GOCACHE") {
		kept = append(kept, "GOCACHE="+buildCache())
	}
	return append(append(kept, "XDG_CACHE_HOME="+h.cache), h.env...)
}

var buildCache = sync.OnceValue(func() string {
	cmd := exec.Command("go", "env", "GOCACHE")
	cmd.Env = slices.DeleteFunc(os.Environ(), func(e string) bool { return strings.HasPrefix(e, "XDG_CACHE_HOME=") })
	out, _ := cmd.Output()
	return strings.TrimSpace(string(out))
})

// settle runs what does not hold, and gives the word of each unit that ran, by the unit's test.
func (h *host) settle() map[string]string {
	h.t.Helper()
	out := map[string]string{}
	for name, ended := range h.settleAll() {
		_, test, _ := strings.Cut(name, " ")
		out[test] = ended
	}
	return out
}

// settleAll is settle with the whole name of each unit. The tests of one binary go into one run.
func (h *host) settleAll() map[string]string {
	h.t.Helper()
	c := h.start()
	_, values := c.ask("", question{kind: "units"})
	var units []unit
	if err := json.Unmarshal(values[0], &units); err != nil {
		h.t.Fatal(err)
	}
	stale := map[string][]map[string]string{}
	for _, u := range units {
		may, _ := c.ask(u.Asker, question{kind: "may_keep", of: u.Unit})
		record, held := h.records[u.Unit]
		if may[0] == "null" || !held || record.why != "" || record.ended != "done" || !h.holds(c, u.Asker, record) {
			stale[u.Asker] = append(stale[u.Asker], map[string]string{"unit": u.Unit})
		}
	}
	out := map[string]string{}
	for _, todo := range stale {
		c.say(map[string]any{"run": map[string]any{"id": 7, "units": todo}})
		h.record(c, out)
	}
	return out
}

func (h *host) holds(c *talk, asker string, r kept) bool {
	own := slices.Collect(maps.Keys(r.facts))
	// Where the project is the engine knows itself.
	if place := (question{kind: "place"}); slices.Contains(own, place) {
		root, err := filepath.EvalSymlinks(h.root)
		if err != nil {
			h.t.Fatal(err)
		}
		if r.facts[place] != strconv.Quote(root) {
			return false
		}
		own = slices.DeleteFunc(own, func(q question) bool { return q == place })
	}
	if len(own) == 0 {
		return true
	}
	texts, _ := c.ask(asker, own...)
	for i, q := range own {
		if texts[i] != r.facts[q] {
			return false
		}
	}
	return true
}

func (h *host) record(c *talk, out map[string]string) {
	h.t.Helper()
	shared := map[string][]int{}
	var lines []ran
	for {
		m := c.next()
		if done := m["done"]; done != nil {
			if string(done) != "7" {
				h.t.Fatalf("the plug-in is done with %s", done)
			}
			break
		}
		switch {
		case m["facts"] != nil:
			var raw []json.RawMessage
			if err := json.Unmarshal(m["facts"], &raw); err != nil {
				h.t.Fatal(err)
			}
			for _, one := range raw {
				var q question
				var two [2]json.RawMessage
				if err := errors.Join(json.Unmarshal(one, &two), json.Unmarshal(two[0], &q)); err != nil {
					h.t.Fatal(err)
				}
				c.facts = append(c.facts, numbered{q, string(two[1])})
			}
		case m["shared"] != nil:
			var s struct {
				Name  string
				Asked []int
			}
			if err := json.Unmarshal(m["shared"], &s); err != nil {
				h.t.Fatal(err)
			}
			shared[s.Name] = s.Asked
		case m["ran"] != nil:
			var r ran
			if err := json.Unmarshal(m["ran"], &r); err != nil {
				h.t.Fatal(err)
			}
			lines = append(lines, r)
		}
	}
	for _, r := range lines {
		k := kept{ended: r.Ended, facts: map[question]string{}, parts: len(r.Parts) > 0}
		if r.Complete != true {
			k.why = fmt.Sprint(r.Complete)
		}
		var numbers []int
		for _, p := range append(r.Parts, part{Asked: r.Asked}) {
			for _, a := range p.Asked {
				numbers = append(numbers, int(a.(float64)))
			}
		}
		for _, name := range r.Shared {
			numbers = append(numbers, shared[name]...)
		}
		for _, n := range numbers {
			k.facts[c.facts[n].question] = c.facts[n].answer
		}
		h.records[r.Unit] = k
		out[r.Unit] = r.Ended
	}
}

// project copies testdata/project, whose Go files end in .txt so that no tool takes them for ours.
func project(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	from := filepath.Join("testdata", "project")
	err := filepath.WalkDir(from, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		to := filepath.Join(root, strings.TrimSuffix(rel, ".txt"))
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return err
		}
		return os.WriteFile(to, data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func newHost(t *testing.T) *host {
	t.Helper()
	rewriter := os.Getenv("GOTESTS_REWRITE")
	if rewriter != "" {
		// Bazel names it from the directory that holds the checkout's files, two or more above this one.
		if out, err := filepath.Abs(filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), rewriter)); err == nil {
			rewriter = out
		}
	} else if rewriter = filepath.Join(t.TempDir(), "rewrite"); true {
		buildRewriter(t, rewriter)
	}
	keep := t.TempDir()
	proven(t, keep)
	cache := t.TempDir()
	t.Cleanup(func() { openPlaces(cache) })
	return &host{t: t, root: project(t), args: []string{"-rewrite", rewriter, "-keep", keep}, records: map[string]kept{}, cache: cache}
}

// proofFiles are what the plug-in finds out of the go command here, by their names. It takes a while and is the same for each test.
var proofFiles = sync.OnceValues(func() (map[string][]byte, error) {
	keep, err := os.MkdirTemp("", "proven-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(keep)
	settings, err := settingsOf(context.Background(), keep)
	if err != nil {
		return nil, err
	}
	var all proofs
	cachesOf(settings, func(command string) bool { return all.looks(context.Background(), command, settings["GOROOT"], keep) })
	files := map[string][]byte{}
	entries, err := os.ReadDir(keep)
	for _, e := range entries {
		if files[e.Name()], err = os.ReadFile(filepath.Join(keep, e.Name())); err != nil {
			break
		}
	}
	return files, err
})

func proven(t *testing.T, keep string) {
	t.Helper()
	files, err := proofFiles()
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(keep, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func buildRewriter(t *testing.T, rewriter string) {
	t.Helper()
	if out, err := exec.Command("go", "build", "-o", rewriter, "github.com/sjawhar/legion/tools/reusego/rewrite").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func (h *host) write(name, text string) {
	h.t.Helper()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(h.root, name)), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.root, name), []byte(text), 0o644); err != nil {
		h.t.Fatal(err)
	}
}

func (h *host) edit(name, from, to string) {
	h.t.Helper()
	data, err := os.ReadFile(filepath.Join(h.root, name))
	if err != nil {
		h.t.Fatal(err)
	}
	if !strings.Contains(string(data), from) {
		h.t.Fatalf("%s holds no %q", name, from)
	}
	h.write(name, strings.Replace(string(data), from, to, 1))
}

// edits makes one edit after the other, and compares the tests that settle says ran after each with those
// that used what the edit changed. Nobody sees which test read a variable that the engine gives, so each counts for all.
func edits(h *host, settle func() []string) {
	t := h.t
	all := []string{"ExampleGreeting", "TestArea", "TestConfig", "TestCount", "TestDescribe", "TestGreeting", "TestHookIsRead", "TestHookIsSet", "TestServerFirst", "TestServerSecond", "TestSkips", "TestWritesItsOwn"}
	expect := func(what string, tests ...string) {
		t.Helper()
		slices.Sort(tests)
		if got := settle(); !slices.Equal(got, tests) {
			t.Errorf("after %s these ran:\n  %s\nwant\n  %s", what, strings.Join(got, " "), strings.Join(tests, " "))
		}
	}
	expect("the first run", all...)
	expect("no edit")

	h.edit("shape/shape.go", "// Package shape holds types.", "// Package shape holds other types.")
	expect("a comment")
	h.edit("shape/shape.go", `return "unused"`, `return "still unused"`)
	expect("an edit to a function that no test runs")
	h.edit("shape/shape.go", "const Sides = 4", "const Sides = 2 + 2")
	expect("a constant with the value it had")

	h.edit("store/store.go", `return "one"`, `return "o" + "ne"`)
	expect("an edit to what starts the server that one test starts and two use", "TestServerFirst", "TestServerSecond")

	h.edit("project_test.go", "Side: 3}).Area(); got != 9", "Side: 4}).Area(); got != 16")
	expect("an edit to one subtest", "TestArea")

	h.write("shape/string.go", "package shape\n\nfunc (s Square) Double() int { return 2 * s.Side }\n")
	expect("a new file with a method of a type that two tests use", "TestArea", "TestDescribe")

	h.write("data/b", "b")
	expect("a new file in a directory that one test lists", "TestCount")
	h.write("config.txt", "there")
	expect("a file that one test looked for and did not find", "TestConfig")
	h.env = append(h.env, "PROJECT_NAME=you")
	expect("a variable that one function reads", all...)

	h.write("shape/aaa.go", "package shape\n\nfunc init() {}\n")
	expect("a new first file with an empty init", all...)
	h.write("shape/special.go", "//go:build special\n\npackage shape\n\nvar Loaded = make([]int, len(\"x\"))\n")
	expect("a new file that the build tags leave out")
	h.args = append(h.args, "-tags", "special")
	expect("the tag that brings the file in", all...)
	expect("no edit, once more")
}

func TestTestsThatDoNotChangeEachOtherAreKeptWithWhatTheyShare(t *testing.T) {
	h := newHost(t)
	h.args = append(h.args, "-together")
	h.settle()
	if ran := h.settle(); len(ran) != 1 || ran["TestSkips"] == "" {
		t.Errorf("with no edit %v ran, want TestSkips alone", ran)
	}
	h.edit("store/store.go", `return "one"`, `return "o" + "ne"`)
	if ran := slices.Sorted(maps.Keys(h.settle())); !slices.Equal(ran, []string{"TestServerFirst", "TestServerSecond", "TestSkips"}) {
		t.Errorf("after an edit to what starts the server that one test starts and two use, %v ran", ran)
	}
}

// No code writes the variable: a method makes the value once, behind the pointer that the variable holds.
func TestATestThatIsGivenAValueThatAMethodMadeDependsOnWhatMadeIt(t *testing.T) {
	h := only(t, map[string]string{
		"p.go":      "package project\n\nimport \"sync\"\n\ntype cache struct {\n\tonce sync.Once\n\tsaid string\n}\n\nvar kept = &cache{}\n\nfunc (c *cache) Load() string {\n\tc.once.Do(func() { c.said = fetch() })\n\treturn c.said\n}\n\nfunc fetch() string { return \"fetched\" }\n",
		"p_test.go": "package project\n\nimport \"testing\"\n\nfunc TestFirst(t *testing.T) { t.Log(kept.Load()) }\n\nfunc TestSecond(t *testing.T) { t.Log(kept.Load()) }\n\nfunc TestThird(t *testing.T) {}\n",
	})
	h.args = append(h.args, "-together")
	h.settle()
	if ran := h.settle(); len(ran) != 0 {
		t.Errorf("with no edit %v ran", ran)
	}
	h.edit("p.go", `return "fetched"`, `return "other"`)
	if ran := slices.Sorted(maps.Keys(h.settle())); !slices.Equal(ran, []string{"TestFirst", "TestSecond"}) {
		t.Errorf("after an edit to what makes the value that the first test makes and the second is given, %v ran", ran)
	}
}

func TestATestThatEndsItsProcessLeavesTheOthersAsTheyAre(t *testing.T) {
	h := newHost(t)
	h.write("ends_test.go", "package project\n\nimport \"testing\"\n\nfunc TestPanics(t *testing.T) { panic(\"no\") }\n")
	for test, ended := range h.settle() {
		if want := map[bool]string{true: "failed", false: "done"}[test == "TestPanics"]; ended != want {
			t.Errorf("%s is %s, want %s", test, ended, want)
		}
	}
	if ran := slices.Sorted(maps.Keys(h.settle())); !slices.Equal(ran, []string{"TestPanics", "TestSkips"}) {
		t.Errorf("with no edit %v ran", ran)
	}
}

func TestATestThatEndsTheProcessLeavesTheOthersToRunAgain(t *testing.T) {
	h := newHost(t)
	h.args = append(h.args, "-together")
	h.write("ends_test.go", "package project\n\nimport \"testing\"\n\nfunc TestPanics(t *testing.T) { panic(\"no\") }\n\nfunc TestZLast(t *testing.T) {}\n")
	for test, ended := range h.settle() {
		want := "not_run"
		switch test {
		case "TestPanics":
			want = "failed"
		case "ExampleGreeting":
			want = "done"
		}
		if ended != want {
			t.Errorf("%s is %s, want %s", test, ended, want)
		}
	}
	h.edit("ends_test.go", `panic("no")`, `t.Log("yes")`)
	for test, ended := range h.settle() {
		if ended != "done" {
			t.Errorf("%s is %s once nothing ends the process", test, ended)
		}
	}
}

// The engine kills a plug-in that takes too long and starts another, which would share the tree with the first
// one's tests.
func TestATestEndsWithThePluginThatStartedIt(t *testing.T) {
	h := newHost(t)
	h.write("waits_test.go", waits)
	c := h.start()
	c.say(map[string]any{"run": map[string]any{"id": 1, "units": []map[string]string{{"unit": root + "TestWaits"}}}})
	number := h.number()
	if err := c.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	h.gone(number, "its plug-in was killed")
}

// zombie says whether a process has ended and nobody has asked for its end yet.
func zombie(number int) bool {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", number))
	_, rest, _ := strings.Cut(string(data), ") ")
	return err == nil && strings.HasPrefix(rest, "Z")
}
