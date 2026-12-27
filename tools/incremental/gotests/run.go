package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/legion/tools/incremental/gotests/marks"
	"github.com/sjawhar/legion/tools/incremental/gotests/uses"
	"github.com/sjawhar/legion/tools/testkeys/analysis"
)

// longest is the most bytes of test names that one process is given. Linux refuses a single argument of
// more than 128 KiB.
const longest = 100 << 10

// leftover is how long a program that a test left running may hold the output of its process.
const leftover = 5 * time.Second

// batches says which tests share a process: none, unless they are to run together. Together, an example still
// has a process of its own, because it takes no testing value and so nothing says what it alone ran.
func batches(names []string, together bool) [][]string {
	if !together {
		return slices.Collect(slices.Chunk(names, 1))
	}
	var out [][]string
	var tests []string
	size := 0
	for _, name := range names {
		if strings.HasPrefix(name, "Example") {
			out = append(out, []string{name})
			continue
		}
		if size += len(name) + 1; size > longest {
			out, tests, size = append(out, tests), nil, len(name)+1
		}
		tests = append(tests, name)
	}
	if len(tests) > 0 {
		out = append([][]string{tests}, out...)
	}
	return out
}

// process is one run of the test binary.
type process struct {
	asked    []string
	outcomes map[string]outcome
	// exit says what was wrong with the end of the process, and is empty where nothing was.
	exit  string
	marks marks.Process
	// blind says why the marks and the analysis do not show what the process ran, and is empty where they do.
	blind string
	home  home
	// watched is the recorded binary where the engine watches the process, and else empty.
	watched string
	// numbers are those of the process and of each copy of itself that it started.
	numbers []string
}

// runner runs tests of one recorded binary, in the directory of their package.
type runner struct {
	binary, dir string
	limit       time.Duration
	to          io.Writer
	// marks is a directory that gets the marks of each process, or empty.
	marks  string
	unitOf func(test string) string
}

// start runs these tests in one process.
func (r *runner) start(ctx context.Context, names []string) (process, error) {
	p := process{asked: names, home: newHome()}
	// A test can leave a file there that nobody but it may remove.
	defer func() { _ = os.RemoveAll(string(p.home)) }()
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = regexp.QuoteMeta(name)
	}
	// go test gives -test.paniconexit0 as well, so that a test that ends the process with 0 fails.
	command := []string{r.binary, "-test.v=test2json", "-test.count=1", "-test.paniconexit0", "-test.timeout=" + r.limit.String(), "-test.run=^(" + strings.Join(quoted, "|") + ")$"}
	if os.Getenv(markVariable) != "" {
		self, err := os.Executable()
		if err != nil {
			return p, err
		}
		starter := []string{self, "marked", string(p.home)}
		for _, name := range names {
			starter = append(starter, r.unitOf(name))
		}
		p.watched, command = r.binary, slices.Concat(starter, []string{"--"}, command)
	} else if err := p.home.make(); err != nil {
		return p, err
	}
	cmd := exec.CommandContext(ctx, command[0], command[1:]...)
	cmd.Dir, cmd.SysProcAttr = r.dir, endWithUs()
	cmd.Env = append(os.Environ(), "LEGION_RECORD_RAW="+p.home.marks(), "LEGION_RECORD_WHOLE=1", "TMPDIR="+p.home.temp(), "PWD="+r.dir)
	// A program that a test left running can hold the output open. go test waits a little for it, and then
	// calls the run failed.
	cmd.WaitDelay = leftover
	out, said := io.Pipe()
	cmd.Stdout, cmd.Stderr = said, r.to
	if err := cmd.Start(); err != nil {
		return p, err
	}
	heard := make(chan map[string]outcome)
	go func() { heard <- read(out, r.to) }()
	err := cmd.Wait()
	_ = said.Close()
	p.outcomes = <-heard
	var failed *exec.ExitError
	switch {
	case errors.As(err, &failed):
		p.exit = fmt.Sprintf("the process then ended with %d", failed.ExitCode())
	case errors.Is(err, exec.ErrWaitDelay):
		p.exit = "a program that it started still held its output"
	case err != nil:
		return p, err
	}
	number := []byte(strconv.Itoa(cmd.Process.Pid))
	if p.watched != "" {
		if number, err = os.ReadFile(p.home.number()); err != nil {
			return p, fmt.Errorf("%s started no test: %w", command[0], err)
		}
	}
	p.blind = p.read(p.home.marks(), string(number)+".jsonl")
	if r.marks != "" {
		return p, os.CopyFS(filepath.Join(r.marks, strings.Replace(filepath.Base(string(p.home)), "gotest", "marks", 1)), os.DirFS(p.home.marks()))
	}
	return p, nil
}

