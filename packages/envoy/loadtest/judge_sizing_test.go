package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestTheLayoutTableShowsThePoolSizesTheRunSet: a Deployment whose run set pool sizes shows each
// setting and its value in the Layout table, and only a Deployment that set none shows the
// defaults.
func TestTheLayoutTableShowsThePoolSizesTheRunSet(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	renderLayoutMarkdown(&b, &stepLayout{Layout: layoutSplit, Deployments: []layoutDeployment{
		{Name: "dispatch", Roles: []string{"api", "rooms"}, Replicas: 2, CPU: "4", Memory: "8Gi",
			Pools: map[string]string{"DISPATCH_POOL_SIZE_SHARED": "32", "DISPATCH_POOL_SIZE_ROOMS": "6"}},
		{Name: "dispatch-worker", Roles: []string{"worker"}, Replicas: 1, CPU: "2", Memory: "4Gi"},
	}})
	for _, row := range []string{
		"| dispatch | api,rooms | 2 | 4 | 8Gi | DISPATCH_POOL_SIZE_ROOMS=6, DISPATCH_POOL_SIZE_SHARED=32 |",
		"| dispatch-worker | worker | 1 | 2 | 4Gi | the defaults |",
	} {
		if !strings.Contains(b.String(), row) {
			t.Errorf("the Layout table lacks %q:\n%s", row, b.String())
		}
	}
}

func TestTheLayoutReportNamesTheBusAndListenersOfItsWindow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		listeners string
		want      []string
		absent    string
	}{
		{"one", `[{"name":"listener","image":"example/listener@sha256:111"}]`,
			[]string{"The run's one listener", "example/listener@sha256:111", "dispatch/dispatch-listener"}, ""},
		{"two", `[{"name":"listener","image":"example/listener@sha256:111"},{"name":"dispatch-listener","image":"example/dispatch@sha256:222"}]`,
			[]string{"Dispatch alone calls `dispatch-listener`", "example/listener@sha256:111", "example/dispatch@sha256:222"}, "The run's one listener"},
		{"unrecorded", `null`, []string{"The window recorded no listener layout"}, "The run's one listener"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var layout stepLayout
			err := json.Unmarshal([]byte(`{"layout":"all","bus":{"image":"example/nats@sha256:333","servers":3,"claim_gib":1467,"storage_class":"premium-rwo"},"listeners":`+tc.listeners+`}`), &layout)
			if err != nil {
				t.Fatal(err)
			}
			var b strings.Builder
			renderLayoutMarkdown(&b, &layout)
			for _, want := range append(tc.want, "example/nats@sha256:333", "3 servers", "1467 GiB", "premium-rwo") {
				if !strings.Contains(b.String(), want) {
					t.Errorf("the %s window's layout lacks %q:\n%s", tc.name, want, b.String())
				}
			}
			if tc.absent != "" && strings.Contains(b.String(), tc.absent) {
				t.Errorf("the %s window's layout says %q:\n%s", tc.name, tc.absent, b.String())
			}
		})
	}
}

func sizingRunInput() judgeInput {
	return judgeInput{
		Window:     windowSeries{Delta: map[string]float64{}},
		Measured:   reportWindow{From: winStart, To: winStart.Add(time.Hour)},
		Layout:     &stepLayout{Layout: layoutSplit},
		Copy:       &copyFacts{Multiple: 3, MultipleRule: copyRuleSmallestMultiple},
		Load:       &loadFacts{MixSHA256: "planned", RateMultiple: 11.7, SessionMultiple: 11.7, MixHour: mixHourPeak, BusiestHour: 22, WindowSeconds: 3600},
		Plan:       &mixPlanFile{Name: "mix-agents.json", SHA256: "planned", Doc: agentsMix(11.7)},
		Background: reportBackground{Start: &backgroundFile{Multiple: 10}},
		Sizing: &sizingReadings{Roles: []sizingRoleReading{{Deployment: "dispatch", Roles: []string{"api", "rooms"}, Replicas: 2, CPU: "4",
			CPUCoresP95: new(7.0), CPUCoresMax: new(10.0), ConnectionsPerPod: new(87)}}},
	}
}

