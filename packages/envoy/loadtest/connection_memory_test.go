package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const memoryTestQuotaMiB = 102400

// memorySample is the instance's memory in use at a time, in MiB; a fifth of the instance is the file cache.
type memorySample struct {
	at   time.Duration
	used float64
}

func memorySeries(samples []memorySample) map[string][]cloudsqlPoint {
	series := map[string][]cloudsqlPoint{}
	for _, s := range samples {
		used := 100 * s.used / memoryTestQuotaMiB
		for name, v := range map[string]float64{"usage": used, "cache": 20, "free": 80 - used} {
			series[name] = append(series[name], cloudsqlPoint{At: cgWinStart.Add(s.at), Value: v})
		}
	}
	return series
}

func memoryServer(t *testing.T, raw, byMinute []memorySample) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		aligned := r.URL.Query().Get("aggregation.perSeriesAligner") != ""
		switch metric := cloudsqlMetricOf(r); metric {
		case cloudsqlMemoryQuotaMetric:
			fmt.Fprint(w, cloudsqlSeriesAnswer(metric, true, "", minutePoints(memoryTestQuotaMiB<<20)...))
		case cloudsqlMemoryComponentsMetric:
			samples := raw
			if aligned {
				samples = byMinute
			}
			fmt.Fprint(w, cloudsqlLabeledAnswer(metric, cloudsqlMemoryComponentLabel, memorySeries(samples)))
		default:
			t.Errorf("connection-memory read %s", metric)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func testSessions(from, n int) []dispatchSession {
	var out []dispatchSession
	for i := range n {
		out = append(out, dispatchSession{PID: uint32(from + i), Started: cgWinStart})
	}
	return out
}

func testCount(shared []dispatchSession, others int) sessionCount {
	return sessionCount{At: cgWinStart, Pools: map[string][]dispatchSession{"shared": shared, "dispatch-leases": testSessions(9000, others)}}
}

func memoryState(name string, from, to time.Duration, counts ...sessionCount) connectionMemoryState {
	return connectionMemoryState{Name: name, From: cgWinStart.Add(from), To: cgWinStart.Add(to), Counts: counts}
}

func readMemoryOf(t *testing.T, api string, files map[string][]connectionMemoryState) (connectionMemory, error) {
	t.Helper()
	dir := cloudsqlStepDir(t)
	for name, states := range files {
		if err := writeIndentedJSON(filepath.Join(dir, name), connectionMemoryStates{States: states}); err != nil {
			t.Fatal(err)
		}
	}
	runErr := connectionMemoryCommand([]string{"-step", dir, "-project", cloudsqlTestProject, "-instance", cloudsqlTestInstance, "-api", api}, cloudsqlTestTokens)
	var f connectionMemory
	b, err := os.ReadFile(filepath.Join(dir, connectionMemoryFile))
	if err != nil {
		if runErr == nil {
			t.Fatal(err)
		}
		return f, runErr
	}
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	return f, runErr
}

func mibNear(got *float64, want float64) bool { return got != nil && math.Abs(*got-want) < 0.01 }

// The minutes at the edges of each state hold values that would move every figure.
func splitMinutes(stepEnd, sharedEnded, stopped float64) []memorySample {
	const edge = 100
	return []memorySample{{60 * time.Second, edge}, {120 * time.Second, stepEnd}, {180 * time.Second, stepEnd}, {240 * time.Second, stepEnd}, {300 * time.Second, edge},
		{360 * time.Second, sharedEnded}, {420 * time.Second, sharedEnded}, {480 * time.Second, sharedEnded}, {540 * time.Second, edge},
		{600 * time.Second, stopped}, {660 * time.Second, stopped}, {720 * time.Second, stopped}, {780 * time.Second, edge}}
}

func splitStates(end, start, after sessionCount) []connectionMemoryState {
	return []connectionMemoryState{memoryState("step_end", 40*time.Second, 240*time.Second, end, end), memoryState("shared_ended", 260*time.Second, 480*time.Second, start, after),
		memoryState("stopped", 510*time.Second, 720*time.Second, sessionCount{}, sessionCount{})}
}

func TestTheSplitDividesEachDropByTheSessionsThatWent(t *testing.T) {
	t.Parallel()
	shared := testSessions(1, 100)
	for name, c := range map[string]struct {
		states                       []connectionMemoryState
		used                         [3]float64
		shared, atMost, other, mean  float64
		ended, fresh, others         int
		why, sharedWhy, otherWhySays string
	}{
		"100 of 200 MiB and 40 of 60 MiB": {states: splitStates(testCount(shared, 40), testCount(nil, 40), testCount(nil, 40)), used: [3]float64{61440, 41440, 39040},
			shared: 200, atMost: 200, other: 60, mean: 160, ended: 100, others: 40},
		"10 fresh sessions hide some of the first drop": {states: splitStates(testCount(shared, 40), testCount(testSessions(500, 4), 40), testCount(testSessions(500, 10), 40)),
			used: [3]float64{61440, 41440, 39040}, shared: 200, atMost: 204.8, other: 48, mean: 160, ended: 100, fresh: 10, others: 40},
		"the shared pool filled again": {states: splitStates(testCount(shared, 40), testCount(nil, 40), testCount(testSessions(500, 26), 40)),
			used: [3]float64{61440, 41440, 39040}, mean: 160, ended: 100, fresh: 26, others: 40, sharedWhy: "26 fresh sessions, more than a quarter of the 100 ended", otherWhySays: "more than a quarter"},
		"the memory rose as the shared pool ended": {states: splitStates(testCount(shared, 40), testCount(nil, 40), testCount(nil, 40)), used: [3]float64{41440, 61440, 39040},
			other: 560, mean: 2400.0 / 140, ended: 100, others: 40, sharedWhy: "did not fall"},
		"a session that stayed is not divided by": {states: splitStates(testCount(shared, 40), testCount(testSessions(1, 20), 40), testCount(testSessions(1, 20), 40)),
			used: [3]float64{61440, 45440, 39040}, shared: 200, atMost: 200, other: 6400.0 / 60, mean: 160, ended: 80, others: 40},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, err := readMemoryOf(t, memoryServer(t, nil, splitMinutes(c.used[0], c.used[1], c.used[2])), map[string][]connectionMemoryState{connectionMemorySplitStatesFile: c.states})
			if err != nil || f.Split == nil || f.Hour != nil {
				t.Fatalf("the split read %+v (%v)", f, err)
			}
			p := f.Split
			if p.SharedEnded != c.ended || p.SharedFresh != c.fresh || p.OtherSessions != c.others || p.Sessions != 140 || p.Group != "shared" {
				t.Errorf("the split counts %d ended, %d fresh, %d of other pools and %d in all of %s, want %d, %d, %d and 140 of shared", p.SharedEnded, p.SharedFresh, p.OtherSessions, p.Sessions, p.Group, c.ended, c.fresh, c.others)
			}
			for what, v := range map[string]struct {
				got  *float64
				want float64
			}{"one shared session": {p.SharedMiB, c.shared}, "one shared session at most": {p.SharedMiBAtMost, c.atMost}, "one other session": {p.OtherMiB, c.other}, "one session": {p.MiB, c.mean}} {
				if (v.want == 0) != (v.got == nil) || v.want != 0 && !mibNear(v.got, v.want) {
					t.Errorf("%s takes %v MiB, want %g (0: none)", what, shown(v.got), v.want)
				}
			}
			if !strings.Contains(p.SharedWhy, c.sharedWhy) || (c.sharedWhy == "") != (p.SharedWhy == "") || !strings.Contains(p.OtherWhy, c.otherWhySays) || (c.otherWhySays == "") != (p.OtherWhy == "") {
				t.Errorf("the split says %q of the shared pool and %q of the others, want %q and %q", p.SharedWhy, p.OtherWhy, c.sharedWhy, c.otherWhySays)
			}
		})
	}
}

