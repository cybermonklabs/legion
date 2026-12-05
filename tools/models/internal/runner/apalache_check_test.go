package runner

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/buildjob"
	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

func isVerify(c checker.Command) bool { return len(c.Args) > 1 && c.Args[1] == "verify" }

// argAfter is the value a command line gives flag, or "".
func argAfter(c checker.Command, flag string) string {
	if i := slices.Index(c.Args, flag); i >= 0 && i+1 < len(c.Args) {
		return c.Args[i+1]
	}
	return ""
}

// apalacheRun is how a fake `quint verify --backend=apalache` ends: the result it writes at its
// --out path, in the shape quint 0.35.0 writes (cliMain.ts writes the stage it reached, with its
// status, the invariants it checked, the counterexample's states and the error message), and its
// exit code.
type apalacheRun struct {
	stage, status, message string
	invariants             []string
	states                 int
	raw                    *string // Written in place of the result, as a write cut short leaves it.
	code                   int
}

func (r apalacheRun) answer(t *testing.T, c checker.Command) checker.Output {
	t.Helper()
	var data []byte
	if r.raw != nil {
		data = []byte(*r.raw)
	} else {
		result := map[string]any{"stage": cmp.Or(r.stage, "verifying"), "errors": []any{}, "invariants": r.invariants}
		if r.status != "" {
			result["status"] = r.status
		}
		if r.message != "" {
			result["message"] = r.message
		}
		if r.states > 0 {
			trace := make([]any, r.states)
			for i := range trace {
				trace[i] = map[string]any{"kind": "app", "opcode": "Rec", "args": []any{i}}
			}
			result["trace"] = trace
		}
		var err error
		if data, err = json.Marshal(result); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(argAfter(c, "--out"), data, 0o600); err != nil {
		t.Fatalf("quint verify --out: %v", err)
	}
	return checker.Output{Code: r.code, Elapsed: new(time.Second)}
}

var (
	cleanRun          = apalacheRun{status: "ok", invariants: []string{"bounded"}}
	counterexampleRun = apalacheRun{status: "violation", message: "found a counterexample", invariants: []string{"bounded"}, states: 2, code: 1}
	deadlockRun       = apalacheRun{status: "violation", message: "reached a deadlock", invariants: []string{"bounded"}, states: 2, code: 1}
	malformedRun      = apalacheRun{stage: "parsing", message: "parsing failed", code: 1}
)

// apalacheProperty is a property that Apalache checks within one step from anyInit.
func apalacheProperty(name, kind string) manifest.Property {
	return manifest.Property{Name: name, Kind: kind, Stage: "exhaustive", Timeout: "30s",
		Quint: manifest.Invocation{Init: "anyInit", Backend: "apalache", Steps: "1"}}
}

// An Apalache row is a bounded invariant result of the property's own run: a completed run passes a
// hold and fails a violate within the bound, the property's counterexample within the bound does
// the opposite, and a deadlock, a counterexample past the bound, a run that checked no invariant or
// another one, a source quint did not verify, a cut result and a timeout decide nothing. The row
// gives the backend, the bound and the selectors, and the check transpiles nothing and runs no TLC.
func TestApalacheRowIsABoundedResultOfItsOwnRun(t *testing.T) {
	truncated := `{"stage":"verifying","status":"ok","invariants":["bound`
	for _, tc := range []struct {
		name, kind string
		run        apalacheRun
		timeout    bool
		want       string
	}{
		{"a hold within its bound", "hold", cleanRun, false, "PASS no violation of bounded found within 1 steps"},
		{"a violate that its bound misses", "violate", cleanRun, false, "FAIL no violation of bounded found within 1 steps"},
		{"a violate met within its bound", "violate", counterexampleRun, false, "PASS bounded was violated within 1 steps"},
		{"a hold broken within its bound", "hold", counterexampleRun, false, "FAIL bounded was violated within 1 steps"},
		{"a counterexample past the bound", "violate", apalacheRun{status: "violation", message: "found a counterexample", invariants: []string{"bounded"}, states: 3, code: 1}, false,
			"NORESULT Apalache gave a counterexample of 2 steps to bounded, past its bound of 1 steps"},
		{"a deadlock", "violate", deadlockRun, false, "NORESULT Apalache reported a deadlock within 1 steps, which decides no invariant"},
		{"no invariant checked", "hold", apalacheRun{status: "ok"}, false, "NORESULT Quint checked no invariant, not bounded"},
		{"another invariant checked", "violate", apalacheRun{status: "violation", message: "found a counterexample", invariants: []string{"other"}, states: 2, code: 1}, false,
			"NORESULT Quint checked other, not bounded"},
		{"a source quint did not verify", "violate", malformedRun, false, "NORESULT Quint did not verify bounded: parsing failed (stage parsing)"},
		{"a cut result", "hold", apalacheRun{raw: &truncated}, false, "NORESULT Quint did not verify bounded: no complete result (exit 0)"},
		{"a clean result with a failing exit", "hold", apalacheRun{status: "ok", invariants: []string{"bounded"}, code: 1}, false, "NORESULT no checker result for bounded (exit 1)"},
		{"a timeout", "hold", cleanRun, true, "NORESULT timed out after 30s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m := searchFixture(t)
			withFakeServers(t, s)
			m.Properties = []manifest.Property{apalacheProperty("bounded", tc.kind)}
			var verifies []string
			s.Capture = func(_ context.Context, c checker.Command) checker.Output {
				if !isVerify(c) {
					t.Fatalf("an Apalache check ran another checker: %v", c.Args)
				}
				verifies = append(verifies, fmt.Sprintf("%s %s %s %s %s %v", argAfter(c, "--main"), argAfter(c, "--init"), argAfter(c, "--step"),
					argAfter(c, "--max-steps"), c.Args[len(c.Args)-1], c.Timeout))
				if tc.timeout {
					return timedOut(c)
				}
				return tc.run.answer(t, c)
			}
			s.runSearchForTest(t, *m, []string{"exhaustive"})
			if !slices.Equal(verifies, []string{"main anyInit step 1 --invariant=bounded 30s"}) {
				t.Fatalf("quint verify calls %q, want one of bounded from anyInit within 1 step and 30s", verifies)
			}
			rows := s.results.Rows
			if len(rows) != 1 {
				t.Fatalf("rows %+v", rows)
			}
			row := rows[0]
			if got := row.Verdict.Status + " " + row.Verdict.Detail; got != tc.want {
				t.Fatalf("row %q, want %q", got, tc.want)
			}
			if row.Backend != "Apalache 0.62.4 (quint 0.35.0)" || row.Bounds != "steps=1 heap=2G timeout=30s main=model.qnt module=main init=anyInit step=step" ||
				row.Elapsed == nil || row.Stage != "exhaustive" {
				t.Fatalf("row %s does not give the backend, its bound, selectors and time", row.Line())
			}
		})
	}
}

