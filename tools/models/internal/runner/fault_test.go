package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/selection"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

func TestFaultVerdictsPrintInManifestOrder(t *testing.T) {
	s, m := searchFixture(t)
	m.Faults = []manifest.Fault{{Name: "first"}, {Name: "second"}}
	s.options.Jobs = 2
	s.results.Models = []selection.Model{selected(*m, "simulate")}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	secondFinished := make(chan struct{})
	tasks := make(faultTasks)
	for _, f := range slices.Backward(m.Faults) {
		tasks[f.Name] = func(ctx context.Context) []faultCheck {
			if f.Name == "first" {
				select {
				case <-secondFinished:
				case <-ctx.Done():
					t.Error("second fault could not run concurrently")
				}
			} else {
				defer close(secondFinished)
			}
			return unmetered(report.Row{Model: m.ID, Property: "mutex", Fault: f.Name, Stage: "simulate", Verdict: verdict.Verdict{Status: verdict.Fail, Detail: "escaped"}})
		}
	}
	s.runFaults(ctx, *m, tasks, 1, nil)
	first, second := s.results.Rows[0].Line(), s.results.Rows[1].Line()
	stdout := fmt.Sprint(s.Stdout)
	if !strings.Contains(first, "fault first ") || !strings.Contains(second, "fault second ") || stdout != first+"\n"+second+"\n" {
		t.Fatal(stdout)
	}
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if err := s.results.Write(path); err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, e := range reportEvents(t, path) {
		if strings.Contains(e.Output, " fault ") {
			lines = append(lines, strings.TrimSuffix(e.Output, "\n"))
		}
	}
	if !slices.Equal(lines, []string{first, second}) {
		t.Fatal(lines)
	}
	summary := s.results.Summary()
	i, j := strings.Index(summary, "fault `first`"), strings.Index(summary, "fault `second`")
	if i < 0 || j <= i || !strings.Contains(summary, "`mutex`: not decided by this run.") {
		t.Fatal(summary)
	}
}