func TestTheSplitGivesNoFigureForAStateWithNoWholeMinute(t *testing.T) {
	t.Parallel()
	states := splitStates(testCount(testSessions(1, 100), 40), testCount(nil, 40), testCount(nil, 40))
	states[1].To = states[1].From.Add(50 * time.Second)
	f, err := readMemoryOf(t, memoryServer(t, nil, splitMinutes(61440, 41440, 39040)), map[string][]connectionMemoryState{connectionMemorySplitStatesFile: states})
	if err != nil || f.Split == nil {
		t.Fatalf("the split read %+v (%v)", f, err)
	}
	const why = "shared_ended holds no whole minute"
	if p := f.Split; p.SharedMiB != nil || p.OtherMiB != nil || !strings.Contains(p.SharedWhy, why) || !strings.Contains(p.OtherWhy, why) || !mibNear(p.MiB, 160) {
		t.Errorf("the split is %+v, want no figure for the two pools, each with why, and the mean of 160", p)
	}
	f, err = readMemoryOf(t, memoryServer(t, nil, splitMinutes(61440, 41440, 39040)), map[string][]connectionMemoryState{connectionMemorySplitStatesFile: states[:1]})
	if err != nil || f.Split == nil || f.Split.SharedMiB != nil || f.Split.MiB != nil || !strings.Contains(f.Split.SharedWhy, "holds no state shared_ended") || !strings.Contains(f.Split.Why, "holds no state stopped") {
		t.Errorf("a split that ended at its first state read %+v (%v), want each missing state named", f.Split, err)
	}
}