// A planted fault of an Apalache property is caught only by its property's counterexample within
// the bound, at the fault's own timeout or else the property's: a deadlock, a source quint does not
// verify and a timeout are no detection, and a completed clean run is a fault that escaped.
func TestApalacheFaultIsCaughtOnlyByItsPropertysCounterexample(t *testing.T) {
	s, m := searchFixture(t)
	withFakeServers(t, s)
	m.Properties = []manifest.Property{apalacheProperty("bounded", "hold")}
	answers := map[string]apalacheRun{"baseline": cleanRun, "caught": counterexampleRun, "deadlock": deadlockRun, "malformed": malformedRun, "escaped": cleanRun}
	for _, name := range []string{"caught", "deadlock", "malformed", "late", "escaped"} {
		f := faultPatch(t, s, name, "model/model.qnt", "baseline", name)
		f.Violates = "bounded"
		if name == "late" {
			f.Timeout = "5s"
		}
		m.Faults = append(m.Faults, f)
	}
	var bounds []string
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "git" {
			return checker.Capture(ctx, c)
		}
		if !isVerify(c) {
			t.Fatalf("an Apalache check ran another checker: %v", c.Args)
		}
		source := sourceOf(t, c)
		bounds = append(bounds, source+" "+c.Timeout.String())
		if source == "late" {
			return timedOut(c)
		}
		return answers[source].answer(t, c)
	}
	s.runSearchForTest(t, *m, []string{"exhaustive"})
	if want := []string{"baseline 30s", "caught 30s", "deadlock 30s", "malformed 30s", "late 5s", "escaped 30s"}; !slices.Equal(bounds, want) {
		t.Fatalf("verify bounds %q, want %q", bounds, want)
	}
	var rows []string
	for _, row := range s.results.Rows {
		rows = append(rows, row.Fault+" "+row.Verdict.Status+" "+row.Verdict.Detail)
	}
	want := []string{
		" PASS no violation of bounded found within 1 steps",
		"caught PASS caught: bounded was violated within 1 steps",
		"deadlock NORESULT Apalache reported a deadlock within 1 steps, which decides no invariant",
		"malformed NORESULT Quint did not verify bounded: parsing failed (stage parsing)",
		"late NORESULT timed out after 5s",
		"escaped FAIL fault escaped: no violation of bounded found within 1 steps",
	}
	if !slices.Equal(rows, want) {
		t.Fatalf("rows\n%s\nwant\n%s", strings.Join(rows, "\n"), strings.Join(want, "\n"))
	}
	if !strings.Contains(s.results.Rows[4].Bounds, " timeout=5s ") || !strings.Contains(s.results.Rows[1].Bounds, " timeout=30s ") {
		t.Fatalf("fault bounds %q and %q", s.results.Rows[4].Bounds, s.results.Rows[1].Bounds)
	}
}