func TestInterruptKillsBothRunningFaultCheckers(t *testing.T) {
	s, m := searchFixture(t)
	s.options.Jobs = 2
	m.Faults = []manifest.Fault{{Name: "one"}, {Name: "two"}, {Name: "never"}}
	interrupted, stop := signal.NotifyContext(t.Context(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(interrupted, 8*time.Second)
	defer cancel()
	outputs := make(chan [2]checker.Output, 2)
	tasks := make(faultTasks)
	for _, f := range m.Faults[:2] {
		tasks[f.Name] = func(ctx context.Context) []faultCheck {
			out := checker.Capture(ctx, checker.Command{Args: []string{"sh", "-c", `printf '%s\n' "$$" > "$1"; exec sleep 30`, "checker", f.Name}, Dir: s.work, Timeout: 20 * time.Second})
			next := checker.Capture(ctx, checker.Command{Args: []string{"sleep", "0"}, Dir: s.work})
			outputs <- [2]checker.Output{out, next}
			return nil
		}
	}
	tasks["never"] = func(context.Context) []faultCheck { t.Error("started a queued fault after cancellation"); return nil }
	done := make(chan struct{})
	go func() { s.runFaults(ctx, *m, tasks, 1, nil); close(done) }()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	var pids []int
	for len(pids) != 2 {
		select {
		case <-ctx.Done():
			t.Fatal("checkers did not start")
		case <-tick.C:
			pids = pids[:0]
			for _, f := range m.Faults[:2] {
				b, _ := os.ReadFile(filepath.Join(s.work, f.Name))
				if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
					pids = append(pids, pid)
				}
			}
		}
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("interrupted fault checkers did not return")
	}
	for _, pid := range pids {
		if err := syscall.Kill(-pid, 0); err != syscall.ESRCH {
			t.Errorf("group %d: %v", pid, err)
		}
	}
	for range 2 {
		pair := <-outputs
		if !pair[0].Incomplete() || pair[0].Problem != "interrupted" || pair[0].Elapsed == nil || pair[1].Problem != "interrupted" || pair[1].Elapsed != nil {
			t.Fatal(pair)
		}
	}
}

func TestFaultParallelismAccountsForRunningTLCWorkers(t *testing.T) {
	for _, tc := range []struct {
		name          string
		java          bool
		stages        []string
		jobs, workers int
		limit         int
	}{
		{"three TLC workers", true, []string{"simulate", "exhaustive"}, 8, 3, 2},
		{"more TLC workers than jobs", true, []string{"simulate", "exhaustive"}, 2, 3, 1},
		{"two TLC workers", true, []string{"exhaustive"}, 8, 2, 4},
		{"TLC disabled", false, []string{"simulate", "exhaustive"}, 8, 3, 8},
		{"simulation only", true, []string{"simulate"}, 8, 3, 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m := searchFixture(t)
			s.java, s.options.Jobs = tc.java, tc.jobs
			m.Depths["ci"].Exhaustive.Workers = json.Number(strconv.Itoa(tc.workers))
			for i := range 8 {
				f := faultPatch(t, s, fmt.Sprintf("fault-%d", i), "model/model.qnt", "baseline", "planted")
				f.Violates = "mutex"
				m.Faults = append(m.Faults, f)
			}
			synctest.Test(t, func(t *testing.T) {
				release, done := make(chan struct{}), make(chan struct{})
				var mu sync.Mutex
				active, peak, started := 0, 0, 0
				s.Capture = func(_ context.Context, c checker.Command) checker.Output {
					if c.Args[0] == "git" {
						if err := os.WriteFile(filepath.Join(c.Dir, "model/model.qnt"), []byte("planted\n"), 0o600); err != nil {
							t.Error(err)
							return checker.Output{Code: 1}
						}
						return checker.Output{}
					}
					if isTranspile(c) { // A transpile serves the runs of its tree; only checkers are gated.
						return transpiledFrom(t, c)
					}
					if sourceOf(t, c) == "planted" {
						mu.Lock()
						active++
						peak = max(peak, active)
						started++
						mu.Unlock()
						<-release
						mu.Lock()
						active--
						mu.Unlock()
						if isTLC(c) {
							return checker.Output{Text: tlcBad, Code: 1}
						}
						return checker.Output{Text: "[violation] Found an issue\n❌ mutex\n", Code: 1}
					}
					if isTLC(c) {
						return checker.Output{Text: tlcOK}
					}
					return checker.Output{Text: simOK}
				}
				go func() {
					defer close(done)
					s.model(t.Context(), selected(*m, tc.stages...), nil)
				}()
				synctest.Wait() // Every first-wave fault checker has entered the gate.
				close(release)
				<-done
				if started != len(m.Faults) || peak != tc.limit {
					t.Errorf("fault checkers: %d started, peak %d; want %d started, peak %d", started, peak, len(m.Faults), tc.limit)
				}
			})
		})
	}
}

