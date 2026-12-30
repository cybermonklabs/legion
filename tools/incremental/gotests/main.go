// Command gotests is the engine's plug-in for Go tests (tools/incremental/engine). A unit is one top-level
// test, fuzz target or example of a package, named by the package's import path and its own name.
//
//	incremental-engine run --watch --accept plug-in --give HOME ... --store <dir> --
//		gotests -rewrite <program> [-tags <list>] [-race] [-keep <dir>] [-p <n>] [-timeout <duration>] [-parallel <n>] [-together] [<package>...]
//
// It asks nothing of the project but that go test works in it. The engine watches, and so it knows what each test used:
// each test process marks its begin and its end (marked.go). The plug-in answers for the one thing that no recorder sees,
// which is what the test binary is made of. Where nobody watches, no test has a record and each runs every time.
//
// The plug-in and the tests get PATH and the variables that --give names, and no other. The go command needs HOME, or
// GOCACHE and GOMODCACHE, and each GO variable that is set. prepared.go is the form for a place without the go command.
//
// The tests of a package run in the order of go test: those that do not call t.Parallel one after the other, with none of the
// package beside them, and then those that do, up to -parallel at the same time (order.go). Up to -p packages run beside each
// other, as many as the engine's --jobs allows.
//
// Each test runs in a process of its own, so its result is that of the test alone, and nothing that another
// test did is behind it. In one process with others a test can find what they left: a variable, a value that the
// standard library keeps, a file, the environment. -together runs the tests of a package in one process, and says
// that somebody has shown that none of them changes the result of another one.
//
// The test binary is built from a rewritten copy of the project and on a changed copy of the Go runtime. The first notes
// which declarations a test ran, and the second what a test asked the runtime about the program or the machine, such as the
// line of a call or the number of processors (asked.go). Only the runtime of a version of Go that this program knows is
// changed. With another one each test runs each time, and the engine says why.
//
// The result is that of go test -json, so testing.Verbose() is true. It is that of the test and not that of go vet,
// which go test runs first. Three things that a test can see are in no record. The lines that the testing package puts before
// its messages move with the source; a test sees them only where it takes over the output of its own process. A program that
// reads the machine code of a module's own assembly sees other addresses. And one that asks for the rights or the time
// of a file is kept when only those change: the engine asks for the content, and for whether it may be executed.
package main

import (
	"bufio"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/testkeys/analysis"
)

type plugin struct {
	root     string
	rewriter string
	keep     string
	patterns []string
	flags    flags
	limits   limits
	together bool
	say      *speaker
	facts    facts
	proofs   proofs
	// ready is the binary that somebody else built, or nil.
	ready *prepared

	// packages is how many packages run at the same time, and building holds a place for each that is built.
	packages int
	building chan struct{}

	mu sync.Mutex
	// last is the newest analysis of each test binary, for as long as it holds.
	last map[string]*analysed
	runs int
	// turns are of each test binary.
	turns map[string]*turn
}

// builders is how many packages are built at the same time, whatever -p says. Each build is a go command of its own, which starts as
// many compilers as there are processors. Where the build cache is empty, all of them compile the same packages.
const builders = 4

func main() {
	if len(os.Args) > 1 && os.Args[1] == "marked" {
		code, err := marked(os.Args[2:])
		if err != nil {
			fmt.Fprintln(os.Stderr, "gotests:", err)
		}
		os.Exit(code)
	}
	if len(os.Args) > 1 && os.Args[1] == "parent" {
		if err := showParent(); err != nil {
			fmt.Fprintln(os.Stderr, "gotests:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "prepare" {
		if err := prepare(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "gotests:", err)
			os.Exit(1)
		}
		return
	}
	if err := withoutSignals(); err != nil {
		fmt.Fprintln(os.Stderr, "gotests:", err)
		os.Exit(1)
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "gotests:", err)
		os.Exit(1)
	}
}

