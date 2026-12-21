package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/selection"
)

// fitMeter counts the --jobs slots and the JVM heaps in use at once over a run, and their peaks.
type fitMeter struct {
	mu                sync.Mutex
	slots, peakSlots  int
	heapGiB, peakHeap float64
}

func (fm *fitMeter) add(slots int, gib float64) {
	fm.mu.Lock()
	defer fm.mu.Unlock()
	fm.slots, fm.heapGiB = fm.slots+slots, fm.heapGiB+gib
	fm.peakSlots, fm.peakHeap = max(fm.peakSlots, fm.slots), max(fm.peakHeap, fm.heapGiB)
}

// meteredServer is a fake Apalache server whose heap, its JVM_ARGS' -Xmx, counts from its start to
// its stop.
type meteredServer struct {
	Server
	meter *fitMeter
	gib   float64
	once  sync.Once
}

func (s *meteredServer) Stop() *time.Duration {
	s.once.Do(func() { s.meter.add(0, -s.gib) })
	return s.Server.Stop()
}

// xmxGiB reads the -Xmx size of a JVM command line or JVM_ARGS.
func xmxGiB(t *testing.T, args []string) float64 {
	t.Helper()
	for _, arg := range args {
		if size, ok := strings.CutPrefix(arg, "-Xmx"); ok {
			n, err := strconv.ParseFloat(size[:len(size)-1], 64)
			if err != nil || !strings.ContainsAny(size[len(size)-1:], "gG") {
				t.Fatalf("heap %q: want whole GiB", arg)
			}
			return n
		}
	}
	t.Fatalf("no -Xmx in %v", args)
	return 0
}

// fitTree writes what the runner reads of m into root: its main file, which declares the runs its
// faults' tests name, and each fault's patch, which changes one line of it; and, for its Go tests,
// their module and package.
func fitTree(t *testing.T, root string, m manifest.Model) {
	t.Helper()
	main := filepath.Join(m.Dir, m.Quint.Main)
	lines := []string{"module " + m.Quint.Module + " {"}
	for _, f := range m.Faults {
		for _, run := range f.Tests {
			if line := "  run " + run + " = true"; !slices.Contains(lines, line) {
				lines = append(lines, line)
			}
		}
	}
	lines = append(lines, "  val state = 0", "}")
	file(t, root, main, strings.Join(lines, "\n")+"\n")
	hunk := fmt.Sprintf("--- a/%s\n+++ b/%s\n@@ -1,%d +1,%d @@\n", main, main, len(lines), len(lines))
	for _, line := range lines {
		if line == "  val state = 0" {
			hunk += "-" + line + "\n+  val state = 1\n"
		} else {
			hunk += " " + line + "\n"
		}
	}
	for _, f := range m.Faults {
		file(t, root, f.Patch, hunk)
	}
	for _, test := range m.GoTests {
		file(t, root, filepath.Join(test.Module, "go.mod"), "go 1.27.3\n")
		file(t, root, filepath.Join(test.Module, test.Package, "lock_test.go"), "package lock\n")
	}
	file(t, root, manifest.ToolRows, "")
}

// fitModels reads the fit rule's agentsession entry, from the manifest package's testdata, and the
// repository manifest's fixture entry.
func fitModels(t *testing.T) []manifest.Model {
	t.Helper()
	root, err := manifest.Root(".")
	if err != nil {
		t.Fatal(err)
	}
	entry, err := os.ReadFile(filepath.Join(root, "tools/models/internal/manifest/testdata/fit-agentsession-deep.json"))
	if err != nil {
		t.Fatal(err)
	}
	agentsession, err := manifest.ModelOf(entry)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, manifest.Path))
	if err != nil {
		t.Fatal(err)
	}
	var catalog struct{ Models []json.RawMessage }
	if err := json.Unmarshal(data, &catalog); err != nil {
		t.Fatal(err)
	}
	for _, raw := range catalog.Models {
		if m, err := manifest.ModelOf(raw); err == nil && m.ID == "fixture" {
			return []manifest.Model{agentsession, m}
		}
	}
	t.Fatal("the manifest has no fixture entry")
	return nil
}