// Only a transpile talks to an Apalache server; TLC runs on the transpiled file without one.
func TestConcurrentFaultTranspilesGetDistinctApalacheEndpoints(t *testing.T) {
	s, m := searchFixture(t)
	s.options.Jobs = 2
	m.Properties = append(m.Properties, manifest.Property{Name: "reached", Kind: "witness"})
	for _, name := range []string{"first", "second"} {
		f := faultPatch(t, s, name, "model/model.qnt", "baseline", name)
		f.Violates = "mutex"
		m.Faults = append(m.Faults, f)
	}
	faultPorts := make(chan string, 2)
	var hold, witness string
	both := make(chan struct{})
	done := make(chan []string, 1)
	go func() {
		var ports []string
		for range 2 {
			select {
			case port := <-faultPorts:
				ports = append(ports, port)
			case <-time.After(5 * time.Second):
				t.Error("faults were not concurrent")
			}
		}
		close(both)
		done <- ports
	}()
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "git" {
			return checker.Capture(ctx, c)
		}
		port := ""
		for _, arg := range c.Args {
			if v, ok := strings.CutPrefix(arg, "--server-endpoint="); ok {
				port = strings.TrimPrefix(v, "localhost:")
			}
		}
		if isTLC(c) {
			if port != "" {
				t.Errorf("TLC run holds an Apalache endpoint: %v", c.Args)
			}
			switch source := tlcSourceOf(t, c); {
			case strings.HasPrefix(tlcCheckOf(t, c), "q_noObservation0 =="):
				witness = source
				return checker.Output{Text: tlcWitness, Code: 1}
			case source == "baseline":
				return checker.Output{Text: tlcOK}
			}
			return checker.Output{Text: tlcBad, Code: 1}
		}
		if n, err := strconv.Atoi(port); err != nil || n <= 0 {
			t.Error(c.Args)
		}
		out := transpiledFrom(t, c)
		if strings.Contains(out.Text, "source: baseline") {
			hold = port
			return out
		}
		faultPorts <- port
		<-both
		return out
	}
	s.runSearchForTest(t, *m, []string{"exhaustive"})
	ports := <-done
	if hold == "" || witness != "baseline" || len(ports) != 2 || ports[0] == ports[1] || len(s.results.Rows) != 4 || s.results.ExitCode() != 0 {
		t.Fatalf("ports %v; rows %v", ports, s.results.Rows)
	}
}