func run() error {
	p := &plugin{last: map[string]*analysed{}, say: &speaker{to: bufio.NewWriter(os.Stdout)}, facts: facts{at: map[fact]int{}}}
	flag.StringVar(&p.rewriter, "rewrite", "", "the program of tools/reusego/rewrite")
	flag.StringVar(&p.flags.tags, "tags", "", "comma-separated build tags")
	flag.BoolVar(&p.flags.race, "race", false, "build with the race detector")
	flag.StringVar(&p.keep, "keep", "", "a directory that keeps the analysis of each package")
	flag.IntVar(&p.packages, "p", runtime.GOMAXPROCS(0), "how many packages run at the same time")
	flag.DurationVar(&p.limits.time, "timeout", 10*time.Minute, "how long one process may take")
	flag.IntVar(&p.limits.parallel, "parallel", runtime.GOMAXPROCS(0), "how many tests of a package that call t.Parallel run at the same time")
	flag.BoolVar(&p.together, "together", false, "run the tests of a package in one process, where somebody has shown that none changes the result of another")
	binary := flag.String("binary", "", "a test binary that gotests prepare built, and then each argument is one of its tests")
	file := flag.String("analysis", "", "the analysis that gotests prepare wrote with that binary")
	dir := flag.String("dir", ".", "the directory in which the tests of that binary run")
	flag.Parse()
	flag.Visit(func(f *flag.Flag) { p.limits.given = p.limits.given || f.Name == "parallel" })
	if p.limits.parallel < 1 {
		return errors.New("-parallel takes a number from 1 on")
	}
	if p.packages < 1 {
		return errors.New("-p takes a number from 1 on")
	}
	p.building = make(chan struct{}, min(p.packages, builders))
	made, err := p.open(*binary, *file, *dir, flag.Args())
	if err != nil {
		return err
	}
	if p.root, err = os.Getwd(); err != nil {
		return err
	}
	if p.root, err = filepath.EvalSymlinks(p.root); err != nil {
		return err
	}
	if p.ready != nil {
		p.ready.analysed.dir = within(p.root, p.ready.dir)
	}
	// It is there before the engine asks about anything in it.
	if _, err := place(); err != nil {
		return err
	}
	// Each test gets PWD with its directory in it, and knowsPlace says which one read it.
	if err := p.say.tell("plugin", map[string]any{"speaks": 3, "name": "gotests", "version": made, "takes": p.packages, "hears": []string{"PWD"}}); err != nil {
		return err
	}
	// Where the input ends, the engine is gone, and the next one works in the same tree.
	ctx, stop := context.WithCancel(context.Background())
	var running sync.WaitGroup
	defer running.Wait()
	defer stop()
	return requests(os.Stdin, func(r request) error {
		switch {
		case r.Answer != nil:
			if err := p.answer(ctx, r.Answer.Questions, r.Answer.Asker, r.Answer.Values); err != nil {
				return p.say.tell("failed", err.Error())
			}
		case r.Run != nil:
			units := make([]string, len(r.Run.Units))
			for i, u := range r.Run.Units {
				units[i] = u.Unit
			}
			running.Go(func() {
				err := p.run(ctx, units)
				if err != nil {
					err = p.say.tell("failed", err.Error())
				} else {
					err = p.say.tell("done", r.Run.ID)
				}
				if err != nil {
					fmt.Fprintln(os.Stderr, "gotests:", err)
				}
			})
		}
		return nil
	})
}

// open takes the packages, or the prepared binary, and gives the version of the plug-in for them.
func (p *plugin) open(binary, file, dir string, args []string) (made string, err error) {
	if binary != "" || file != "" {
		if p.ready, err = readPrepared(binary, file, dir, args); err != nil {
			return "", err
		}
		return maker(p.ready.Recorder, p.together)
	}
	if p.patterns = args; len(args) == 0 {
		p.patterns = []string{"./..."}
	}
	if p.rewriter == "" {
		return "", errors.New("-rewrite names no program")
	}
	if p.rewriter, err = filepath.Abs(p.rewriter); err != nil {
		return "", err
	}
	builder, err := recorder(p.rewriter)
	if err != nil {
		return "", err
	}
	return maker(builder, p.together)
}

