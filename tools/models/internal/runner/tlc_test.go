package runner

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

// tlcRun is what one TLC run was given: its wrapper module with the run's own name taken out,
// its config, the directory of the transpiled module it extends, and its command line.
type tlcRun struct {
	wrapper, config, dir string
	args                 []string
}

func readTLCRun(t *testing.T, c checker.Command) tlcRun {
	t.Helper()
	main := c.Args[len(c.Args)-1]
	name := strings.TrimSuffix(filepath.Base(main), ".tla")
	wrapper, err := os.ReadFile(main)
	if err != nil {
		t.Fatalf("wrapper module: %v", err)
	}
	return tlcRun{
		wrapper: strings.ReplaceAll(string(wrapper), name, "<run>"),
		config:  tlcConfigOf(t, c),
		dir:     filepath.Dir(main),
		args:    slices.Clone(c.Args),
	}
}

// Every check of an entry runs TLC on the one transpile of that entry, each with the operator and
// the config quint's own TLC backend would have given it.
func TestExhaustiveTranspilesAnEntryOnceAndGivesEachCheckItsWrapperAndConfig(t *testing.T) {
	s, m := searchFixture(t)
	s.env["JAVA_HOME"], s.env["QUINT_HOME"], s.env["QUINT"] = "/jdk", "/quint-home", "/quint"
	m.Properties = []manifest.Property{
		{Name: "mutex", Kind: "hold"}, {Name: "second", Kind: "hold"}, {Name: "expected", Kind: "violate"},
		{Name: "reached", Kind: "witness"}, {Name: "live", Kind: "hold", Temporal: true},
	}
	var transpiles []checker.Command
	runs := map[string]tlcRun{}
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "git" {
			return checker.Capture(ctx, c)
		}
		if isTranspile(c) {
			transpiles = append(transpiles, c)
			return transpiledFrom(t, c)
		}
		if !isTLC(c) {
			t.Fatalf("unexpected checker: %v", c.Args)
		}
		op := tlcCheckOf(t, c)
		runs[op] = readTLCRun(t, c)
		switch op {
		case "q_inv == expected":
			return checker.Output{Text: tlcBad, Code: 12}
		case "q_noObservation0 == ~reached":
			return checker.Output{Text: tlcWitness, Code: 12}
		}
		return checker.Output{Text: tlcOK}
	}
	s.runSearchForTest(t, *m, []string{"exhaustive"})

	if len(transpiles) != 1 {
		t.Fatalf("transpiles: %d, want one for every check of the entry", len(transpiles))
	}
	c := transpiles[0]
	if want := []string{"/quint", "compile", "--target=tlaplus", "--main", "main", "--invariant", "true", "--apalache-version", "0.62.4"}; !slices.Equal(c.Args[:len(want)], want) ||
		!strings.HasPrefix(c.Args[len(want)], "--server-endpoint=localhost:") || !slices.Equal(c.Args[len(want)+1:], []string{"--verbosity=0", filepath.Join(c.Dir, "model.qnt")}) {
		t.Fatalf("transpile: %v", c.Args)
	}
	const head = "INIT q_init\nNEXT q_step\n"
	want := map[string]tlcRun{
		"q_inv == mutex /\\ second":    {wrapper: "q_inv == mutex /\\ second", config: head + "INVARIANT q_inv\n"},
		"q_inv == expected":            {wrapper: "q_inv == expected", config: head + "INVARIANT q_inv\n"},
		"q_noObservation0 == ~reached": {wrapper: "q_noObservation0 == ~reached", config: head + "INVARIANT q_noObservation0\n"},
		"q_temporalProps == live":      {wrapper: "q_temporalProps == live", config: head + "PROPERTY q_temporalProps\n"},
	}
	if len(runs) != len(want) {
		t.Fatalf("TLC runs: %v, want %d", runs, len(want))
	}
	var dir string
	for op, w := range want {
		got, ok := runs[op]
		if !ok {
			t.Fatalf("no TLC run checks %q; runs: %v", op, runs)
		}
		if body := "---- MODULE <run> ----\nEXTENDS main\n" + w.wrapper + "\n====\n"; got.wrapper != body {
			t.Errorf("%s: wrapper %q, want %q", op, got.wrapper, body)
		}
		if got.config != w.config {
			t.Errorf("%s: config %q, want %q", op, got.config, w.config)
		}
		if dir == "" {
			dir = got.dir
		}
		if got.dir != dir {
			t.Errorf("%s ran on %s, another check on %s", op, got.dir, dir)
		}
		meta := filepath.Join(got.dir, "<run>")
		args := strings.Join(got.args, " ")
		args = strings.ReplaceAll(args, filepath.Base(strings.TrimSuffix(got.args[len(got.args)-1], ".tla")), "<run>")
		if wantArgs := "/jdk/bin/java -Xmx2G -Xss515m -XX:+UseParallelGC -Djava.io.tmpdir=" + meta + " -cp /quint-home/apalache-dist-0.62.4/apalache/lib/apalache.jar tlc2.TLC -deadlock -workers 1 -metadir " + meta + " " + meta + ".tla"; args != wantArgs {
			t.Errorf("%s: TLC command\n%s\nwant\n%s", op, args, wantArgs)
		}
	}
	if len(s.results.Rows) != len(m.Properties) {
		t.Fatal(s.results.Rows)
	}
	for _, row := range s.results.Rows {
		if row.Verdict.Status != verdict.Pass {
			t.Fatal(row)
		}
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("transpiled module left after its tree: %s %v", dir, err)
	}
}