// eventLog is the order in which a run's checkers and servers start and end.
type eventLog struct {
	mu     sync.Mutex
	events []string
}

func (l *eventLog) add(event string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, event)
}

func (l *eventLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.events)
}

// loggedServer is a fake server whose stop the log records.
type loggedServer struct {
	*fakeServer
	log *eventLog
}

func (s loggedServer) Stop() *time.Duration {
	s.log.add(fmt.Sprintf("stop server %d", s.pid))
	return s.fakeServer.Stop()
}

// loggedServers gives s fake servers whose starts and stops log records.
func loggedServers(t *testing.T, s *session, log *eventLog) *fakeServers {
	t.Helper()
	servers := withFakeServers(t, s)
	s.StartServer = func(ctx context.Context, c checker.Command, port int) (Server, error) {
		started, err := servers.start(ctx, c, port)
		if err != nil {
			return nil, err
		}
		f := started.(*fakeServer)
		log.add(fmt.Sprintf("start server %d", f.pid))
		return loggedServer{f, log}, nil
	}
	return servers
}

// apalacheSearch is the exhaustive search of the fixture with a --jobs pool of jobs slots, and a
// tree whose model is "baseline".
func apalacheSearch(t *testing.T, s *session, m *manifest.Model, jobs int) (*search, string) {
	t.Helper()
	s.slots, s.options.Jobs = newSlots(jobs), jobs
	q, err := s.newSearch(t.Context(), *m, "exhaustive", *m.Depths["ci"].Exhaustive)
	if err != nil {
		t.Fatal(err)
	}
	file(t, s.work, "tree/model/model.qnt", "baseline\n")
	return q, filepath.Join(s.work, "tree")
}

