package main

import (
	"bufio"
	"bytes"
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
	"time"

	"github.com/sjawhar/envoy/testwait"
)

// TestMain runs the plug-in itself where the test below starts this binary as one.
func TestMain(m *testing.M) {
	// gcc starts this program with "parent" (compiler.go), and whichever test asked it to is no plug-in.
	if os.Getenv("GOTESTS_PLUGIN") != "" || len(os.Args) > 1 && os.Args[1] == "parent" {
		main()
		os.Exit(0)
	}
	if err := fillBuildCache(); err != nil {
		fmt.Fprintln(os.Stderr, "gotests:", err)
		os.Exit(1)
	}
	os.Exit(testwait.Run(m))
}

// fillBuildCache gives the go command a build cache of this process's own that holds the standard library already compiled
// (build_cache.bzl). Bazel can hand each shard the same GOCACHE (--test_env), and a copy into a cache that another shard uses
// shortens files that its go command has mapped: SIGBUS.
func fillBuildCache() error {
	filled := os.Getenv("GOTESTS_BUILD_CACHE")
	if filled == "" {
		return nil
	}
	to, err := os.MkdirTemp(os.Getenv("TEST_TMPDIR"), "go-build-")
	if err != nil {
		return err
	}
	if err := os.Setenv("GOCACHE", to); err != nil {
		return err
	}
	return copyBuildCache(filled, to)
}

func copyBuildCache(filled, to string) error {
	from, err := inBazel(filled)
	if err != nil {
		return err
	}
	// A copy, since the go command writes in its cache and sets the times of what it takes from it.
	if said, err := exec.Command("cp", "-RL", "--reflink=auto", "--no-preserve=mode", from+"/.", to).CombinedOutput(); err != nil {
		return fmt.Errorf("copy the build cache: %w: %s", err, said)
	}
	return nil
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
	// accepts are what the engine is told to leave out besides what the plug-in's own process used, and terminal is a run at a terminal.
	// Where it is quiet too, only its standard error goes elsewhere. The terminal has rows lines, of 80 columns.
	accepts  []string
	terminal bool
	quiet    bool
	rows     uint16
	// rewriter is the program of the first arguments, where a prepared binary has taken their place.
	rewriter string
	args     []string
	records  map[string]kept
	// of is the package that a plain go test is given, where that is not the one at the root.
	of    string
	cache string
	// stderr takes what the plug-in and the tests say, where that is not only for a failure.
	stderr io.Writer
	// analysed says how often the last run of keptBy analysed each binary.
	analysed map[string]int
}

// ownCache is a build cache for this test alone. It holds nothing that a test compiled: only the standard library, where Bazel gave
// that ([fillBuildCache]).
func ownCache(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	asNew(t, dir)
	return dir
}

// asNew takes out of a cache of [ownCache] all that a test compiled.
func asNew(t *testing.T, cache string) {
	t.Helper()
	if err := os.RemoveAll(cache); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	if filled := os.Getenv("GOTESTS_BUILD_CACHE"); filled != "" {
		if err := copyBuildCache(filled, cache); err != nil {
			t.Fatal(err)
		}
	}
}

// share is what one of several tests takes of a long table: each row whose number leaves this rest. In Bazel a test may take a minute
// (bazel/casecap), and several of them run at once.
type share struct{ rest, of int }

func (s share) has(row int) bool { return row%s.of == s.rest }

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
	word  string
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
	// As the engine does where it records what a test uses. Nobody looks at the marks here.
	cmd.Env = append(h.environ(), "GOTESTS_PLUGIN=1", markVariable+"="+filepath.Join(h.t.TempDir(), "marks"))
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
	if h.stderr != nil {
		cmd.Stderr = h.stderr
	}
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
		k := kept{ended: r.Ended, word: r.Word, facts: map[question]string{}, parts: len(r.Parts) > 0}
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

// fromBazel gives the whole path of a program that the environment names.
func fromBazel(t *testing.T, program string) string {
	t.Helper()
	whole, err := inBazel(program)
	if err != nil {
		t.Fatal(err)
	}
	return whole
}

// inBazel gives the whole path of what the environment names. Bazel names it from the directory that holds the checkout's
// files, two or more above this one.
func inBazel(name string) (string, error) {
	if filepath.IsAbs(name) {
		return name, nil
	}
	return filepath.Abs(filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), name))
}

