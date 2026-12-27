package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testwait"
)

// TestMain runs the plug-in itself where the test below starts this binary as one.
func TestMain(m *testing.M) {
	if args := os.Getenv("GOTESTS_PLUGIN"); args != "" {
		os.Args = append(os.Args[:1], strings.Split(args, "\n")...)
		if err := run(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(testwait.Run(m))
}

// host stands in for the engine: it holds one record for each unit and compares answers, as the
// contract says, with no layer and no store. So these tests show the plug-in alone.
type host struct {
	t       *testing.T
	root    string
	env     []string
	unset   []string
	args    []string
	records map[string]kept
}

type kept struct {
	ended string
	facts map[question]string
	why   string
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
	cmd := exec.Command(os.Args[0])
	cmd.Dir = h.root
	cmd.Env = append(h.environ(), "GOTESTS_PLUGIN="+strings.Join(h.args, "\n"))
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

// environ is what the plug-in's process is given: this one's variables without those of unset, and env.
func (h *host) environ() []string {
	kept := slices.DeleteFunc(os.Environ(), func(e string) bool {
		name, _, _ := strings.Cut(e, "=")
		return slices.Contains(h.unset, name)
	})
	return append(kept, h.env...)
}

// outside answers a question of the engine's own.
func (h *host) outside(q question) string {
	path := q.of
	if !filepath.IsAbs(path) {
		path = filepath.Join(h.root, path)
	}
	switch q.kind {
	case "variable":
		for _, e := range slices.Backward(h.environ()) {
			if value, ok := strings.CutPrefix(e, q.of+"="); ok {
				return "=" + value
			}
		}
		return "none"
	case "link":
		to, err := os.Readlink(path)
		if err != nil {
			return "no link"
		}
		return to
	case "file":
		if info, err := os.Stat(path); err == nil && !info.Mode().IsRegular() {
			return info.Mode().Type().String()
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return "none"
		}
		return fmt.Sprintf("%x", sha256.Sum256(data))
	case "dir":
		entries, err := os.ReadDir(path)
		if err != nil {
			return "none"
		}
		names := ""
		for _, e := range entries {
			names += e.Name() + "\n"
		}
		return names
	}
	h.t.Fatalf("the engine has no question of the kind %s", q.kind)
	return ""
}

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
	var own []question
	for q, answer := range r.facts {
		if q.kind == "own" {
			own = append(own, q)
		} else if h.outside(q) != answer {
			return false
		}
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
				if json.Unmarshal(one, &two) == nil {
					if err := json.Unmarshal(two[0], &q); err != nil {
						h.t.Fatal(err)
					}
					c.facts = append(c.facts, numbered{q, string(two[1])})
				} else if err := json.Unmarshal(one, &q); err != nil {
					h.t.Fatal(err)
				} else {
					c.facts = append(c.facts, numbered{q, h.outside(q)})
				}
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
		k := kept{ended: r.Ended, facts: map[question]string{}}
		if r.Complete != true {
			k.why = fmt.Sprint(r.Complete)
		} else if r.ObservedBy == "" {
			k.why = "nobody watched this process"
		}
		var numbers []int
		for _, a := range r.Asked {
			numbers = append(numbers, int(a.(float64)))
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
	return &host{t: t, root: project(t), args: []string{"-rewrite", rewriter, "-keep", t.TempDir(), "-watched"}, records: map[string]kept{}}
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

func TestAnEditRunsTheTestsThatUsedWhatItChanged(t *testing.T) {
	h := newHost(t)
	edits(h, func() []string { return slices.Sorted(maps.Keys(h.settle())) })
}

// edits makes one edit after the other, and compares the tests that settle says ran after each with those
// that used what the edit changed.
func edits(h *host, settle func() []string) {
	t := h.t
	always := []string{"TestSkips"}
	all := []string{"ExampleGreeting", "TestArea", "TestConfig", "TestCount", "TestDescribe", "TestGreeting", "TestHookIsRead", "TestHookIsSet", "TestServerFirst", "TestServerSecond", "TestSkips", "TestWritesItsOwn"}
	expect := func(what string, tests ...string) {
		t.Helper()
		if len(tests) < len(all) {
			tests = append(slices.Clone(always), tests...)
		}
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
	expect("a variable that one function reads", "TestGreeting", "ExampleGreeting")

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

func TestNothingIsKeptOfAProcessThatNobodyWatched(t *testing.T) {
	h := newHost(t)
	h.args = slices.DeleteFunc(h.args, func(a string) bool { return a == "-watched" })
	all := len(h.settle())
	if again := len(h.settle()); all == 0 || again != all {
		t.Errorf("%d tests ran, and then %d", all, again)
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
	h.write("waits_test.go", `package project

import (
	"fmt"
	"os"
	"testing"
	"time"
)

func TestWaits(t *testing.T) {
	if err := os.WriteFile("number.new", fmt.Appendf(nil, "%d", os.Getpid()), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename("number.new", "number"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Minute)
}
`)
	c := h.start()
	c.say(map[string]any{"run": map[string]any{"id": 1, "units": []map[string]string{{"unit": "example.com/project TestWaits"}}}})
	var number int
	wait := func(what string, done func() bool) {
		t.Helper()
		for range 600 {
			if done() {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatal(what)
	}
	wait("the test never started", func() bool {
		data, err := os.ReadFile(filepath.Join(h.root, "number"))
		if err != nil {
			return false
		}
		number, err = strconv.Atoi(string(data))
		return err == nil
	})
	if err := syscall.Kill(number, 0); err != nil {
		t.Fatalf("the test's process is not there: %v", err)
	}
	if err := c.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(number, syscall.SIGKILL) })
	began := time.Now()
	for syscall.Kill(number, 0) == nil && !zombie(number) {
		if time.Since(began) > 10*time.Second {
			t.Fatal("the test still runs 10 s after its plug-in was killed")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// zombie says whether a process has ended and nobody has asked for its end yet.
func zombie(number int) bool {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", number))
	_, rest, _ := strings.Cut(string(data), ") ")
	return err == nil && strings.HasPrefix(rest, "Z")
}