func TestTLCReservationRetriesProbeAndReleasesBothEndpoints(t *testing.T) {
	var ports = []int{12345, 12345, 12346}
	e := endpoints{probe: func() (int, error) { n := ports[0]; ports = ports[1:]; return n, nil }}
	func() {
		first, releaseFirst, err := e.reserve(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer releaseFirst()
		second, releaseSecond, err := e.reserve(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer releaseSecond()
		if first != "--server-endpoint=localhost:12345" || second != "--server-endpoint=localhost:12346" || len(e.held) != 2 || len(ports) != 0 {
			t.Fatalf("%s %s %v", first, second, e.held)
		}
	}()
	if len(e.held) != 0 {
		t.Fatal(e.held)
	}
}

func TestGoFaultsReuseExecutableOrKeepWarmBuildAndDoNotKeepEvents(t *testing.T) {
	r, m, stdout := leanFixture(t)
	m.Stages = []string{"go-tests"}
	m.Properties = []manifest.Property{{Name: "agrees", Kind: "hold", GoTest: "comparison"}}
	m.GoTests = []manifest.GoTest{{Name: "comparison", Module: "lean", Package: ".", Run: "^TestComparison$", Fuzz: "FuzzComparison"}}
	m.Depths["ci"] = manifest.Depth{Fuzz: "3s"}
	m.Code = []string{"code/logic.go"}
	file(t, r.Root, "lean/go.mod", "go 1.27.3\n")
	for _, tc := range []struct{ name, target string }{{"go-only", "code/logic.go"}, {"lean-model", "lean/Proofs.lean"}} {
		f := faultPatch(t, &session{Runner: r}, tc.name, tc.target, "baseline", tc.name)
		f.Violates = "agrees"
		m.Faults = append(m.Faults, f)
	}
	var baseline string
	const exe = ".lake/build/bin/airlock-model"
	r.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		switch c.Args[0] {
		case "git":
			return checker.Capture(ctx, c)
		case "lake":
			if baseline == "" {
				baseline = filepath.Join(c.Dir, exe)
				file(t, c.Dir, exe, "")
			} else {
				proof, err := os.ReadFile(filepath.Join(c.Dir, "Proofs.lean"))
				if err != nil {
					t.Error(err)
					return checker.Output{Code: 1}
				}
				if !manifest.RegularFile(filepath.Join(c.Dir, exe)) || string(proof) != "lean-model\n" {
					t.Error("rebuilt without warm .lake or the patched proof")
				}
			}
			return checker.Output{Text: "Build completed successfully.\n", Elapsed: new(1500 * time.Millisecond)}
		case "go":
			if c.Args[1] == "list" {
				return checker.Output{Text: goPackage + "\n", Elapsed: new(250 * time.Millisecond)}
			}
			if slices.Contains(c.Args, "-fuzz") {
				t.Error("fault ran fuzz")
			}
		default:
			t.Error(c.Args)
		}
		proof, err := os.ReadFile(filepath.Join(c.Dir, "Proofs.lean"))
		if err != nil {
			t.Error(err)
			return checker.Output{Code: 1}
		}
		code, err := os.ReadFile(filepath.Join(filepath.Dir(c.Dir), "code/logic.go"))
		if err != nil {
			t.Error(err)
			return checker.Output{Code: 1}
		}
		want := baseline
		if string(proof) == "lean-model\n" {
			want = filepath.Join(c.Dir, exe)
		} else if manifest.RegularFile(filepath.Join(c.Dir, exe)) {
			t.Error("copied executable for Go-only run")
		}
		if c.Env["MODEL_EXE"] != want || !manifest.RegularFile(want) {
			t.Errorf("exe: %q want %q", c.Env["MODEL_EXE"], want)
		}
		if string(proof) == "baseline\n" && string(code) == "baseline\n" {
			return checker.Output{Text: goEvents("TestComparison", "pass"), Elapsed: new(2 * time.Second)}
		}
		return checker.Output{Text: goEvents("TestComparison", "fail"), Code: 1, Elapsed: new(2 * time.Second)}
	}
	path := filepath.Join(t.TempDir(), "events.jsonl")
	run(t, r, []selection.Model{m}, Options{Depth: "ci", Report: path, Jobs: 1}, 0)
	data := stdout.String()
	for _, token := range []string{"PASS airlock agrees fault go-only go-tests: caught:", "PASS airlock agrees fault lean-model go-tests: caught:", "go-tests fault go-only (run=^TestComparison$): 2.2s", "go-tests fault lean-model (run=^TestComparison$): 3.8s"} {
		if !strings.Contains(data, token) {
			t.Fatal(data)
		}
	}
	count := 0
	for _, e := range reportEvents(t, path) {
		if e.Package == goPackage {
			count++
			if e.Action == "fail" {
				t.Fatal(e)
			}
		}
	}
	if count != 5 {
		t.Fatalf("baseline Go events: %d", count)
	}
}

func TestMissingGoFaultPatchDoesNotMakeTree(t *testing.T) {
	s, m := searchFixture(t)
	f := manifest.Fault{Name: "missing", Patch: "missing.patch"}
	rows := s.goFault(t.Context(), *m, f, manifest.GoTest{}, "", "", manifest.Depth{}, report.Row{Verdict: verdict.Verdict{Status: verdict.Pass}})
	row := rows[0]
	if row.Fault != "missing" || row.Verdict.Status != verdict.NoResult || row.Elapsed != nil || !strings.Contains(row.Verdict.Detail, "missing.patch") {
		t.Fatal(row)
	}
	if trees, err := filepath.Glob(filepath.Join(s.work, "tree-*")); err != nil || len(trees) != 0 {
		t.Fatalf("scratch trees: %v %v", trees, err)
	}
}

func TestSuccessfulExitWithLeanProofErrorDoesNotCatchFault(t *testing.T) {
	r, m, stdout := leanFixture(t)
	m.Properties = m.Properties[:1]
	m.Stages = []string{"build"}
	path := "patches/proof.patch"
	file(t, r.Root, "lean/Proofs.lean", "theorem T1 : True := by\n  trivial\n")
	file(t, r.Root, path, "--- a/lean/Proofs.lean\n+++ b/lean/Proofs.lean\n@@ -1,2 +1,2 @@\n theorem T1 : True := by\n-  trivial\n+  fail\n")
	m.Faults = []manifest.Fault{{Name: "broken-proof", Patch: path, Violates: "T1"}}
	proofError := checker.Output{Text: "error: Proofs.lean:2:2: unsolved goals\n", Elapsed: new(2 * time.Second)}
	r.Capture = func(context.Context, checker.Command) checker.Output { return proofError }
	run(t, r, []selection.Model{m}, Options{Depth: "ci"}, 1)
	if !strings.Contains(stdout.String(), "NORESULT airlock T1 build: build failed in T1") || strings.Contains(stdout.String(), "fault broken-proof") {
		t.Fatal(stdout)
	}
	stdout.Reset()
	m.Stages = append(m.Stages, "axioms")
	r.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		switch c.Args[0] {
		case "git":
			return checker.Capture(ctx, c)
		case "lake":
			proof, err := os.ReadFile(filepath.Join(c.Dir, "Proofs.lean"))
			if err != nil {
				t.Error(err)
				return checker.Output{Code: 1}
			}
			if strings.Contains(string(proof), "  fail\n") {
				if !manifest.RegularFile(filepath.Join(c.Dir, ".lake/build/bin/airlock-model")) {
					t.Error("fault tree was not warm")
				}
				return proofError
			}
			return lakeOutput(t, c)
		case "bash":
			return checker.Output{Text: "'Airlock.T1' does not depend on any axioms\n"}
		default:
			t.Error(c.Args)
			return checker.Output{}
		}
	}
	run(t, r, []selection.Model{m}, Options{Depth: "ci", Jobs: 1}, 1)
	if !strings.Contains(stdout.String(), "NORESULT airlock T1 fault broken-proof build: build failed in T1 [backend=") ||
		!strings.Contains(stdout.String(), "build fault broken-proof (none): 2.0s") {
		t.Fatal(stdout)
	}
}

