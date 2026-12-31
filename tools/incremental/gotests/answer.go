package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// The plug-in's own questions. Each that says nothing else here names a test binary (analysis.Options.Name), which is
// also the asker of all its tests, and rests on the first.
//
//	binary   the analysis of the test binary; it rests on every file that the analysis read, and on every
//	         directory and variable that decides which those are
//	build    how the binary is built, and the version of each module in it
//	order    what fixes when each package's initialization runs
//	dir      the directory in which the tests run
//	code     what one declaration is to a test that executed it (keys.Use); it names the declaration
//	packages the test binaries of the packages that the plug-in was given; it names their patterns
//	heads    what the go command reads of the test files of an imported package; it names the package's directory
//	names    the names of the files that a repository tracks, which an include of C or assembly code could
//	         find; it names a directory in the repository
//	processors how many processors Go code uses here
//	total    the processors that the machine has and those that this process may use
//	whole    all that is compiled into the test binary
//	bytes    all that the bytes of its file depend on but paths, such as a comment, whose hash stands in them
//	place    where a declaration of the binary stands in the source, which code can ask for; it names the declaration
//	paths    the directories with which the paths in the binary begin
//	programs the directory of the go command, which comes first in the PATH of a test
//	imported what is in a directory outside the project, without those below it, from which a binary takes packages or tools
//	sums     whether the module cache has the go.mod files that a go.sum names, as it says
//	limit    how long one process may take, and -parallel where the user gave it, which a test can ask for
const (
	kindBinary     = "binary"
	kindBuild      = "build"
	kindOrder      = "order"
	kindDir        = "dir"
	kindCode       = "code"
	kindPackages   = "packages"
	kindHeads      = "heads"
	kindImported   = "imported"
	kindSums       = "sums"
	kindNames      = "names"
	kindProcessors = "processors"
	kindTotal      = "total"
	kindWhole      = "whole"
	kindBytes      = "bytes"
	kindPlace      = "place"
	kindPaths      = "paths"
	kindPrograms   = "programs"
	kindLimit      = "limit"
)

// processors is what the Go runtime makes of the machine, its cgroup and GOMAXPROCS. It reads the cgroup's
// files as it starts, and they differ from one container to the next where this does not.
func processors() string { return fmt.Sprint(runtime.GOMAXPROCS(0)) }

// total is what a program finds that asks for the processors of the machine, or for those that it may use. The runtime uses
// the number for no more than how it does its own work.
func total() string {
	var mask [128]uint64
	// Not RawSyscall: with that the scheduler does not know of the call, and a collection waits until the recorder answered it.
	size, _, _ := syscall.Syscall(syscall.SYS_SCHED_GETAFFINITY, 0, unsafe.Sizeof(mask), uintptr(unsafe.Pointer(&mask[0])))
	return fmt.Sprintf("%d: %x", runtime.NumCPU(), mask[:size/8])
}

// summary is what the plug-in wants back of the analysis of a binary, so that it can say these with no new analysis.
type summary struct {
	Unknown string `json:"unknown,omitempty"`
	Build   string `json:"build"`
	Order   string `json:"order"`
	Dir     string `json:"dir"`
	Whole   string `json:"whole"`
	Paths   string `json:"paths"`
	// Programs is the directory of the go command that built it, or empty.
	Programs string `json:"programs"`
}

// build is how the binary is built, or why nobody can say what is in it. Each test rests on it. So none is kept once an edit makes the
// binary one that the analysis can't follow, also where the edit is in code that the test does not use.
func (s *summary) build() string {
	if s.Unknown != "" {
		return s.Build + ": " + s.Unknown
	}
	return s.Build
}

// answering is one request for answers. Got holds the analyses that it used, so that all its answers about
// one binary are of one moment.
type answering struct {
	*plugin
	ctx    context.Context
	asker  string
	values map[question]json.RawMessage
	got    map[string]*analysed
	code   map[string]*analysis.Use
	sums   map[string]full
}