// TestEachFamilyMeasureReachesTheSizing: the report's sizing carries each gated family measure the
// judge made with its state, so a family that fails its limit leaves the sizing showing the run did
// not meet the API families' limits.
func TestEachFamilyMeasureReachesTheSizing(t *testing.T) {
	t.Parallel()
	in := sizingRunInput()
	in.Families = []routeClass{{familyComments, kindRead}}
	httpObs(in.Window.Delta, "GET", "/api/v1/issues/{key}/comments", "2xx", slices.Repeat([]float64{2.5}, 100)...)
	s := judgeReport(in, reportRun{}, runJudgeMeasures(in)).Sizing
	i := slices.IndexFunc(s.Families, func(f sizingFamily) bool { return f.ID == "family.comments.read.p95" })
	if i < 0 || s.Families[i].State != measureFail || s.FamiliesPass {
		t.Fatalf("the sizing's families %+v (pass %t), want family.comments.read.p95 failed and not every family passed", s.Families, s.FamiliesPass)
	}
	var b strings.Builder
	renderSizingMarkdown(&b, s)
	if !strings.Contains(b.String(), "family.comments.read.p95 fail") || !strings.Contains(b.String(), "not every one passed") {
		t.Errorf("the Sizing section does not show the failed family:\n%s", b.String())
	}
}

// TestTheSizingIsForProductionOnlyFromR21sRun: a run of R21's gives counts for production and
// records its copy's multiple, its rate multiple, its window and its background multiple; a run
// short of each condition (the copy at a multiple the run gave, the rate multiple 10, not the mix file's,
// or a share of 0.5 of the load, a ten-minute window, the background at multiple 1, or a whole hour that its searches chose)
// gives counts that are not for production, naming the condition it missed. A step after the judged hour has no peak hour and
// no raised background work, and says that the two are not part of it.
func TestTheSizingIsForProductionOnlyFromR21sRun(t *testing.T) {
	t.Parallel()
	s := sizingOf(sizingRunInput(), nil)
	if r := s.Run; r == nil || !r.ForProduction || r.RateMultiple != 11.7 || r.CopyMultiple != 3 || r.BackgroundMultiple == nil || *r.BackgroundMultiple != 10 || r.Window.To.Sub(r.Window.From) != time.Hour {
		t.Fatalf("R21's run: %+v, want for production with its multiples and window recorded", s.Run)
	}
	for _, c := range []struct {
		condition string
		short     func(*judgeInput)
	}{
		{sizingDataTenfold, func(in *judgeInput) { in.Copy = &copyFacts{Multiple: 3, MultipleRule: copyRuleGivenMultiple} }},
		{sizingLoadTenfold, func(in *judgeInput) { in.Load.RateMultiple = 10 }},
		{sizingLoadTenfold, func(in *judgeInput) { in.Load.Share = 0.5 }},
		{sizingPeakHour, func(in *judgeInput) { in.Load.WindowSeconds = 600 }},
		{sizingBackgroundTenfold, func(in *judgeInput) { in.Background.Start = &backgroundFile{Multiple: 1} }},
		{sizingPeakHour, func(in *judgeInput) { chooseStepsHour(in.Plan.Doc.Agents, mixChosenBySearches) }},
	} {
		condition := c.condition
		in := sizingRunInput()
		load := *in.Load
		in.Load = &load
		c.short(&in)
		r := sizingOf(in, nil).Run
		i := slices.IndexFunc(r.Conditions, func(c sizingCondition) bool { return c.Condition == condition })
		if r.ForProduction || i < 0 || r.Conditions[i].Met {
			t.Errorf("a run short of %s: %+v, want not for production, the condition unmet", condition, r)
		}
		var b strings.Builder
		renderSizingMarkdown(&b, sizingOf(in, nil))
		if !strings.Contains(b.String(), "not for production") || !strings.Contains(b.String(), "| "+condition+" | no |") {
			t.Errorf("a run short of %s: the Sizing section does not say so:\n%s", condition, b.String())
		}
	}

	in := sizingRunInput()
	chooseStepsHour(in.Plan.Doc.Agents, mixChosenByWrites)
	in.Load.WindowSeconds, in.Background.Start = 1200, &backgroundFile{Multiple: 1}
	var b strings.Builder
	renderSizingMarkdown(&b, sizingOf(in, nil))
	for _, condition := range []string{sizingPeakHour, sizingBackgroundTenfold} {
		if want := "| " + condition + " | no | not part of this step: "; !strings.Contains(b.String(), want) {
			t.Errorf("the Sizing section of a step after the judged hour does not hold %q:\n%s", want, b.String())
		}
	}
}