// An Apalache check takes every slot of the --jobs pool at once: it waits for the transpile that
// holds a slot, and a checker that arrives after it waits behind it. With the slots held it stops
// the run's transpile server, runs on a server of its own at the stage's heap, and stops that
// server before it frees the slots; a transpile after it starts a server of its own and never
// reaches the check's. A check that took fewer slots would start beside the transpile.
func TestApalacheCheckWaitsForTheWholePoolAndNeverServesATranspile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, m := searchFixture(t)
		log := &eventLog{}
		servers := loggedServers(t, s, log)
		p := apalacheProperty("bounded", "hold")
		m.Properties = append(m.Properties, p)
		q, tree := apalacheSearch(t, s, m, 2)
		var verified checker.Command
		var transpiles []string
		s.Capture = func(_ context.Context, c checker.Command) checker.Output {
			name := c.Args[0]
			switch {
			case isTranspile(c):
				name = "compile"
				transpiles = append(transpiles, endpointOf(c))
			case isVerify(c):
				name, verified = "verify", c
			}
			log.add("start " + name)
			defer log.add("end " + name)
			time.Sleep(time.Second)
			switch name {
			case "verify":
				return cleanRun.answer(t, c)
			case "compile":
				return transpiledFrom(t, c)
			}
			return checker.Output{}
		}
		dir := filepath.Join(tree, "model")
		transpiled := make(chan error, 1)
		go func() {
			_, _, err := s.transpiled(t.Context(), q, dir, filepath.Join(dir, "model.qnt"), "main", time.Minute)
			transpiled <- err
		}()
		synctest.Wait()
		checked := make(chan report.Row, 1)
		go func() { checked <- q.one(t.Context(), tree, p, "hold", manifest.Fault{}, false) }()
		synctest.Wait()
		late := make(chan checker.Output, 1)
		go func() { late <- s.captureSlots(t.Context(), checker.Command{Args: []string{"late"}}, 1) }()
		synctest.Wait()
		if got := log.all(); !slices.Equal(got, []string{"start server 1000", "start compile"}) {
			t.Fatalf("while the transpile runs: %q; the check must wait for its slot, and the late checker behind the check", got)
		}
		if err := <-transpiled; err != nil {
			t.Fatal(err)
		}
		row := <-checked
		<-late
		want := []string{"start server 1000", "start compile", "end compile", "stop server 1000", "start server 1001",
			"start verify", "end verify", "stop server 1001", "start late", "end late"}
		if got := log.all(); !slices.Equal(got, want) {
			t.Fatalf("events\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		if row.Verdict.Status != verdict.Pass || strings.Contains(row.Verdict.Detail, "server") {
			t.Fatal(row.Line())
		}
		own := servers.all()[1]
		if c := servers.commands[1]; c.Env["JVM_ARGS"] != "-Xmx2G" || filepath.Dir(c.Dir) != s.work || endpointOf(verified) != strconv.Itoa(own.port) {
			t.Fatalf("the check's server %v in %s with JVM_ARGS %q, and quint verify on port %s; want the stage's 2G heap and the check on its own server's port %d",
				c.Args, c.Dir, c.Env["JVM_ARGS"], endpointOf(verified), own.port)
		}
		file(t, s.work, "later/model/model.qnt", "later\n")
		later := filepath.Join(s.work, "later", "model")
		if _, _, err := s.transpiled(t.Context(), q, later, filepath.Join(later, "model.qnt"), "main", time.Minute); err != nil {
			t.Fatal(err)
		}
		all := servers.all()
		if len(all) != 3 || transpiles[1] != strconv.Itoa(all[2].port) || transpiles[1] == strconv.Itoa(own.port) {
			t.Fatalf("%d servers, transpiles on ports %q; want the later transpile on a server of its own, %d", len(all), transpiles, all[len(all)-1].port)
		}
	})
}