func TestLeanAxiomsFaultSummaryUsesNoneBounds(t *testing.T) {
	r, m, stdout := leanFixture(t)
	m.Properties = m.Properties[:1]
	m.Stages = []string{"axioms"}
	f := faultPatch(t, &session{Runner: r}, "extra-axiom", "lean/Proofs.lean", "baseline", "planted")
	f.Violates = m.Properties[0].Name
	m.Faults = []manifest.Fault{f}
	r.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		switch c.Args[0] {
		case "git":
			return checker.Capture(ctx, c)
		case "lake":
			if err := os.MkdirAll(filepath.Join(c.Dir, ".lake/build/bin"), 0o700); err != nil {
				t.Error(err)
				return checker.Output{Code: 1}
			}
			if err := os.WriteFile(filepath.Join(c.Dir, ".lake/build/bin/airlock-model"), nil, 0o700); err != nil {
				t.Error(err)
				return checker.Output{Code: 1}
			}
			return checker.Output{Text: "Build completed successfully.\n", Elapsed: new(time.Second)}
		case "bash":
			proof, err := os.ReadFile(filepath.Join(c.Dir, "Proofs.lean"))
			if err != nil {
				t.Error(err)
				return checker.Output{Code: 1}
			}
			if string(proof) == "planted\n" {
				return checker.Output{Text: "'Airlock.T1' depends on axioms: [sorryAx]\n", Code: 1, Elapsed: new(time.Second)}
			}
			return checker.Output{Text: "'Airlock.T1' does not depend on any axioms\n"}
		default:
			t.Errorf("unexpected checker: %v", c.Args)
			return checker.Output{Code: 1}
		}
	}
	run(t, r, []selection.Model{m}, Options{Depth: "ci", Jobs: 1}, 0)
	if !strings.Contains(stdout.String(), "PASS airlock T1 fault extra-axiom axioms: caught:") ||
		!strings.Contains(stdout.String(), "axioms fault extra-axiom (none): 2.0s") {
		t.Fatal(stdout)
	}
}
