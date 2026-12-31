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
	"syscall"
	"time"

	"github.com/sjawhar/legion/tools/incremental/gotests/marks"
	"github.com/sjawhar/legion/tools/incremental/gotests/uses"
)

// longest is the most bytes of test names that one process is given. Linux refuses a single argument of
// more than 128 KiB.
const longest = 100 << 10

// leftover is how long the output of a process may still come once the process has ended, as with go test (testWaitDelay in
// cmd/go/internal/test/test.go): a program that a test left running can hold it. What is in the pipe by then still counts (output).
func (l limits) leftover() time.Duration { return max(5*time.Second, l.time/10) }

// batches says which tests share a process: none, unless they are to run together. Together, an example still
// has a process of its own, because it takes no testing value and so nothing says what it alone ran.
func batches(names []string, together bool) [][]string {
	if !together {
		return slices.Collect(slices.Chunk(names, 1))
	}
	isExample := func(name string) bool { return strings.HasPrefix(name, "Example") }
	out := sized(slices.DeleteFunc(slices.Clone(names), isExample))
	for _, name := range names {
		if isExample(name) {
			out = append(out, []string{name})
		}
	}
	return out
}

// sized puts these tests into as few processes as their names allow.
func sized(names []string) (out [][]string) {
	from, size := 0, 0
	for i, name := range names {
		if size += len(name) + 1; size > longest {
			out, from, size = append(out, names[from:i]), i, len(name)+1
		}
	}
	if from < len(names) {
		out = append(out, names[from:])
	}
	return out
}

// process is one run of the test binary.
type process struct {
	asked    []string
	outcomes map[string]outcome
	// exit says what was wrong with the end of the process, and is empty where nothing was.
	exit string
	// end is the status or the signal with which it ended.
	end   string
	marks marks.Process
	// blind says why the marks and the analysis do not show what the process ran, and is empty where they do.
	blind string
	// foreign says that code of C runs before Go does, so what the process used before its look at "ready" is not only what
	// Go's own start uses.
	foreign bool
	home    home
	// root is where the project is, by its real path.
	root string
	// binary is the recorded test binary, dir names the directory that it ran in, and programs came first in its PATH.
	binary, dir, programs string
	// imported says what the binary takes from outside the project (imported.go).
	imported []fact
	// caches are the directories that the go command remembers in (cache.go).
	caches []part
	limits limits
	holdsC bool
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
	// made is what the file system said of the binary as it was built. A test can put another file there.
	made stamp
	// named is dir as the plug-in's answers name it.
	named string
	// programs comes first in the PATH of a test.
	programs string
	limits   limits
	holdsC   bool
	// plain says that the binary is the one of go test, which writes no marks.
	plain  bool
	to     io.Writer
	unitOf func(test string) string
}

// start runs these tests in one process, and calls hear with how many tests of the package may run beside each other as soon as the
// process has said it.
func (r *runner) start(ctx context.Context, names []string, hear func(int)) (process, error) {
	p := process{asked: names, binary: r.binary, dir: r.named, programs: r.programs, limits: r.limits, holdsC: r.holdsC}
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
	command := []string{r.binary, "-test.paniconexit0", "-test.v=test2json", "-test.run=^(" + strings.Join(quoted, "|") + ")$", "-test.timeout=" + r.limits.time.String()}
	if r.limits.given {
		command = append(command, "-test.parallel="+strconv.Itoa(r.limits.parallel))
	}
	self, err := os.Executable()
	if err != nil {
		return p, err
	}
	command = slices.Concat([]string{self, "marked", string(p.home)}, units, []string{"--"}, command)
	cmd := exec.CommandContext(ctx, command[0], command[1:]...)
	cmd.Dir, cmd.SysProcAttr = r.dir, endWithUs()
	cmd.Env = append(os.Environ(), "TMPDIR="+p.home.temp(), "PWD="+r.dir)
	if !r.plain {
		cmd.Env = append(cmd.Env, hookVariables+"RAW="+p.home.marks(), hookVariables+"WHOLE=1")
	}
	if r.programs != "" {
		cmd.Env = append(cmd.Env, "PATH="+strings.TrimSuffix(r.programs+string(filepath.ListSeparator)+os.Getenv("PATH"), string(filepath.ListSeparator)))
	}
	if _, given := os.LookupEnv(counters); !given {
		cmd.Env = append(cmd.Env, counters+"="+p.home.counters())
	}
	if _, given := os.LookupEnv(arenas); !given {
		cmd.Env = append(cmd.Env, arenas+"=128")
	}
	another := ""
	if now, err := os.Lstat(r.binary); !r.plain && (err != nil || stampOf(now) != r.made) {
		another = "something changed the test's binary after the build, so nobody knows what ran"
	}
	out, said, err := os.Pipe()
	if err != nil {
		return p, err
	}
	defer out.Close()
	// Both outputs are one pipe, as under go test. With the standard error of this program, a test would see whether somebody has a
	// terminal there, and a record that was made without one would not hold for them.
	cmd.Stdout, cmd.Stderr = said, said
	err = cmd.Start()
	_ = said.Close()
	if err != nil {
		return p, err
	}
	text := &output{from: out}
	heard := make(chan map[string]outcome)
	go func() {
		most := 0
		heard <- read(text, r.to, func() {
			if most > 0 {
				return
			}
			// The hook writes the number before a test runs any code, so before it can call t.Parallel.
			if number, err := os.ReadFile(p.home.number()); err == nil {
				if most = marks.Parallel(filepath.Join(p.home.marks(), string(number)+".jsonl")); most > 0 {
					hear(most)
				}
			}
		})
	}()
	err = cmd.Wait()
	// A program that a test left running can hold the output open. go test waits a little for it, and then
	// calls the run failed.
	late := out.SetReadDeadline(time.Now().Add(r.limits.leftover()))
	p.outcomes = <-heard
	var failed *exec.ExitError
	if err != nil && !errors.As(err, &failed) || late != nil {
		return p, errors.Join(err, late)
	}
	p.end = cmd.ProcessState.String()
	if signal, err := os.ReadFile(p.home.signal()); err == nil {
		p.end = string(signal)
	}
	switch {
	case failed != nil:
		p.exit = "the process then ended with " + p.end
	case text.held:
		p.exit = "a program that it started still held its output"
	}
	number, err := os.ReadFile(p.home.number())
	if err != nil {
		return p, fmt.Errorf("%s started no test: %w", command[0], err)
	}
	if !r.plain {
		p.blind = cmp.Or(another, p.read(p.home.marks(), string(number)+".jsonl"))
	}
	return p, nil
}

