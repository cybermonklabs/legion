package runner

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

// Two checks of one entry share its transpile, and a third reads an entry of its own. With
// --jobs 2 the check that waits for the shared transpile holds neither of the stage's two task
// workers, so the third check's transpile starts while the shared one still runs, not once it has
// ended. The shared transpile runs until the third one starts, or for 10s. The test keeps the real
// clock: a wait for the shared transpile that blocks on a mutex is not durable for synctest, which
// would then hold its fake clock still and never end. Each transpile still runs once.
func TestACheckWaitingForASharedTranspileHoldsNoTaskWorker(t *testing.T) {
	s, m := searchFixture(t)
	s.options.Jobs = 2
	m.Properties = []manifest.Property{
		{Name: "first", Kind: "hold", Temporal: true},
		{Name: "second", Kind: "hold", Temporal: true},
		{Name: "third", Kind: "hold", Temporal: true, Quint: manifest.Invocation{Init: "otherInit"}},
	}
	var mu sync.Mutex
	var events []string
	note := func(event string) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, event)
	}
	thirdStarted := make(chan struct{})
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		if !isTranspile(c) {
			return checker.Output{Text: tlcOK, Elapsed: new(time.Second)}
		}
		init := c.Args[slices.Index(c.Args, "--init")+1]
		note(init + " transpile started")
		if init != manifest.DefaultInit {
			close(thirdStarted)
			return transpiledFrom(t, c)
		}
		select {
		case <-thirdStarted:
			note("shared transpile ended")
		case <-time.After(10 * time.Second):
			note("shared transpile ended before the third started")
		}
		return transpiledFrom(t, c)
	}
	s.runSearchForTest(t, *m, []string{"exhaustive"})
	if want := []string{"init transpile started", "otherInit transpile started", "shared transpile ended"}; !slices.Equal(slices.Sorted(slices.Values(events)), want) {
		t.Errorf("events %q, want %q in any order: the third transpile while the shared one runs, each once", events, want)
	}
	var rows []string
	for _, row := range s.results.Rows {
		rows = append(rows, row.Property+" "+row.Verdict.Status)
	}
	if want := []string{"first " + verdict.Pass, "second " + verdict.Pass, "third " + verdict.Pass}; !slices.Equal(rows, want) {
		t.Fatalf("rows %q, want %q", rows, want)
	}
}

// A fault that TLC alone checks transpiles its patched tree as soon as a slot is free, while its
// property's unpatched TLC run still goes; only the fault's TLC run waits for that baseline. The
// fault's row and its summary line count that transpile once, as part of the fault's check, whose
// span begins with it. On the fake clock each transpile takes 5s and the baseline's TLC run 100s.
func TestAFaultTranspilesItsTreeWhileItsBaselineRuns(t *testing.T) {
	s, m := searchFixture(t)
	s.options.Jobs = 2
	m.Properties = []manifest.Property{{Name: "live", Kind: "hold", Temporal: true}}
	f := faultPatch(t, s, "planted", "model/model.qnt", "baseline", "planted")
	f.Violates = "live"
	m.Faults = []manifest.Fault{f}
	var mu sync.Mutex
	at := map[string]time.Duration{}
	var began time.Time
	synctest.Test(t, func(t *testing.T) {
		began = time.Now()
		note := func(event string) {
			mu.Lock()
			defer mu.Unlock()
			if _, ok := at[event]; ok {
				t.Errorf("%s twice", event)
			}
			at[event] = time.Since(began)
		}
		s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
			switch {
			case c.Args[0] == "git":
				return checker.Capture(ctx, c)
			case isTranspile(c):
				source := sourceOf(t, c)
				note(source + " transpile started")
				time.Sleep(5 * time.Second)
				out := transpiledFrom(t, c)
				out.Elapsed, out.CPU = new(5*time.Second), new(4*time.Second)
				return out
			}
			source := tlcSourceOf(t, c)
			note(source + " TLC started")
			if source == "baseline" {
				time.Sleep(100 * time.Second)
				note("baseline TLC ended")
				return checker.Output{Text: tlcOK, Elapsed: new(100 * time.Second), CPU: new(90 * time.Second)}
			}
			return checker.Output{Text: tlcTemporalViolated, Code: 13, Elapsed: new(time.Second), CPU: new(time.Second)}
		}
		s.runSearchForTest(t, *m, []string{"exhaustive"})
	})
	want := map[string]time.Duration{
		"baseline transpile started": 0, "planted transpile started": 0,
		"baseline TLC started": 5 * time.Second, "baseline TLC ended": 105 * time.Second, "planted TLC started": 105 * time.Second,
	}
	if len(at) != len(want) {
		t.Errorf("events %v, want %v", at, want)
	}
	for event, when := range want {
		if got, ok := at[event]; !ok || got != when {
			t.Errorf("%s at %v (seen %t), want +%v; events %v", event, got, ok, when, at)
		}
	}
	var rows []string
	for _, row := range s.results.Rows {
		rows = append(rows, strings.Join(strings.Fields(row.Property+" "+row.Fault+" "+row.Verdict.Status), " "))
	}
	if want := []string{"live " + verdict.Pass, "live planted " + verdict.Pass}; !slices.Equal(rows, want) || s.results.ExitCode() != 0 {
		t.Fatalf("rows %q exit %d, want %q exit 0", rows, s.results.ExitCode(), want)
	}
	if fault := s.results.Rows[1]; fault.Elapsed == nil || *fault.Elapsed != 6*time.Second {
		t.Errorf("fault row time %v, want the transpile's 5s and the TLC run's 1s", fault.Elapsed)
	}
	timings := map[string]report.Timing{}
	for _, timing := range s.results.Timings[m.ID] {
		check, _, _ := strings.Cut(timing.Label, " (")
		timings[check] = timing
	}
	value := func(d *time.Duration) time.Duration {
		if d == nil {
			return -1
		}
		return *d
	}
	baseline, fault := timings["exhaustive"], timings["exhaustive fault planted"]
	if len(s.results.Timings[m.ID]) != 2 || baseline.Elapsed != 105*time.Second || value(baseline.Transpile) != 5*time.Second ||
		fault.Elapsed != 6*time.Second || value(fault.Transpile) != 5*time.Second || value(fault.CPU) != 5*time.Second || !fault.At.Start.Equal(began) {
		t.Errorf("timings %+v; want the baseline's 105s with its 5s transpile, and the fault's 6s with its 5s transpile and 5s of CPU from +0s", s.results.Timings[m.ID])
	}
}