// read takes the marks of the process that this program started, which wrote the file main, and says why
// they do not show all that ran. A test can start the test binary again. What such a process ran is in
// a file of its own, and nothing says which test started it, so it is shared by all of them.
func (p *process) read(raw, main string) string {
	blind := "the process wrote no marks"
	entries, err := os.ReadDir(raw)
	if errors.Is(err, os.ErrNotExist) {
		return blind
	} else if err != nil {
		return err.Error()
	}
	for _, e := range entries {
		p.numbers = append(p.numbers, strings.TrimSuffix(e.Name(), ".jsonl"))
		one, err := marks.Read(filepath.Join(raw, e.Name()))
		if err != nil {
			return err.Error()
		}
		if e.Name() == main {
			blind = ""
			p.marks.Tests = one.Tests
		} else {
			for _, t := range one.Tests {
				one.Shared = append(one.Shared, t.Decls...)
				one.SharedSeen = append(one.SharedSeen, t.Seen...)
			}
		}
		p.marks.Shared = append(p.marks.Shared, one.Shared...)
		p.marks.SharedSeen = append(p.marks.SharedSeen, one.SharedSeen...)
		p.marks.Why = cmp.Or(p.marks.Why, one.Why)
	}
	return cmp.Or(blind, p.marks.Why)
}

// ends says how each asked test ended, in the engine's words. Where the process died, the test that ended
// it is failed, and one that it kept from its end is not run. Nothing says which of several tests running
// at once ended the process, unless one of them is reported as failed, so then each of them is failed.
// A test that skips itself is done, as it is for go test, and its record is never complete, so it is
// asked each time.
func (p *process) ends() map[string]ran {
	died := 0
	culprit := false
	for _, name := range p.asked {
		switch o := p.outcomes[name]; {
		case o.word == wordRunning:
			died++
		case o.word == "fail":
			culprit = true
		}
	}
	out := map[string]ran{}
	for _, name := range p.asked {
		o := p.outcomes[name]
		r := ran{TookMS: o.took.Milliseconds(), Word: o.word}
		switch {
		case !o.started:
			r.Ended, r.Word = "not_run", "the process never started it"
		case o.word == "pass" && p.exit != "" && died == 0 && !culprit:
			r.Ended, r.Word = "failed", "it passed, and "+p.exit
		case o.word == "pass", o.word == "skip":
			r.Ended = "done"
		case o.word == wordPaused, o.word == wordRunning && died > 1 && culprit:
			r.Ended = "not_run"
		default:
			r.Ended = "failed"
		}
		out[name] = r
	}
	// Every test that never started would be asked for again. Where nothing in this process says that a
	// test ended it, the next process would end the same way.
	if died == 0 && !culprit {
		for name, r := range out {
			if r.Ended == "not_run" {
				r.Ended = "failed"
				r.Word = strings.TrimSpace("the process ran no such test; " + p.exit)
				out[name] = r
			}
		}
	}
	return out
}

// facts numbers each fact once, from the start of the plug-in on. New ones are said before the first line
// that names them, so one process is reported at a time.
type facts struct {
	mu    sync.Mutex
	at    map[fact]int
	fresh []any
}

func (f *facts) number(q question, answer any) any { return f.add(fact{q, answer}, fact{q, answer}) }

// alone is a question that the engine answers, after the run.
func (f *facts) alone(q question) any { return f.add(fact{question: q}, q) }

func (f *facts) add(key fact, line any) any {
	i, ok := f.at[key]
	if !ok {
		i = len(f.at)
		f.at[key] = i
		f.fresh = append(f.fresh, line)
	}
	return i
}

// word is what somebody else has shown about the tests of a package, which no run of the plug-in can.
//
// together: no test changes the result of another one, so they can share a process. watched: in a traced run
// of all of them, no process looked at a file, reached a server or started a program that the records do not
// name. Go's test logger reports what the os package does; a raw system call, a connection and what a started
// program does are not in it. So without this word the plug-in vouches for no process, and the engine has to
// watch it (marked.go).
type word struct{ together, watched bool }

