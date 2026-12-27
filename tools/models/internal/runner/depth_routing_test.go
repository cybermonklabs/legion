package runner

import (
	"context"
	"io"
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
	"github.com/sjawhar/legion/tools/models/internal/selection"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

func depthRoutingFixture(t *testing.T) (*session, manifest.Model) {
	t.Helper()
	s, _ := searchFixture(t)
	m, err := manifest.ModelOf([]byte(`{
		"id":"fixture","kind":"quint","dir":"model","code":["source/logic.go"],
		"quint":{"main":"model.qnt","module":"main","tests":[]},
		"properties":[
			{"name":"mutex","kind":"hold"},
			{"name":"marked","kind":"hold","stage":"exhaustive"},
			{"name":"live","kind":"hold","temporal":true,"stage":"exhaustive"},
			{"name":"agrees","kind":"hold","go_test":"comparison"}
		],
		"go_tests":[{"name":"comparison","module":"mod","package":"./checks","run":"^TestComp$"}],
		"depths":{
			"ci":{"simulate":{"seed":"1","samples":100,"steps":12},"exhaustive":{"module":"marks","temporal_module":"marksTemporal","workers":1,"heap":"1G","properties":["marked","live"]},"legs":[
				{"name":"quint","stages":["typecheck","simulate"]},
				{"name":"marks","stages":["exhaustive"]},
				{"name":"go-tests","stages":["go-tests"]}
			]},
			"deep":{"simulate":{"samples":100,"steps":12},"exhaustive":{"temporal_module":"mainTemporal","workers":1,"heap":"1G"},"legs":[
				{"name":"quint","stages":["typecheck","simulate","exhaustive"],"properties":["mutex"]},
				{"name":"marks","stages":["exhaustive"],"properties":["marked","live"]},
				{"name":"go-tests","stages":["go-tests"],"properties":["agrees"]}
			]}
		}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	f := faultPatch(t, s, "baseline-fault", "model/model.qnt", "baseline", "fault")
	f.Violates = "mutex"
	mark, live := f, f
	mark.Name, mark.Violates = "mark-fault", "marked"
	live.Name, live.Violates = "live-fault", "live"
	m.Faults = []manifest.Fault{f, mark, live}
	return s, m
}

func TestCIExhaustivePropertiesRunnerRoutes(t *testing.T) {
	for _, depth := range []string{"ci", "deep"} {
		for _, leg := range []string{"", "quint", "marks", "go-tests"} {
			t.Run(depth+"/"+leg, func(t *testing.T) {
				s, m := depthRoutingFixture(t)
				models, err := selection.Select(t.Context(), s.Root, []manifest.Model{m}, selection.Options{Models: []string{m.ID}, Depth: depth, Leg: leg, Jobs: 1}, nil, io.Discard)
				if err != nil || len(models) != 1 {
					t.Fatalf("selection: %+v (%v)", models, err)
				}
				var mu sync.Mutex
				var calls []string
				s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
					if c.Args[0] == "git" {
						return checker.Capture(ctx, c)
					}
					if c.Args[0] == "go" {
						if slices.Contains(c.Args, "-json") {
							mu.Lock()
							calls = append(calls, "go")
							mu.Unlock()
						}
						return reply(c)
					}
					if c.Args[1] == "typecheck" {
						if err := os.WriteFile(c.Args[len(c.Args)-1], []byte(`{"stage":"typechecking","modules":[{}],"types":{}}`), 0o600); err != nil {
							t.Fatal(err)
						}
						return checker.Output{}
					}
					if isTranspile(c) {
						return transpiledFrom(t, c)
					}
					fault := sourceOf(t, c) == "fault"
					var call string
					var out checker.Output
					if isTLC(c) {
						call = "tlc " + tlcModuleOf(t, c) + " " + tlcCheckOf(t, c)
						out.Text = tlcOK
						if fault {
							out.Text, out.Code = tlcBad, 1
							if strings.Contains(tlcCheckOf(t, c), "q_temporalProps") {
								out.Text = tlcTemporalViolated
							}
						}
					} else {
						at := slices.Index(c.Args, "--main")
						call = "simulate " + c.Args[at+1] + " " + strings.Join(c.Args[at+2:], " ")
						out.Text = simOK
						if fault {
							out.Text, out.Code = "[violation] Found an issue (2ms).\n  ❌ mutex\n", 1
						}
					}
					if fault {
						call += " fault"
					}
					mu.Lock()
					calls = append(calls, call)
					mu.Unlock()
					return out
				}
				s.options.Depth = depth
				s.model(t.Context(), models[0], nil)
				var want []string
				if leg == "" || leg == "quint" {
					want = append(want, "simulate main --invariants mutex", "simulate main --invariant=mutex fault")
					if depth == "deep" {
						want = append(want, "tlc main q_inv == mutex")
					}
				}
				if leg == "" || leg == "marks" {
					module, temporal := "marks", "marksTemporal"
					if depth == "deep" {
						module, temporal = "main", "mainTemporal"
					}
					hold := "marked"
					if depth == "deep" && leg == "" {
						hold = "mutex /\\ marked"
						want = slices.DeleteFunc(want, func(call string) bool { return call == "tlc main q_inv == mutex" })
					}
					want = append(want, "tlc "+module+" q_inv == "+hold, "tlc "+module+" q_inv == marked fault", "tlc "+temporal+" q_temporalProps == live", "tlc "+temporal+" q_temporalProps == live fault")
				}
				if leg == "" || leg == "go-tests" {
					want = append(want, "go")
				}
				slices.Sort(calls)
				slices.Sort(want)
				if !slices.Equal(calls, want) || s.results.ExitCode() != 0 {
					t.Fatalf("commands %v, want %v; exit=%d rows=%+v", calls, want, s.results.ExitCode(), s.results.Rows)
				}
				for _, row := range s.results.Rows {
					if row.Verdict.Status != verdict.Pass {
						t.Errorf("routed check did not pass: %+v", row)
					}
					if depth == "ci" && row.Property == "mutex" && (row.Stage != "simulate" || row.AwaitingTLC) {
						t.Errorf("baseline simulation acquired a TLC obligation: %+v", row)
					}
				}
			})
		}
	}
}

func TestCIExhaustivePropertiesBaselineFaultMissKeepsDepthVerdict(t *testing.T) {
	for _, depth := range []string{"ci", "deep"} {
		for _, leg := range []string{"", "quint"} {
			t.Run(depth+"/"+leg, func(t *testing.T) {
				s, m := depthRoutingFixture(t)
				properties := []string{"mutex", "marked"}
				m.Faults = m.Faults[:1]
				models, err := selection.Select(t.Context(), s.Root, []manifest.Model{m}, selection.Options{Models: []string{m.ID}, Properties: properties, Depth: depth, Leg: leg, Jobs: 1}, nil, io.Discard)
				if err != nil || len(models) != 1 {
					t.Fatalf("selection: %+v (%v)", models, err)
				}
				s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
					if c.Args[0] == "git" {
						return checker.Capture(ctx, c)
					}
					if c.Args[1] == "typecheck" {
						if err := os.WriteFile(c.Args[len(c.Args)-1], []byte(`{"stage":"typechecking","modules":[{}],"types":{}}`), 0o600); err != nil {
							t.Fatal(err)
						}
						return checker.Output{}
					}
					if isTranspile(c) {
						return transpiledFrom(t, c)
					}
					if isTLC(c) {
						if sourceOf(t, c) == "fault" {
							return checker.Output{Text: tlcBad, Code: 1}
						}
						return checker.Output{Text: tlcOK}
					}
					return checker.Output{Text: simOK}
				}
				s.options.Depth = depth
				s.results.Models = models
				s.model(t.Context(), models[0], nil)
				var faults []string
				for _, row := range s.results.Rows {
					if row.Fault != "" {
						faults = append(faults, row.Stage+" "+row.Verdict.Status)
					}
				}
				want, exit, terminal := []string{"simulate FAIL"}, 1, "fail"
				if depth == "deep" {
					want, exit, terminal = []string{"simulate DEFERRED", "exhaustive PASS"}, 0, "pass"
				}
				if !slices.Equal(faults, want) || s.results.ExitCode() != exit {
					t.Fatalf("fault rows %v, want %v; exit=%d, want %d; rows=%+v", faults, want, s.results.ExitCode(), exit, s.results.Rows)
				}
				path := filepath.Join(s.work, "routing-report.jsonl")
				if err := s.results.Write(path); err != nil {
					t.Fatal(err)
				}
				var ended []string
				for _, event := range reportEvents(t, path) {
					if event.Test == "mutex" && (event.Action == "pass" || event.Action == "fail") {
						ended = append(ended, event.Action)
					}
				}
				if !slices.Equal(ended, []string{terminal}) {
					t.Fatalf("baseline report ends %v, want %s", ended, terminal)
				}
			})
		}
	}
}

func TestCIExhaustivePropertiesBaselineFaultDoesNotAwaitUnrelatedTLC(t *testing.T) {
	s, m := depthRoutingFixture(t)
	m.Faults = m.Faults[:1]
	models, err := selection.Select(t.Context(), s.Root, []manifest.Model{m}, selection.Options{
		Models: []string{m.ID}, Properties: []string{"mutex", "live"}, Stages: []string{"simulate", "exhaustive"}, Depth: "ci", Jobs: 4,
	}, nil, io.Discard)
	if err != nil || len(models) != 1 {
		t.Fatalf("selection: %+v (%v)", models, err)
	}
	s.options.Jobs = 4
	synctest.Test(t, func(t *testing.T) {
		faultStarted := make(chan struct{})
		s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
			switch {
			case c.Args[0] == "git":
				return checker.Capture(ctx, c)
			case isTranspile(c):
				return transpiledFrom(t, c)
			case isTLC(c):
				select {
				case <-faultStarted:
				case <-time.After(time.Second):
					t.Error("baseline fault waited for an unrelated exhaustive property")
				}
				return checker.Output{Text: tlcOK}
			}
			if sourceOf(t, c) == "fault" {
				close(faultStarted)
			}
			return checker.Output{Text: simOK}
		}
		s.model(t.Context(), models[0], nil)
	})
	if s.results.ExitCode() != 1 {
		t.Fatalf("missed baseline fault exit=%d, want failure; rows=%+v", s.results.ExitCode(), s.results.Rows)
	}
}