// However an Apalache check ends, it stops its server and waits for it before the checker queued
// behind it starts: on a clean run, a counterexample, a failed command, a timeout and an interrupt.
func TestApalacheServerStopsBeforeItsSlotsAreFreedOnEveryEnd(t *testing.T) {
	for _, tc := range []struct{ end, row string }{
		{"clean", "PASS no violation of bounded found within 1 steps"},
		{"counterexample", "FAIL bounded was violated within 1 steps"},
		{"failure", "NORESULT Quint did not verify bounded: no complete result (exit 1)"},
		{"timeout", "NORESULT timed out after 30s"},
		{"interrupt", "NORESULT interrupted"},
	} {
		t.Run(tc.end, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, m := searchFixture(t)
				log := &eventLog{}
				servers := loggedServers(t, s, log)
				p := apalacheProperty("bounded", "hold")
				q, tree := apalacheSearch(t, s, m, 2)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				late := make(chan struct{})
				s.Capture = func(_ context.Context, c checker.Command) checker.Output {
					if !isVerify(c) {
						log.add("start " + c.Args[0])
						return checker.Output{}
					}
					go func() {
						s.captureSlots(t.Context(), checker.Command{Args: []string{"late"}}, 1)
						close(late)
					}()
					synctest.Wait()
					log.add("verify")
					switch tc.end {
					case "clean":
						return cleanRun.answer(t, c)
					case "counterexample":
						return counterexampleRun.answer(t, c)
					case "failure":
						return checker.Output{Code: 1, Stderr: "error: the server went away\n"}
					case "timeout":
						time.Sleep(time.Until(c.Deadline))
						return timedOut(c)
					}
					cancel()
					return checker.Output{Code: -1, Problem: checker.Interrupted}
				}
				row := q.one(ctx, tree, p, "hold", manifest.Fault{}, false)
				<-late
				if got, want := log.all(), []string{"start server 1000", "verify", "stop server 1000", "start late"}; !slices.Equal(got, want) {
					t.Fatalf("events %q, want %q", got, want)
				}
				if !servers.first(t).wasStopped() || tlcPorts.held[servers.first(t).port] {
					t.Fatal("the check's server outlived it, or its port stays held")
				}
				if got := row.Verdict.Status + " " + row.Verdict.Detail; got != tc.row {
					t.Fatalf("row %q, want %q", got, tc.row)
				}
			})
		})
	}
}

// At --jobs 1 an Apalache row and then a TLC row run one after the other: the check's own server is
// stopped before the transpile that the TLC row needs starts the run's server.
func TestApalacheRowThenTLCRowAtOneJob(t *testing.T) {
	s, m := searchFixture(t)
	log := &eventLog{}
	loggedServers(t, s, log)
	m.Properties = []manifest.Property{apalacheProperty("bounded", "violate"), {Name: "expected", Kind: "violate"}}
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		switch {
		case isVerify(c):
			log.add("verify bounded")
			return counterexampleRun.answer(t, c)
		case isTranspile(c):
			log.add("compile " + selectorsOf(c))
			return transpiledFrom(t, c)
		}
		log.add("tlc " + tlcCheckOf(t, c))
		return checker.Output{Text: tlcBad, Code: 12}
	}
	s.runSearchForTest(t, *m, []string{"exhaustive"})
	want := []string{"start server 1000", "verify bounded", "stop server 1000", "start server 1001", "compile init/step", "tlc q_inv == expected"}
	if got := log.all(); !slices.Equal(got, want) {
		t.Fatalf("events %q, want %q", got, want)
	}
	if len(s.results.Rows) != 2 || s.results.ExitCode() != 0 {
		t.Fatal(s.results.Rows)
	}
}