// A view names what TLC counts as one state: each invariant run's config names it, and a temporal
// run's does not, as TLC checks no temporal property under a view.
func TestTLCConfigHasView(t *testing.T) {
	const head = "INIT q_init\nNEXT q_step\n"
	for _, tc := range []struct{ view, invariant string }{
		{"SymView", head + "INVARIANT q_inv\nVIEW SymView\n"},
		{"", head + "INVARIANT q_inv\n"},
	} {
		t.Run(cmp.Or(tc.view, "no view"), func(t *testing.T) {
			s, m := searchFixture(t)
			m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "live", Kind: "hold", Temporal: true}}
			m.Depths["ci"].Exhaustive.View = tc.view
			configs := map[string]string{}
			s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				switch {
				case c.Args[0] == "git":
					return checker.Capture(ctx, c)
				case isTranspile(c):
					return transpiledFrom(t, c)
				case isTLC(c):
					configs[tlcCheckOf(t, c)] = tlcConfigOf(t, c)
					return checker.Output{Text: tlcOK}
				}
				t.Fatalf("unexpected checker: %v", c.Args)
				return checker.Output{}
			}
			s.runSearchForTest(t, *m, []string{"exhaustive"})
			want := map[string]string{"q_inv == mutex": tc.invariant, "q_temporalProps == live": head + "PROPERTY q_temporalProps\n"}
			if !maps.Equal(configs, want) {
				t.Fatalf("configs %q, want %q", configs, want)
			}
		})
	}
}

// A fault patches its own tree, so TLC checks the transpile of the patched text, not the baseline's.
func TestFaultTreeGetsItsOwnTranspile(t *testing.T) {
	s, m := searchFixture(t)
	m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "expected", Kind: "violate"}}
	f := faultPatch(t, s, "planted", "model/model.qnt", "baseline", "fault")
	f.Violates = "mutex"
	m.Faults = []manifest.Fault{f}
	var transpiled, checked []string
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "git" {
			return checker.Capture(ctx, c)
		}
		if isTranspile(c) {
			out := transpiledFrom(t, c)
			transpiled = append(transpiled, sourceOf(t, checker.Command{Dir: c.Dir}))
			return out
		}
		source, op := tlcSourceOf(t, c), tlcCheckOf(t, c)
		checked = append(checked, source+": "+op)
		if source == "fault" || op == "q_inv == expected" {
			return checker.Output{Text: tlcBad, Code: 12}
		}
		return checker.Output{Text: tlcOK}
	}
	s.runSearchForTest(t, *m, []string{"exhaustive"})
	if !slices.Equal(transpiled, []string{"baseline", "fault"}) {
		t.Fatalf("transpiled %q, want the baseline tree once and the fault's tree once", transpiled)
	}
	if want := []string{"baseline: q_inv == mutex", "baseline: q_inv == expected", "fault: q_inv == mutex"}; !slices.Equal(checked, want) {
		t.Fatalf("checked %q, want %q", checked, want)
	}
	if len(s.results.Rows) != 3 || s.results.ExitCode() != 0 || !strings.Contains(s.results.Rows[2].Line(), "caught: mutex was violated") {
		t.Fatal(s.results.Rows)
	}
}