// fitRun runs m's deep depth at --jobs jobs on the fake clock, every checker taking its full bound
// and missing every search, and gives the run's end, its peak slots and its peak heaps.
func fitRun(t *testing.T, m manifest.Model, jobs int) (time.Duration, *fitMeter) {
	t.Helper()
	root := t.TempDir()
	fitTree(t, root, m)
	s := &session{Runner: Runner{Root: root, Stdout: io.Discard, Stderr: io.Discard}, work: t.TempDir(),
		options: Options{Depth: "deep", Jobs: jobs}, env: checker.Environment(), java: true, apalache: "0.62.4"}
	s.env["QUINT_HOME"] = "/quint-home"
	servers := withFakeServers(t, s)
	meter := &fitMeter{}
	s.StartServer = func(ctx context.Context, c checker.Command, port int) (Server, error) {
		srv, err := servers.start(ctx, c, port)
		if err != nil {
			return nil, err
		}
		gib := xmxGiB(t, strings.Fields(c.Env["JVM_ARGS"]))
		meter.add(0, gib)
		return &meteredServer{Server: srv, meter: meter, gib: gib}, nil
	}
	s.Packages = func(_ context.Context, test manifest.GoTest) (map[string][]string, error) {
		return map[string][]string{filepath.Join(test.Module, test.Package): nil}, nil
	}
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "git" {
			return checker.Capture(ctx, c)
		}
		bound := c.Timeout
		if bound == 0 {
			bound = checker.Timeout
		}
		if !c.Deadline.IsZero() {
			bound = time.Until(c.Deadline)
		}
		slots, gib := 1, 0.0
		if isTLC(c) {
			workers, err := strconv.Atoi(c.Args[slices.Index(c.Args, "-workers")+1])
			if err != nil {
				t.Fatal(err)
			}
			slots, gib = min(workers, jobs), xmxGiB(t, c.Args)+manifest.TLCOverheadGiB
		}
		meter.add(slots, gib)
		defer meter.add(-slots, -gib)
		select {
		case <-ctx.Done():
			return checker.Output{Code: -1, Problem: ctx.Err().Error()}
		case <-time.After(bound):
		}
		out := reply(c)
		if isVerify(c) {
			out = checker.Output{Text: indOK}
		}
		out.Elapsed = new(bound)
		return out
	}
	var props []manifest.Property
	for _, p := range m.Properties {
		if p.ChecksAt("deep") {
			props = append(props, p)
		}
	}
	m.Properties = props
	var end time.Duration
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		s.model(t.Context(), selection.Model{Model: m, Stages: manifest.QuintStages}, nil)
		end = time.Since(start)
	})
	return end, meter
}

// The fit rule's schedule (manifest.Fit) is a model of this runner. Run on a fake clock with every
// checker taking its full bound and every search missing, the runner holds the slots and the heaps
// at once that the model says. Checkers that ask for slots at the same instant are served in
// goroutine order, which no model fixes; such ties move the runner's end, mostly earlier, so the
// test holds the end to the model's W(J) plus a one-minute allowance, with no lower bound.
func TestFitMatchesRunnerOnAFakeClock(t *testing.T) {
	models := fitModels(t)
	for _, tc := range []struct {
		model manifest.Model
		jobs  int
	}{{models[0], 4}, {models[0], 3}, {models[0], 1}, {models[1], 4}} {
		t.Run(fmt.Sprintf("%s/jobs=%d", tc.model.ID, tc.jobs), func(t *testing.T) {
			fit := manifest.FitAt(tc.model, "deep", "", manifest.HostedRunner, tc.jobs)
			end, meter := fitRun(t, tc.model, tc.jobs)
			t.Logf("the runner ended at %.2f minutes and held %v GiB of heaps; the model's W is %v and H %v", end.Minutes(), meter.peakHeap, fit.WorstMinutes, fit.HeapGiB)
			if end.Minutes() > fit.WorstMinutes+1 {
				t.Errorf("the runner ended at %.2f minutes, more than a minute after the model's %v", end.Minutes(), fit.WorstMinutes)
			}
			if want := manifest.PeakSlots(tc.model, "deep", "", tc.jobs); meter.peakSlots != want {
				t.Errorf("peak slots %d, the model's %d", meter.peakSlots, want)
			}
			if meter.peakHeap != fit.HeapGiB {
				t.Errorf("peak heaps %v GiB, the model's %v", meter.peakHeap, fit.HeapGiB)
			}
		})
	}
}