func (p *plugin) answer(ctx context.Context, questions []question, asker *string, values []handed) error {
	a := answering{plugin: p, ctx: ctx, values: map[question]json.RawMessage{}, got: map[string]*analysed{}, sums: map[string]full{}}
	if asker != nil {
		a.asker = *asker
	}
	for _, v := range values {
		a.values[v.Question] = v.Value
	}
	// A value that the engine hands over can be of the state before an edit, and a look at the same binary of the one after it.
	// So the looks that this request needs come before its first answer, and every answer goes by them.
	var names, imported []string
	for _, q := range questions {
		of := ""
		switch {
		case q.kind == "own" && q.of == kindImported:
			imported = append(imported, q.name)
		case q.kind == "own" && q.of == kindSums:
			if err := a.summed(q.name); err != nil {
				return err
			}
		case q.kind == "own" && (q.of == kindBinary || q.of == kindBytes):
			of = q.name
		case q.kind == "own" && (q.of == kindCode || q.of == kindPlace):
			of = a.asker
		}
		if of != "" && !slices.Contains(names, of) {
			names = append(names, of)
		}
	}
	if err := a.getAll(names); err != nil {
		return err
	}
	if len(imported) > 0 {
		// What nobody can read has no answer, and the tests that rest on it run.
		if _, err := p.imports.look(p.root, p.keep, imported, time.Now()); err != nil {
			fmt.Fprintln(os.Stderr, "gotests:", err)
		}
	}
	answers := make([]any, len(questions))
	for i, q := range questions {
		var err error
		if answers[i], err = a.one(q); err != nil {
			return err
		}
	}
	return p.say.tell("answers", answers)
}

// summed answers about a go.sum. An analysis from before another answer holds no more, though no file of the project changed.
func (a *answering) summed(name string) error {
	settings, err := a.settings()
	if err != nil {
		return err
	}
	now := sums(a.root, name, settings["GOMODCACHE"])
	a.sums[name] = now
	a.mu.Lock()
	defer a.mu.Unlock()
	if was, known := a.summedAs[name]; known && was != now.Answer {
		clear(a.last)
	}
	if a.summedAs == nil {
		a.summedAs = map[string]any{}
	}
	a.summedAs[name] = now.Answer
	return nil
}

// unitName is "<test binary> <test>". The name of a binary holds no space.
func unitName(of, test string) string { return of + " " + test }

func first(questions ...question) any { return map[string][]question{"first": questions} }

func (a *answering) one(q question) (any, error) {
	switch {
	case q.kind == "units":
		return a.units()
	case q.kind == "asks":
		return full{Value: knownBefore, Complete: true}, nil
	case q.kind == "may_keep":
		// Whatever keeps a test from it is in the answer about the build, which rests on files.
		return full{Answer: "yes", Complete: true}, nil
	case q.kind != "own":
		return nil, nil
	}
	switch q.of {
	case kindPackages:
		all, err := a.list(a.ctx)
		return full{Value: all}, err
	case kindProcessors:
		return processors(), nil
	case kindTotal:
		return total(), nil
	case kindLimit:
		return a.limits.String(), nil
	case kindHeads:
		return heads(a.root, q.name), nil
	case kindImported:
		return a.imports.answer(q.name), nil
	case kindSums:
		return a.sums[q.name], nil
	case kindNames:
		return names(a.ctx, q.name), nil
	case kindBinary:
		b, err := a.get(q.name)
		if err != nil {
			return nil, err
		}
		// The answer is not the digest of the value, which leaves the declarations out: every answer about
		// one of them rests on this one, and has to be asked again where any of them changed. So has one about the directories
		// outside of the project.
		return full{Answer: strings.Join([]string{b.Digest(), b.dir, b.settings["GOROOT"], b.settings["GOMODCACHE"]}, " "), Value: summaryOf(b), RestsOn: b.rests, Complete: b.complete}, nil
	case kindBytes:
		// The answer about the binary is the same after an edit of a comment, so this one can't rest on it.
		b, err := a.get(q.name)
		if err != nil {
			return nil, err
		}
		return full{Answer: b.Bytes(), RestsOn: b.rests, Complete: b.complete}, nil
	case kindBuild, kindOrder, kindDir, kindWhole, kindPaths, kindPrograms:
		s, need := a.summary(q.name)
		if need != nil {
			return need, nil
		}
		answer := map[string]string{kindBuild: s.build(), kindOrder: s.Order, kindDir: s.Dir, kindWhole: s.Whole, kindPaths: s.Paths, kindPrograms: s.Programs}[q.of]
		return full{Answer: answer, RestsOn: []question{own(kindBinary, q.name)}, Complete: true}, nil
	case kindCode, kindPlace:
		if a.asker == "" {
			return full{ByAsker: true}, nil
		}
		return a.declaration(q.of, q.name)
	}
	return nil, nil
}