// The typecheck stage checks its files side by side within --jobs, each on one slot, and records
// them in file order. On the fake clock each check takes 10s, so two at once take 10s, not 20s.
func TestTypecheckChecksItsFilesSideBySide(t *testing.T) {
	s, m := quintFixture(t)
	s.options.Jobs = 2
	m.Stages = []string{"typecheck"}
	m.Depths["ci"] = manifest.Depth{Simulate: &manifest.Search{Main: "sample.qnt", Seed: "0x1", Samples: "1", Steps: "1"}, Exhaustive: &manifest.Search{}}
	file(t, s.Root, "model/sample.qnt", "")
	var mu sync.Mutex
	running, peak := 0, 0
	var took time.Duration
	synctest.Test(t, func(t *testing.T) {
		s.Capture = func(_ context.Context, c checker.Command) checker.Output {
			mu.Lock()
			running++
			peak = max(peak, running)
			mu.Unlock()
			time.Sleep(10 * time.Second)
			mu.Lock()
			running--
			mu.Unlock()
			if err := os.WriteFile(c.Args[len(c.Args)-1], []byte(`{"stage":"typechecking","modules":[{}],"types":{}}`), 0o600); err != nil {
				t.Error(err)
			}
			return checker.Output{Elapsed: new(10 * time.Second)}
		}
		began := time.Now()
		s.model(t.Context(), m, nil)
		took = time.Since(began)
	})
	if peak != 2 || took != 10*time.Second {
		t.Errorf("%d typechecks at once, the stage took %v; want 2 and 10s", peak, took)
	}
	var rows []string
	for _, row := range s.results.Rows {
		rows = append(rows, row.Stage+" "+row.Bounds+" "+row.Verdict.Status)
	}
	if want := []string{"typecheck main=model.qnt " + verdict.Pass, "typecheck main=sample.qnt " + verdict.Pass}; !slices.Equal(rows, want) {
		t.Fatalf("rows %q, want %q", rows, want)
	}
}

// slotRig gives a test of the slot order a search, scratch trees and a checker that logs each
// command as it starts: a transpile as "compile <tree>", a TLC run as "tlc <property>", any other
// command by its first argument. A transpile, or another command, whose name has a gate waits
// for that gate to close; a TLC run ends at once.
type slotRig struct {
	s     *session
	q     *search
	trees map[string]string
	gates map[string]chan struct{}
	mu    sync.Mutex
	log   []string
}

func newSlotRig(t *testing.T, jobs int, trees ...string) *slotRig {
	t.Helper()
	s, m := searchFixture(t)
	s.options.Jobs, s.slots = jobs, newSlots(jobs)
	q, err := s.newSearch(t.Context(), *m, "exhaustive", *m.Depths["ci"].Exhaustive)
	if err != nil {
		t.Fatal(err)
	}
	r := &slotRig{s: s, q: q, trees: map[string]string{}, gates: map[string]chan struct{}{}}
	for _, name := range trees {
		tree, err := s.quintTree(t.Context(), *m, treeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.removeTree(tree) })
		r.trees[name] = tree
	}
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		name := c.Args[0]
		switch {
		case isTranspile(c):
			for tree, dir := range r.trees {
				if strings.HasPrefix(c.Dir, dir+string(os.PathSeparator)) {
					name = "compile " + tree
				}
			}
		case isTLC(c):
			name = "tlc " + strings.TrimPrefix(tlcCheckOf(t, c), "q_temporalProps == ")
		}
		r.mu.Lock()
		r.log = append(r.log, name)
		gate := r.gates[name]
		r.mu.Unlock()
		if gate != nil {
			<-gate
		}
		switch {
		case isTranspile(c):
			return transpiledFrom(t, c)
		case isTLC(c):
			return checker.Output{Text: tlcOK}
		}
		return checker.Output{}
	}
	return r
}