// A run's wrapper module has a name no Quint module can have, so it cannot replace the transpile of
// a main module that is named like a wrapper.
func TestWrapperKeepsAMainModuleNamedLikeIt(t *testing.T) {
	s, m := searchFixture(t)
	m.Quint.Module = "q_run_1"
	m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "expected", Kind: "violate"}}
	var runs []string
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "git" {
			return checker.Capture(ctx, c)
		}
		if isTranspile(c) {
			return transpiledFrom(t, c)
		}
		main := c.Args[len(c.Args)-1]
		module, err := os.ReadFile(filepath.Join(filepath.Dir(main), "q_run_1.tla"))
		runs = append(runs, fmt.Sprintf("%s extends %s; q_run_1.tla %q %v", filepath.Base(main), tlcModuleOf(t, c), module, err))
		if !strings.HasPrefix(string(module), "---- MODULE q_run_1 ----\n\\* source: ") || filepath.Base(main) == "q_run_1.tla" {
			return checker.Output{Code: 1, Text: "Error: the transpiled module is gone\n"}
		}
		if tlcCheckOf(t, c) == "q_inv == expected" {
			return checker.Output{Text: tlcBad, Code: 12}
		}
		return checker.Output{Text: tlcOK}
	}
	s.runSearchForTest(t, *m, []string{"exhaustive"})
	if len(runs) != 2 || s.results.ExitCode() != 0 {
		t.Fatalf("TLC runs:\n%s\nrows: %+v", strings.Join(runs, "\n"), s.results.Rows)
	}
}

// A failed transpile decides no check of its entry: each one is NORESULT, naming the module, and
// the entry is not transpiled again for each check.
func TestTranspileFailureNamesTheModule(t *testing.T) {
	for _, tc := range []struct {
		name   string
		out    checker.Output
		detail string
	}{
		{"error", checker.Output{Code: 1, Stderr: "error: [QNT404] Name 'missing' not found\n"},
			"quint compile --target=tlaplus safety: error: [QNT404] Name 'missing' not found"},
		{"fetch", checker.Output{Text: "Downloading Apalache distribution 0.62.4... done.\n---- MODULE safety ----\n====\n"},
			"quint compile --target=tlaplus safety: Quint tried to fetch Apalache"},
		{"no TLA+", checker.Output{}, "quint compile --target=tlaplus safety: no TLA+ on stdout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m := searchFixture(t)
			m.Depths["ci"].Exhaustive.Module = "safety"
			m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "expected", Kind: "violate"}, {Name: "reached", Kind: "witness"}}
			transpiles := 0
			s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				if c.Args[0] == "git" {
					return checker.Capture(ctx, c)
				}
				if !isTranspile(c) {
					t.Fatalf("checker ran without a transpiled module: %v", c.Args)
				}
				transpiles++
				return tc.out
			}
			s.runSearchForTest(t, *m, []string{"exhaustive"})
			if transpiles != 1 || len(s.results.Rows) != 3 {
				t.Fatalf("transpiles=%d rows=%v", transpiles, s.results.Rows)
			}
			for _, row := range s.results.Rows {
				if row.Verdict.Status != verdict.NoResult || row.Verdict.Detail != tc.detail {
					t.Fatalf("%s: %+v, want NORESULT %q", row.Property, row.Verdict, tc.detail)
				}
			}
		})
	}
}

