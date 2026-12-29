package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type testProxy struct {
	role, pod string
	limit     int
	share     func(minute int) float64
}

func steadyShare(share float64) func(int) float64 { return func(int) float64 { return share } }

func writeProxySamples(t *testing.T, dir string, proxies []testProxy) {
	t.Helper()
	var samples strings.Builder
	used := make([]float64, len(proxies))
	for s := -5; s <= 30*60+5; s += 5 {
		at := winStart.Add(time.Duration(s) * time.Second).Format(time.RFC3339Nano)
		for i, p := range proxies {
			if p.share == nil {
				fmt.Fprintf(&samples, `{"at":%q,"role":%q,"pod":%q,"container":"cloud-sql-proxy","usage_usec":null,"throttled_usec":null,"cpu_max":"","memory_current":null,"inactive_file":null,"error":"no shell in the image"}`+"\n", at, p.role, p.pod)
				continue
			}
			if s > 0 {
				used[i] += 5e6 * float64(p.limit) * p.share((s-5)/60)
			}
			fmt.Fprintf(&samples, `{"at":%q,"role":%q,"pod":%q,"container":"cloud-sql-proxy","usage_usec":%.0f,"throttled_usec":0,"cpu_max":"%d00000 100000","memory_current":1000,"inactive_file":0,"error":""}`+"\n",
				at, p.role, p.pod, used[i], p.limit)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup.jsonl"), []byte(samples.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

func nameTheFixturesPod(t *testing.T, dir, pod string) {
	t.Helper()
	path := filepath.Join(dir, judgeProcessesFile)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rec judgeProcessRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatal(err)
	}
	rec.Pod = pod
	writeJudgeStepJSON(t, dir, judgeProcessesFile, rec)
}

func TestAnAuthProxyAtItsCPULimitVoidsARun(t *testing.T) {
	const server, driver = "void.sql_proxy.dispatch-a.cpu_p95", "void.sql_proxy.runner-x.cpu_p95"
	beside := func(server, driver func(int) float64) []testProxy {
		return []testProxy{{"dispatch-sql-proxy", "dispatch-a", 12, server}, {"runner-sql-proxy", "runner-x", 16, driver}}
	}
	highIn := func(minutes int) func(int) float64 {
		return func(minute int) float64 {
			if minute < minutes {
				return 0.95
			}
			return 0.40
		}
	}
	for name, c := range map[string]struct {
		direct  bool
		proxies []testProxy
		want    map[string]float64
		not     map[string]string
	}{
		"both at 0.85":                       {proxies: beside(steadyShare(0.85), steadyShare(0.85)), want: map[string]float64{server: 0.85, driver: 0.85}},
		"a server's at 0.95":                 {proxies: beside(steadyShare(0.95), steadyShare(0.85)), want: map[string]float64{server: 0.95, driver: 0.85}, not: map[string]string{server: "fail"}},
		"the driver's at 0.95":               {proxies: beside(steadyShare(0.85), steadyShare(0.95)), want: map[string]float64{server: 0.85, driver: 0.95}, not: map[string]string{driver: "fail"}},
		"a server's at 0.90":                 {proxies: beside(steadyShare(0.90), steadyShare(0.10)), want: map[string]float64{server: 0.90, driver: 0.10}, not: map[string]string{server: "fail"}},
		"a server's at 0.95 for one minute":  {proxies: beside(highIn(1), steadyShare(0.10)), want: map[string]float64{server: 0.40, driver: 0.10}},
		"a server's at 0.95 for two minutes": {proxies: beside(highIn(2), steadyShare(0.10)), want: map[string]float64{server: 0.95, driver: 0.10}, not: map[string]string{server: "fail"}},
		"a server's whose reads all failed":  {proxies: beside(nil, steadyShare(0.10)), want: map[string]float64{driver: 0.10}, not: map[string]string{server: "unmeasured"}},
		"a server's never sampled":           {proxies: beside(nil, steadyShare(0.10))[1:], want: map[string]float64{driver: 0.10}, not: map[string]string{server: "unmeasured"}},
		"the driver's never sampled":         {proxies: beside(steadyShare(0.10), nil)[:1], want: map[string]float64{server: 0.10}, not: map[string]string{"void.sql_proxy.runner-sql-proxy.cpu_p95": "unmeasured"}},
		"no sample at all":                   {not: map[string]string{server: "unmeasured", "void.sql_proxy.runner-sql-proxy.cpu_p95": "unmeasured"}},
		"no proxy":                           {direct: true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := judgeInputFixture(t)
			nameTheFixturesPod(t, dir, "dispatch-a")
			if c.proxies != nil {
				writeProxySamples(t, dir, c.proxies)
			}
			args := []string{"-step", dir}
			if !c.direct {
				args = append(args, "-sql-proxy")
			}
			if err := runJudgeInput(args); err != nil {
				t.Fatal(err)
			}
			in, _, err := readJudgeInput(dir)
			if err != nil {
				t.Fatal(err)
			}
			lines, got, not := passingLines(), map[string]float64{}, map[string]string{}
			for _, m := range runJudgeMeasures(in) {
				if !strings.HasPrefix(m.ID, "void.sql_proxy.") {
					continue
				}
				if m.Gated || m.Limit == nil || *m.Limit != 0.90 {
					t.Errorf("%s is %+v, want an ungated line with its limit", m.ID, m)
				}
				if m.Value != nil {
					got[m.ID] = math.Round(*m.Value*1e6) / 1e6
				}
				if m.State != measurePass {
					not[m.ID] = string(m.State)
				}
				lines = append(lines, m)
			}
			if !maps.Equal(got, c.want) || !maps.Equal(not, c.not) {
				t.Errorf("the proxies' void lines read %v, not passing %v; want %v, not passing %v", got, not, c.want, c.not)
			}
			sum, _ := runShapesReportOn(t, shared("a", 3000, lines))
			run := shapeNamed(t, sum, "a").Runs[0]
			if run.Void != (len(c.not) > 0) || run.Passes == run.Void || len(run.VoidReasons) != len(c.not) {
				t.Errorf("the run is void %t for %q and passes %t, want it void for each of %v alone", run.Void, run.VoidReasons, run.Passes, slices.Sorted(maps.Keys(c.not)))
			}
			for id := range c.not {
				if !strings.Contains(strings.Join(run.VoidReasons, ";"), id) {
					t.Errorf("the run is void for %q, want %s named", run.VoidReasons, id)
				}
			}
		})
	}
}