// recorder names what builds a recorded binary: this program and the rewriter, by their content.
func recorder(rewriter string) (string, error) {
	program, err := analysis.Version()
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(rewriter)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%.16s %.16x", program, sha256.Sum256(data)), nil
}

// maker is the version of the plug-in for the engine, which keeps no record and no answer of another one. It
// changes with this program, with what built the recorded binary, and with whether tests share a process.
func maker(recorder string, together bool) (string, error) {
	program, err := analysis.Version()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\n%s\n%t", program, recorder, together))
	return hex.EncodeToString(sum[:8]), nil
}

// binary gives the analysis of the test binary of a name in the tree as it is now.
func (p *plugin) binary(ctx context.Context, name string) (*analysed, error) {
	if p.ready != nil {
		if name != p.ready.Name {
			return nil, fmt.Errorf("the prepared binary is %s, and not %s", p.ready.Name, name)
		}
		return p.ready.analysed, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if b := p.last[name]; b != nil && b.holds(ctx, p.root) {
		return b, nil
	}
	b, err := analyse(ctx, p.root, name, p.keep, p.flags)
	if err != nil {
		return nil, err
	}
	p.last[name] = b
	return b, nil
}

// run does the work of these units, which are tests of one package.
func (p *plugin) run(ctx context.Context, units []string) error {
	of, _, _ := strings.Cut(units[0], " ")
	names := make([]string, len(units))
	for i, u := range units {
		names[i] = strings.TrimPrefix(u, of+" ")
	}
	b, err := p.binary(ctx, of)
	if err != nil {
		return err
	}
	p.mu.Lock()
	p.runs++
	run := fmt.Sprint(of, " ", p.runs)
	p.mu.Unlock()
	if p.ready != nil {
		return p.each(ctx, b, p.ready.file, p.ready.dir, run, "", names)
	}
	// The name is the same in each run, since the record of a test that uses its own binary holds it.
	at, leave, err := claim([]string{"binary", of})
	if err != nil {
		return err
	}
	defer leave()
	work := string(at)
	if err := os.Mkdir(work, 0o755); err != nil {
		return err
	}
	p.building <- struct{}{}
	binary, err := build(ctx, b, p.rewriter, p.root, work, p.flags)
	<-p.building
	if err != nil {
		return err
	}
	changed, err := b.compiler.doubted(ctx, p.root, b.settings)
	if err != nil {
		return err
	}
	if same, err := b.same(ctx, p.root, p.keep, p.flags); err != nil {
		return err
	} else if !same {
		changed = "a file that the binary is built from can have changed while it was built"
	}
	return p.each(ctx, b, binary, b.place, run, changed, names)
}

// each runs these tests of one binary. A blind that is not empty says why none of them may be kept.
func (p *plugin) each(ctx context.Context, b *analysed, binary, dir, run, blind string, names []string) error {
	early, err := beforeGo(binary)
	if err != nil {
		return err
	}
	if early != "" {
		blind = cmp.Or(blind, early+" runs before Go does, and can read what no declaration stands for")
	}
	root, err := filepath.EvalSymlinks(p.root)
	if err != nil {
		return err
	}
	info, err := os.Stat(binary)
	if err != nil {
		return err
	}
	r := &runner{binary: binary, built: stampOf(info), dir: dir, named: b.dir, programs: b.programs(), limits: p.limits, holdsC: holdsC(b.Binary, p.flags.race), to: os.Stderr, unitOf: func(test string) string { return unitName(b.Name, test) }}
	return r.inTurn(ctx, stagesOf(b.Binary, names, p.together), p.turnOf(b.Name), func(i int, one process) error {
		one.root, one.blind, one.foreign = root, cmp.Or(one.blind, blind), early != ""
		if one.started() {
			one.caches = cachesOf(b.settings, func(command string) bool { return p.proofs.looks(ctx, command, b.settings["GOROOT"], p.keep) })
		}
		return one.say(p.say, &p.facts, b.Binary, fmt.Sprintf("%s process %d", run, i), r.unitOf)
	})
}