func newHost(t *testing.T) *host {
	t.Helper()
	rewriter := os.Getenv("GOTESTS_REWRITE")
	if rewriter != "" {
		rewriter = fromBazel(t, rewriter)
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
	if out, err := exec.Command("go", "build", "-o", rewriter, "github.com/sjawhar/legion/tools/incremental/gotests/reusego/rewrite").CombinedOutput(); err != nil {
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
	if ran := h.settle(); len(ran) != 0 {
		t.Errorf("with no edit %v ran", ran)
	}
	h.edit("store/store.go", `return "one"`, `return "o" + "ne"`)
	if ran := slices.Sorted(maps.Keys(h.settle())); !slices.Equal(ran, []string{"TestServerFirst", "TestServerSecond"}) {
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
	if ran := slices.Sorted(maps.Keys(h.settle())); !slices.Equal(ran, []string{"TestPanics"}) {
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

// ends holds a test for each way in which a process can end while the test runs.
const ends = `package project

import (
	"os"
	"syscall"
	"testing"
	"time"
)

func TestExits(t *testing.T) { os.Exit(3) }

func TestIsKilled(t *testing.T) {
	_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
	time.Sleep(time.Minute)
}
`

func TestATestThatEndsItsProcessIsSaidWithHowItEnded(t *testing.T) {
	h := only(t, map[string]string{"p.go": "package project\n", "p_test.go": ends})
	h.settle()
	for test, want := range map[string]string{
		"TestExits":    "the process ended while it ran, with exit status 3",
		"TestIsKilled": "the process ended while it ran, with signal: killed",
	} {
		if got := h.records[root+test]; got.ended != "failed" || got.word != want {
			t.Errorf("%s is %s: %q, want failed: %q", test, got.ended, got.word, want)
		}
	}
}

// says holds a test whose text does not fit into one pipe.
const says = `package project

import (
	"fmt"
	"strings"
	"testing"
)

func TestSaysMuch(t *testing.T) {
	for range 130 {
		fmt.Println(strings.Repeat("x", 1000))
	}
}
`

// slow takes nothing for a while from the first text of a test on. How long that is, is what its test is about, so nothing else
// can end this wait.
type slow struct {
	once sync.Once
	wait time.Duration
}

func (s *slow) Write(text []byte) (int, error) {
	if bytes.Contains(text, []byte("xxx")) {
		s.once.Do(func() { <-time.NewTimer(s.wait).C })
	}
	return len(text), nil
}

// Whoever takes the output of the plug-in can be busy for longer than a program that a test leaves may hold the output of the test.
func TestATestIsHeardHoweverLateItsOutputIsTaken(t *testing.T) {
	h := only(t, map[string]string{"p.go": "package project\n", "p_test.go": says})
	h.args = append(h.args, "-timeout", "30s")
	h.stderr = &slow{wait: limits{time: 30 * time.Second}.leftover() + 2*time.Second}
	h.settle()
	if got := h.records[root+"TestSaysMuch"]; got.ended != "done" || got.word != "pass" {
		t.Errorf("a test that passed, and whose output was taken late, is %s: %q", got.ended, got.word)
	}
}

// binary is where the plug-in builds the test binary of a package, the first one or a later one that is there beside it.
func (h *host) binary(of string, n int) string {
	return filepath.Join(h.cache, "gotests", "0", fmt.Sprintf("%s-%d", digest("binary", of)[:12], n), "binary", filepath.Base(of)+".test")
}

// The engine asks about the files that a test used when it takes the end of the test, and that can be after the plug-in has said the last word
// of the run.
func TestTheBinaryStaysUntilTheEngineHasSaidItsLastWord(t *testing.T) {
	h := only(t, map[string]string{"p.go": "package project\n\nfunc one() int { return 1 }\n", "p_test.go": "package project\n\nimport \"testing\"\n\nfunc TestOne(t *testing.T) { t.Log(one()) }\n"})
	of, _, _ := strings.Cut(root, " ")
	at := func(n int) string { return h.binary(of, n) }
	// None of the four runs tells the plug-in that the engine has taken the end of another one.
	h.args = append(h.args, "-p", "4")
	c := h.start()
	run := func(what string, n int) os.FileInfo {
		t.Helper()
		out := map[string]string{}
		c.say(map[string]any{"run": map[string]any{"id": 7, "units": []map[string]string{{"unit": root + "TestOne"}}}})
		if h.record(c, out); out[root+"TestOne"] != "done" {
			t.Fatalf("%s: %v", what, out)
		}
		there, err := os.Stat(at(n))
		if err != nil {
			t.Fatalf("%s is over, and the engine can still ask: %v", what, err)
		}
		return there
	}
	same := func(x, y os.FileInfo) bool { return os.SameFile(x, y) && x.ModTime().Equal(y.ModTime()) }
	first := run("the first run", 0)
	if again := run("a second run", 0); !same(first, again) {
		t.Error("a second run with no edit put another file in the place of the binary")
	}
	// Then the plug-in analyses the binary again, and finds the same.
	h.write("p.go", "package project\n\nfunc one() int { return 1 }\n")
	if again := run("a run after p.go was written with what it held", 0); !same(first, again) {
		t.Error("a run after p.go was written with what it held put another file in the place of the binary")
	}
	if _, err := os.Stat(at(1)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a run after p.go was written with what it held built the same binary a second time: %v", err)
	}
	h.edit("p.go", "return 1", "return 2")
	if other := run("a run after an edit", 1); other.ModTime().Equal(first.ModTime()) {
		t.Error("a run after an edit used the binary from before it")
	}
	if still, err := os.Stat(at(0)); err != nil || !same(first, still) {
		t.Errorf("a run after an edit took the binary away about which the engine can still ask: %v", err)
	}
	if err := errors.Join(c.in.Close(), c.cmd.Wait()); err != nil {
		t.Fatal(err)
	}
	for n := range 2 {
		if _, err := os.Stat(at(n)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the engine has said its last word, and binary %d stays: %v", n, err)
		}
	}
}

// The engine says of each run request when it asks nothing any more about its tests, and then their binary can go once another one needs
// the room: a run of many packages has no room for all of them.
func TestABinaryGoesOnceTheEngineHasTakenTheEndOfEachRunFromIt(t *testing.T) {
	passes := "package p\n\nimport \"testing\"\n\nfunc TestOne(t *testing.T) {}\nfunc TestTwo(t *testing.T) {}\n"
	began, let := filepath.Join(t.TempDir(), "began"), filepath.Join(t.TempDir(), "go on")
	h := only(t, map[string]string{"b/p_test.go": passes, "c/p_test.go": passes, "d/p_test.go": passes, "a/p_test.go": `package p

import (
	"os"
	"testing"
	"time"
)

func TestOne(t *testing.T) {
	if err := os.WriteFile(` + strconv.Quote(began) + `, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(5 * time.Minute); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(` + strconv.Quote(let) + `); err == nil {
			return
		} else if time.Now().After(end) {
			t.Fatal(err)
		}
	}
}
`})
	h.args = append(h.args, "-p", "2", "./...")
	c := h.start()
	run := func(id int, unit string) {
		t.Helper()
		c.say(map[string]any{"run": map[string]any{"id": id, "units": []map[string]string{{"unit": "example.com/project/" + unit}}}})
	}
	ends := func(id int) {
		t.Helper()
		for {
			m := c.next()
			var one ran
			if m["ran"] != nil && (json.Unmarshal(m["ran"], &one) != nil || one.Ended != "done") {
				t.Fatalf("%s", m["ran"])
			}
			if done := m["done"]; done != nil {
				if string(done) != strconv.Itoa(id) {
					t.Fatalf("the plug-in is done with %s, want %d", done, id)
				}
				return
			}
		}
	}
	are := func(when, want string) {
		t.Helper()
		var there []string
		for _, name := range []string{"a", "b", "c", "d"} {
			if _, err := os.Stat(h.binary("example.com/project/"+name, 0)); err == nil {
				there = append(there, name)
			}
		}
		if got := strings.Join(there, " "); got != want {
			t.Errorf("%s the binaries of these are there: %q, want %q", when, got, want)
		}
	}
	run(1, "a TestOne")
	until(t, "the first test began", func() bool { _, err := os.Stat(began); return err == nil })
	taken := func(id int) {
		t.Helper()
		c.say(map[string]any{"taken": id})
	}
	run(2, "b TestOne")
	ends(2)
	are("after the first end", "a b")
	first, err := os.Stat(h.binary("example.com/project/b", 0))
	if err != nil {
		t.Fatal(err)
	}
	taken(2)
	run(3, "b TestTwo")
	ends(3)
	are("where a run came whose binary is one that could go", "a b")
	if again, err := os.Stat(h.binary("example.com/project/b", 0)); err != nil || !os.SameFile(first, again) || !again.ModTime().Equal(first.ModTime()) {
		t.Errorf("the binary was there and was built again: %v", err)
	}
	if err := os.WriteFile(let, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	ends(1)
	run(4, "c TestOne")
	ends(4)
	are("while the engine has taken one of the two runs of b, and not that of a,", "a b c")
	taken(3)
	taken(4)
	run(5, "d TestOne")
	ends(5)
	are("after it has taken all but that of a, which began first,", "a d")
	if err := errors.Join(c.in.Close(), c.cmd.Wait()); err != nil {
		t.Fatal(err)
	}
	are("after the engine has said its last word", "")
}

// Each test uses its binary after its own start, so the engine asks about that file at the end of the test.
func TestTestsThatUseTheirOwnBinaryAreKeptHoweverManyPackagesThereAre(t *testing.T) {
	engine := program(t)
	files := map[string]string{}
	for _, name := range []string{"a", "b", "c", "d", "e", "f"} {
		files[name+"/p_test.go"] = `package p

import (
	"os"
	"os/exec"
	"testing"
)

func TestInner(t *testing.T) {}

func TestStartsItself(t *testing.T) {
	if out, err := exec.Command(os.Args[0], "-test.run=^TestInner$").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
`
	}
	h := only(t, files)
	h.args = append(h.args, "-p", "2", "./...")
	store := t.TempDir()
	if ran, _ := h.engine(engine, store); len(ran) != 12 {
		t.Fatalf("these ran at first: %v, want all 12 tests", ran)
	}
	if ran, _ := h.engine(engine, store); len(ran) != 0 {
		t.Errorf("these ran again after no edit: %v", ran)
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
