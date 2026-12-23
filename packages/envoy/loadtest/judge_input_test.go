package main

//ci:reads packages/envoy/internal/dispatch/docs/compaction_sweep.go TestTheSweepReadingReadsTheLineTheServersSweepLogs parses the line each pass of the server's compaction sweep logs

import (
	"cmp"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/token"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/gosource"
)

// judgeInputFixture writes a whole step directory loadgen judge-input can assemble: a measured
// window of one pre-existing process, the mix the run drove, its summary, meta, statements,
// restarts, probe lines and the copy's request lines. It returns the directory.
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
		Step: "tenfold", WindowStart: winStart, WindowEnd: windowEnd,
		DispatchCommit: "servercommit", BuildCommit: "harnesscommit", DispatchBinarySHA256: "sha256:digest",
	})

	// One pre-existing Dispatch process: 100 issue-read observations in the window, and a 3 s
	// outbox-oldest-unsent gauge on its last scrape.
	first := map[string]float64{}
	httpObs(first, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 100)...)
	last := map[string]float64{}
	httpObs(last, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 200)...)
	last["envoy_dispatch_outbox_oldest_unsent_seconds"] = 3
	rec := judgeProcessRecord{Address: "10.0.0.1:8080", Scrapes: []processScrape{
		{At: winStart, Series: first},
		{At: winStart.Add(judgeScrapeInterval), Series: last},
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

	logLine := `time=2026-11-30T12:00:04.498Z level=INFO msg="dispatch: request" method=GET route=/api/v1/issues/{key} path=/api/v1/issues/FIXT-1 caller_kind=shared-token caller="" host=h:8766 address=192.0.2.1 peer=192.0.2.1 user_agent="x" status=200 elapsed_ms=%d bytes=10954 db_ms=21 db_calls=13 db_wait_ms=0 roster_wait_ms=0`
	var log strings.Builder
	for _, ms := range []int{10, 20, 22, 25, 30} {
		fmt.Fprintf(&log, logLine+"\n", ms)
	}
	if err := os.WriteFile(filepath.Join(dir, "final-metrics-pod.log"), []byte(log.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// readAssembledInput runs judge-input over dir and reads back judge-input.json.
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

// TestJudgeInputAssemblesEveryField: the assembled input of a fixture step holds each field the
// judge reads, each from its own file.
func TestJudgeInputAssemblesEveryField(t *testing.T) {
	t.Parallel()
	j := readAssembledInput(t, judgeInputFixture(t))

	if j.Window.Unmeasured {
		t.Fatalf("the window is unmeasured: %s", j.Window.Reason)
	}
	h := aggregateHistogram(j.Window.Delta, httpDurationMetric, keepClass(routeClass{familyIssueRead, kindRead}))
	if h.Count != 100 {
		t.Errorf("the window holds %g issue-read observations, want the 100 of the delta", h.Count)
	}
	if len(j.Families) != 1 || j.Families[0] != (routeClass{familyIssueRead, kindRead}) {
		t.Errorf("families = %+v, want the one (issue-read, read) the mix drove", j.Families)
	}
	if j.RouteDaily["GET /api/v1/issues/{key}"] != 5000 {
		t.Errorf("route_daily = %+v, want GET /api/v1/issues/{key} at 5000", j.RouteDaily)
	}
	if _, has := j.RouteDaily["GET /healthz"]; has {
		t.Errorf("route_daily holds the none-family /healthz: %+v", j.RouteDaily)
	}
	if j.CPUMinutesExpected != 30 {
		t.Errorf("cpu_minutes_expected = %d, want 30 for a 30-minute window", j.CPUMinutesExpected)
	}
	if j.Restarts == nil || j.Restarts.Restarts != 0 {
		t.Errorf("restarts = %+v, want 0 from two listings of the same restart count", j.Restarts)
	}
	if len(j.Probe) != len(probeFamilies()) {
		t.Errorf("probe = %+v, want one line per probe family", j.Probe)
	}
	if len(j.Statements) != 1 || j.Statements[0].QueryID != 1003 || !j.StatementsPartial {
		t.Errorf("statements = %+v, partial = %t, want the one statement and partial true", j.Statements, j.StatementsPartial)
	}
	if j.OutboxOldestUnsentMax == nil || *j.OutboxOldestUnsentMax != 3 {
		t.Errorf("outbox_oldest_unsent_max = %v, want 3", j.OutboxOldestUnsentMax)
	}
	if j.LockWaits == nil || *j.LockWaits != 3 {
		t.Errorf("lock_waits = %v, want the 3 groups the file held", shown(j.LockWaits))
	}
	if len(j.Entries) != 1 || j.Entries[0] != (replayEntryCounts{Entry: issueReadPlanned.Name, Offered: 100, Sent: 98, Answered: 97, Dropped: 2}) {
		t.Errorf("entries = %+v, want the one replay entry", j.Entries)
	}
	if _, has := j.RequestLineP95[familyIssueRead]; !has {
		t.Errorf("request_line_p95 = %+v, want an issue-read p95 from the pod logs", j.RequestLineP95)
	}
	if j.Run.RunID != "tenfold" || j.Run.ServerCommit != "servercommit" || j.Run.MixSHA256 != "mixsha" || j.Run.Multiples.Corpus != 10 {
		t.Errorf("run identity = %+v, want it from meta.json and summary.json's mix block", j.Run)
	}
	if len(j.Run.MixChanges) != 1 || !strings.HasPrefix(j.Run.MixChanges[0], "move 0.5 GET /api/v1/issues/{key}") {
		t.Errorf("run mix_changes = %+v, want the one -mix-change from summary.json's mix block", j.Run.MixChanges)
	}
	if !j.Run.Window.From.Equal(winStart) || !j.Run.Window.To.Equal(winStart.Add(30*time.Minute)) {
		t.Errorf("run window = %+v, want the step's window", j.Run.Window)
	}
}

// TestJudgeInputReadsTheVoidReadings: judge-input holds the stub embedder's query delays drawn in
// the window (its log's lines ending ", query delay <n>us", none before or after the window, and
// no other call) beside -embed-query-delays' production times, each p50, p95 and p99 by nearest
// rank; and each Dispatch pod's p95 minute of CPU and its limit from cgroup.jsonl, a pod with no
// limit unmeasured. Without the delays file, or with no draw in the window, the embed reading is
// unmeasured; a delays file that is not one number a line is refused.
func TestJudgeInputReadsTheVoidReadings(t *testing.T) {
	dir := judgeInputFixture(t)
	at := func(d time.Duration) string { return winStart.Add(d).UTC().Format(logTimeLayout) }
	var stub strings.Builder
	fmt.Fprintf(&stub, "%s loadgen stub-embed: POST /openai/deployments/e/embeddings: query 1 texts, 9 bytes, HTTP 200, query delay 999999us\n", at(-time.Minute))
	for i := 1; i <= 20; i++ {
		fmt.Fprintf(&stub, "%s loadgen stub-embed: POST /openai/deployments/e/embeddings: query 1 texts, 9 bytes, HTTP 200, query delay %dus\n", at(time.Duration(i)*time.Minute), i*1000)
	}
	fmt.Fprintf(&stub, "%s loadgen stub-embed: POST /openai/deployments/e/embeddings: 4 texts, 90 bytes, HTTP 200\n", at(2*time.Minute))
	fmt.Fprintf(&stub, "%s loadgen stub-embed: POST /openai/deployments/e/embeddings: query 1 texts, 9 bytes, HTTP 200, query delay 888888us\n", at(31*time.Minute))
	if err := os.WriteFile(filepath.Join(dir, stubEmbedLogFile), []byte(stub.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	// Pod a uses one core of its two over the whole window; pod b states no limit (cpu.max max).
	var samples strings.Builder
	for s := -10; s <= 31*60+10; s += 5 {
		for _, p := range []struct{ pod, cpuMax string }{{"dispatch-a", "200000 100000"}, {"dispatch-b", "max 100000"}} {
			fmt.Fprintf(&samples, `{"at":%q,"role":"dispatch","pod":%q,"container":"envoy-dispatch","usage_usec":%d,"throttled_usec":0,"cpu_max":%q,"memory_current":1000,"inactive_file":0,"error":""}`+"\n",
				winStart.Add(time.Duration(s)*time.Second).Format(time.RFC3339Nano), p.pod, int64(s+100)*1_000_000, p.cpuMax)
		}
		fmt.Fprintf(&samples, `{"at":%q,"role":"postgres","pod":"postgres-0","container":"postgres","usage_usec":%d,"throttled_usec":0,"cpu_max":"100000 100000","memory_current":1000,"inactive_file":0,"error":""}`+"\n",
			winStart.Add(time.Duration(s)*time.Second).Format(time.RFC3339Nano), int64(s+100)*1_000_000)
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup.jsonl"), []byte(samples.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	delays := credentialFileAt(t, "query-delays", "1000\n2000\n3000\n4000\n5000\n6000\n7000\n8000\n9000\n10000\n")

	if err := runJudgeInput([]string{"-step", dir, "-embed-query-delays", delays}); err != nil {
		t.Fatalf("judge-input: %v", err)
	}
	j := readAssembledInputFile(t, dir)
	if j.Void == nil {
		t.Fatal("judge-input.json holds no void block")
	}
	e := j.Void.EmbedQuery
	if e.Unmeasured != "" || e.Production == nil || e.Drawn == nil {
		t.Fatalf("the embed reading is %+v, want both times", e)
	}
	// Production: 10 times, ranks 5, 10, 10. Drawn: the 20 in the window, ranks 10, 19, 20.
	if *e.Production != (delayQuantiles{Count: 10, P50Us: 5000, P95Us: 10000, P99Us: 10000}) {
		t.Errorf("production is %+v, want 10 times at 5000, 10000, 10000 µs", *e.Production)
	}
	if *e.Drawn != (delayQuantiles{Count: 20, P50Us: 10000, P95Us: 19000, P99Us: 20000}) {
		t.Errorf("drawn is %+v, want the window's 20 draws at 10000, 19000, 20000 µs", *e.Drawn)
	}
	pods := j.Void.DispatchCPU
	if len(pods) != 2 || pods[0].Pod != "dispatch-a" || pods[1].Pod != "dispatch-b" {
		t.Fatalf("the pods are %+v, want dispatch-a and dispatch-b and no postgres", pods)
	}
	if a := pods[0]; a.Unmeasured != "" || a.CoresP95 == nil || math.Abs(*a.CoresP95-1) > 1e-9 || a.LimitCores == nil || *a.LimitCores != 2 || a.Minutes != 30 {
		t.Errorf("dispatch-a is %+v (p95 %v, limit %v), want 1 core of 2 over 30 minutes", a, shown(a.CoresP95), shown(a.LimitCores))
	}
	if b := pods[1]; !strings.Contains(b.Unmeasured, "CPU limit") {
		t.Errorf("dispatch-b is %+v, want unmeasured for its missing CPU limit", b)
	}

	if err := runJudgeInput([]string{"-step", dir}); err != nil {
		t.Fatalf("judge-input without -embed-query-delays: %v", err)
	}
	if e := readAssembledInputFile(t, dir).Void.EmbedQuery; !strings.Contains(e.Unmeasured, "-embed-query-delays") || e.Drawn != nil {
		t.Errorf("without a delays file the embed reading is %+v, want it unmeasured naming the flag", e)
	}
	if err := os.WriteFile(filepath.Join(dir, stubEmbedLogFile), []byte(strings.SplitAfter(stub.String(), "\n")[0]), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runJudgeInput([]string{"-step", dir, "-embed-query-delays", delays}); err != nil {
		t.Fatalf("judge-input: %v", err)
	}
	if e := readAssembledInputFile(t, dir).Void.EmbedQuery; !strings.Contains(e.Unmeasured, "in the window") || e.Drawn != nil || e.Production == nil {
		t.Errorf("with no draw in the window the embed reading is %+v, want it unmeasured, production's times kept", e)
	}
	if err := runJudgeInput([]string{"-step", dir, "-embed-query-delays", credentialFileAt(t, "bad-delays", "1000\n2ms\n")}); err == nil || !strings.Contains(err.Error(), "line 2") {
		t.Errorf("a delays file holding 2ms was not refused by its line: %v", err)
	}
}

func readAssembledInputFile(t *testing.T, dir string) judgeInputJSON {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, judgeInputFile))
	if err != nil {
		t.Fatal(err)
	}
	var j judgeInputJSON
	if err := json.Unmarshal(b, &j); err != nil {
		t.Fatal(err)
	}
	return j
}

// TestJudgeInputCarriesTheDatabasesReadsToTheJudge: judge-input carries pg-statements.json's io,
// hot_set and each statement's read time into judge-input.json, and the judge in the issue pod
// reads them back, with the Cloud SQL instance's reads from cloudsql-io.json beside it.
func TestJudgeInputCarriesTheDatabasesReadsToTheJudge(t *testing.T) {
	dir := judgeInputFixture(t)
	j := readAssembledInput(t, dir)
	if j.IO == nil || !j.IO.TrackIOTiming || j.IO.Totals.Reads != 3000 || j.IO.ClientBackend.ReadTimeMs != 1500 || len(j.IO.Rows) != 1 {
		t.Errorf("io = %+v, want pg-statements.json's", j.IO)
	}
	if j.HotSet == nil || j.HotSet.TotalBytes != 1000<<20 || len(j.HotSet.Relations) != 1 || j.HotSet.Relations[0].Name != "public.embeddings" {
		t.Errorf("hot_set = %+v, want pg-statements.json's", j.HotSet)
	}
	if len(j.Statements) != 1 || j.Statements[0].SharedBlkReadTimeIncrease != 29 || j.Statements[0].SharedBlksReadIncrease != 58 {
		t.Errorf("statements = %+v, want the statement's 58 blocks read in 29 ms", j.Statements)
	}

	cio := cloudsqlIOFile{DatabaseID: "example-project:example-scratch-b", ReadOps: cloudsqlRate{Samples: 2, PerSMean: new(150.0)},
		DataCache: cloudsqlDataCache{Absent: "the instance has no data cache"}}
	b, err := json.Marshal(cio)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, cloudsqlIOFileName), b, 0o600); err != nil {
		t.Fatal(err)
	}
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	if in.IO == nil || in.IO.Totals.Reads != 3000 || in.HotSet == nil || in.HotSet.TotalBytes != 1000<<20 {
		t.Errorf("the judge read io %+v and hot_set %+v, want judge-input.json's", in.IO, in.HotSet)
	}
	if in.CloudSQLIO == nil || in.CloudSQLIO.DatabaseID != cio.DatabaseID || in.CloudSQLIO.DataCache.Absent == "" {
		t.Errorf("the judge read %+v from %s, want the instance's reads", in.CloudSQLIO, cloudsqlIOFileName)
	}
	if m := measureByID(t, runJudgeMeasures(in), "db.statement.1003.read_ms_per_block"); m.Value == nil || *m.Value != 0.5 {
		t.Errorf("db.statement.1003.read_ms_per_block is %+v, want 29 ms over 58 blocks", m)
	}
}

// The digests of two Dispatch images: the one a run's Dispatch pods ran, and another.
var (
	digestRan   = "sha256:" + strings.Repeat("a", 64)
	digestOther = "sha256:" + strings.Repeat("b", 64)
)

// podOfImage is one pod of a run as the Kubernetes API lists it, with its role label and the
// imageID the kubelet reports for its envoy-dispatch container: imageID, else the registry's
// repository at digest.
func podOfImage(name, role, digest, imageID string) map[string]any {
	return map[string]any{
		"metadata": map[string]any{"name": name, "uid": name + "-uid",
			"labels": map[string]string{"dispatch-loadtest/run": "lt-run", "dispatch-loadtest/role": role}},
		"status": map[string]any{"phase": "Running", "containerStatuses": []map[string]any{{
			"name": "envoy-dispatch", "image": "ghcr.io/example/envoy:main", "restartCount": 0,
			"imageID": cmp.Or(imageID, "ghcr.io/example/envoy@"+digest)}}},
	}
}

// writeClusterBuild makes dir a cluster step's: its meta.json names the build commit cluster.sh
// passes and no Dispatch build record; its pod listings at the window's start and end are start
// and end, each absent where nil; and its images.json is images, absent where nil.
func writeClusterBuild(t *testing.T, dir, buildCommit string, start, end []map[string]any, images map[string]string) {
	t.Helper()
	meta, err := readStepMeta(dir)
	if err != nil {
		t.Fatal(err)
	}
	meta.BuildCommit, meta.DispatchCommit, meta.DispatchBinarySHA256 = buildCommit, "", ""
	writeJudgeStepJSON(t, dir, "meta.json", meta)
	for name, items := range map[string][]map[string]any{podsWindowStartFile: start, podsWindowEndFile: end} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if items != nil {
			writeJudgeStepJSON(t, dir, name, map[string]any{"kind": "PodList", "metadata": map[string]any{"resourceVersion": "100"}, "items": items})
		}
	}
	if images != nil {
		writeJudgeStepJSON(t, dir, "images.json", images)
	}
}

// TestJudgeInputNamesTheCommitOfTheImageTheDispatchPodsRan: for a cluster step, whose meta.json
// names no Dispatch build record, judge-input reads the digest of the image the kubelet reports each
// Dispatch pod ran, in the pod listings at the window's start and end and the deleted pods between,
// and names as the server's commit the one build images.json maps to an image of that digest. A
// migrate Job's pod and the ranking Dispatch's run the same container and are no server. Where
// images.json names no build of that digest, maps the build commit to another image, or is
// missing, the run keeps the digest and names no commit; pods that ran two images, and listings
// that name no image a Dispatch pod ran, give neither; each says why.
func TestJudgeInputNamesTheCommitOfTheImageTheDispatchPodsRan(t *testing.T) {
	t.Parallel()
	ref := func(digest string) string { return "ghcr.io/example/envoy@" + digest }
	start := []map[string]any{
		podOfImage("dispatch-a", "dispatch", digestRan, ""),
		podOfImage("dispatch-migrate-x", "migrate", digestOther, ""),
		podOfImage("dispatch-rank-y", "dispatch-rank", digestOther, ""),
	}
	end := []map[string]any{
		podOfImage("dispatch-a", "dispatch", digestRan, ""),
		podOfImage("dispatch-b", "dispatch", digestRan, "docker-pullable://mirror.example/legion/envoy@"+digestRan),
	}
	twoImages := []map[string]any{podOfImage("dispatch-a", "dispatch", digestRan, ""), podOfImage("dispatch-b", "dispatch", digestOther, "")}
	for _, c := range []struct {
		name                string
		start, end, deleted []map[string]any
		images              map[string]string
		commit, digest      string
		unread              []string
	}{
		{name: "one image", start: start, end: end,
			images: map[string]string{"buildcommit": ref(digestRan), "othercommit": ref(digestOther)}, commit: "buildcommit", digest: digestRan},
		{name: "images.json names no build of the image", start: start, end: end,
			images: map[string]string{"othercommit": ref(digestOther)}, digest: digestRan, unread: []string{"images.json", digestRan}},
		{name: "images.json maps the build commit to another image", start: start, end: end,
			images: map[string]string{"buildcommit": ref(digestOther)}, digest: digestRan, unread: []string{"images.json", digestRan}},
		{name: "no images.json", start: start, end: end, digest: digestRan, unread: []string{"images.json", digestRan}},
		{name: "two images", start: start, end: twoImages,
			images: map[string]string{"buildcommit": ref(digestRan), "othercommit": ref(digestOther)},
			unread: []string{digestRan, digestOther, "dispatch-a", "dispatch-b"}},
		{name: "a pod deleted in the window ran another image", start: start, end: end,
			deleted: []map[string]any{podOfImage("dispatch-c", "dispatch", digestOther, "")},
			images:  map[string]string{"buildcommit": ref(digestRan), "othercommit": ref(digestOther)},
			unread:  []string{digestRan, digestOther, "dispatch-c"}},
		{name: "no pod listing", images: map[string]string{"buildcommit": ref(digestRan)}, unread: []string{"unknown"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := judgeInputFixture(t)
			writeClusterBuild(t, dir, "buildcommit", c.start, c.end, c.images)
			if c.deleted != nil {
				var events []map[string]any
				for _, p := range c.deleted {
					events = append(events, map[string]any{"at": winStart.Add(time.Minute), "type": "DELETED", "object": p})
				}
				writeJudgeStepJSON(t, dir, podsWindowDeletedFile, map[string]any{"resource_version": "100", "complete": true, "events": events})
			}
			r := readAssembledInput(t, dir).Run
			if r.ServerCommit != c.commit || r.ServerImageDigest != c.digest {
				t.Errorf("server_commit %q, server_image_digest %q; want %q, %q (server_commit_unread %q)", r.ServerCommit, r.ServerImageDigest, c.commit, c.digest, r.ServerCommitUnread)
			}
			if len(c.unread) == 0 && r.ServerCommitUnread != "" {
				t.Errorf("server_commit_unread %q for a run that names its commit", r.ServerCommitUnread)
			}
			for _, w := range c.unread {
				if !strings.Contains(r.ServerCommitUnread, w) {
					t.Errorf("server_commit_unread %q does not name %q", r.ServerCommitUnread, w)
				}
			}
		})
	}
}

// TestJudgeInputReadsRequestLinesFromPodLogs: judge-input computes request_line_p95 from the
// Dispatch pods' logs the run followed (final-metrics-<pod>.log), the files that actually hold the
// request lines; nothing writes dispatch-requests.log. Seen failing first: head read only
// dispatch-requests.log, so request_line_p95 was empty.
func TestJudgeInputReadsRequestLinesFromPodLogs(t *testing.T) {
	t.Parallel()
	j := readAssembledInput(t, judgeInputFixture(t))
	if _, has := j.RequestLineP95[familyIssueRead]; !has {
		t.Errorf("request_line_p95 = %+v, want an issue-read p95 read from the pod logs", j.RequestLineP95)
	}
}

// TestJudgeInputReadsTheCompactionSweepsPassesInTheWindow: judge-input reads each pass of the
// server's compaction sweep from the Dispatch pods' logs the run followed (final-metrics-<pod>.log),
// across pods and in time order: those logged in the measured window, a failed pass with its
// error, and none before or after it; REPORT.md's Background work section gives them. A step with
// no such log gives the sweep unmeasured, naming the file; so does a sweep line that does not read,
// one a pod killed mid-write cut short among them, naming its log and its line's position and time,
// while every other reading of the logs stands.
func TestJudgeInputReadsTheCompactionSweepsPassesInTheWindow(t *testing.T) {
	t.Parallel()
	const sweep = `level=INFO msg="dispatch: document compaction sweep" candidates=%d compacted=%d rows_deleted=%d left_to_queue=%d forgotten=%d`
	withSweeps := func(t *testing.T, logs map[string][]string) string {
		t.Helper()
		dir := judgeInputFixture(t)
		for name, lines := range logs {
			f, err := os.OpenFile(filepath.Join(dir, name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range lines {
				if _, err := fmt.Fprintln(f, line); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
		}
		writeJudgeStepJSON(t, dir, backgroundStartFile, backgroundFile{Phase: backgroundPhaseStart, Multiple: 1, At: winStart})
		return dir
	}
	report := func(t *testing.T, dir string) string {
		t.Helper()
		in, run, err := readJudgeInput(dir)
		if err != nil {
			t.Fatal(err)
		}
		return renderReportMarkdown(reportOf(in, run, runJudgeMeasures(in)))
	}

	dir := withSweeps(t, map[string][]string{
		"final-metrics-pod.log": {
			"time=2026-12-01T11:59:59Z " + fmt.Sprintf(sweep, 9, 9, 90, 0, 0),
			"time=2026-12-01T12:20:00.25Z " + fmt.Sprintf(sweep, 5, 3, 40, 1, 1),
			`time=2026-12-01T12:30:01Z level=ERROR msg="dispatch: document compaction sweep" error="list the documents to compact: timeout"`,
		},
		"final-metrics-pod-b.log": {
			`time=2026-12-01T12:05:00Z level=ERROR msg="dispatch: document compaction sweep" error="list the documents to compact: timeout"`,
			"time=2026-12-01T12:30:00Z " + fmt.Sprintf(sweep, 2, 2, 9, 0, 0),
			"time=2026-12-01T12:30:00.5Z " + fmt.Sprintf(sweep, 1, 1, 1, 0, 0),
		},
	})
	j := readAssembledInput(t, dir)
	want := []compactionSweepPass{
		{At: winStart.Add(5 * time.Minute), Error: "list the documents to compact: timeout"},
		{At: winStart.Add(20*time.Minute + 250*time.Millisecond), Candidates: 5, Compacted: 3, RowsDeleted: 40, LeftToQueue: 1, Forgotten: 1},
		{At: winStart.Add(30 * time.Minute), Candidates: 2, Compacted: 2, RowsDeleted: 9},
	}
	if s := j.Background.CompactionSweep; s == nil || s.Unmeasured != "" || !slices.EqualFunc(s.Passes, want, func(a, b compactionSweepPass) bool {
		return a.At.Equal(b.At) && a.Candidates == b.Candidates && a.Compacted == b.Compacted && a.RowsDeleted == b.RowsDeleted &&
			a.LeftToQueue == b.LeftToQueue && a.Forgotten == b.Forgotten && a.Error == b.Error
	}) {
		t.Errorf("the compaction sweep's reading is %+v, want the three passes in the window, in time order: %+v", s, want)
	}
	if md, want := report(t, dir), "The server's compaction sweep ran 3 passes in the window: at 2026-12-01T12:05:00Z, failed: list the documents to compact: timeout; "+
		"at 2026-12-01T12:20:00Z, 3 compacted of 5 candidates (40 rows deleted, 1 left to the queue, 1 forgotten); at 2026-12-01T12:30:00Z, 2 compacted of 2 candidates"; !strings.Contains(md, want) {
		t.Errorf("REPORT.md lacks %q:\n%s", want, md)
	}

	none := withSweeps(t, nil)
	if s := readAssembledInput(t, none).Background.CompactionSweep; s == nil || s.Unmeasured != "" || len(s.Passes) != 0 {
		t.Errorf("a step whose pods' logs hold no sweep line read the sweep as %+v, want no pass, measured", s)
	}
	if md, want := report(t, none), "The server's compaction sweep ran no pass in the window."; !strings.Contains(md, want) {
		t.Errorf("REPORT.md lacks %q:\n%s", want, md)
	}

	bare := withSweeps(t, nil)
	if err := os.Remove(filepath.Join(bare, "final-metrics-pod.log")); err != nil {
		t.Fatal(err)
	}
	if s := readAssembledInput(t, bare).Background.CompactionSweep; s == nil || !strings.Contains(s.Unmeasured, "final-metrics-<pod>.log") || len(s.Passes) != 0 {
		t.Errorf("a step with no pod log read the sweep as %+v, want it unmeasured naming final-metrics-<pod>.log", s)
	}
	if md, want := report(t, bare), "The server's compaction sweep in the window: unmeasured, since the step holds no final-metrics-<pod>.log"; !strings.Contains(md, want) {
		t.Errorf("REPORT.md lacks %q:\n%s", want, md)
	}

	for name, c := range map[string]struct{ line, where string }{
		"a count that is no number": {`time=2026-12-01T12:20:00Z level=INFO msg="dispatch: document compaction sweep" candidates=many compacted=0 rows_deleted=0 left_to_queue=0 forgotten=0`,
			"final-metrics-pod.log's line 7 (at 2026-12-01T12:20:00Z), a compaction sweep line, does not read"},
		"a count missing": {`time=2026-12-01T12:20:00Z level=INFO msg="dispatch: document compaction sweep" candidates=1 compacted=0 rows_deleted=0 left_to_queue=0`,
			"final-metrics-pod.log's line 7 (at 2026-12-01T12:20:00Z), a compaction sweep line, does not read"},
		"no time": {`level=INFO msg="dispatch: document compaction sweep" candidates=1 compacted=0 rows_deleted=0 left_to_queue=0 forgotten=0`,
			"final-metrics-pod.log's line 7, a compaction sweep line, does not read"},
		"a line cut short": {`time=2026-12-01T12:20:00Z level=INFO msg="dispatch: document compaction sweep" candidates=1 compac`,
			"final-metrics-pod.log's line 7, a compaction sweep line, does not read"},
	} {
		dir := withSweeps(t, map[string][]string{
			"final-metrics-pod.log":   {"time=2026-12-01T12:10:00Z " + fmt.Sprintf(sweep, 1, 1, 1, 0, 0), c.line},
			"final-metrics-pod-b.log": {"time=2026-12-01T12:15:00Z " + fmt.Sprintf(sweep, 2, 2, 2, 0, 0)},
		})
		j := readAssembledInput(t, dir)
		if s := j.Background.CompactionSweep; s == nil || !strings.Contains(s.Unmeasured, c.where) || len(s.Passes) != 0 {
			t.Errorf("%s: the compaction sweep's reading is %+v, want it unmeasured, naming %q", name, s, c.where)
		}
		if _, has := j.RequestLineP95[familyIssueRead]; !has {
			t.Errorf("%s: request_line_p95 = %+v, want the request lines read beside the unread sweep line", name, j.RequestLineP95)
		}
		if md, want := report(t, dir), "The server's compaction sweep in the window: unmeasured, since "+c.where; !strings.Contains(md, want) {
			t.Errorf("%s: REPORT.md lacks %q:\n%s", name, want, md)
		}
	}
}

// TestTheSweepReadingReadsTheLineTheServersSweepLogs: the line judge-input reads each pass of the
// compaction sweep from is the one the server's pass logs, with the message and counts it names.
func TestTheSweepReadingReadsTheLineTheServersSweepLogs(t *testing.T) {
	t.Parallel()
	path := filepath.Join("..", "internal", "dispatch", "docs", "compaction_sweep.go")
	file, err := gosource.ParseFile(token.NewFileSet(), path, nil)
	if err != nil {
		t.Fatal(err)
	}
	logged := map[string][][]string{}
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		msg, ok := call.Args[0].(*ast.BasicLit)
		if !ok || msg.Kind != token.STRING {
			return true
		}
		if text, _ := strconv.Unquote(msg.Value); text != compactionSweepMessage {
			return true
		}
		var keys []string
		for i := 1; i < len(call.Args); i += 2 {
			if key, ok := call.Args[i].(*ast.BasicLit); ok {
				k, _ := strconv.Unquote(key.Value)
				keys = append(keys, k)
			}
		}
		logged[sel.Sel.Name] = append(logged[sel.Sel.Name], keys)
		return true
	})
	if len(logged["Info"]) != 1 || !slices.Equal(logged["Info"][0], compactionSweepCounts) {
		t.Errorf("%s logs each pass %q with %v, want one line with the counts judge-input reads, %v", path, compactionSweepMessage, logged["Info"], compactionSweepCounts)
	}
	for _, keys := range logged["Error"] {
		if !slices.Equal(keys, []string{"error"}) {
			t.Errorf("%s logs a failed pass %q with %v, want its error alone", path, compactionSweepMessage, keys)
		}
	}
}

// TestJudgeInputNamesAMissingFile: a step missing one file it needs is refused by that file's name.
func TestJudgeInputNamesAMissingFile(t *testing.T) {
	t.Parallel()
	for missing, want := range map[string]string{
		judgeProcessesFile:    judgeProcessesFile,
		"meta.json":           "meta.json",
		"summary.json":        "summary.json",
		"mix-2026-11-30.json": "mix",
	} {
		dir := judgeInputFixture(t)
		if err := os.Remove(filepath.Join(dir, missing)); err != nil {
			t.Fatal(err)
		}
		err := runJudgeInput([]string{"-step", dir})
		if err == nil {
			t.Fatalf("a step without %s assembled without error", missing)
		}
		if !strings.Contains(err.Error(), want) {
			t.Errorf("a step without %s was refused with %q, which does not name the missing file", missing, err)
		}
	}
}

// TestReadJudgeInputReadsTheWrittenRequestLineP95: readJudgeInput in the issue pod takes
// request_line_p95 from judge-input.json, which judge-input wrote from the pods' logs, so the Job
// need not ship those logs.
func TestReadJudgeInputReadsTheWrittenRequestLineP95(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	j := judgeInputJSON{
		Window:         windowSeries{Delta: map[string]float64{}},
		RequestLineP95: map[routeFamily]float64{familySearch: 1.25},
	}
	b, _ := json.Marshal(j)
	if err := os.WriteFile(filepath.Join(dir, judgeInputFile), b, 0o600); err != nil {
		t.Fatal(err)
	}
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	if in.RequestLineP95[familySearch] != 1.25 || len(in.RequestLineP95) != 1 {
		t.Errorf("request_line_p95 = %+v, want the written search p95 alone", in.RequestLineP95)
	}
}

// TestJudgeInputMarksAMixThatHoldsAResultsRoute: judge-input reads from the run's planned entries
// whether it replays a results route, either the saved mix's own or one a -mix-change moved traffic
// to, and the judge then judges the results family; a plan of neither route, or one whose change
// moved all of the results route away, is not marked.
func TestJudgeInputMarksAMixThatHoldsAResultsRoute(t *testing.T) {
	t.Parallel()
	if j := readAssembledInput(t, judgeInputFixture(t)); j.ResultsMix {
		t.Error("a mix of the issue read alone is marked as holding a results route")
	}
	dir := judgeInputFixture(t)
	doc := mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Routes: []mixRoute{
		{Method: "GET", Route: "/api/v1/issues/{key}", Family: familyIssueRead, Kind: kindRead, RequestsPerDay: 5000},
		{Method: "GET", Route: "/api/v1/issues/{key}/results", Family: familyOther, Kind: kindRead, RequestsPerDay: 14877},
	}}
	results := mixEntryRecord{Name: "GET /api/v1/issues/{key}/results", Method: "GET", Route: "/api/v1/issues/{key}/results",
		Family: familyOther, Kind: kindRead, PerSecond: 14877.0 / 86400, RequestsPerDay: 14877}
	writeJudgeStepJSON(t, dir, "mix-2026-11-30.json", doc)
	writeJudgeStepJSON(t, dir, "summary.json", summary{Mix: &mixRecord{Entries: []mixEntryRecord{issueReadPlanned, results}}})
	readAssembledInput(t, dir)
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !in.ResultsMix || !hasMeasure(runJudgeMeasures(in), "results.p95") {
		t.Errorf("a mix holding GET /api/v1/issues/{key}/results gives results_mix %t and no results.p95 line", in.ResultsMix)
	}

	moved := judgeInputFixture(t)
	checks := mixEntryRecord{Name: "GET /api/v2/issues/{key}/checks", Method: "GET", Route: "/api/v2/issues/{key}/checks",
		Family: familyOther, Kind: kindRead, PerSecond: 0.01, RequestsPerDay: 864, Offered: 10}
	writeJudgeStepJSON(t, moved, "summary.json", summary{Mix: &mixRecord{Entries: []mixEntryRecord{issueReadPlanned, checks}}})
	if j := readAssembledInput(t, moved); !j.ResultsMix {
		t.Error("a run that replayed GET /api/v2/issues/{key}/checks through a mix change is not marked")
	}

	emptied := judgeInputFixture(t)
	results.PerSecond = 0
	writeJudgeStepJSON(t, emptied, "mix-2026-11-30.json", doc)
	writeJudgeStepJSON(t, emptied, "summary.json", summary{Mix: &mixRecord{Entries: []mixEntryRecord{issueReadPlanned, results}}})
	if j := readAssembledInput(t, emptied); j.ResultsMix {
		t.Error("a run whose -mix-change moved all of GET /api/v1/issues/{key}/results away is marked as holding a results route")
	}
}

// issueReadPlanned is the planned entry a run of the fixture's mix writes for its issue read.
var issueReadPlanned = mixEntryRecord{Name: "GET /api/v1/issues/{key}", Method: "GET", Route: "/api/v1/issues/{key}",
	Family: familyIssueRead, Kind: kindRead, PerSecond: 5000.0 / 86400, RequestsPerDay: 5000,
	Offered: 100, Sent: 98, Answered: 97, Dropped: 2}

// writeJudgeStepJSON writes v as JSON to the step directory's file name.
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

// TestJudgeInputCarriesTheGitHubFakesCountsToTheJudge: the run's github-fake.json reaches the judge
// through judge-input.json with the measured window, and its budgets are judged over that window;
// a step without the file holds no fake, and so no budget line.
func TestJudgeInputCarriesTheGitHubFakesCountsToTheJudge(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	fake := githubFakeWindow{URL: "http://github-fake:9022", From: budgetCounts(0, 0, 0, 0, 0, 0), To: budgetCounts(1800, 0, 0, 0, 0, 0)}
	b, err := json.Marshal(fake)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, githubFakeFile), b, 0o600); err != nil {
		t.Fatal(err)
	}
	readAssembledInput(t, dir)
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	if in.GitHubFake == nil || in.GitHubFake.URL != fake.URL || in.GitHubFake.To.Installations["inst-1"].Core.Charged != 1800 {
		t.Fatalf("the judge's input holds the fake %+v, want the run's github-fake.json", in.GitHubFake)
	}
	if !in.Measured.From.Equal(winStart) || !in.Measured.To.Equal(winStart.Add(30*time.Minute)) {
		t.Errorf("the measured window is %+v, want the step's 30 minutes", in.Measured)
	}
	if v := measureValueOf(t, runJudgeMeasures(in), "github.inst-1.core.calls_per_hour"); v != 3600 {
		t.Errorf("1,800 calls in the 30-minute window are %g an hour, want 3,600", v)
	}

	bare := judgeInputFixture(t)
	readAssembledInput(t, bare)
	in, _, err = readJudgeInput(bare)
	if err != nil {
		t.Fatal(err)
	}
	if in.GitHubFake != nil || hasMeasure(runJudgeMeasures(in), measureFakeUnhandled) {
		t.Errorf("a step without %s judged a fake: %+v", githubFakeFile, in.GitHubFake)
	}
}

// TestJudgeInputCarriesTheCopysSectionsIntoTheReport: a step's layout.json, background-start.json,
// background-end.json, rollout.json, stand-ins.json and summary.json's minutes reach the judge
// through judge-input.json, and REPORT.md renders each from them: the Deployment and the pod with
// their roles, each loop's owed work at the window's start and at its end ("unmeasured", never a
// count, for a loop no count measured) and each loop out of R20 with its reason, each minute's 5xx
// and resets, the rollout's migrate Job and pods, and the answer time of each stand-in under any key
// stand-ins.json names, with its line's verdict. A step without those files renders each section
// with the reason it has none, naming the file it lacks. A stand-in whose answer time is unreadable
// has an unmeasured line, without losing the other sections.
func TestJudgeInputCarriesTheCopysSectionsIntoTheReport(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	write := func(name string, v any) {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(layoutFileName, stepLayout{Layout: layoutAll,
		Deployments: []layoutDeployment{{Name: "dispatch", Roles: []string{"all"}, Replicas: 2, CPU: "16", Memory: "32Gi"}},
		Pods:        []layoutPod{{Pod: "dispatch-7f9c-abcde", Deployment: "dispatch", Roles: []string{"all"}}}})
	start := winStart
	write(backgroundStartFile, backgroundFile{Phase: backgroundPhaseStart, Multiple: 10, At: start, Loops: []backgroundLoop{
		{Loop: "embedding queue", Owed: 1370, Unit: "embeddings", How: "cleared the embedded hash of 1233 embedded rows"},
		{Loop: "outbox publisher", Owed: 4, Unit: "events", How: "left at its count: published events stay published"},
		{Loop: "delivery intakes", Unit: "messages", Unmeasured: "no -nats was given", How: "unmeasured: no -nats was given"},
		{Loop: "check states settler", Owed: 3, Unit: "issues", How: "raised to 3 issues"},
	}, Out: []backgroundOut{{Loop: "registry prune", Reason: "it deletes rows of processes that ended, which the copy's load does not make"}}})
	write(backgroundEndFile, backgroundFile{Phase: backgroundPhaseEnd, Multiple: 10, At: start.Add(30 * time.Minute), Loops: []backgroundLoop{
		{Loop: "embedding queue", Owed: 12, Unit: "embeddings", How: "counted at the window's end"},
		{Loop: "outbox publisher", Owed: 0, Unit: "events", How: "counted at the window's end"},
		{Loop: "delivery intakes", Unit: "messages", Unmeasured: "no -nats was given", How: "unmeasured: no -nats was given"},
		{Loop: "check states settler", Unit: "issues", Unmeasured: "its table was locked", How: "unmeasured: its table was locked"},
	}})
	ready := start.Add(15*time.Minute + 40*time.Second)
	write(rolloutFileName, stepRollout{MigrateJob: &rolloutMigrateJob{Name: "migrate-dispatch-loadtest", CompletedAt: start.Add(15 * time.Minute)},
		Pods: []rolloutPod{{Pod: "dispatch-8a1b-fghij", Deployment: "dispatch", Build: "tobuild", StartedAt: start.Add(15*time.Minute + 10*time.Second), ReadyAt: &ready}}})
	write("summary.json", summary{Minutes: []minuteFailures{
		{Minute: start, Requests: 41},
		{Minute: start.Add(time.Minute), Requests: 40, FiveXX: 3, Resets: 2, Aborted: 1},
	}})
	mixFrom := time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC)
	from, to := mixFrom.Format(time.RFC3339), mixFrom.Add(24*time.Hour).Format(time.RFC3339)
	write("mix-2026-11-30.json", mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Source: mixSource{From: mixFrom, To: mixFrom.Add(24 * time.Hour)},
		Routes: []mixRoute{{Method: "GET", Route: "/api/v1/issues/{key}", Family: familyIssueRead, Kind: kindRead, RequestsPerDay: 5000}}})
	write(standInsFileName, stepStandIns{
		"merge_window": &standIn{AnswerTime: standInSample, Day: "2026-11-30", From: from, To: to, Source: "the merge-window worker's request lines", Answers: 1204, P50Seconds: 0.84, P95Seconds: 2.1,
			Served: &standInServed{Alive: true, Answered: 310}},
		"identity": &standIn{AnswerTime: standInSample, Day: "2026-11-30", From: from, To: to, Source: "Dispatch's /auth/callback request lines", Answers: 37, P50Seconds: 0.31, P95Seconds: 0.62,
			Served: &standInServed{Alive: true, Answered: 37}},
		"embed": &standIn{AnswerTime: standInFallback, Latency: "300ms", Why: "no record of production's embedding calls holds the day",
			Served: &standInServed{Alive: true, Answered: 40, Refused: 2}},
		"embed_documents": &standIn{AnswerTime: standInFallback, Latency: "250ms", Why: "production logs no line for each embedding call",
			Served: &standInServed{Alive: true, Answered: 12}},
		"secrets_broker": &standIn{AnswerTime: standInFallback, Latency: "1s", Why: "the broker's log holds no line of the day",
			Served: &standInServed{Alive: false}},
		"chat": &standIn{AnswerTime: standInFallback, Latency: "1s", Why: "the answerer's log holds no line of the day"},
	})

	readAssembledInput(t, dir)
	in, run, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	if in.MixDay == nil || !in.MixDay.From.Equal(mixFrom) || !in.MixDay.To.Equal(mixFrom.Add(24*time.Hour)) {
		t.Errorf("the judge's input holds the mix's day %+v, want %s to the next day's 04:00Z", in.MixDay, from)
	}
	md := renderReportMarkdown(reportOf(in, run, runJudgeMeasures(in)))
	section := func(md, heading string) string {
		t.Helper()
		i := strings.Index(md, "## "+heading+"\n")
		if i < 0 {
			t.Fatalf("REPORT.md has no %s section:\n%s", heading, md)
		}
		rest := md[i+len(heading)+4:]
		if j := strings.Index(rest, "\n## "); j >= 0 {
			rest = rest[:j]
		}
		return rest
	}
	for heading, rows := range map[string][]string{
		"Layout": {"Layout `all`.", "| dispatch | all | 2 | 16 | 32Gi | the defaults |", "| dispatch-7f9c-abcde | dispatch | all |"},
		"Background work": {"Multiple 10;", "| embedding queue | embeddings | 1370 | 12 | cleared the embedded hash of 1233 embedded rows |", "| outbox publisher | events | 4 | 0 |",
			"| delivery intakes | messages | unmeasured | unmeasured | unmeasured: no -nats was given |",
			"| check states settler | issues | 3 | unmeasured | raised to 3 issues; at the window's end, unmeasured: its table was locked |",
			"Not counted, as out of R20:", "| registry prune | it deletes rows of processes that ended, which the copy's load does not make |"},
		"5xx and resets by minute": {"| 2026-12-01T12:00:00Z | 41 | 0 | 0 | 0 |", "| 2026-12-01T12:01:00Z | 40 | 3 | 2 | 1 |"},
		"Rollout":                  {"Migrate Job migrate-dispatch-loadtest completed at 2026-12-01T12:15:00Z.", "| dispatch-8a1b-fghij | dispatch | tobuild | 2026-12-01T12:15:10Z | 2026-12-01T12:15:40Z | — |"},
		"Stand-ins": {"| merge_window | drawn from a sample: p50 0.84 s, p95 2.1 s | 1204 answers of 2026-11-30, from the merge-window worker's request lines | pass: ",
			"| chat | the fallback, 1s | the answerer's log holds no line of the day | unmeasured: ",
			"| identity | drawn from a sample: p50 0.31 s, p95 0.62 s | 37 answers of 2026-11-30, from Dispatch's /auth/callback request lines | pass: ",
			"| embed | the fallback, 300ms | no record of production's embedding calls holds the day | unmeasured: ",
			"| embed_documents | the fallback, 250ms | production logs no line for each embedding call | pass: ",
			"| secrets_broker | the fallback, 1s | the broker's log holds no line of the day | unmeasured: "},
	} {
		got := section(md, heading)
		for _, row := range rows {
			if !strings.Contains(got, row) {
				t.Errorf("the %s section lacks %q:\n%s", heading, row, got)
			}
		}
	}

	bare := judgeInputFixture(t)
	readAssembledInput(t, bare)
	in, run, err = readJudgeInput(bare)
	if err != nil {
		t.Fatal(err)
	}
	md = renderReportMarkdown(reportOf(in, run, runJudgeMeasures(in)))
	for heading, file := range map[string]string{
		"Layout": layoutFileName, "Background work": backgroundStartFile, "5xx and resets by minute": "summary.json", "Rollout": rolloutFileName, "Sizing": layoutFileName, "Stand-ins": standInsFileName,
	} {
		if got := section(md, heading); !strings.HasPrefix(got, "\nSkipped: ") || !strings.Contains(got, file) {
			t.Errorf("the %s section of a step without %s gives no reason naming it:\n%s", heading, file, got)
		}
	}

	for name, bad := range map[string]stepStandIns{
		"an answer time that is neither kind": {"chat": &standIn{AnswerTime: "measured", Latency: "1s", Why: "x"}},
		"a sample with no answers":            {"chat": &standIn{AnswerTime: standInSample, Day: "2026-12-01", Source: "the access log", P50Seconds: 1, P95Seconds: 2}},
		"a fallback with no reason":           {"chat": &standIn{AnswerTime: standInFallback, Latency: "1s"}},
	} {
		dir = judgeInputFixture(t)
		write(standInsFileName, bad)
		j := readAssembledInput(t, dir)
		m := measureByID(t, standInMeasures(judgeInput{StandIns: j.StandIns, MixDay: j.MixDay}), "standin.chat.served")
		if m.State != measureUnmeasured || !strings.Contains(m.Reason, standInsFileName) {
			t.Errorf("%s: the stand-in chat has line %+v; want unmeasured naming %s", name, m, standInsFileName)
		}
	}
}

