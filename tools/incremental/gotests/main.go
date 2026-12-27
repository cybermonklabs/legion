// Command gotests is the engine's plug-in for Go tests (tools/incremental/engine). A unit is one top-level
// test, fuzz target or example of a package, named by the package's import path and its own name.
//
//	gotests -rewrite <program> [-tags <list>] [-race] [-keep <dir>] [-timeout <duration>] [-isolated] [-marks <dir>] [<package>...]
//
// It asks nothing of the project but that go test works in it. gotests action (action.go) is the other way
// round: something else decides when tests run, and calls the engine.
//
// -isolated says that somebody has shown that no test of these packages changes the result of another
// one. Without it, a test that another one can have handed a value, or with which it can share a
// server, has an incomplete record and runs each time.
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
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
	isolated bool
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
	flag.BoolVar(&p.isolated, "isolated", false, "no test of these packages changes the result of another")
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
	if err := p.say.tell("plugin", map[string]any{"speaks": 2, "name": "gotests", "version": version(), "takes": takes}); err != nil {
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

// version changes with the code of the plug-in, because an answer of another version may mean something
// else.
func version() string {
	info, _ := debug.ReadBuildInfo()
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" {
			return s.Value
		}
	}
	return "unversioned"
}

func (p *plugin) binary(ctx context.Context, path string) (*analysis.Binary, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if b := p.today[path]; b != nil {
		return b, nil
	}
	b, err := analysis.Load(ctx, p.root, path, p.flags.options(p.keep))
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(os.Stderr, "gotests: analysed %s: %d of its %d packages from their source, in %.1f s\n", path, b.Stats.Analysed, b.Stats.Packages, b.Stats.Seconds)
	p.today[path] = b
	return b, nil
}

// run does the work of these units, which are tests of one package.
func (p *plugin) run(ctx context.Context, units []string) error {
	path, _, _ := strings.Cut(units[0], " ")
	names := make([]string, len(units))
	for i, u := range units {
		names[i] = strings.TrimPrefix(u, path+" ")
	}
	b, err := p.binary(ctx, path)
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
	dir, err := command(ctx, p.root, "go", append(append([]string{"list", "-f", "{{.Dir}}"}, p.flags.args()...), path)...)
	if err != nil {
		return err
	}
	if err := p.each(ctx, b, binary, dir, work, path+" "+number, names); err != nil {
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
	type ended struct {
		at      int
		process process
		err     error
	}
	all := batches(names)
	done := make(chan ended, len(all))
	slots := make(chan struct{}, max(1, runtime.GOMAXPROCS(0)/2))
	for i, batch := range all {
		go func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			one, err := start(ctx, binary, dir, work, batch, limitOr(p.limit), os.Stderr)
			done <- ended{i, one, err}
		}()
	}
	for range all {
		e := <-done
		if e.err != nil {
			return e.err
		}
		name := fmt.Sprintf("%s process %d", run, e.at)
		if err := e.process.say(p.say, &p.facts, b, p.root, name, p.isolated, func(test string) string { return unitName(b.Path, test) }); err != nil {
			return err
		}
	}
	return nil
}