// output is what a process says, until nobody holds its end of the pipe any more or the read deadline of the pipe is over.
//
// All that the process itself said is in the pipe when it ends, so what is there when the deadline is over still counts. This
// program can come to read it only then: a machine with much to do, or whoever watches it, can hold it up for longer than that.
type output struct {
	from *os.File
	over bool
	// left is how many bytes can be of those that were there then: no more than the pipe holds.
	left int
	// held says that a program still had the other end of the pipe then.
	held bool
}

func (o *output) Read(to []byte) (n int, err error) {
	if !o.over {
		if n, err = o.from.Read(to); !errors.Is(err, os.ErrDeadlineExceeded) {
			return n, err
		}
		o.over = true
		if err := o.control(func(pipe int) error {
			const getPipeSize = 1032
			size, _, why := syscall.Syscall(syscall.SYS_FCNTL, uintptr(pipe), getPipeSize, 0)
			if why != 0 {
				return os.NewSyscallError("fcntl", why)
			}
			o.left = int(size)
			return nil
		}); err != nil {
			return 0, err
		}
	}
	if o.left > 0 {
		to = to[:min(len(to), o.left)]
	}
	err = o.control(func(pipe int) (err error) {
		n, err = syscall.Read(pipe, to)
		return err
	})
	switch {
	case err == nil && n == 0:
		return 0, io.EOF
	case err == nil && o.left > 0:
		o.left -= n
		return n, nil
	case err == nil, errors.Is(err, syscall.EAGAIN):
		o.held = true
		return 0, io.EOF
	}
	return 0, err
}

// control does not wait, and so it does not care that the deadline is over.
func (o *output) control(do func(pipe int) error) error {
	raw, err := o.from.SyscallConn()
	if err != nil {
		return err
	}
	for {
		var did error
		if err := raw.Control(func(pipe uintptr) { did = do(int(pipe)) }); err != nil {
			return err
		}
		if !errors.Is(did, syscall.EINTR) {
			return did
		}
	}
}

// started says whether these tests started a program.
func (p *process) started() bool {
	is := func(looks []marks.Seen) bool {
		return slices.ContainsFunc(looks, func(one marks.Seen) bool { return one[0] == "child" })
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
			p.marks.Tests, p.marks.Parallel = one.Tests, one.Parallel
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
// A test that skips itself is done, as it is for go test.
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
		case o.word == wordRunning:
			r.Ended, r.Word = "failed", o.word+", with "+p.end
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

// say reports one process: its shared questions, and each of its tests.
//
// The engine watches the process and knows what each test looked at (marked.go). The plug-in says what no recorder can
// see: which part of the binary each test used. The binary itself is another file at each build, and the declarations stand
// for it.
func (p *process) say(to *speaker, f *facts, b *analysed, name string, unitOf func(test string) string) error {
	run := uses.Of(p.marks, b.Binary)
	f.mu.Lock()
	defer f.mu.Unlock()
	shared := sharedLine{Name: name, Asked: []any{f.number(own(kindBuild, b.Name), summaryOf(b).build()), f.number(own(kindOrder, b.Name), b.Order)}}
	code, stands := usesOf(b.Binary), standingIn(b.Binary)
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
			case kindBytes:
				out = append(out, f.number(q, b.Bytes()))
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
		f.number(own(kindDir, b.Name), p.dir), f.number(own(kindPrograms, b.Name), p.programs), f.number(own(kindLimit, ""), p.limits.String()))
	for _, one := range p.imported {
		shared.Asked = append(shared.Asked, f.number(one.question, one.answer))
	}
	if p.holdsC {
		shared.Asked = append(shared.Asked, f.number(own(kindTotal, ""), total()))
	}
	place := func(looks []marks.Seen) (out []any) {
		if knowsPlace(looks) {
			out = append(out, f.number(question{kind: "place"}, p.root))
		}
		return out
	}
	// C can read PWD, and it tells nobody.
	if foreignC(b.Binary) {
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
		case !watched:
			r.Complete = notRecorded
		case b.Unknown != "":
			r.Complete = b.Unknown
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
			// The next build puts the binary elsewhere. A test that reads it can see all of it, with the paths of the sources, and
			// one that starts it again can hear all of that from a process that nobody listens to.
			after := of([]question{own(kindBytes, b.Name), own(kindPaths, b.Name)})
			r.Parts, r.Asked = []part{
				{Files: []string{p.binary}, Asked: r.Asked, Start: true, After: after[:0]},
				{Files: container, Asked: []any{f.number(own(kindProcessors, ""), processors())}, Start: true},
			}, nil
		}
		r.Parts = append(r.Parts, p.caches...)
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
		p, err := r.start(ctx, s.batches[i], t.hear)
		// Where no test began, nothing changed the usual number.
		t.hear(cmp.Or(p.marks.Parallel, r.limits.parallel))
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