// TestReadEnvoyProcessesSplitsARestartAtOneAddress: envoy-processes.jsonl holds one record whose
// counter drops partway, a container that restarted at the same address; readEnvoyProcesses reads it
// as two processes, not one summed process. Seen failing first: head returned one process.
func TestReadEnvoyProcessesSplitsARestartAtOneAddress(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	scrape := func(count int) processScrape {
		d := map[string]float64{}
		httpObs(d, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, count)...)
		return processScrape{At: winStart, Series: d}
	}
	rec := judgeProcessRecord{Address: "10.0.0.1:8080", Scrapes: []processScrape{scrape(10), scrape(20), scrape(5), scrape(8)}}
	line, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, judgeProcessesFile), append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	procs, err := readEnvoyProcesses(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(procs) != 2 {
		t.Fatalf("a counter that dropped gave %d processes, want 2", len(procs))
	}
}

// TestReadEnvoyProcessesReadsALineOverTheScannerCap: a process record whose JSON line is larger than
// the old 16 MiB bufio.Scanner cap is read whole by the json.Decoder. Seen failing first: head
// returned "bufio.Scanner: token too long".
func TestReadEnvoyProcessesReadsALineOverTheScannerCap(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	d := map[string]float64{}
	for k := range 500000 {
		d[fmt.Sprintf("envoy_dispatch_filler_%06d_count", k)] = float64(k % 7)
	}
	rec := judgeProcessRecord{Address: "10.0.0.1:8080", Scrapes: []processScrape{{At: winStart, Series: d}}}
	line, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if len(line) <= 1<<24 {
		t.Fatalf("the record's line is %d bytes, want over the 16 MiB cap", len(line))
	}
	if err := os.WriteFile(filepath.Join(dir, judgeProcessesFile), append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	procs, err := readEnvoyProcesses(dir)
	if err != nil {
		t.Fatalf("readEnvoyProcesses over the cap: %v", err)
	}
	if len(procs) != 1 {
		t.Fatalf("got %d processes, want 1", len(procs))
	}
}

// judge-input carries pg-statements.json's meaning_graphs, graph-walkable's reading at each edge of
// the window with each kind's bound and comparison, into judge-input.json, and the judge holds the
// run to it: a graph large by its kind's bound (52000 issue copies at a bound of >=52000) and not
// walkable at the end edge fails void.search.graph_not_walkable, naming it, while one at a bound of
// >10000 with 10000 copies is not large. A step whose pg-statements.json holds no meaning_graphs
// carries none, and the line is unmeasured.
func TestJudgeInputCarriesTheMeaningGraphsReadings(t *testing.T) {
	dir := judgeInputFixture(t)
	path := filepath.Join(dir, pgStatementsFileName)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var stmts map[string]any
	if err := json.Unmarshal(b, &stmts); err != nil {
		t.Fatal(err)
	}
	reading := func(walkable bool) map[string]any {
		return map[string]any{
			"read_at": winStart, "server_started": winStart.Add(-time.Hour), "all_large_walkable": walkable, "all_valid_resident": false,
			"bounds": map[string]any{"issue": map[string]any{"bound": 52000, "large_when": ">="}, "comment_block": map[string]any{"bound": 10000, "large_when": ">"}},
			"graphs": []map[string]any{
				{"partition": "public.meaning_vectors_p_infra", "graph": "public.meaning_vectors_p_infra_hnsw", "copies": map[string]any{"issue": 52000, "comment_block": 3},
					"copies_from": "statistics", "large": true, "valid": true, "ready": true, "live": true, "resident": walkable, "walkable": walkable},
				{"partition": "public.meaning_vectors_p_small", "graph": "public.meaning_vectors_p_small_hnsw", "copies": map[string]any{"comment_block": 10000},
					"copies_from": "statistics", "large": false, "valid": true, "ready": true, "live": true, "resident": false, "walkable": false},
			},
		}
	}
	stmts["meaning_graphs"] = map[string]any{"start": reading(true), "end": reading(false)}
	if b, err = json.Marshal(stmts); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	j := readAssembledInput(t, dir)
	if g := j.MeaningGraphs; g == nil || g.Start == nil || g.End == nil || len(g.End.Graphs) != 2 || g.End.Graphs[0].Walkable || g.End.Graphs[0].Copies["issue"] != 52000 ||
		g.End.Bounds["issue"] != (meaningBound{Bound: 52000, LargeWhen: ">="}) || g.End.Bounds["comment_block"] != (meaningBound{Bound: 10000, LargeWhen: ">"}) {
		t.Fatalf("judge-input.json's meaning_graphs is %+v, want pg-statements.json's two edges with their bounds", j.MeaningGraphs)
	}
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	if m := measureByID(t, runJudgeMeasures(in), "void.search.graph_not_walkable"); m.State != measureFail || m.Value == nil || *m.Value != 1 ||
		!strings.Contains(m.Reason, "public.meaning_vectors_p_infra_hnsw") || strings.Contains(m.Reason, "public.meaning_vectors_p_small_hnsw") {
		t.Errorf("void.search.graph_not_walkable is %+v, want it failing at the end edge alone, naming the large graph and not the small one", m)
	}

	bare := judgeInputFixture(t)
	if j := readAssembledInput(t, bare); j.MeaningGraphs != nil {
		t.Errorf("a step whose pg-statements.json holds no meaning_graphs carries %+v", j.MeaningGraphs)
	}
	in, _, err = readJudgeInput(bare)
	if err != nil {
		t.Fatal(err)
	}
	if m := measureByID(t, runJudgeMeasures(in), "void.search.graph_not_walkable"); m.State != measureUnmeasured || m.Reason == "" {
		t.Errorf("void.search.graph_not_walkable with no reading is %+v, want it unmeasured with why", m)
	}
}

// A replay that read no meaning graph writes meaning-graphs.json with why: judge-input carries the
// reason into judge-input.json, and the judge holds void.search.graph_not_walkable unmeasured with
// it, in place of the reason of a step that says nothing.
func TestJudgeHoldsTheMeaningGraphsUnmeasuredWithTheReplaysReason(t *testing.T) {
	const why = "replay-mix was given no --graph-bound, the server build's exact-read bound of each kind"
	dir := judgeInputFixture(t)
	writeJudgeStepJSON(t, dir, meaningGraphsNoteFile, map[string]any{"meaning_graphs": nil, "meaning_graphs_unmeasured": why})
	if j := readAssembledInput(t, dir); j.MeaningGraphs != nil || j.MeaningGraphsUnmeasured != why {
		t.Fatalf("judge-input.json holds meaning_graphs %+v and meaning_graphs_unmeasured %q, want none and the replay's reason", j.MeaningGraphs, j.MeaningGraphsUnmeasured)
	}
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	if m := measureByID(t, runJudgeMeasures(in), "void.search.graph_not_walkable"); m.State != measureUnmeasured || m.Value != nil || !strings.Contains(m.Reason, why) {
		t.Errorf("void.search.graph_not_walkable is %+v, want it unmeasured with the replay's reason", m)
	}
}

// TestJudgeInputCarriesTheShapesReadings: judge-input carries pg-statements.json's database size,
// shared_buffers, extensions, activity and search route's statements, the window's search answers by
// minute from the pods' request lines, and the replay's search answers that found an item from
// summary.json's search entries, and the judge reads each back.
func TestJudgeInputCarriesTheShapesReadings(t *testing.T) {
	dir := judgeInputFixture(t)
	writeJudgeStepJSON(t, dir, pgStatementsFileName, pgStatementsOut{
		Statements: []rankedStatement{}, LockWaits: []pgLockWaitGroup{},
		DatabaseBytes: new(int64(700 << 30)), SharedBuffersBytes: new(int64(14 << 30)),
		Extensions: []pgExtension{{Name: "vector", Version: "0.8.1"}},
		Activity:   &pgActivityWindow{IntervalS: 60, Samples: []pgActivitySample{{At: winStart.Add(time.Minute), Active: 5, Waiting: map[string]int{"IO": 3}}}},
		SearchStatements: &pgSearchStatements{Patterns: []string{"from search_items"},
			Statements: []rankedStatement{{QueryID: 41, SharedBlksReadIncrease: 100, SharedBlkReadTimeIncrease: 40}}},
	})
	search := mixEntryRecord{Name: "GET /api/v1/search", Method: "GET", Route: "/api/v1/search", Family: familySearch, Kind: kindRead,
		PerSecond: 1, RequestsPerDay: 86400, Offered: 10, Sent: 10, Answered: 10, SearchAnswers: 9, SearchFound: 6, SearchUnlisted: 1}
	writeJudgeStepJSON(t, dir, summaryFileName, summary{Mix: &mixRecord{MixSHA256: "mixsha", CorpusMultiple: 10, RateMultiple: 1, SessionMultiple: 1,
		Entries: []mixEntryRecord{issueReadPlanned, search}}})
	lines := slices.Concat(searchAnswers(winStart.Add(time.Minute), 3, ""), searchAnswers(winStart.Add(2*time.Minute), 2, markMeaningTimeout))
	if err := os.WriteFile(filepath.Join(dir, "final-metrics-search.log"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	j := readAssembledInput(t, dir)
	if j.DatabaseBytes == nil || *j.DatabaseBytes != 700<<30 || j.SharedBuffersBytes == nil || *j.SharedBuffersBytes != 14<<30 || len(j.Extensions) != 1 {
		t.Errorf("judge-input holds database_bytes %v, shared_buffers_bytes %v and extensions %+v, want pg-statements.json's",
			shown(j.DatabaseBytes), shown(j.SharedBuffersBytes), j.Extensions)
	}
	if j.Activity == nil || len(j.Activity.Samples) != 1 || j.SearchStatements == nil || len(j.SearchStatements.Statements) != 1 {
		t.Errorf("judge-input holds activity %+v and search_statements %+v, want pg-statements.json's", j.Activity, j.SearchStatements)
	}
	if f := j.SearchFound; f == nil || *f != (searchFoundReading{Answers: 9, Found: 6, Unlisted: 1}) {
		t.Errorf("search_found is %+v, want the search entry's 9 answers, 6 found and 1 unlisted", f)
	}
	if len(j.SearchMinutes) != 2 || j.SearchMinutes[0].Answers != 3 || j.SearchMinutes[1].Degraded != 2 || !j.SearchMinutes[0].Minute.Equal(winStart.Add(time.Minute)) {
		t.Errorf("search_minutes are %+v, want 3 answers in the window's second minute and 2 degraded in its third", j.SearchMinutes)
	}
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	if in.DatabaseBytes == nil || in.Activity == nil || in.SearchStatements == nil || in.SearchFound == nil || len(in.SearchMinutes) != 2 || len(in.Extensions) != 1 {
		t.Errorf("the judge read %+v, want each of judge-input.json's readings", in)
	}
}

// disturbedPodsSection is the Disturbed pods section of the report judge-input and the judge make
// of dir.
func disturbedPodsSection(t *testing.T, dir string) string {
	t.Helper()
	readAssembledInput(t, dir)
	in, run, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	md := renderReportMarkdown(reportOf(in, run, runJudgeMeasures(in)))
	i := strings.Index(md, "\n## Disturbed pods\n")
	if i < 0 {
		t.Fatalf("REPORT.md has no Disturbed pods section:\n%s", md)
	}
	section := md[i+len("\n## Disturbed pods\n"):]
	if j := strings.Index(section, "\n## "); j >= 0 {
		section = section[:j]
	}
	return section
}

// TestJudgeInputPlacesEachDisturbedPodInItsStep: judge-input reads disturbed-pods.json and places
// each pod's loss before the window, naming the stretch of the step it fell in, inside it at its
// offset, or after it, and one with no time nowhere; the report's Disturbed pods section gives
// each with its Deployment, node, reason, message, time and place, in time order, and no measure
// of the run changes for it.
func TestJudgeInputPlacesEachDisturbedPodInItsStep(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	windowEnd := winStart.Add(30 * time.Minute)
	writeJudgeStepJSON(t, dir, "meta.json", metaFile{
		Step: "tenfold", Start: winStart.Add(-30 * time.Second), WindowStart: winStart, WindowEnd: windowEnd,
		DispatchCommit: "servercommit", BuildCommit: "harnesscommit", DispatchBinarySHA256: "sha256:digest",
	})
	at := func(d time.Duration) *time.Time {
		v := winStart.Add(d)
		return &v
	}
	const preempted = "Preempted in order to admit critical pod"
	writeJudgeStepJSON(t, dir, disturbedPodsFileName, disturbedPodsRecord{ReadAt: windowEnd.Add(2 * time.Minute), Pods: []disturbedPod{
		{Pod: "dispatch-worker-7c9d-x2b7q", Deployment: "dispatch-worker", Node: "gke-pool-b-1", Reason: "Preempting", Message: preempted, At: at(5*time.Minute + 12*time.Second), From: "event"},
		{Pod: "postgres-0", Deployment: "postgres", Node: "gke-pool-c-1", Reason: "Terminated", Message: "Pod was terminated in response to imminent node shutdown.", From: "status"},
		{Pod: "listener-6b8f-k3p9z", Deployment: "listener", Node: "gke-pool-a-2", Reason: "Evicted", Message: "The node was low on resource: memory.", At: at(-10 * time.Minute), From: "status"},
		{Pod: "dispatch-5d9c-q8w2e", Deployment: "dispatch", Node: "gke-pool-b-1", Reason: "Preempting", Message: preempted, At: at(31 * time.Minute), From: "event"},
		{Pod: "nats-1", Deployment: "nats", Reason: "TaintManagerEviction", Message: "Marking for deletion Pod dispatch-scratch/nats-1", At: at(-10 * time.Second), From: "event"},
	}})
	j := readAssembledInput(t, dir)
	d := j.DisturbedPods
	if d == nil || d.Unmeasured != "" || d.ReadAt == nil || !d.ReadAt.Equal(windowEnd.Add(2*time.Minute)) || len(d.Pods) != 5 {
		t.Fatalf("judge-input read the disturbed pods as %+v, want the record's five read at the window's end and 2 min", d)
	}
	type place struct {
		place, span string
		seconds     float64
	}
	want := map[string]place{
		"dispatch-worker-7c9d-x2b7q": {disturbedWindow, "", 312},
		"postgres-0":                 {"", "", 0},
		"listener-6b8f-k3p9z":        {disturbedBefore, "the step's setup, or before it", 600},
		"dispatch-5d9c-q8w2e":        {disturbedAfter, "", 60},
		"nats-1":                     {disturbedBefore, "the warm-up", 10},
	}
	for _, p := range d.Pods {
		if got := (place{p.Place, p.Span, p.Seconds}); got != want[p.Pod] {
			t.Errorf("%s is placed %+v, want %+v", p.Pod, got, want[p.Pod])
		}
	}
	section := disturbedPodsSection(t, dir)
	rows := []string{
		"| listener-6b8f-k3p9z | listener | gke-pool-a-2 | Evicted | The node was low on resource: memory. | 2026-12-01T11:50:00Z (status) | before the window, 600 s before its start, in the step's setup, or before it |",
		"| nats-1 | nats | unknown | TaintManagerEviction | Marking for deletion Pod dispatch-scratch/nats-1 | 2026-12-01T11:59:50Z (event) | before the window, 10 s before its start, in the warm-up |",
		"| dispatch-worker-7c9d-x2b7q | dispatch-worker | gke-pool-b-1 | Preempting | " + preempted + " | 2026-12-01T12:05:12Z (event) | in the window, at +312 s |",
		"| dispatch-5d9c-q8w2e | dispatch | gke-pool-b-1 | Preempting | " + preempted + " | 2026-12-01T12:31:00Z (event) | after the window, 60 s past its end |",
		"| postgres-0 | postgres | gke-pool-c-1 | Terminated | Pod was terminated in response to imminent node shutdown. | — | unplaced: the record gives it no time |",
	}
	last := -1
	for _, row := range rows {
		i := strings.Index(section, row)
		if i <= last {
			t.Errorf("the section lacks %q after the row before it, in time order:\n%s", row, section)
		}
		last = i
	}
	if !strings.Contains(section, "as the run's pods and their events read at 2026-12-01T12:32:00Z show") || strings.Contains(section, "unmeasured") {
		t.Errorf("the section does not say when the run's pods and events were read, or calls something unmeasured:\n%s", section)
	}

	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	without := in
	without.DisturbedPods = nil
	got, err := json.Marshal(runJudgeMeasures(in))
	if err != nil {
		t.Fatal(err)
	}
	if bare, err := json.Marshal(runJudgeMeasures(without)); err != nil || string(got) != string(bare) {
		t.Errorf("the disturbed pods change the run's measures (%v):\n%s\nwithout them:\n%s", err, got, bare)
	}
}

// TestDisturbedPodsBeforeTheWindowNameThePreWindowPhasesStep: with a pre-window phase, a loss
// before the window falls in the phase's step whose recorded end comes first after it: steps 0 to 2
// at their counts, step 3 at its last write, steps 4 to 6 at the window's start count, step 7 at
// loadgen run's start, then the warm-up.
func TestDisturbedPodsBeforeTheWindowNameThePreWindowPhasesStep(t *testing.T) {
	t.Parallel()
	ws := winStart
	spans := stepSpansBefore(metaFile{Start: ws.Add(-30 * time.Second)}, &reportPrewindow{
		Before: &backgroundFile{At: ws.Add(-100 * time.Minute)}, Drain: &backgroundFile{At: ws.Add(-80 * time.Minute)},
		Held: &backgroundFile{At: ws.Add(-78 * time.Minute)}, LastWrite: ws.Add(-18 * time.Minute),
	}, &backgroundFile{At: ws.Add(-5 * time.Minute)}, ws)
	for _, c := range []struct {
		before time.Duration
		span   string
	}{
		{120 * time.Minute, "pre-window phase step 0, or before it"},
		{90 * time.Minute, "pre-window phase step 1"},
		{79 * time.Minute, "pre-window phase step 2"},
		{30 * time.Minute, "pre-window phase step 3"},
		{10 * time.Minute, "pre-window phase steps 4 to 6"},
		{2 * time.Minute, "pre-window phase step 7"},
		{10 * time.Second, "the warm-up"},
	} {
		at := ws.Add(-c.before)
		p := placeDisturbance(disturbedPod{Pod: "dispatch-worker-7c9d-x2b7q", At: &at}, spans, ws, ws.Add(time.Hour))
		if p.Place != disturbedBefore || p.Span != c.span || p.Seconds != c.before.Seconds() {
			t.Errorf("a loss %s before the window is placed %s %q %g s, want before %q %g s", c.before, p.Place, p.Span, p.Seconds, c.span, c.before.Seconds())
		}
	}
}

// TestDisturbedPodsSayWhatTheRunCouldNotRead: a step with no disturbed-pods.json gives the section
// unmeasured, naming the file; a record whose events kubectl refused lists the pods' statuses and
// says a pod deleted outright is unmeasured, with the refusal; a record of none says none.
func TestDisturbedPodsSayWhatTheRunCouldNotRead(t *testing.T) {
	t.Parallel()
	missing := judgeInputFixture(t)
	if d := readAssembledInput(t, missing).DisturbedPods; d == nil || !strings.Contains(d.Unmeasured, disturbedPodsFileName) || len(d.Pods) != 0 {
		t.Errorf("a step without %s read the disturbed pods as %+v, want them unmeasured naming the file", disturbedPodsFileName, d)
	}
	if got := disturbedPodsSection(t, missing); !strings.HasPrefix(got, "\nUnmeasured: the step holds no "+disturbedPodsFileName) {
		t.Errorf("the section of a step without %s does not say it is unmeasured:\n%s", disturbedPodsFileName, got)
	}

	const refusal = `Error from server (Forbidden): events is forbidden: User "system:serviceaccount:dispatch-scratch:dispatch-scratch-runner" cannot list resource "events"`
	const unread = "A pod deleted outright, as a taint manager's eviction or a scheduler's preemption deletes it, is unmeasured: the namespace's pod events, which alone name it, were not read (" + refusal + ")."
	readAt := winStart.Add(40 * time.Minute)
	failedAt := winStart.Add(time.Minute)
	statuses := judgeInputFixture(t)
	writeJudgeStepJSON(t, statuses, disturbedPodsFileName, disturbedPodsRecord{ReadAt: readAt, EventsError: refusal, Pods: []disturbedPod{
		{Pod: "dispatch-worker-7c9d-x2b7q", Deployment: "dispatch-worker", Node: "gke-pool-b-1", Reason: "Preempting", Message: "Preempted in order to admit critical pod", At: &failedAt, From: "status"},
	}})
	got := disturbedPodsSection(t, statuses)
	for _, want := range []string{"as the run's pods read at 2026-12-01T12:40:00Z show", unread,
		"| dispatch-worker-7c9d-x2b7q | dispatch-worker | gke-pool-b-1 | Preempting | Preempted in order to admit critical pod | 2026-12-01T12:01:00Z (status) | in the window, at +60 s |"} {
		if !strings.Contains(got, want) {
			t.Errorf("the section of a record whose events were refused lacks %q:\n%s", want, got)
		}
	}

	none := judgeInputFixture(t)
	writeJudgeStepJSON(t, none, disturbedPodsFileName, disturbedPodsRecord{ReadAt: readAt, EventsError: refusal, Pods: []disturbedPod{}})
	if got, want := disturbedPodsSection(t, none), "\nNone: no pod of the run ended Failed or was preempted or evicted, as the run's pods read at 2026-12-01T12:40:00Z show. "+unread; !strings.HasPrefix(got, want) {
		t.Errorf("the section of an empty record whose events were refused is:\n%s\nwant it to begin:\n%s", got, want)
	}
	writeJudgeStepJSON(t, none, disturbedPodsFileName, disturbedPodsRecord{ReadAt: readAt, Pods: []disturbedPod{}})
	if got, want := disturbedPodsSection(t, none), "\nNone: no pod of the run ended Failed or was preempted or evicted, as the run's pods and their events read at 2026-12-01T12:40:00Z show.\n"; got != want {
		t.Errorf("the section of an empty record is %q, want %q", got, want)
	}
}