// A model limit that stops the transpile records each of its checks as reaching the limit; an
// interrupt records none of them and stops the stage.
func TestTranspileStoppedByModelLimitOrInterrupt(t *testing.T) {
	for _, limited := range []bool{false, true} {
		t.Run(fmt.Sprintf("model-limit=%t", limited), func(t *testing.T) {
			s, m := searchFixture(t)
			m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "expected", Kind: "violate"}}
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancelCause(t.Context())
				defer cancel(context.Canceled)
				started := make(chan struct{})
				s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
					if !isTranspile(c) {
						t.Errorf("checker started after the transpile stopped: %v", c.Args)
						return checker.Output{Code: 1}
					}
					close(started)
					<-ctx.Done()
					return checker.Output{Code: -1, Problem: "interrupted"}
				}
				var err error
				done := make(chan struct{})
				go func() {
					defer close(done)
					err = s.searchStages(ctx, selected(*m, "exhaustive"), m.Depths["ci"])
				}()
				<-started
				if limited {
					cancel(&modelLimit{"ci", "5m"})
				} else {
					cancel(context.Canceled)
				}
				<-done
				if !limited {
					if err != context.Canceled || len(s.results.Rows) != 0 {
						t.Fatalf("interrupt: err=%v rows=%v", err, s.results.Rows)
					}
					return
				}
				if err != nil || len(s.results.Rows) != 2 {
					t.Fatalf("model limit: err=%v rows=%v", err, s.results.Rows)
				}
				for _, row := range s.results.Rows {
					if row.Verdict.Status != verdict.NoResult || row.Verdict.Detail != "reached the ci limit of 5m" {
						t.Fatal(row)
					}
				}
			})
		})
	}
}

// A transpile is a checker command of the check that ran it, so its time counts once: in that
// check's row and in the model's total, as quint verify's own transpile counted in each check.
func TestTranspileTimeCountsOnceInTheCheckThatRanIt(t *testing.T) {
	s, m := searchFixture(t)
	m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "expected", Kind: "violate"}, {Name: "live", Kind: "hold", Temporal: true}}
	m.Depths["ci"].Exhaustive.TemporalModule = "live"
	transpiles := 0
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "git" {
			return checker.Capture(ctx, c)
		}
		if isTranspile(c) {
			transpiles++
			out := transpiledFrom(t, c)
			out.Elapsed = new(10 * time.Second)
			return out
		}
		if tlcCheckOf(t, c) == "q_inv == expected" {
			return checker.Output{Text: tlcBad, Code: 12, Elapsed: new(time.Second)}
		}
		return checker.Output{Text: tlcOK, Elapsed: new(time.Second)}
	}
	s.runSearchForTest(t, *m, []string{"exhaustive"})
	var rows []time.Duration
	for _, row := range s.results.Rows {
		if row.Elapsed == nil {
			t.Fatalf("%s has no time", row.Property)
		}
		rows = append(rows, *row.Elapsed)
	}
	// The combined hold run transpiles main, the violate run reuses it, and the temporal run
	// transpiles live.
	if want := []time.Duration{11 * time.Second, time.Second, 11 * time.Second}; transpiles != 2 || !slices.Equal(rows, want) {
		t.Fatalf("transpiles=%d row times %v, want 2 and %v", transpiles, rows, want)
	}
	var total time.Duration
	for _, timing := range s.results.Timings[m.ID] {
		total += timing.Elapsed
	}
	if total != 23*time.Second {
		t.Fatalf("model total %s, want 23s: two transpiles and three TLC runs", total)
	}
}

// The transpile an entry's checks share has the `transpile` bound of the stage and each check's
// TLC run has the whole of its own, so the order the checks reach the transpile in decides no
// verdict: a check with a bound shorter than the transpile passes either way, and the transpile
// is charged to the check that ran it.
func TestSharedTranspileHasItsOwnBoundWhicheverCheckRunsIt(t *testing.T) {
	// The pool runs the combined hold check first, so each case runs the short-bound check in a
	// different place in the order.
	for _, tc := range []struct{ name, hold, violate string }{
		{"short check first", "1s", "10s"},
		{"long check first", "10s", "1s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m := searchFixture(t)
			m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "expected", Kind: "violate", Timeout: tc.violate}}
			m.Depths["ci"].Exhaustive.Timeouts["hold"] = tc.hold
			m.Depths["ci"].Exhaustive.Timeouts["transpile"] = "20s"
			var commands []string
			s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				if c.Args[0] == "git" {
					return checker.Capture(ctx, c)
				}
				if isTranspile(c) {
					commands = append(commands, "compile "+c.Timeout.String())
					if c.Timeout < 2*time.Second {
						return timedOut(c)
					}
					out := transpiledFrom(t, c)
					out.Elapsed = new(2 * time.Second)
					return out
				}
				commands = append(commands, tlcCheckOf(t, c)+" "+c.Timeout.String())
				if tlcCheckOf(t, c) == "q_inv == expected" {
					return checker.Output{Text: tlcBad, Code: 12, Elapsed: new(500 * time.Millisecond)}
				}
				return checker.Output{Text: tlcOK, Elapsed: new(500 * time.Millisecond)}
			}
			s.runSearchForTest(t, *m, []string{"exhaustive"})
			want := []string{"compile 20s", "q_inv == mutex " + tc.hold, "q_inv == expected " + tc.violate}
			if !slices.Equal(commands, want) {
				t.Fatalf("commands %q, want %q", commands, want)
			}
			rows := s.results.Rows
			// The combined hold run transpiled the entry, so it carries that command's time.
			if len(rows) != 2 || rows[0].Verdict.Status != verdict.Pass || rows[1].Verdict.Status != verdict.Pass ||
				*rows[0].Elapsed != 2500*time.Millisecond || *rows[1].Elapsed != 500*time.Millisecond {
				t.Fatalf("rows: %+v", rows)
			}
		})
	}
}

