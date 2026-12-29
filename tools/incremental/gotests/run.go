package main

import (
	"cmp"
	"context"
	"debug/buildinfo"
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
	// foreign says that code of C runs before Go does, so what the process used before its look at "ready" is not only what
	// Go's own start uses.
	foreign bool
	home    home
	// root is where the project is, by its real path.
	root string
	// binary is the recorded test binary, and dir names the directory that it ran in.
	binary, dir string
	// made is the directory that this plug-in built the binary in. It is empty where somebody else gave the binary.
	made string
	// caches are the directories that the go command remembers in, and results says that it could have taken the result of a
	// test from there.
	caches  []part
	results bool
	limits  limits
	holdsC  bool
}

// arenas is the variable for how many arenas the C library's malloc may have. Where it is not set, malloc counts the
// processors of the machine for its own limit as soon as more than eight threads use it, and then the record of a test
// would hold on no machine of another size. 128 is what it takes itself on 16 processors.
const arenas = "MALLOC_ARENA_MAX"

// counters is the variable by which Go's own tests tell each program of Go where to count how often it is used.
const counters = "TEST_TELEMETRY_DIR"

// runner runs tests of one recorded binary, in the directory of their package.
type runner struct {
	binary, dir string
	// named is dir as the plug-in's answers name it.
	named  string
	limits limits
	holdsC bool
	to     io.Writer
	unitOf func(test string) string
}

// start runs these tests in one process.
func (r *runner) start(ctx context.Context, names []string) (process, error) {
	p := process{asked: names, binary: r.binary, dir: r.named, limits: r.limits, holdsC: r.holdsC}
	units := make([]string, len(names))
	for i, name := range names {
		units[i] = r.unitOf(name)
	}
	at, leave, err := claim(units)
	if err != nil {
		return p, err
	}
	defer leave()
	p.home = at
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = regexp.QuoteMeta(name)
	}
	// go test gives -test.paniconexit0 as well, so that a test that ends the process with 0 fails.
	command := []string{r.binary, "-test.v=test2json", "-test.count=1", "-test.paniconexit0", "-test.timeout=" + r.limits.time.String(), "-test.parallel=" + strconv.Itoa(r.limits.parallel), "-test.run=^(" + strings.Join(quoted, "|") + ")$"}
	self, err := os.Executable()
	if err != nil {
		return p, err
	}
	command = slices.Concat([]string{self, "marked", string(p.home)}, units, []string{"--"}, command)
	cmd := exec.CommandContext(ctx, command[0], command[1:]...)
	cmd.Dir, cmd.SysProcAttr = r.dir, endWithUs()
	cmd.Env = append(os.Environ(), "LEGION_RECORD_RAW="+p.home.marks(), "LEGION_RECORD_WHOLE=1", "TMPDIR="+p.home.temp(), "PWD="+r.dir)
	if _, given := os.LookupEnv(counters); !given {
		cmd.Env = append(cmd.Env, counters+"="+p.home.counters())
	}
	if _, given := os.LookupEnv(arenas); !given {
		cmd.Env = append(cmd.Env, arenas+"=128")
	}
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
	err = cmd.Wait()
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
	number, err := os.ReadFile(p.home.number())
	if err != nil {
		return p, fmt.Errorf("%s started no test: %w", command[0], err)
	}
	p.blind = p.read(p.home.marks(), string(number)+".jsonl")
	p.results = p.uncounted() || p.home.results()
	return p, nil
}

// uncounted says whether the tests started a program in which a go command would not count itself in this home. It can count
// itself nowhere: the user can have switched that off, or the program has a home of its own.
func (p *process) uncounted() bool {
	is := func(looks []marks.Seen) bool {
		return slices.ContainsFunc(looks, func(one marks.Seen) bool { return one[0] == "uncounted" })
	}
	return is(p.marks.SharedSeen) || slices.ContainsFunc(p.marks.Tests, func(t marks.Test) bool { return is(t.Seen) })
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
// A test that skips itself is done, as it is for go test. Where nobody watched it, nobody knows why it did, so its record is
// not complete and it is asked each time.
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
	fresh []fact
}

func (f *facts) number(q question, answer any) any {
	one := fact{q, answer}
	i, ok := f.at[one]
	if !ok {
		i = len(f.at)
		f.at[one] = i
		f.fresh = append(f.fresh, one)
	}
	return i
}