// TestTheMemoryShareRule: a role fits where its largest pod's highest minute is at most 80% of its
// memory limit and none of its containers restarted; over 80% it does not, and the rule gives the
// least whole 256 MiB holding that minute at 80%; a container killed for memory fails it with no
// size, since the need is above the limit, as does a restart; and a run that read no restarts
// leaves the fit unknown, saying why.
func TestTheMemoryShareRule(t *testing.T) {
	t.Parallel()
	gib := func(n float64) *float64 { return new(n * (1 << 30)) }
	role := func(max, limit float64, restarts, oom int) sizingRoleReading {
		return sizingRoleReading{Deployment: "dispatch", MemoryBytesMax: gib(max), MemoryLimitBytes: gib(limit), Restarts: new(restarts), OOMKills: new(oom)}
	}
	for _, c := range []struct {
		name    string
		reading sizingRoleReading
		fits    *bool
		size    string
		why     string
	}{
		{"75% of the limit", role(6, 8, 0, 0), new(true), "", ""},
		{"90% of the limit", role(7.2, 8, 0, 0), new(false), "9216Mi", ""},
		{"a container killed for memory", role(8, 8, 1, 1), new(false), "", oomKilledReason},
		{"a restart not for memory", role(4, 8, 1, 0), new(false), "", "restarted 1 times"},
		{"no restarts read", sizingRoleReading{Deployment: "dispatch", MemoryBytesMax: gib(4), MemoryLimitBytes: gib(8)}, nil, "", "no complete restart evidence"},
	} {
		got := sizeRole(c.reading)
		if (got.MemoryFits == nil) != (c.fits == nil) || (c.fits != nil && *got.MemoryFits != *c.fits) || got.MemoryPodSize != c.size || !strings.Contains(got.MemoryWhy, c.why) {
			t.Errorf("%s: fits %v, size %q, why %q; want %v, %q and a why naming %q", c.name, shown(got.MemoryFits), got.MemoryPodSize, got.MemoryWhy, shown(c.fits), c.size, c.why)
		}
	}
	if got := sizeRole(role(6, 8, 0, 0)); got.MemoryShare == nil || *got.MemoryShare != 0.75 {
		t.Errorf("the memory share is %v, want 0.75", shown(got.MemoryShare))
	}

	var reading sizingRoleReading
	reading.Deployment = "dispatch"
	readRoleRestarts(&reading, &podRestarts{Containers: []containerRestart{
		{Pod: "api-a", Container: cgroupDispatchContainer, Restarts: 2, Reason: oomKilledReason},
		{Pod: "api-a", Container: "pprof", Restarts: 5},
		{Pod: "worker-a", Container: cgroupDispatchContainer, Restarts: 1},
	}}, []layoutPod{{Pod: "api-a", Deployment: "dispatch"}, {Pod: "worker-a", Deployment: "dispatch-worker"}})
	if reading.Restarts == nil || *reading.Restarts != 2 || *reading.OOMKills != 2 {
		t.Errorf("the role's restarts %v and OOM kills %v, want its server container's 2 and 2", shown(reading.Restarts), shown(reading.OOMKills))
	}
}

// TestARolesConnectionsAreItsBootCountTimesItsPodsAtTheRoll: a role's connections are each pod's
// boot-line count, which holds its pools and every connection outside them, times its pods at the
// worst roll, never its pool gauges' open connections; the worst roll sums them.
func TestARolesConnectionsAreItsBootCountTimesItsPodsAtTheRoll(t *testing.T) {
	t.Parallel()
	r := sizeRole(sizingRoleReading{Deployment: "dispatch", CPU: "4", CPUCoresP95: new(7.0), CPUCoresMax: new(10.0),
		ConnectionsMax: new(42.0), ConnectionsPerPod: new(87)})
	if r.RollPods == nil || *r.RollPods != 9 || *r.RollConnections != 9*87 {
		t.Fatalf("pods %v and connections %v at the roll, want 9 and %d", shown(r.RollPods), shown(r.RollConnections), 9*87)
	}
	if w := worstRoll([]reportSizingRole{r}); w.Connections != 9*87 {
		t.Errorf("the worst roll holds %d connections, want %d", w.Connections, 9*87)
	}
	var b strings.Builder
	renderSizingMarkdown(&b, &reportSizing{Rule: sizingRule, Roles: []reportSizingRole{r}})
	if !strings.Contains(b.String(), "| 9 | 783 |") {
		t.Errorf("the Sizing row does not carry the role's pods and connections at the roll:\n%s", b.String())
	}
}