// Without a `transpile` bound, the transpile has the stage's timeout, not the bound of the check
// that runs it; a TLC run that reaches its check's bound reports that bound, and the transpile
// before it is in the check's time without shortening its run.
func TestCheckRunsTLCWithinItsWholeBound(t *testing.T) {
	s, m := searchFixture(t)
	m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "expected", Kind: "violate", Timeout: "9s"}}
	m.Depths["ci"].Exhaustive.Timeouts["hold"] = "1m"
	var commands []string
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "git" {
			return checker.Capture(ctx, c)
		}
		if isTranspile(c) {
			commands = append(commands, "compile "+c.Timeout.String())
			out := transpiledFrom(t, c)
			out.Elapsed = new(10 * time.Second)
			return out
		}
		commands = append(commands, tlcCheckOf(t, c)+" "+c.Timeout.String())
		if tlcCheckOf(t, c) == "q_inv == expected" {
			return checker.Output{Text: tlcBad, Code: 12, Elapsed: new(time.Second)}
		}
		return timedOut(c)
	}
	s.runSearchForTest(t, *m, []string{"exhaustive"})
	if want := []string{"compile 30m0s", "q_inv == mutex 1m0s", "q_inv == expected 9s"}; !slices.Equal(commands, want) {
		t.Fatalf("commands %q, want %q", commands, want)
	}
	rows := s.results.Rows
	if len(rows) != 2 || rows[0].Verdict.Status != verdict.NoResult || rows[0].Verdict.Detail != "timed out after 60s" ||
		*rows[0].Elapsed != 70*time.Second || rows[1].Verdict.Status != verdict.Pass {
		t.Fatalf("rows: %+v", rows)
	}
}

// A transpile that reaches its own bound is the result of every check of the entry, which names
// the bound and the field that raises it, and the entry is not transpiled again.
func TestTranspileThatReachesItsBoundFailsEveryCheckOfTheEntry(t *testing.T) {
	s, m := searchFixture(t)
	m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "expected", Kind: "violate", Timeout: "9s"}}
	m.Depths["ci"].Exhaustive.Timeouts["transpile"] = "30s"
	var commands []string
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "git" {
			return checker.Capture(ctx, c)
		}
		if isTranspile(c) {
			commands = append(commands, "compile "+c.Timeout.String())
			return timedOut(c)
		}
		t.Fatalf("TLC ran without a transpiled module: %v", c.Args)
		return checker.Output{}
	}
	s.runSearchForTest(t, *m, []string{"exhaustive"})
	if want := []string{"compile 30s"}; !slices.Equal(commands, want) {
		t.Fatalf("commands %q, want %q", commands, want)
	}
	rows := s.results.Rows
	const detail = "quint compile --target=tlaplus main: timed out after 30s; raise depths.ci.exhaustive.timeouts.transpile"
	if len(rows) != 2 {
		t.Fatalf("rows: %+v", rows)
	}
	for _, row := range rows {
		if row.Verdict.Status != verdict.NoResult || row.Verdict.Detail != detail {
			t.Fatalf("%s: %+v, want NORESULT %q", row.Property, row.Verdict, detail)
		}
	}
}