// usesItself says whether these looks show that a test gave the kernel the path of its own binary, as one does that starts it
// again or reads it. A use by another program is not among them. Then the binary counts as a file that is gone, and the test runs.
func (p *process) usesItself(looks []marks.Seen) bool {
	return slices.ContainsFunc(looks, func(one marks.Seen) bool { return one[0] == "whole" && one[1] == p.binary })
}

// say reports one process: its shared questions, and each of its tests.
//
// The engine watches the process and knows what each test looked at (marked.go). The plug-in says what no recorder can
// see: which part of the binary each test used. The binary itself is another file at each build, and the declarations stand
// for it.
func (p *process) say(to *speaker, f *facts, b *analysis.Binary, name string, unitOf func(test string) string) error {
	run := uses.Of(p.marks, b)
	f.mu.Lock()
	defer f.mu.Unlock()
	shared := sharedLine{Name: name, Asked: []any{f.number(own(kindBuild, b.Name), b.Build), f.number(own(kindOrder, b.Name), b.Order)}}
	code, stands := usesOf(b), standingIn(b)
	named := func(id string) any { return f.number(own(kindCode, id), answerFor(kindCode, code[id])) }
	decl := func(i int32) any { return named(b.Uses[i].ID) }
	of := func(questions []question) (out []any) {
		for _, q := range questions {
			switch q.of {
			case kindPlace:
				out = append(out, f.number(q, answerFor(kindPlace, code[q.name])))
			case kindTotal:
				out = append(out, f.number(q, total()))
			case kindWhole:
				out = append(out, f.number(q, b.Digest()))
			case kindPaths:
				out = append(out, f.number(q, b.Paths))
			}
		}
		return out
	}
	for _, main := range both(b.Path, "TestMain") {
		shared.Asked = append(shared.Asked, named(main))
	}
	for _, i := range run.Shared {
		shared.Asked = append(shared.Asked, decl(i))
	}
	shared.Asked = append(shared.Asked, f.number(own(kindProcessors, ""), processors()),
		f.number(own(kindDir, b.Name), p.dir), f.number(own(kindLimit, ""), p.limits.String()))
	if p.holdsC {
		shared.Asked = append(shared.Asked, f.number(own(kindTotal, ""), total()))
	}
	place := func(looks []marks.Seen) (out []any) {
		if knowsPlace(p.root, looks) {
			out = append(out, f.number(question{kind: "place"}, p.root))
		}
		return out
	}
	// C can open any path, and it tells nobody here.
	if foreignC(b) {
		shared.Asked = append(shared.Asked, f.number(question{kind: "place"}, p.root))
	}
	shared.Asked = append(shared.Asked, of(stands.asked(p.marks.SharedSeen))...)
	shared.Asked = append(shared.Asked, place(p.marks.SharedSeen)...)
	shared.Asked = append(shared.Asked, of(stands.readers(run.Shared))...)
	if b.Entry != "" {
		shared.Asked = append(shared.Asked, of([]question{own(kindWhole, b.Name)})...)
	}
	used, looked := map[string]uses.Test{}, map[string][]marks.Seen{}
	for _, t := range run.Tests {
		used[t.Name] = t
	}
	for _, t := range p.marks.Tests {
		looked[t.Name] = t.Seen
	}
	ends := p.ends()
	_, watched := os.LookupEnv(markVariable)
	var lines []ran
	for _, test := range p.asked {
		r := ends[test]
		r.Unit, r.Shared = unitOf(test), []string{name}
		t, marked := used[test]
		// Both test packages can hold a test of this name, and go test runs both.
		for _, id := range both(b.Path, test) {
			r.Asked = append(r.Asked, named(id))
		}
		for _, i := range slices.Concat(t.Own, t.Left) {
			r.Asked = append(r.Asked, decl(i))
		}
		r.Asked = append(r.Asked, of(stands.asked(looked[test]))...)
		r.Asked = append(r.Asked, place(looked[test])...)
		r.Asked = append(r.Asked, of(stands.readers(slices.Concat(t.Own, t.Left)))...)
		switch {
		case r.Word == "skip" && !watched:
			r.Complete = "it skipped itself"
		case p.blind != "":
			r.Complete = p.blind
		case !marked && len(p.asked) > 1:
			r.Complete = "no mark names it"
		case t.Unknown != "":
			r.Complete = "the analysis does not hold " + t.Unknown + ", which it ran"
		case p.exit != "" && len(p.asked) > 1:
			r.Complete = "it shared its process with other tests, and " + p.exit
		case p.exit != "":
			r.Complete = p.exit
		default:
			r.Complete = true
		}
		if !p.foreign {
			itself := part{Files: []string{p.binary}, Asked: r.Asked, Start: true}
			if p.usesItself(p.marks.SharedSeen) || p.usesItself(looked[test]) {
				// The next build puts it elsewhere, and such a test can see all of it.
				itself.Start, itself.Asked = false, append(itself.Asked, of([]question{own(kindWhole, b.Name)})...)
				if p.made != "" {
					// Whether it may be run counts for a file, and not below a directory. All that is in this one is made for the binary.
					itself.Files = []string{p.made}
				}
			}
			r.Parts, r.Asked = []part{
				itself,
				{Files: container, Asked: []any{f.number(own(kindProcessors, ""), processors())}, Start: true},
			}, nil
		}
		if !p.results {
			r.Parts = append(r.Parts, p.caches...)
		}
		if r.Word == "skip" {
			r.Outputs = map[string]any{"word": map[string]string{"text": r.Word}}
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

// cachesOf gives the build cache of a go command with these settings. It is the memory of that command and of the tools that it
// starts, and it is another one after each link and on each machine. They look by a digest of all that an entry was made from,
// so what is there changes how long a test takes and not what it finds. The result of a test is not found so (home.results).
// What any other program uses there counts.
func cachesOf(settings map[string]string) []part {
	cache, tools := settings["GOCACHE"], settings["GOTOOLDIR"]
	if !filepath.IsAbs(cache) || !filepath.IsAbs(tools) || !filepath.IsAbs(settings["GOROOT"]) {
		return nil
	}
	// A file there has two names in a record where a link is on the way.
	files := []string{cache}
	if real, err := filepath.EvalSymlinks(cache); err == nil && real != cache {
		files = append(files, real)
	}
	// Where a script has the name of the go command, that lies beside it under another one. Who built it knows what it is.
	own, _ := filepath.Glob(filepath.Join(tools, "*"))
	programs, _ := filepath.Glob(filepath.Join(settings["GOROOT"], "bin", "*"))
	is := func(file, path string) bool {
		info, err := buildinfo.ReadFile(file)
		return err == nil && strings.HasPrefix(info.Path+"/", path)
	}
	by := slices.DeleteFunc(own, func(file string) bool { return !is(file, "cmd/") })
	by = append(by, slices.DeleteFunc(programs, func(file string) bool { return !is(file, "cmd/go/") })...)
	if len(by) == 0 {
		return nil
	}
	return []part{{Files: files, Asked: []any{}, By: by}}
}

// both are the names that a declaration of this name has in the package under test and in its external test
// package.
func both(path, name string) [2]string { return [2]string{path + "." + name, path + "_test." + name} }

// inTurn runs the processes of these stages, a stage after the one before it, and hands each to ended as it ends.
func (r *runner) inTurn(ctx context.Context, stages []stage, t *turn, ended func(int, process) error) error {
	first := 0
	for _, s := range stages {
		if err := r.stage(ctx, s, t, func(i int, one process) error { return ended(first+i, one) }); err != nil {
			return err
		}
		first += len(s.batches)
	}
	return nil
}

func (r *runner) stage(ctx context.Context, s stage, t *turn, ended func(int, process) error) error {
	type end struct {
		at      int
		process process
		err     error
	}
	done := make(chan end, len(s.batches))
	one := func(i int) {
		over := t.take(s.parallel)
		defer over()
		p, err := r.start(ctx, s.batches[i])
		done <- end{i, p, err}
	}
	go func() {
		for i := range s.batches {
			if s.parallel {
				go one(i)
			} else {
				one(i)
			}
		}
	}()
	var failed error
	for range s.batches {
		e := <-done
		if failed = errors.Join(failed, e.err); failed == nil {
			failed = ended(e.at, e.process)
		}
	}
	return failed
}