// At --jobs 3, Apalache checks run beside TLC checks of two entries: each Apalache check runs while
// no other checker and no other server runs, and every row keeps the verdict its check gives, none
// a server's exit. It runs on the real clock, since a check waits for a transpile that holds the
// entry's lock, which the fake clock does not count as waiting.
func TestApalacheChecksBesideTLCAtThreeJobsKeepEveryVerdict(t *testing.T) {
	s, m := searchFixture(t)
	s.options.Jobs = 3
	log := &eventLog{}
	servers := loggedServers(t, s, log)
	m.Depths["ci"].Exhaustive.TemporalModule = "live"
	m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "expected", Kind: "violate"}, apalacheProperty("bounded", "violate"),
		{Name: "live", Kind: "hold", Temporal: true}, apalacheProperty("kept", "hold"), {Name: "reached", Kind: "witness"}}
	var mu sync.Mutex
	running, verifies := 0, 0
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		mu.Lock()
		running++
		alone := running == 1
		if isVerify(c) {
			verifies++
		}
		mu.Unlock()
		defer func() {
			mu.Lock()
			running--
			mu.Unlock()
		}()
		if isVerify(c) {
			alive := 0
			for _, f := range servers.all() {
				if !f.Exited() {
					alive++
				}
			}
			if !alone || alive != 1 {
				t.Errorf("quint verify %s started beside another checker (%t) or with %d servers alive", c.Args[len(c.Args)-1], !alone, alive)
			}
		}
		time.Sleep(20 * time.Millisecond)
		switch {
		case isVerify(c) && strings.HasSuffix(c.Args[len(c.Args)-1], "=bounded"):
			return counterexampleRun.answer(t, c)
		case isVerify(c):
			return apalacheRun{status: "ok", invariants: []string{"kept"}}.answer(t, c)
		case isTranspile(c):
			return transpiledFrom(t, c)
		}
		switch tlcCheckOf(t, c) {
		case "q_inv == expected":
			return checker.Output{Text: tlcBad, Code: 12}
		case "q_noObservation0 == ~reached":
			return checker.Output{Text: tlcWitness, Code: 12}
		}
		return checker.Output{Text: tlcOK}
	}
	s.runSearchForTest(t, *m, []string{"exhaustive"})
	var rows []string
	for _, row := range s.results.Rows {
		rows = append(rows, row.Property+" "+row.Verdict.Status+" "+row.Verdict.Detail)
	}
	want := []string{"mutex PASS no violation of mutex found", "expected PASS expected was violated", "bounded PASS bounded was violated within 1 steps",
		"live PASS no violation of live found", "kept PASS no violation of kept found within 1 steps", "reached PASS observed reached"}
	if !slices.Equal(rows, want) || verifies != 2 {
		t.Fatalf("%d verifies; rows\n%s\nwant\n%s\nevents %q", verifies, strings.Join(rows, "\n"), strings.Join(want, "\n"), log.all())
	}
}

// budgetModel is a model at deep with two TLC hold selector groups, an Apalache hold and its fault,
// and a TLC fault, written as the manifest holds it.
const budgetModel = `module main {
  var x: int
  action init = x' = 0
  action step = x' = x
  action anyInit = x' = 1
  val mutex = true
  val second = true
  val induced = true
  val bounded = true
  val expected = false
  temporal live = always(mutex)
}
`