// gate makes the gate of a command; call it in the synctest bubble, so a wait for it is durable.
func (r *slotRig) gate(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.gates[name] = make(chan struct{})
}

// open lets the commands of the named gates go on, and returns whether a gate was shut.
func (r *slotRig) open(names ...string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	opened := false
	for _, name := range names {
		if gate, ok := r.gates[name]; ok {
			close(gate)
			delete(r.gates, name)
			opened = true
		}
	}
	return opened
}

// check runs the temporal check of property in tree: its transpile, unless the entry has one,
// then its TLC run.
func (r *slotRig) check(ctx context.Context, tree, property string) {
	r.q.run(ctx, r.trees[tree], check{tlc: tlcCheck{op: "q_temporalProps", expr: property, temporal: true}}, "temporal", "")
}

func (r *slotRig) started() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.log)
}

// With --jobs 2, the check that transpiled an entry goes on to its TLC run in the transpile's
// slot, and a TLC run whose transpile has ended goes before a transpile that has not started,
// though that transpile asked first. first and second share entry x, and a third task of their
// pool holds the other slot, busy; the transpile of tree y waits in line. When x's transpile
// ends, the check that ran it starts its TLC run in x's slot, and the other check of x, which
// waited for that transpile, asks at once, without waiting for a turn of its pool. When that
// first run ends, the other check's run takes its slot, not y's transpile.
func TestATLCRunWhoseTranspileEndedGoesBeforeATranspileNotStarted(t *testing.T) {
	r := newSlotRig(t, 2, "x", "y")
	var afterX, afterRun []string
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		for _, name := range []string{"compile x", "busy", "compile y", "tlc first", "tlc second"} {
			r.gate(name)
		}
		pool := make(chan struct{})
		go func() {
			defer close(pool)
			runCheckPool(ctx, 2, 1, 3, func(ctx context.Context, i int) bool {
				switch i {
				case 0:
					r.check(ctx, "x", "first")
				case 1:
					r.check(ctx, "x", "second")
				default:
					r.s.capture(ctx, checker.Command{Args: []string{"busy"}})
				}
				return true
			}, func(bool) bool { return false }, func(int, bool, report.Usage) {})
		}()
		synctest.Wait()
		y := make(chan struct{})
		go func() { defer close(y); r.check(ctx, "y", "third") }()
		synctest.Wait()
		r.open("compile x")
		synctest.Wait()
		afterX = r.started()
		if len(afterX) == 3 && strings.HasPrefix(afterX[2], "tlc ") && r.open(afterX[2]) { // The TLC run that took x's slot ends.
			synctest.Wait()
		}
		afterRun = r.started()
		r.open("busy", "compile y", "tlc first", "tlc second")
		<-pool
		<-y
	})
	if len(afterX) != 3 || !slices.Equal(slices.Sorted(slices.Values(afterX[:2])), []string{"busy", "compile x"}) || !strings.HasPrefix(afterX[2], "tlc ") {
		t.Errorf("started %q once x's transpile ended; want compile x and busy, then a TLC run of x in x's slot", afterX)
	}
	if len(afterRun) != 4 || !slices.Equal(slices.Sorted(slices.Values(afterRun[2:])), []string{"tlc first", "tlc second"}) {
		t.Errorf("started %q once that TLC run ended; want the other TLC run of x in its slot, before compile y", afterRun)
	}
	if all := r.started(); len(all) != 6 || all[4] != "compile y" || all[5] != "tlc third" {
		t.Errorf("started %q; want compile y, then third's TLC run, last", all)
	}
}

// With --jobs 1 the slot serves its waiters in arrival order, as before: a transpile that asked
// first starts before a TLC run whose transpile has ended.
func TestOneSlotServesInArrivalOrder(t *testing.T) {
	r := newSlotRig(t, 1, "y", "z")
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		dir := filepath.Join(r.trees["z"], r.q.model.Dir)
		if _, _, err := r.s.transpiled(ctx, r.q, dir, filepath.Join(dir, r.q.file), r.q.module, time.Minute); err != nil {
			t.Fatal(err)
		}
		r.gate("busy")
		var done sync.WaitGroup
		done.Go(func() { r.s.capture(ctx, checker.Command{Args: []string{"busy"}}) })
		synctest.Wait()
		done.Go(func() { r.check(ctx, "y", "third") })
		synctest.Wait()
		done.Go(func() { r.check(ctx, "z", "fourth") })
		synctest.Wait()
		r.open("busy")
		done.Wait()
	})
	if got, want := r.started(), []string{"compile z", "busy", "compile y", "tlc fourth", "tlc third"}; !slices.Equal(got, want) {
		t.Errorf("started %q, want %q", got, want)
	}
}