func TestTheMeasuredStepsDropIsReadFromRawSamplesInsideEachState(t *testing.T) {
	t.Parallel()
	count := testCount(testSessions(1, 100), 40)
	drain, stopped := memoryState("drain", 605*time.Second, 680*time.Second, count), memoryState("stopped", 700*time.Second, 840*time.Second)
	raw := []memorySample{{510 * time.Second, 70000}, {570 * time.Second, 70000}, {609 * time.Second, 100}, {630 * time.Second, 61440}, {678 * time.Second, 100}, {702 * time.Second, 100}, {750 * time.Second, 39000}, {810 * time.Second, 39080}, {838 * time.Second, 100}, {870 * time.Second, 100}}
	f, err := readMemoryOf(t, memoryServer(t, raw, nil), map[string][]connectionMemoryState{connectionMemoryStatesFile: {drain, stopped}})
	if err != nil || f.Hour == nil || f.Split != nil {
		t.Fatalf("the measured step read %+v (%v)", f, err)
	}
	h := f.Hour
	if !mibNear(h.MiB, 160) || !mibNear(h.DropMiB, 22400) || h.Sessions != 140 || h.Group != "shared" || h.Why != "" || !maps.Equal(h.Pools, map[string]int{"shared": 100, "dispatch-leases": 40}) {
		t.Errorf("the hour's end is %+v (%v MiB a session, %v dropped), want 160 MiB for each of 140 and 22400 in all", h, shown(h.MiB), shown(h.DropMiB))
	}
	if len(h.States) != 2 || h.States[0].Samples != 1 || h.States[1].Samples != 2 {
		t.Errorf("the states hold %+v, want 1 sample 5 s inside the drain and 2 inside the time after the stop", h.States)
	}
	if c := h.FileCache; c == nil || !c.At.Equal(cgWinStart.Add(570*time.Second)) || math.Abs(c.GiB-20) > 0.01 || math.Abs(c.Share-0.2) > 1e-6 {
		t.Errorf("the file cache at the hour's end is %+v, want 20 GiB, 0.2 of the instance, at the window's last sample", c)
	}
	short := stopped
	short.To = short.From.Add(30 * time.Second)
	f, err = readMemoryOf(t, memoryServer(t, raw, nil), map[string][]connectionMemoryState{connectionMemoryStatesFile: {drain, short}})
	if err != nil || f.Hour == nil || f.Hour.MiB != nil || !strings.Contains(f.Hour.Why, "no sample lies 5 s inside stopped") || f.Hour.FileCache == nil {
		t.Errorf("a stop with no sample read %+v (%v), want no figure, why, and the file cache still", f.Hour, err)
	}
}

func TestConnectionMemoryCarriesTheInstancesHugePages(t *testing.T) {
	t.Parallel()
	count := testCount(testSessions(1, 100), 40)
	states := []connectionMemoryState{memoryState("drain", 605*time.Second, 680*time.Second, count), memoryState("stopped", 700*time.Second, 840*time.Second)}
	raw := []memorySample{{570 * time.Second, 70000}, {630 * time.Second, 61440}, {750 * time.Second, 39000}, {870 * time.Second, 100}}
	for _, want := range []map[string]any{{"status": "off"}, {"error": "no such setting"}} {
		dir := cloudsqlStepDir(t)
		if err := writeIndentedJSON(filepath.Join(dir, connectionMemoryStatesFile), map[string]any{"huge_pages": want, "states": states}); err != nil {
			t.Fatal(err)
		}
		if err := connectionMemoryCommand([]string{"-step", dir, "-project", cloudsqlTestProject, "-instance", cloudsqlTestInstance, "-api", memoryServer(t, raw, nil)}, cloudsqlTestTokens); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(dir, connectionMemoryFile))
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			HugePages map[string]any `json:"huge_pages"`
		}
		if err := json.Unmarshal(b, &got); err != nil || !maps.Equal(got.HugePages, want) {
			t.Errorf("%s holds huge_pages %v (%v), want the count's %v", connectionMemoryFile, got.HugePages, err, want)
		}
	}
}

func TestConnectionMemoryRefusesAWindowCloudMonitoringHoldsInPart(t *testing.T) {
	t.Parallel()
	count := testCount(testSessions(1, 100), 40)
	measured := map[string][]connectionMemoryState{connectionMemoryStatesFile: {memoryState("drain", 605*time.Second, 680*time.Second, count), memoryState("stopped", 700*time.Second, 840*time.Second)}}
	split := map[string][]connectionMemoryState{connectionMemorySplitStatesFile: splitStates(count, testCount(nil, 40), testCount(nil, 40))}
	for name, c := range map[string]struct {
		api   string
		files map[string][]connectionMemoryState
	}{
		"no sample after the last state": {memoryServer(t, []memorySample{{570 * time.Second, 61440}, {630 * time.Second, 61440}, {750 * time.Second, 39040}}, nil), measured},
		"a minute of a state missing":    {memoryServer(t, nil, splitMinutes(61440, 41440, 39040)[:11]), split},
	} {
		if f, err := readMemoryOf(t, c.api, c.files); err == nil || !strings.Contains(err.Error(), errMonitoringLate.Error()) || f.Hour != nil || f.Split != nil {
			t.Errorf("%s: read %+v (%v), want it refused as held in part and no file", name, f, err)
		}
	}
	if _, err := readMemoryOf(t, "http://example.invalid", nil); err == nil || !strings.Contains(err.Error(), "holds neither "+connectionMemoryStatesFile) {
		t.Errorf("a step with no states ended with %v, want both files named", err)
	}
}