// The deep budget and the Job deadline count the bounds of the commands the runner runs: one hold
// run for each selector group, one transpile for each TLC entry and each TLC fault's tree, and each
// Apalache property and fault at its own timeout, with no transpile.
func TestRunnerBoundsSumToTheExhaustiveBudget(t *testing.T) {
	s, _ := searchFixture(t)
	withFakeServers(t, s)
	s.options.Depth = "deep"
	const dir = "tests/models/budget"
	file(t, s.Root, dir+"/README.md", "")
	file(t, s.Root, dir+"/model.qnt", budgetModel)
	lines := strings.Split(budgetModel, "\n")
	patch := func(name, line string) string {
		path := dir + "/faults/" + name + ".patch"
		at := slices.Index(lines, "  val "+line+" = true")
		file(t, s.Root, path, fmt.Sprintf("--- a/%[1]s/model.qnt\n+++ b/%[1]s/model.qnt\n@@ -%[2]d,3 +%[2]d,3 @@\n %[3]s\n-%[4]s\n+  val %[5]s = false\n %[6]s\n",
			dir, at, lines[at-1], lines[at], line, lines[at+1]))
		return path
	}
	exhaustive := map[string]any{"workers": 1, "heap": "1G", "timeouts": map[string]any{"hold": "1m", "violate": "2m", "temporal": "4m", "fault": "5m", "transpile": "10s"}}
	model := map[string]any{
		"id": "budget", "kind": "quint", "protocol": "A counter whose checks the budget counts.", "owner": "DEMO-1", "dir": dir, "code": []any{},
		"quint": map[string]any{"main": "model.qnt", "module": "main", "tests": []any{}},
		"properties": []any{
			map[string]any{"name": "mutex", "kind": "hold"}, map[string]any{"name": "second", "kind": "hold"},
			map[string]any{"name": "induced", "kind": "hold", "stage": "exhaustive", "quint": map[string]any{"init": "anyInit"}},
			map[string]any{"name": "bounded", "kind": "hold", "stage": "exhaustive", "timeout": "7m", "quint": map[string]any{"backend": "apalache", "steps": 2}},
			map[string]any{"name": "expected", "kind": "violate", "timeout": "3m"}, map[string]any{"name": "live", "kind": "hold", "temporal": true},
		},
		"faults": []any{
			map[string]any{"name": "loose-bound", "patch": patch("loose-bound", "bounded"), "violates": "bounded"},
			// A must-hold observation from the primary's own selectors, and a permitted one from
			// anyInit, which the fault's tree transpiles once more.
			map[string]any{"name": "no-mutex", "patch": patch("no-mutex", "mutex"), "violates": "mutex", "checks": []any{
				map[string]any{"property": "second", "stage": "exhaustive"},
				map[string]any{"property": "induced", "stage": "exhaustive", "co_violation": "the fault frees induced too"}}},
		},
		"inputs": []any{},
		"depths": map[string]any{"ci": map[string]any{"limit": "5m", "exhaustive": exhaustive}, "deep": map[string]any{"exhaustive": exhaustive}},
	}
	data, err := json.Marshal(map[string]any{"schema": 1, "models": []any{model}})
	if err != nil {
		t.Fatal(err)
	}
	file(t, s.Root, manifest.Path, string(data))
	catalog, err := manifest.Load(t.Context(), s.Root)
	if err != nil {
		t.Fatal(err)
	}
	m := catalog.Models()[0]
	var commands []string
	var total time.Duration
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "git" {
			return checker.Capture(ctx, c)
		}
		total += c.Timeout
		source, _ := os.ReadFile(filepath.Join(c.Dir, "model.qnt"))
		switch {
		case isVerify(c):
			commands = append(commands, fmt.Sprintf("verify %s %v", c.Args[len(c.Args)-1], c.Timeout))
			if strings.Contains(string(source), "bounded = false") {
				return counterexampleRun.answer(t, c)
			}
			return cleanRun.answer(t, c)
		case isTranspile(c):
			commands = append(commands, fmt.Sprintf("compile %s %v", selectorsOf(c), c.Timeout))
			out := selectorTranspile(c)
			if strings.Contains(string(source), "mutex = false") {
				out.Text = strings.Replace(out.Text, "source: ", "source: patched ", 1)
			}
			return out
		}
		op := tlcCheckOf(t, c)
		commands = append(commands, fmt.Sprintf("tlc %s %v", op, c.Timeout))
		if op == "q_inv == expected" || strings.HasPrefix(tlcSourceOf(t, c), "patched") && op != "q_inv == second" {
			return checker.Output{Text: tlcBad, Code: 12}
		}
		return checker.Output{Text: tlcOK}
	}
	s.model(t.Context(), selected(m, "exhaustive"), nil)
	if s.results.ExitCode() != 0 || len(s.results.Rows) != 10 {
		t.Fatalf("rows %+v\ncommands %q", s.results.Rows, commands)
	}
	budget := catalog.ExhaustiveBudget("budget", "deep")
	if want := big.NewInt(int64(38*time.Minute + 40*time.Second)); budget.Cmp(want) != 0 || budget.Cmp(big.NewInt(int64(total))) != 0 {
		t.Fatalf("budget %s, runner bounds %v, want both 38m40s: the commands\n%s", time.Duration(budget.Int64()), total, strings.Join(commands, "\n"))
	}
	job := buildjob.Manifest(m, budget, buildjob.Options{Depth: "deep", Image: buildjob.Image})
	if deadline := job["spec"].(map[string]any)["activeDeadlineSeconds"]; deadline != int64(1800+38*60+40) {
		t.Fatalf("Job deadline %v, want the setup allowance and the budget", deadline)
	}
}
