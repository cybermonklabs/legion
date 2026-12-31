package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
)

func leStr(le float64) string {
	if math.IsInf(le, 1) {
		return "+Inf"
	}
	return strconv.FormatFloat(le, 'g', -1, 64)
}

func histObs(delta map[string]float64, metric string, labels map[string]string, latencies ...float64) {
	histObsAt(delta, metric, labels, metrics.LimitBuckets, latencies...)
}

func histObsAt(delta map[string]float64, metric string, labels map[string]string, bounds []float64, latencies ...float64) {
	withLE := func(le string) map[string]string {
		m := map[string]string{"le": le}
		for k, v := range labels {
			m[k] = v
		}
		return m
	}
	bucketKeys := make([]string, len(bounds))
	for i, b := range bounds {
		bucketKeys[i] = metricKey(metric+"_bucket", withLE(leStr(b)))
	}
	infKey := metricKey(metric+"_bucket", withLE("+Inf"))
	countKey := metricKey(metric+"_count", labels)
	sumKey := metricKey(metric+"_sum", labels)
	for _, lat := range latencies {
		for i, b := range bounds {
			if lat <= b {
				delta[bucketKeys[i]]++
			}
		}
		delta[infKey]++
		delta[countKey]++
		delta[sumKey] += lat
	}
}

func httpObs(delta map[string]float64, method, route, code string, latencies ...float64) {
	histObs(delta, httpDurationMetric, map[string]string{"method": method, "route": route, "code": code}, latencies...)
}

var (
	winStart = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	winEnd   = winStart.Add(2 * judgeScrapeInterval)
)

func hasMeasure(measures []measure, id string) bool {
	for _, m := range measures {
		if m.ID == id {
			return true
		}
	}
	return false
}

func measureByID(t *testing.T, measures []measure, id string) measure {
	t.Helper()
	for _, m := range measures {
		if m.ID == id {
			return m
		}
	}
	t.Fatalf("no measure %s", id)
	return measure{}
}

const testMarkerNonce = "000000042"

func driverLine(line string) string {
	return line + ` user_agent="` + mixWindowAgent(testMarkerNonce) + `"`
}

func judgeInputFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	windowEnd := winStart.Add(30 * time.Minute)

	write := func(name string, v any) {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal %s: %v", name, err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	write("meta.json", metaFile{
		Step: "tenfold", WindowStart: winStart, WindowEnd: windowEnd, MarkerNonce: testMarkerNonce,
		DispatchCommit: "servercommit", BuildCommit: "servercommit", HarnessCommit: "harnesscommit", DispatchBinarySHA256: "sha256:digest",
	})

	first := map[string]float64{}
	httpObs(first, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 100)...)
	last := map[string]float64{}
	httpObs(last, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 200)...)
	last["envoy_dispatch_outbox_oldest_unsent_seconds"] = 3
	rec := judgeProcessRecord{Address: "10.0.0.1:8080", Scrapes: []processScrape{
		{At: winStart, CompletedAt: winStart, Series: first},
		{At: winStart.Add(judgeScrapeInterval), CompletedAt: winStart.Add(judgeScrapeInterval), Series: last},
	}}
	line, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, judgeProcessesFile), append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	write("mix-2026-11-30.json", mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Routes: []mixRoute{
		{Method: "GET", Route: "/api/v1/issues/{key}", Family: familyIssueRead, Kind: kindRead, RequestsPerDay: 5000},
		{Method: "GET", Route: "/healthz", Family: familyNone, Kind: kindRead, RequestsPerDay: 9999},
	}})

	write("summary.json", summary{Mix: &mixRecord{
		MixSHA256: "mixsha", CopySHA256: "copysha", CorpusMultiple: 10, RateMultiple: 1, SessionMultiple: 1,
		Changes: []mixChange{{Text: "move 0.5 GET /api/v1/issues/{key} -> GET /api/v2/issues/{key}?exclude=artifacts callers=session"}},
		Entries: []mixEntryRecord{issueReadPlanned},
	}})

	write(pgStatementsFileName, pgStatementsOut{
		Statements:        []rankedStatement{{QueryID: 1003, TotalExecTimeIncrease: 89950, SharedBlksReadIncrease: 58, SharedBlkReadTimeIncrease: 29}},
		StatementsPartial: true,
		LockWaits:         make([]pgLockWaitGroup, 3),
		IO: &pgIOWindow{TrackIOTiming: true, ReadBytesSource: pgIOReadBytes,
			Rows:          []pgIODelta{{BackendType: "client backend", Object: "relation", Context: "normal", Reads: 3000, ReadTimeMs: 1500, ReadBytes: new(int64(3000 * 8192))}},
			Totals:        pgIOTotals{Reads: 3000, ReadTimeMs: 1500, ReadBytes: new(int64(3000 * 8192))},
			ClientBackend: pgIOTotals{Reads: 3000, ReadTimeMs: 1500, ReadBytes: new(int64(3000 * 8192))}},
		HotSet: &pgHotSet{At: winStart, TotalBytes: 1000 << 20, Missing: []string{},
			Relations: []pgRelationSize{{Name: "public.embeddings", Bytes: 100 << 20, TotalBytes: 1000 << 20}}},
	})
	listing := json.RawMessage(`{"items":[{"metadata":{"name":"dispatch-a"},"status":{"containerStatuses":[{"name":"envoy-dispatch","restartCount":2}]}}]}`)
	write(podsWindowStartFile, listing)
	write(podsWindowEndFile, listing)

	probe := newProbeResults()
	for _, family := range probeFamilies() {
		probe.get(family).Reads = 1
	}
	write(probeFile, probe.measures())

	logLine := `time=2026-12-01T12:00:04.498Z level=INFO msg="dispatch: request" method=GET route=/api/v1/issues/{key} path=/api/v1/issues/FIXT-1 caller_kind=shared-token caller="" host=h:8766 address=192.0.2.1 peer=192.0.2.1 user_agent="x" status=200 elapsed_ms=%d bytes=10954 db_ms=21 db_calls=13 db_wait_ms=0 roster_wait_ms=0`
	var log strings.Builder
	for _, ms := range []int{10, 20, 22, 25, 30} {
		fmt.Fprintf(&log, logLine+"\n", ms)
	}
	if err := os.WriteFile(filepath.Join(dir, "final-metrics-pod.log"), []byte(log.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func readAssembledInput(t *testing.T, dir string) judgeInputJSON {
	t.Helper()
	if err := runJudgeInput([]string{"-step", dir}); err != nil {
		t.Fatalf("judge-input: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(dir, judgeInputFile))
	if err != nil {
		t.Fatalf("judge-input wrote no %s: %v", judgeInputFile, err)
	}
	var j judgeInputJSON
	if err := json.Unmarshal(b, &j); err != nil {
		t.Fatalf("%s is not a judge input: %v", judgeInputFile, err)
	}
	return j
}

var issueReadPlanned = mixEntryRecord{Name: "GET /api/v1/issues/{key}", Method: "GET", Route: "/api/v1/issues/{key}",
	Family: familyIssueRead, Kind: kindRead, PerSecond: 5000.0 / 86400, RequestsPerDay: 5000,
	Offered: 100, Sent: 98, Answered: 97, Dropped: 2}

func writeJudgeStepJSON(t *testing.T, dir, name string, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func ungatedValue(t *testing.T, ms []measure, id string, want float64) {
	t.Helper()
	m := measureByID(t, ms, id)
	if m.Gated || m.State != measurePass || m.Value == nil || math.Abs(*m.Value-want) > 1e-9 {
		var got any
		if m.Value != nil {
			got = *m.Value
		}
		t.Errorf("%s is %+v (value %v), want an ungated %g", id, m, got, want)
	}
}

func ungatedUnmeasured(t *testing.T, ms []measure, id, why string) {
	t.Helper()
	m := measureByID(t, ms, id)
	if m.Gated || m.State != measureUnmeasured || m.Value != nil || !strings.Contains(m.Reason, why) {
		t.Errorf("%s is %+v, want it ungated and unmeasured, naming %q", id, m, why)
	}
}

func sentBatchLine(first, last int64, ackMS int, ackID int64) string {
	line := fmt.Sprintf(`time=2026-12-01T12:04:03.100Z level=INFO msg="dispatch outbox: sent batch" instance=i-1 sent=%d published=%d first_id=%d last_id=%d started=2026-12-01T12:04:02.900Z`,
		last-first+1, last-first+1, first, last)
	if ackMS >= 0 {
		line += fmt.Sprintf(" max_commit_to_ack_ms=%d max_commit_to_ack_id=%d commit_to_ack_sent_stamped=%d", ackMS, ackID, last-first+1)
	}
	return line + "\n"
}

func prewindowRun(m int, baseOf func(def backgroundLoopDef) int64, start func(def backgroundLoopDef, base int64) int64, stops []float64, baseStop float64) reportBackground {
	last := time.Date(2026, 12, 20, 10, 10, 0, 0, time.UTC)
	baseLast := last.Add(-time.Hour)
	base := &backgroundFile{Phase: backgroundPhaseStart, Multiple: 1,
		Prewindow: &backgroundPrewindow{Duration: "10m", LastWrite: baseLast, Cutoff: baseLast.Add(time.Second),
			StopClocks: phaseClockOrigins{Actual: phaseClockOrigin{Earliest: baseLast, Latest: baseLast}, Cutoff: phaseClockOrigin{Earliest: baseLast, Latest: baseLast},
				ByUID: map[string]phasePodOrigins{"base-uid": {
					Actual: phaseClockOrigin{Earliest: baseLast, Latest: baseLast}, Cutoff: phaseClockOrigin{Earliest: baseLast, Latest: baseLast},
				}}},
			Pods: []reportPrewindowPod{{Pod: "base-a", UID: "base-uid", Deployment: "dispatch", ScaledAt: baseLast.Add(time.Second),
				LastPresentAt: baseLast.Add(time.Duration(baseStop * float64(time.Second))), GoneAt: baseLast.Add(time.Duration(baseStop * float64(time.Second)))}}}}
	startFile := &backgroundFile{Phase: backgroundPhaseStart, Multiple: float64(m)}
	count := func(def backgroundLoopDef, n int64) backgroundLoop {
		l := backgroundLoop{Loop: def.name, Owed: n, Unit: def.unit, Class: def.class.String()}
		if n < 0 {
			l.Owed, l.Unmeasured = 0, "no -nats was given"
		}
		return l
	}
	for _, def := range backgroundLoops {
		b := baseOf(def)
		base.Loops = append(base.Loops, count(def, b))
		startFile.Loops = append(startFile.Loops, count(def, start(def, b)))
	}
	p := &reportPrewindow{Multiple: m, Duration: "10m", LastWrite: last, Cutoff: last.Add(time.Second),
		StopClocks: phaseClockOrigins{Actual: phaseClockOrigin{Earliest: last, Latest: last}, Cutoff: phaseClockOrigin{Earliest: last, Latest: last},
			ByUID: map[string]phasePodOrigins{}},
		Base: base, Rooms: &prewindowRooms{Multiple: m, Sockets: 5,
			BySize: prewindowRoomPick{Rooms: 3}, Fallback: prewindowRoomPick{Rooms: 1}, StoppedAt: last.Add(30 * time.Second), RoomsAtStop: 4, SocketsAtStop: 5}}
	for i, s := range stops {
		p.Pods = append(p.Pods, reportPrewindowPod{Pod: "dispatch-" + string(rune('a'+i)), UID: "uid-" + string(rune('a'+i)), Deployment: "dispatch",
			ScaledAt: last.Add(time.Second), LastPresentAt: last.Add(time.Duration(s * float64(time.Second))), GoneAt: last.Add(time.Duration(s * float64(time.Second)))})
		p.StopClocks.ByUID[p.Pods[len(p.Pods)-1].UID] = phasePodOrigins{
			Actual: phaseClockOrigin{Earliest: last, Latest: last}, Cutoff: phaseClockOrigin{Earliest: last, Latest: last},
		}
	}
	return reportBackground{Start: startFile, Prewindow: p}
}

func timesBase(m int64) func(backgroundLoopDef, int64) int64 {
	return func(_ backgroundLoopDef, b int64) int64 { return m * b }
}

func hundred(backgroundLoopDef) int64 { return 100 }
