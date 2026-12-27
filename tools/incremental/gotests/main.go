// Command gotests is the engine's plug-in for Go tests (tools/incremental/engine). A unit is one top-level
// test, fuzz target or example of a package, named by the package's import path and its own name.
//
//	gotests -rewrite <program> [-tags <list>] [-race] [-keep <dir>] [-timeout <duration>] [-together] [-watched] [-marks <dir>] [<package>...]
//
// It asks nothing of the project but that go test works in it. gotests action (action.go) is the other way
// round: something else decides when tests run, and calls the engine.
//
// Each test runs in a process of its own, so its result is that of the test alone, and nothing that another
// test did is behind it. In one process with others a test can find what they left: a variable, a value that the
// standard library keeps, a file, the environment. -together runs the tests of a package in one process, and says
// that somebody has shown that none of them changes the result of another one.
//
// The result is that of the test and not that of go vet, which go test runs first. A test that shows no more than
// a line number of its own source is kept when only that line moves, and one that asks for the rights or the time
// of a file is kept when only those change: the engine asks for the content, and for whether it may be executed.
//
// What a test used is known where the engine watches: incremental-engine run --watch --accept plug-in, with --give for
// HOME and for each variable that the go command needs. Each test process then marks its begin and its end (marked.go).
// The plug-in answers for one thing that no recorder sees, which is what the test binary is made of.
//
// Without that, a record counts only with -watched. It is the word of somebody who traced the tests and found nothing that
// their records do not name, because Go's test logger does not see all that a process can look at. It is for a machine
// that has no recorder, and for gotests action, where the tests are not started by the engine.
package main

import (
	"bufio"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	work     string
	rewriter string
	keep     string
	patterns []string
	flags    flags
	limit    time.Duration
	word     word
	marks    string
	say      *speaker
	facts    facts

	mu sync.Mutex
	// last is the newest analysis of each test binary, for as long as it holds.
	last map[string]*analysed
	runs int
}

// takes is how many packages the plug-in builds and runs at the same time.
const takes = 4

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "action" || os.Args[1] == "marked") {
		do := action
		if os.Args[1] == "marked" {
			do = marked
		}
		code, err := do(os.Args[2:])
		if err != nil {
			fmt.Fprintln(os.Stderr, "gotests:", err)
		}
		os.Exit(code)
	}
	if len(os.Args) > 1 && os.Args[1] == "prepare" {
		if err := prepare(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "gotests:", err)
			os.Exit(1)
		}
		return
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
	flag.DurationVar(&p.limit, "timeout", 0, "how long one process may take (default 10m)")
	flag.BoolVar(&p.word.together, "together", false, "run the tests of a package in one process, where somebody has shown that none changes the result of another")
	flag.BoolVar(&p.word.watched, "watched", false, "a traced run of these packages looked at nothing that their records do not name")
	flag.StringVar(&p.marks, "marks", "", "a directory that keeps the marks of each run, for a person or a check")
	flag.Parse()
	if p.patterns = flag.Args(); len(p.patterns) == 0 {
		p.patterns = []string{"./..."}
	}
	if p.rewriter == "" {
		return fmt.Errorf("-rewrite names no program")
	}
	var err error
	if p.rewriter, err = filepath.Abs(p.rewriter); err != nil {
		return err
	}
	recorder, err := recorder(p.rewriter)
	if err != nil {
		return err
	}
	made, err := maker(recorder, p.word)
	if err != nil {
		return err
	}
	if p.root, err = os.Getwd(); err != nil {
		return err
	}
	if p.root, err = filepath.EvalSymlinks(p.root); err != nil {
		return err
	}
	if p.work, err = os.MkdirTemp("", "gotests-"); err != nil {
		return err
	}
	defer os.RemoveAll(p.work)
	if err := p.say.tell("plugin", map[string]any{"speaks": 3, "name": "gotests", "version": made, "takes": takes}); err != nil {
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
// changes with this program, with what built the recorded binary, and with what somebody's word makes
// complete.
func maker(recorder string, w word) (string, error) {
	program, err := analysis.Version()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\n%s\n%+v", program, recorder, w))
	return hex.EncodeToString(sum[:8]), nil
}

// binary gives the analysis of the test binary of a name in the tree as it is now.
func (p *plugin) binary(ctx context.Context, name string) (*analysed, error) {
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
	number := fmt.Sprint(p.runs)
	p.mu.Unlock()
	work := filepath.Join(p.work, number)
	if err := os.MkdirAll(work, 0o755); err != nil {
		return err
	}
	binary, err := build(ctx, b.Binary, p.rewriter, p.root, work, p.flags)
	if err != nil {
		return err
	}
	dir, err := command(ctx, p.root, "go", append(append([]string{"list", "-f", "{{.Dir}}"}, p.flags.args()...), b.Path)...)
	if err != nil {
		return err
	}
	changed := ""
	if same, err := b.same(ctx, p.root, p.keep, p.flags); err != nil {
		return err
	} else if !same {
		changed = "a file that the binary is built from can have changed while it was built"
	}
	if err := p.each(ctx, b.Binary, binary, dir, of+" "+number, changed, names); err != nil {
		return err
	}
	return os.RemoveAll(work)
}

func (p *plugin) each(ctx context.Context, b *analysis.Binary, binary, dir, run, changed string, names []string) error {
	r := &runner{binary: binary, dir: dir, limit: limitOr(p.limit), to: os.Stderr, unitOf: func(test string) string { return unitName(b.Name, test) }}
	if p.marks != "" {
		r.marks = filepath.Join(p.marks, run[strings.LastIndex(run, " ")+1:])
	}
	return r.inTurn(ctx, batches(names, p.word.together), max(1, runtime.GOMAXPROCS(0)/2), func(i int, one process) error {
		one.blind = cmp.Or(one.blind, changed)
		return one.say(p.say, &p.facts, b, p.root, fmt.Sprintf("%s process %d", run, i), p.word, r.unitOf)
	})
}