// say reports one process: its shared questions, and each of its tests.
//
// Where the engine watched the process, it knows what each test looked at better than the marks do. The plug-in then says
// only what the engine cannot see: which part of the binary each test used. The binary itself is another file at each
// build, and the declarations stand for it.
func (p *process) say(to *speaker, f *facts, b *analysis.Binary, root, name string, w word, unitOf func(test string) string) error {
	run := uses.Of(p.marks, b)
	f.mu.Lock()
	defer f.mu.Unlock()
	shared := sharedLine{Name: name, Asked: []any{f.number(own(kindBuild, b.Name), b.Build), f.number(own(kindOrder, b.Name), b.Order)}}
	code := codeOf(b)
	named := func(id string) any { return f.number(own(kindCode, id), code(id)) }
	decl := func(i int32) any { return named(b.Uses[i].ID) }
	for _, main := range both(b.Path, "TestMain") {
		shared.Asked = append(shared.Asked, named(main))
	}
	for _, i := range run.Shared {
		shared.Asked = append(shared.Asked, decl(i))
	}
	shared.Asked = append(shared.Asked, f.number(own(kindProcessors, ""), processors()))
	if p.watched == "" {
		for _, q := range runtimeReads {
			shared.Asked = append(shared.Asked, f.alone(q))
		}
	}
	blind := p.blind
	looks := func(list []marks.Seen) (asked []any) {
		if p.watched != "" {
			return nil
		}
		for _, s := range list {
			q, why := p.outside(f, root, s)
			asked, blind = append(asked, q...), cmp.Or(blind, why)
		}
		return asked
	}
	shared.Asked = append(shared.Asked, looks(p.marks.SharedSeen)...)
	of := map[string]uses.Test{}
	for _, t := range run.Tests {
		of[t.Name] = t
	}
	ends := p.ends()
	var lines []ran
	for _, test := range p.asked {
		r := ends[test]
		r.Unit, r.Shared = unitOf(test), []string{name}
		t, marked := of[test]
		// Both test packages can hold a test of this name, and go test runs both.
		for _, id := range both(b.Path, test) {
			r.Asked = append(r.Asked, named(id))
		}
		for _, i := range slices.Concat(t.Own, t.Left) {
			r.Asked = append(r.Asked, decl(i))
		}
		for _, m := range p.marks.Tests {
			if m.Name == test || slices.Contains(t.From, m.Name) {
				r.Asked = append(r.Asked, looks(m.Seen)...)
			}
		}
		switch {
		case r.Word == "skip":
			r.Complete = "it skipped itself"
		case blind != "":
			r.Complete = blind
		case !marked && len(p.asked) > 1:
			r.Complete = "no mark names it"
		case t.Unknown != "":
			r.Complete = "the analysis does not hold " + t.Unknown + ", which it ran"
		case p.exit != "":
			r.Complete = "it shared its process with other tests, and " + p.exit
		default:
			r.Complete = true
		}
		if w.watched {
			r.ObservedBy = "plug-in"
		}
		if p.watched != "" {
			r.Parts, r.Asked = []part{{Files: []string{p.watched}, Asked: r.Asked}}, nil
			if p.onlyCounts(b, run) {
				r.Parts = append(r.Parts, part{Files: container, Asked: []any{f.number(own(kindProcessors, ""), processors())}})
			}
		}
		lines = append(lines, r)
	}
	if len(f.fresh) > 0 {
		if err := to.tell("facts", f.fresh); err != nil {
			return err
		}
		f.fresh = nil
	}
	if err := to.tell("shared", shared); err != nil {
		return err
	}
	for _, r := range lines {
		if err := to.tell("ran", r); err != nil {
			return err
		}
	}
	return nil
}

// container is what the Go runtime of each program reads as it starts, to count the processors that it may use. All of it
// is another text in each container, so no record that names it would hold on another machine.
var container = []string{"/proc/self/cgroup", "/proc/self/mountinfo", "/sys/fs/cgroup"}

// onlyCounts says whether nothing but the Go runtime can have looked at container. Then the count of processors stands for
// it. The marks tell what Go code looked at through the os package, and the analysis which functions of this project can
// look below it. A package of another module that does so, to read one of these, is not seen here.
func (p *process) onlyCounts(b *analysis.Binary, run uses.Process) bool {
	looked := func(s marks.Seen) bool {
		// Of a process by its number too, as in /proc/123/cgroup.
		name, isProc := strings.CutPrefix(s[1], "/proc/")
		return s[0] != "getenv" && (isProc && slices.Contains([]string{"cgroup", "mountinfo"}, filepath.Base(name)) || strings.HasPrefix(s[1], "/sys/fs/cgroup"))
	}
	below := func(i int32) bool { return b.Uses[i].Below }
	if slices.ContainsFunc(p.marks.SharedSeen, looked) || slices.ContainsFunc(run.Shared, below) {
		return false
	}
	return !slices.ContainsFunc(p.marks.Tests, func(t marks.Test) bool { return slices.ContainsFunc(t.Seen, looked) }) &&
		!slices.ContainsFunc(run.Tests, func(t uses.Test) bool { return slices.ContainsFunc(t.Own, below) })
}