// declaration answers for one declaration, false where the binary has none of that name.
func (a *answering) declaration(kind, id string) (any, error) {
	if a.code == nil {
		b, err := a.get(a.asker)
		if err != nil {
			return nil, err
		}
		a.code = usesOf(b.Binary)
	}
	return full{Answer: answerFor(kind, a.code[id]), RestsOn: []question{own(kindBinary, a.asker)}, Complete: true}, nil
}

func usesOf(b *analysis.Binary) map[string]*analysis.Use {
	out := make(map[string]*analysis.Use, len(b.Uses))
	for i := range b.Uses {
		out[b.Uses[i].ID] = &b.Uses[i]
	}
	return out
}

func answerFor(kind string, u *analysis.Use) any {
	switch {
	case u == nil:
		return false
	case kind == kindPlace:
		return u.Place.Key()
	}
	return u.Code
}

func (a *answering) get(name string) (*analysed, error) {
	if b := a.got[name]; b != nil {
		return b, nil
	}
	b, err := a.binary(a.ctx, name)
	if err == nil {
		a.got[name] = b
	}
	return b, err
}

// getAll looks at these binaries beside each other.
func (a *answering) getAll(names []string) error {
	found, failed := make([]*analysed, len(names)), make([]error, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Go(func() { found[i], failed[i] = a.binary(a.ctx, name) })
	}
	wg.Wait()
	for i, name := range names {
		if failed[i] != nil {
			return failed[i]
		}
		a.got[name] = found[i]
	}
	return nil
}

func summaryOf(b *analysed) *summary {
	return &summary{Unknown: b.Unknown, Build: b.Build, Order: b.Order, Dir: b.dir, Whole: b.Digest(), Paths: b.Paths, Programs: b.programs()}
}

// summary gives what is known of a binary, or what the plug-in has to be handed first. The engine hands over
// a value only while it holds.
func (a *answering) summary(of string) (*summary, any) {
	if b := a.got[of]; b != nil {
		return summaryOf(b), nil
	}
	q := own(kindBinary, of)
	var s summary
	if value, ok := a.values[q]; !ok || json.Unmarshal(value, &s) != nil {
		return nil, first(q)
	}
	return &s, nil
}

// knownBefore is what is known to matter to a test before it runs. The engine asks it for each test, also for one without a record. So it
// names nothing: how the package is built takes an analysis, and stands in each record.
var knownBefore = asks{Asks: []question{}, Complete: "what a test uses shows only as it runs"}

// earlierRuns is how many runs of a test count besides its newest. A test that goes by the clock, by chance or by which
// goroutine is first does not use the same code in each run, and an edit of what only an earlier run used can break it.
const earlierRuns = 10

func (a *answering) units() (any, error) {
	list := own(kindPackages, a.flags.options("").Name(strings.Join(a.patterns, " ")))
	value, ok := a.values[list]
	if !ok {
		return first(list), nil
	}
	var all []listed
	if err := json.Unmarshal(value, &all); err != nil {
		return nil, err
	}
	units := []unit{}
	for _, of := range all {
		for _, test := range of.Tests {
			units = append(units, unit{Unit: unitName(of.Name, test), Asker: of.Name, Older: earlierRuns})
		}
	}
	return full{Value: units, RestsOn: []question{list}, Complete: true}, nil
}
