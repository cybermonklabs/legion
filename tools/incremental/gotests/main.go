// Command gotests is the engine's plug-in for Go tests (tools/incremental/engine). A unit is one top-level
// test, fuzz target or example of a package, named by the package's import path and its own name.
//
//	gotests -rewrite <program> [-tags <list>] [-race] [-keep <dir>] [-timeout <duration>] [-alone] [-isolated] [-watched] [-marks <dir>] [<package>...]
//
// It asks nothing of the project but that go test works in it. gotests action (action.go) is the other way
// round: something else decides when tests run, and calls the engine.
//
// -isolated says that somebody has shown that no test of these packages changes the result of another
// one. Without it, a test that another one can have handed a value, or with which it can share a
// server, has an incomplete record and runs each time. -alone runs each test in a process of its own, where
// no other test can do either.
//
// -watched says that somebody traced the tests and found nothing that their records do not name. Without it,
// and until the engine itself watches a process, no record is complete, because Go's test logger does not
// see all that a process can look at.
package main

import (
	"bufio"
	"context"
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
	alone    bool
	marks    string
	say      *speaker
	facts    facts

	mu sync.Mutex
	// today is what is known of each test binary. No test needs another unit, so what is so as the
	// plug-in starts is what every test ran with.
	today map[string]*analysis.Binary
	runs  int
}

// takes is how many packages the plug-in builds and runs at the same time.
const takes = 4

func main() {
	if len(os.Args) > 1 && os.Args[1] == "action" {
		code, err := action(os.Args[2:])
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
	p := &plugin{today: map[string]*analysis.Binary{}, say: &speaker{to: bufio.NewWriter(os.Stdout)}, facts: facts{at: map[fact]int{}}}
	flag.StringVar(&p.rewriter, "rewrite", "", "the program of tools/reusego/rewrite")
	flag.StringVar(&p.flags.tags, "tags", "", "comma-separated build tags")
	flag.BoolVar(&p.flags.race, "race", false, "build with the race detector")
	flag.StringVar(&p.keep, "keep", "", "a directory that keeps the analysis of each package")
	flag.DurationVar(&p.limit, "timeout", 0, "how long one process may take (default 10m)")
	flag.BoolVar(&p.word.isolated, "isolated", false, "no test of these packages changes the result of another")
	flag.BoolVar(&p.word.watched, "watched", false, "a traced run of these packages looked at nothing that their records do not name")
	flag.BoolVar(&p.alone, "alone", false, "run each test in a process of its own")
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
	if err := p.say.tell("plugin", map[string]any{"speaks": 3, "name": "gotests", "version": version(), "takes": takes}); err != nil {
		return err
	}
	var running sync.WaitGroup
	defer running.Wait()
	return requests(os.Stdin, func(r request) error {
		switch {
		case r.Answer != nil:
			if err := p.answer(context.Background(), r.Answer.Questions, r.Answer.Asker, r.Answer.Values); err != nil {
				return p.say.tell("failed", err.Error())
			}
		case r.Run != nil:
			units := make([]string, len(r.Run.Units))
			for i, u := range r.Run.Units {
				units[i] = u.Unit
			}
			running.Go(func() {
				err := p.run(context.Background(), units)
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

// version is the hash of this program, because an answer or a record of another one may mean something else.
func version() string {
	v, err := analysis.Version()
	if err != nil {
		return "unknown: " + err.Error()
	}
	return v[:16]
}

// binary analyses the test binary of a name once.
func (p *plugin) binary(ctx context.Context, name string) (*analysis.Binary, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if b := p.today[name]; b != nil {
		return b, nil
	}
	o := p.flags.options(p.keep)
	if o.Name(analysis.PathOf(name)) != name {
		return nil, fmt.Errorf("%s is built with other flags than these", name)
	}
	b, err := analysis.Load(ctx, p.root, analysis.PathOf(name), o)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(os.Stderr, "gotests: analysed %s: %d of its %d packages from their source, in %.1f s\n", name, b.Stats.Analysed, b.Stats.Packages, b.Stats.Seconds)
	p.today[name] = b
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
	binary, err := build(ctx, b, p.rewriter, p.root, work, p.flags)
	if err != nil {
		return err
	}
	dir, err := command(ctx, p.root, "go", append(append([]string{"list", "-f", "{{.Dir}}"}, p.flags.args()...), b.Path)...)
	if err != nil {
		return err
	}
	if err := p.each(ctx, b, binary, dir, work, of+" "+number, names); err != nil {
		return err
	}
	if p.marks != "" {
		if err := os.CopyFS(filepath.Join(p.marks, number), os.DirFS(work)); err != nil {
			return err
		}
	}
	return os.RemoveAll(work)
}

func (p *plugin) each(ctx context.Context, b *analysis.Binary, binary, dir, work, run string, names []string) error {
	return inTurn(ctx, binary, dir, work, batches(names, p.alone), max(1, runtime.GOMAXPROCS(0)/2), limitOr(p.limit), os.Stderr, func(i int, one process) error {
		return one.say(p.say, &p.facts, b, p.root, fmt.Sprintf("%s process %d", run, i), p.word, func(test string) string { return unitName(b.Name, test) })
	})
}