// both are the names that a declaration of this name has in the package under test and in its external test
// package.
func both(path, name string) [2]string { return [2]string{path + "." + name, path + "_test." + name} }

// codeOf answers for a declaration by its name, false where the binary has none of that name.
func codeOf(b *analysis.Binary) func(id string) any {
	code := make(map[string]string, len(b.Uses))
	for _, u := range b.Uses {
		code[u.ID] = u.Code
	}
	return func(id string) any {
		if c, ok := code[id]; ok {
			return c
		}
		return false
	}
}

// runtimeReads is what the Go runtime and the time package look at in every process with no word to the test
// logger, and what changes how a program runs.
var runtimeReads = []question{
	{kind: "variable", of: "GODEBUG"}, {kind: "variable", of: "GOGC"}, {kind: "variable", of: "GOMEMLIMIT"}, {kind: "variable", of: "GOMAXPROCS"}, {kind: "variable", of: "GORACE"},
	{kind: "variable", of: "TZ"}, {kind: "variable", of: "ZONEINFO"}, {kind: "file", of: "/etc/localtime"},
}

// outside turns something that the process looked at into the engine's questions about it, or says why it
// cannot. What stands in the process's own directory, which was empty as it started, the process made.
func (p *process) outside(f *facts, root string, s marks.Seen) (asked []any, why string) {
	kind, name := s[0], s[1]
	if kind == "getenv" {
		if name == "TMPDIR" || name == "PWD" || strings.HasPrefix(name, "LEGION_RECORD_") {
			return nil, ""
		}
		return []any{f.alone(question{kind: "variable", of: name})}, ""
	}
	// A line of the marks holds no byte that is not UTF-8, and has this in its place.
	if strings.ContainsRune(name, utf8.RuneError) {
		return nil, "it looked at a file whose name is not UTF-8"
	}
	if name = plain(name); filepath.Clean(name) == name {
		if p.itself(name) {
			return nil, ""
		}
		if p.home.holds(name) {
			return nil, ""
		}
		if rel, err := filepath.Rel(root, name); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
			name = rel
		}
	}
	at := name
	if !filepath.IsAbs(at) {
		at = root + "/" + at
	}
	if kind == "stat" {
		// os.Lstat is a stat for the logger too, and asks whether the name is a link.
		asked = append(asked, f.alone(question{kind: "link", of: name}))
	}
	// A stat of a directory says that it is one, and nothing of what is in it.
	if info, err := os.Stat(at); kind == "open" && err == nil && info.IsDir() {
		return append(asked, f.alone(question{kind: "dir", of: name})), ""
	}
	return append(asked, f.alone(question{kind: "file", of: name})), ""
}

// itself says whether a file below /proc tells the process no more than what it did so far: the time and the
// memory that it took, its threads, its open files. Like the clock, that has no answer that could be the same
// again. What else stands there, such as its cgroup or its limits, comes from outside, and is asked for.
func (p *process) itself(name string) bool {
	rest, ok := strings.CutPrefix(name, "/proc/")
	if !ok {
		return false
	}
	of, file, _ := strings.Cut(rest, "/")
	file, _, _ = strings.Cut(file, "/")
	return (of == "self" || slices.Contains(p.numbers, of)) &&
		slices.Contains([]string{"fd", "fdinfo", "io", "maps", "sched", "schedstat", "smaps", "smaps_rollup", "stat", "statm", "status", "task"}, file)
}

// plain gives a path without its ".." where that names the same file. After a link, ".." leads to the parent
// of what the link names, which the text does not say.
func plain(name string) string {
	clean := filepath.Clean(name)
	if !strings.Contains(name, "..") {
		return clean
	}
	was, err := os.Stat(name)
	if err != nil {
		return name
	}
	if is, err := os.Stat(clean); err != nil || !os.SameFile(was, is) {
		return name
	}
	return clean
}

// inTurn runs these processes, at most jobs of them at the same time, and hands each to ended as it ends,
// one after the other.
func (r *runner) inTurn(ctx context.Context, all [][]string, jobs int, ended func(int, process) error) error {
	type end struct {
		at      int
		process process
		err     error
	}
	done := make(chan end, len(all))
	slots := make(chan struct{}, jobs)
	for i, batch := range all {
		go func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			one, err := r.start(ctx, batch)
			done <- end{i, one, err}
		}()
	}
	var failed error
	for range all {
		e := <-done
		if failed = errors.Join(failed, e.err); failed == nil {
			failed = ended(e.at, e.process)
		}
	}
	return failed
}

func limitOr(limit time.Duration) time.Duration { return cmp.Or(limit, 10*time.Minute) }
