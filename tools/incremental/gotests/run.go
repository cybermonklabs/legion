package main

import (
	"bytes"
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

// batches says which tests share a process. An example takes no testing value, so nothing says what it
// alone ran, and each gets a process of its own. The other tests share one, as they do in go test, unless
// each is to be alone. A test that is alone finds nothing that another one left, and all that its process
// did is its own.
func batches(names []string, alone bool) [][]string {
	if alone {
		return slices.Collect(slices.Chunk(names, 1))
	}
	var out [][]string
	var together []string
	size := 0
	for _, name := range names {
		if strings.HasPrefix(name, "Example") {
			out = append(out, []string{name})
			continue
		}
		if size += len(name) + 1; size > longest {
			out, together, size = append(out, together), nil, len(name)+1
		}
		together = append(together, name)
	}
	if len(together) > 0 {
		out = append([][]string{together}, out...)
	}
	return out
}

// process is one run of the test binary.
type process struct {
	asked    []string
	outcomes map[string]outcome
	exit     int
	marks    marks.Process
	// blind says why the marks and the analysis do not show what the process ran, and is empty where they do.
	blind string
	temp  string
}

// start runs these tests in one process of the recorded binary, in the directory of their package.
func start(ctx context.Context, binary, dir, work string, names []string, limit time.Duration, to io.Writer) (process, error) {
	p := process{asked: names}
	raw, err := os.MkdirTemp(work, "marks-")
	if err != nil {
		return p, err
	}
	if p.temp, err = os.MkdirTemp(work, "tmp-"); err != nil {
		return p, err
	}
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = regexp.QuoteMeta(name)
	}
	cmd := exec.CommandContext(ctx, binary, "-test.v=test2json", "-test.count=1", "-test.timeout="+limit.String(), "-test.run=^("+strings.Join(quoted, "|")+")$")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "LEGION_RECORD_RAW="+raw, "LEGION_RECORD_WHOLE=1", "TMPDIR="+p.temp, "PWD="+dir)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return p, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = io.MultiWriter(&stderr, to)
	if err := cmd.Start(); err != nil {
		return p, err
	}
	p.outcomes = read(out, to)
	var failed *exec.ExitError
	if err := cmd.Wait(); errors.As(err, &failed) {
		p.exit = failed.ExitCode()
	} else if err != nil {
		return p, err
	}
	p.blind = p.read(raw, fmt.Sprint(cmd.Process.Pid)+".jsonl")
	return p, nil
}

// read takes the marks of the process that this program started, which wrote the file main, and says why
// they do not show all that ran. A test can start the test binary again. What such a process ran is in
// a file of its own, and nothing says which test started it, so it is shared by all of them.
func (p *process) read(raw, main string) string {
	entries, err := os.ReadDir(raw)
	if err != nil {
		return err.Error()
	}
	blind := "the process wrote no marks"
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
		case o.word == "pass" && p.exit != 0 && died == 0 && !culprit:
			r.Ended, r.Word = "failed", fmt.Sprintf("it passed, and the process then ended with %d", p.exit)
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
				r.Word = fmt.Sprintf("the process ended with %d and ran no such test", p.exit)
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

func (f *facts) number(q question, answer string) any { return f.add(fact{q, answer}, fact{q, answer}) }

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
// isolated: no test changes the result of another one. watched: in a traced run of all of them, no process
// looked at a file, reached a server or started a program that the records do not name. Go's test logger
// reports what the os package does; a raw system call, a connection and what a started program does are not
// in it. So without this word the plug-in vouches for no process, and the engine has to watch it.
type word struct{ isolated, watched bool }

// say reports one process: its shared questions, and each of its tests.
func (p *process) say(to *speaker, f *facts, b *analysis.Binary, root, name string, w word, unitOf func(test string) string) error {
	run := uses.Of(p.marks, b)
	f.mu.Lock()
	defer f.mu.Unlock()
	shared := sharedLine{Name: name, Asked: []any{f.number(own(kindBuild, b.Name), b.Build), f.number(own(kindOrder, b.Name), b.Order)}}
	decl := func(i int32) any { return f.number(own(kindCode, b.Uses[i].ID), b.Uses[i].Code) }
	for _, i := range run.Shared {
		shared.Asked = append(shared.Asked, decl(i))
	}
	shared.Asked = append(shared.Asked, f.number(own(kindProcessors, ""), processors()))
	for _, q := range runtimeReads {
		shared.Asked = append(shared.Asked, f.alone(q))
	}
	for _, s := range p.marks.SharedSeen {
		shared.Asked = append(shared.Asked, p.outside(f, root, s)...)
	}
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
		alone := len(p.asked) == 1
		switch {
		case r.Word == "skip":
			r.Complete = "it skipped itself"
		case p.blind != "":
			r.Complete = p.blind
		case !marked && !alone:
			r.Complete = "no mark names it"
		case t.Unknown != "":
			r.Complete = "the analysis does not hold " + t.Unknown + ", which it ran"
		case t.Shares != "" && !w.isolated:
			r.Complete = "another test can have changed " + t.Shares
		default:
			r.Complete = true
		}
		if w.watched {
			r.ObservedBy = "plug-in"
		}
		for _, i := range slices.Concat(t.Own, t.Left) {
			r.Asked = append(r.Asked, decl(i))
		}
		for _, m := range p.marks.Tests {
			if m.Name == test || slices.Contains(t.From, m.Name) {
				for _, s := range m.Seen {
					r.Asked = append(r.Asked, p.outside(f, root, s)...)
				}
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

// runtimeReads is what the Go runtime and the time package look at in every process with no word to the test
// logger, and what changes how a program runs.
var runtimeReads = []question{
	{kind: "variable", of: "GODEBUG"}, {kind: "variable", of: "GOGC"}, {kind: "variable", of: "GOMEMLIMIT"}, {kind: "variable", of: "GOMAXPROCS"},
	{kind: "variable", of: "TZ"}, {kind: "variable", of: "ZONEINFO"}, {kind: "file", of: "/etc/localtime"},
}

// outside turns something that the process looked at into the engine's question about it. What stands in
// the process's own temporary directory, which was empty as it started, the process made.
func (p *process) outside(f *facts, root string, s marks.Seen) []any {
	kind, name := s[0], s[1]
	if kind == "getenv" {
		if name == "TMPDIR" || name == "PWD" || strings.HasPrefix(name, "LEGION_RECORD_") {
			return nil
		}
		return []any{f.alone(question{kind: "variable", of: name})}
	}
	if name = plain(name); filepath.Clean(name) == name {
		if name == p.temp || strings.HasPrefix(name, p.temp+"/") {
			return nil
		}
		if rel, err := filepath.Rel(root, name); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
			name = rel
		}
	}
	at := name
	if !filepath.IsAbs(at) {
		at = root + "/" + at
	}
	if info, err := os.Stat(at); err == nil && info.IsDir() {
		return []any{f.alone(question{kind: "dir", of: name})}
	} else if err == nil && !info.Mode().IsRegular() {
		return nil
	}
	return []any{f.alone(question{kind: "file", of: name})}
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
func inTurn(ctx context.Context, binary, dir, work string, all [][]string, jobs int, limit time.Duration, to io.Writer, ended func(int, process) error) error {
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
			one, err := start(ctx, binary, dir, work, batch, limit, to)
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
