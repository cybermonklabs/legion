package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func openDocsTestWriteExtract(t *testing.T, path string, lines []openDocsExtractLine, gz bool) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create %s: %v", path, err)
	}
	defer f.Close()
	var w io.Writer = f
	var gzw *gzip.Writer
	if gz {
		gzw = gzip.NewWriter(f)
		w = gzw
	}
	for _, l := range lines {
		b, err := json.Marshal(l)
		if err != nil {
			t.Fatalf("marshal line: %v", err)
		}
		if _, err := w.Write(append(b, '\n')); err != nil {
			t.Fatalf("write line: %v", err)
		}
	}
	if gzw != nil {
		if err := gzw.Close(); err != nil {
			t.Fatalf("close gzip: %v", err)
		}
	}
}

func openDocsTestWriteMemory(t *testing.T, path string, m openDocsMemoryExtract) {
	t.Helper()
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatalf("marshal memory extract: %v", err)
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestOpenDocsDayGivesThePeakAndTheDocumentsOpenAtIt(t *testing.T) {
	// Hand-built 2-hour day: 2026-11-30T04:00:00Z to 2026-11-30T06:00:00Z.
	// Hour 0 (04:00Z..05:00Z):
	//   - doc-a open [04:00:00Z, 04:01:00Z) on pod-a and pod-b (2 sockets, 1 doc, by_process 2).
	//   - doc-b open [04:00:10Z, 04:00:25Z) on pod-a; at reading 04:00:15Z: 2 docs (doc-a, doc-b), 3 sockets, by_process 3.
	//   - doc-c open [04:00:05.500Z, 04:00:12.000Z) on pod-b, between readings; at 04:00:10Z all 3 docs are open (instant_max = 3 at 04:00:10Z).
	// Hour 1 (05:00Z..06:00Z):
	//   - doc-d open [05:10:00Z, 05:10:30Z) on pod-a; highest reading in hour 1 is 1 (at 05:10:00Z and 05:10:15Z), so quietest_hour is 05:00:00Z with peak 1.
	dir := t.TempDir()
	linesPath := filepath.Join(dir, "lines.jsonl")
	memPath := filepath.Join(dir, "memory.json")
	outDir := filepath.Join(dir, "out")

	lines := []openDocsExtractLine{
		{Timestamp: "2026-11-30T04:01:00.1Z", Time: "2026-11-30T04:01:00Z", Pod: "dispatch-pod-a", Room: "doc-a", Status: 101, ElapsedMS: 60000},
		{Timestamp: "2026-11-30T04:01:00.2Z", Time: "2026-11-30T04:01:00Z", Pod: "dispatch-pod-b", Room: "doc-a", Status: 101, ElapsedMS: 60000},
		{Timestamp: "2026-11-30T04:00:25.1Z", Time: "2026-11-30T04:00:25Z", Pod: "dispatch-pod-a", Room: "doc-b", Status: 101, ElapsedMS: 15000},
		{Timestamp: "2026-11-30T04:00:12.1Z", Time: "2026-11-30T04:00:12Z", Pod: "dispatch-pod-b", Room: "doc-c", Status: 101, ElapsedMS: 6500},
		{Timestamp: "2026-11-30T05:10:30.1Z", Time: "2026-11-30T05:10:30Z", Pod: "dispatch-pod-a", Room: "doc-d", Status: 101, ElapsedMS: 30000},
	}
	openDocsTestWriteExtract(t, linesPath, lines, false)

	mem := openDocsMemoryExtract{
		Source: "test",
		Window: []string{"2026-11-30T04:00:00Z", "2026-11-30T06:00:00Z"},
		WorkingSet: []openDocsPodMemorySeries{{
			Pod: "dispatch-pod-a",
			Points: []openDocsMemoryPoint{
				{Time: openDocsTestMustTime(t, "2026-11-30T05:59:30Z"), Value: 1000},
				{Time: openDocsTestMustTime(t, "2026-11-30T04:00:30Z"), Value: 1000},
			},
		}},
		Limit: []openDocsPodMemorySeries{{
			Pod: "dispatch-pod-a",
			Points: []openDocsMemoryPoint{
				{Time: openDocsTestMustTime(t, "2026-11-30T05:59:28Z"), Value: 10000},
				{Time: openDocsTestMustTime(t, "2026-11-30T04:00:28Z"), Value: 10000},
			},
		}},
	}
	openDocsTestWriteMemory(t, memPath, mem)

	var stdout bytes.Buffer
	err := openDocsDayRunWith(context.Background(), []string{
		"-from", "2026-11-30T04:00:00Z",
		"-to", "2026-11-30T06:00:00Z",
		"-lines", linesPath,
		"-memory", memPath,
		"-out", outDir,
	}, openDocsDayDeps{stdout: &stdout, loggingPace: 0})
	if err != nil {
		t.Fatalf("open-docs-day: %v", err)
	}

	b, err := os.ReadFile(filepath.Join(outDir, "peak.json"))
	if err != nil {
		t.Fatalf("read peak.json: %v", err)
	}
	var peak openDocsDayPeak
	if err := json.Unmarshal(b, &peak); err != nil {
		t.Fatalf("decode peak.json: %v", err)
	}
	if peak.Documents != 2 {
		t.Errorf("peak.documents = %d, want 2", peak.Documents)
	}
	if peak.At != "2026-11-30T04:00:15Z" {
		t.Errorf("peak.at = %q, want 2026-11-30T04:00:15Z", peak.At)
	}
	if peak.Sockets != 3 {
		t.Errorf("peak.sockets = %d, want 3", peak.Sockets)
	}
	if peak.ByProcess.Count != 3 || peak.ByProcess.At != "2026-11-30T04:00:15Z" {
		t.Errorf("by_process = %+v, want {3, 2026-11-30T04:00:15Z}", peak.ByProcess)
	}
	if peak.InstantMax.Documents != 3 || peak.InstantMax.At != "2026-11-30T04:00:10Z" {
		t.Errorf("instant_max = %+v, want {3, 2026-11-30T04:00:10Z}", peak.InstantMax)
	}
	if peak.QuietestHour.From != "2026-11-30T05:00:00Z" || peak.QuietestHour.Peak != 1 {
		t.Errorf("quietest_hour = %+v, want {2026-11-30T05:00:00Z, 1}", peak.QuietestHour)
	}
	gotOpen := map[string]int{}
	for _, o := range peak.Open {
		gotOpen[o.Room] = o.Sockets
	}
	if len(gotOpen) != 2 || gotOpen["doc-a"] != 2 || gotOpen["doc-b"] != 1 {
		t.Errorf("open = %+v, want doc-a:2, doc-b:1", peak.Open)
	}
}

func TestOpenDocsDayWritesTheMixFile(t *testing.T) {
	artFixture, err := os.ReadFile(filepath.Join("testdata", "opendocs", "artifact-versions.json"))
	if err != nil {
		t.Fatalf("read artifact fixture: %v", err)
	}
	const fixtureID = "490fe638-da20-4710-bcf8-977d6062ada9"
	const wantToken = "test-bearer-secret"

	var gotAuth []string
	dispatchSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = append(gotAuth, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/artifacts/" + fixtureID:
			// Fixture has v3 at 2026-11-30T22:19:28Z (size 7846) and v4 at 2026-12-01T16:52:33Z (size 8233).
			_, _ = w.Write(artFixture)
		case "/api/v1/artifacts/doc-big":
			_, _ = w.Write([]byte(`{"id":"doc-big","versions":[{"number":1,"created_at":"2026-11-30T20:00:00Z","size":300000}]}`))
		case "/api/v1/artifacts/doc-zero":
			_, _ = w.Write([]byte(`{"id":"doc-zero","versions":[{"number":1,"created_at":"2026-11-30T20:00:00Z","size":0}]}`))
		case "/api/v1/artifacts/doc-future":
			_, _ = w.Write([]byte(`{"id":"doc-future","versions":[{"number":1,"created_at":"2026-12-01T00:00:00Z","size":100}]}`))
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer dispatchSrv.Close()

	dir := t.TempDir()
	linesPath := filepath.Join(dir, "lines.jsonl")
	memPath := filepath.Join(dir, "memory.json")
	tokPath := filepath.Join(dir, "token")
	mixPath := filepath.Join(dir, "mix.json")
	outDir := filepath.Join(dir, "out")

	if err := os.WriteFile(tokPath, []byte(wantToken+"\n"), 0o600); err != nil {
		t.Fatalf("write token: %v", err)
	}

	// Peak at 2026-11-30T23:13:45Z: 3 documents open (fixtureID: 1 socket, doc-big: 2 sockets, doc-zero: 7 sockets).
	lines := []openDocsExtractLine{
		{Timestamp: "2026-11-30T23:14:00Z", Time: "2026-11-30T23:14:00Z", Pod: "dispatch-pod-a", Room: fixtureID, Status: 101, ElapsedMS: 30000},
		{Timestamp: "2026-11-30T23:14:00Z", Time: "2026-11-30T23:14:00Z", Pod: "dispatch-pod-a", Room: "doc-big", Status: 101, ElapsedMS: 30000},
		{Timestamp: "2026-11-30T23:14:01Z", Time: "2026-11-30T23:14:01Z", Pod: "dispatch-pod-b", Room: "doc-big", Status: 101, ElapsedMS: 31000},
	}
	for i := range 7 {
		lines = append(lines, openDocsExtractLine{
			Timestamp: time.Date(2026, 11, 30, 23, 14, i, 0, time.UTC).Format(time.RFC3339),
			Time:      time.Date(2026, 11, 30, 23, 14, i, 0, time.UTC).Format(time.RFC3339),
			Pod:       "dispatch-pod-a",
			Room:      "doc-zero",
			Status:    101,
			ElapsedMS: 30000 + int64(i)*1000,
		})
	}
	openDocsTestWriteExtract(t, linesPath, lines, false)
	openDocsTestWriteMemory(t, memPath, openDocsMemoryExtract{
		WorkingSet: []openDocsPodMemorySeries{{
			Pod:    "dispatch-pod-a",
			Points: []openDocsMemoryPoint{{Time: openDocsTestMustTime(t, "2026-11-30T23:14:30Z"), Value: 1000}},
		}},
		Limit: []openDocsPodMemorySeries{{
			Pod:    "dispatch-pod-a",
			Points: []openDocsMemoryPoint{{Time: openDocsTestMustTime(t, "2026-11-30T23:14:28Z"), Value: 10000}},
		}},
	})

	const readingLink = "dispatch://EXAMPLE-1/artifact/open-documents-md"
	var stdout bytes.Buffer
	err = openDocsDayRunWith(context.Background(), []string{
		"-from", "2026-11-30T23:13:00Z",
		"-to", "2026-11-30T23:15:00Z",
		"-lines", linesPath,
		"-memory", memPath,
		"-dispatch-url", dispatchSrv.URL,
		"-token-file", tokPath,
		"-mix-out", mixPath,
		"-reading-link", readingLink,
		"-out", outDir,
	}, openDocsDayDeps{stdout: &stdout, loggingPace: 0})
	if err != nil {
		t.Fatalf("open-docs-day with mix: %v", err)
	}
	if strings.Contains(stdout.String(), wantToken) {
		t.Errorf("stdout leaked bearer token")
	}
	if len(gotAuth) != 3 {
		t.Fatalf("dispatch requests = %d, want 3", len(gotAuth))
	}
	for _, a := range gotAuth {
		if a != "Bearer "+wantToken {
			t.Errorf("Authorization = %q, want Bearer %s", a, wantToken)
		}
	}

	mix, err := openDocsReadMix(mixPath)
	if err != nil {
		t.Fatalf("read mix: %v", err)
	}
	if mix.Reading != readingLink {
		t.Errorf("reading = %q, want %q", mix.Reading, readingLink)
	}
	if mix.ReadingsS != 15 {
		t.Errorf("readings_s = %d, want 15", mix.ReadingsS)
	}
	if mix.Peak.Documents != 3 || mix.Peak.Sockets != 10 {
		t.Errorf("peak = %+v, want 3 docs, 10 sockets", mix.Peak)
	}
	// Rows sorted largest first: 300000 (2), 7846 (1) [v3 not v4!], 0 (7).
	wantRows := []openDocsMixRow{
		{Bytes: 300000, Sockets: 2},
		{Bytes: 7846, Sockets: 1},
		{Bytes: 0, Sockets: 7},
	}
	if len(mix.Rows) != len(wantRows) {
		t.Fatalf("rows = %+v, want %+v", mix.Rows, wantRows)
	}
	for i, w := range wantRows {
		if mix.Rows[i] != w {
			t.Errorf("row[%d] = %+v, want %+v", i, mix.Rows[i], w)
		}
	}

	sizeSum := 0.0
	sockSum := 0.0
	for _, b := range mix.Bands {
		switch b.By {
		case "size":
			sizeSum += b.Share
			if b.Sockets == nil {
				t.Errorf("size band %q missing sockets field", b.Label)
			}
		case "sockets":
			sockSum += b.Share
			if b.Sockets != nil {
				t.Errorf("socket band %q unexpectedly has sockets field", b.Label)
			}
		}
	}
	if math.Abs(sizeSum-100.0) > 1e-9 {
		t.Errorf("size band shares sum = %.4f, want 100.0", sizeSum)
	}
	if math.Abs(sockSum-100.0) > 1e-9 {
		t.Errorf("socket band shares sum = %.4f, want 100.0", sockSum)
	}

	// Raw JSON must not HTML-escape >= or <project> and must end with a newline.
	rawMix, err := os.ReadFile(mixPath)
	if err != nil {
		t.Fatalf("read raw mix: %v", err)
	}
	if !bytes.HasSuffix(rawMix, []byte("\n")) {
		t.Errorf("mix file missing trailing newline")
	}
	if strings.Contains(string(rawMix), `\u003c`) || strings.Contains(string(rawMix), `\u003e`) {
		t.Errorf("mix file contains HTML-escaped angle brackets")
	}

	// A document with no version at or before peak is an error naming it.
	badLinesPath := filepath.Join(dir, "bad-lines.jsonl")
	openDocsTestWriteExtract(t, badLinesPath, []openDocsExtractLine{
		{Timestamp: "2026-11-30T23:14:00Z", Time: "2026-11-30T23:14:00Z", Pod: "dispatch-pod-a", Room: "doc-future", Status: 101, ElapsedMS: 30000},
	}, false)
	err = openDocsDayRunWith(context.Background(), []string{
		"-from", "2026-11-30T23:13:00Z",
		"-to", "2026-11-30T23:15:00Z",
		"-lines", badLinesPath,
		"-memory", memPath,
		"-dispatch-url", dispatchSrv.URL,
		"-token-file", tokPath,
		"-mix-out", filepath.Join(dir, "bad-mix.json"),
		"-out", filepath.Join(dir, "bad-out"),
	}, openDocsDayDeps{stdout: &stdout, loggingPace: 0})
	if err == nil || !strings.Contains(err.Error(), "doc-future") {
		t.Errorf("expected error naming doc-future, got %v", err)
	}
}

func TestOpenDocsDayReadsTheKeptCopies(t *testing.T) {
	dir := t.TempDir()
	linesPath := filepath.Join(dir, "kept-lines.jsonl.gz")
	memPath := filepath.Join(dir, "kept-memory.json")
	outDir := filepath.Join(dir, "out")

	// Extract lines without caller (matching the kept copy shape).
	openDocsTestWriteExtract(t, linesPath, []openDocsExtractLine{
		{Timestamp: "2026-11-30T04:01:00Z", Time: "2026-11-30T04:01:00Z", Pod: "dispatch-pod-a", Room: "doc-1", Status: 101, ElapsedMS: 45000},
		{Timestamp: "2026-11-30T04:01:00Z", Time: "2026-11-30T04:01:00Z", Pod: "dispatch-pod-a", Room: "doc-2", Status: 101, ElapsedMS: 45000},
	}, true)
	// Memory extract without restart_count (matching the kept copy shape).
	openDocsTestWriteMemory(t, memPath, openDocsMemoryExtract{
		Source: "test extract",
		Window: []string{"2026-11-30T04:00:00Z", "2026-11-30T04:05:00Z"},
		Metrics: map[string]string{
			"working_set": openDocsMetricUsedBytes + " memory_type=non-evictable",
			"limit":       openDocsMetricLimitBytes,
		},
		WorkingSet: []openDocsPodMemorySeries{{
			Pod: "dispatch-pod-a",
			Points: []openDocsMemoryPoint{
				{Time: openDocsTestMustTime(t, "2026-11-30T04:04:30Z"), Value: 100000},
				{Time: openDocsTestMustTime(t, "2026-11-30T04:03:30Z"), Value: 120000},
			},
		}},
		Limit: []openDocsPodMemorySeries{{
			Pod: "dispatch-pod-a",
			Points: []openDocsMemoryPoint{
				{Time: openDocsTestMustTime(t, "2026-11-30T04:04:28Z"), Value: 1000000},
				{Time: openDocsTestMustTime(t, "2026-11-30T04:03:28Z"), Value: 1000000},
			},
		}},
	})

	// No -project and no -api: must succeed with no Google call.
	var stdout bytes.Buffer
	err := openDocsDayRunWith(context.Background(), []string{
		"-from", "2026-11-30T04:00:00Z",
		"-to", "2026-11-30T04:05:00Z",
		"-lines", linesPath,
		"-memory", memPath,
		"-out", outDir,
	}, openDocsDayDeps{stdout: &stdout, loggingPace: 0})
	if err != nil {
		t.Fatalf("open-docs-day kept copies: %v", err)
	}

	s, err := openDocsReadSeries(filepath.Join(outDir, "series.json"))
	if err != nil {
		t.Fatalf("read series: %v", err)
	}
	if s.Target != 2 {
		t.Errorf("target = %d, want 2", s.Target)
	}
	if len(s.Processes) != 1 || s.Processes[0].Ended != openDocsEndedRunning {
		t.Errorf("processes = %+v, want 1 running pod", s.Processes)
	}
}

// TestOpenDocsDayReadsTheWindowOfAKeptMemoryExtract: open-docs-day reads each pod's memory from
// -from to -to (README.md, "loadgen open-docs-day"), from Cloud Monitoring or from a kept extract
// alike. A 30-minute extract (04:00Z to 04:30Z) judged over 04:15Z to 04:25Z: dispatch-pod-old,
// whose points end at 04:09Z, is no process of that window, and dispatch-pod-live's restart_count,
// which rises at 04:28Z, after -to, is no restart in it. So the window's series holds
// dispatch-pod-live alone, running, and the judge passes it.
func TestOpenDocsDayReadsTheWindowOfAKeptMemoryExtract(t *testing.T) {
	dir := t.TempDir()
	linesPath := filepath.Join(dir, "kept-lines.jsonl")
	memPath := filepath.Join(dir, "kept-memory.json")
	outDir := filepath.Join(dir, "out")
	openDocsTestWriteExtract(t, linesPath, []openDocsExtractLine{
		{Timestamp: "2026-11-30T04:26:00Z", Time: "2026-11-30T04:26:00Z", Pod: "dispatch-pod-live", Room: "doc-1", Status: 101, ElapsedMS: 720000},
	}, false)
	minute := func(m int, v int64) openDocsMemoryPoint {
		return openDocsMemoryPoint{Time: openDocsTestMustTime(t, "2026-11-30T04:00:00Z").Add(time.Duration(m) * time.Minute), Value: v}
	}
	points := func(from, to int, v func(m int) int64) []openDocsMemoryPoint {
		var out []openDocsMemoryPoint
		for m := to; m >= from; m-- { // newest first, as Cloud Monitoring gives them
			out = append(out, minute(m, v(m)))
		}
		return out
	}
	ws := func(int) int64 { return 100000 }
	limit := func(int) int64 { return 1000000 }
	restarts := func(m int) int64 {
		if m >= 28 {
			return 1
		}
		return 0
	}
	openDocsTestWriteMemory(t, memPath, openDocsMemoryExtract{
		Source: "test extract",
		Window: []string{"2026-11-30T04:00:00Z", "2026-11-30T04:30:00Z"},
		Metrics: map[string]string{
			"working_set": openDocsMetricUsedBytes + " memory_type=non-evictable",
			"limit":       openDocsMetricLimitBytes,
		},
		WorkingSet: []openDocsPodMemorySeries{
			{Pod: "dispatch-pod-old", Points: points(1, 9, ws)},
			{Pod: "dispatch-pod-live", Points: points(1, 30, ws)},
		},
		Limit: []openDocsPodMemorySeries{
			{Pod: "dispatch-pod-old", Points: points(1, 9, limit)},
			{Pod: "dispatch-pod-live", Points: points(1, 30, limit)},
		},
		RestartCount: []openDocsPodMemorySeries{
			{Pod: "dispatch-pod-old", Points: points(1, 9, func(int) int64 { return 0 })},
			{Pod: "dispatch-pod-live", Points: points(1, 30, restarts)},
		},
	})
	var stdout bytes.Buffer
	if err := openDocsDayRunWith(context.Background(), []string{
		"-from", "2026-11-30T04:15:00Z", "-to", "2026-11-30T04:25:00Z", "-lines", linesPath, "-memory", memPath, "-out", outDir,
	}, openDocsDayDeps{stdout: &stdout}); err != nil {
		t.Fatalf("open-docs-day: %v", err)
	}
	seriesPath := filepath.Join(outDir, "series.json")
	s, err := openDocsReadSeries(seriesPath)
	if err != nil {
		t.Fatalf("read series: %v", err)
	}
	var got []string
	for _, p := range s.Processes {
		got = append(got, p.Name+" "+p.Ended)
	}
	if want := []string{"dispatch-pod-live running"}; strings.Join(got, ", ") != strings.Join(want, ", ") {
		t.Errorf("processes %q, want %q", got, want)
	}
	openDocsJudgeTestJudgeFile(seriesPath).passed(t)
}

func TestOpenDocsDayWritesTheDayForm(t *testing.T) {
	dir := t.TempDir()
	linesPath := filepath.Join(dir, "lines.jsonl")
	memPath := filepath.Join(dir, "memory.json")
	outDir := filepath.Join(dir, "out")

	openDocsTestWriteExtract(t, linesPath, []openDocsExtractLine{
		{Timestamp: "2026-11-30T04:01:00Z", Time: "2026-11-30T04:01:00Z", Pod: "dispatch-pod-a", Room: "doc-1", Status: 101, ElapsedMS: 45000},
	}, false)
	openDocsTestWriteMemory(t, memPath, openDocsMemoryExtract{
		WorkingSet: []openDocsPodMemorySeries{{
			Pod: "dispatch-pod-a",
			Points: []openDocsMemoryPoint{
				{Time: openDocsTestMustTime(t, "2026-11-30T04:01:30Z"), Value: 5000},
				{Time: openDocsTestMustTime(t, "2026-11-30T04:00:30Z"), Value: 4000},
			},
		}},
		Limit: []openDocsPodMemorySeries{{
			Pod: "dispatch-pod-a",
			Points: []openDocsMemoryPoint{
				{Time: openDocsTestMustTime(t, "2026-11-30T04:01:28Z"), Value: 50000},
				{Time: openDocsTestMustTime(t, "2026-11-30T04:00:28Z"), Value: 50000},
			},
		}},
	})

	var stdout bytes.Buffer
	if err := openDocsDayRunWith(context.Background(), []string{
		"-from", "2026-11-30T04:00:00Z",
		"-to", "2026-11-30T04:02:00Z",
		"-lines", linesPath,
		"-memory", memPath,
		"-out", outDir,
	}, openDocsDayDeps{stdout: &stdout, loggingPace: 0}); err != nil {
		t.Fatalf("open-docs-day: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(outDir, "series.json"))
	if err != nil {
		t.Fatalf("read raw series.json: %v", err)
	}
	var rawObj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rawObj); err != nil {
		t.Fatalf("unmarshal raw series.json: %v", err)
	}
	if string(rawObj["drive"]) != "null" {
		t.Errorf("drive = %s, want null", string(rawObj["drive"]))
	}

	s, err := openDocsReadSeries(filepath.Join(outDir, "series.json"))
	if err != nil {
		t.Fatalf("read series: %v", err)
	}
	if s.Schema != 1 {
		t.Errorf("schema = %d, want 1", s.Schema)
	}
	if s.Kind != "day" {
		t.Errorf("kind = %q, want day", s.Kind)
	}
	if s.CadenceS.Memory != 60 || s.CadenceS.Documents != 15 {
		t.Errorf("cadence_s = %+v, want {60, 15}", s.CadenceS)
	}
	if s.Target != 1 {
		t.Errorf("target = %d, want 1", s.Target)
	}
	if s.Measured.From != "2026-11-30T04:00:15Z" || s.Measured.To != "2026-11-30T04:00:15Z" {
		t.Errorf("measured = %+v, want peak reading 2026-11-30T04:00:15Z", s.Measured)
	}
	if len(s.Documents) != 8 {
		t.Fatalf("documents readings = %d, want 8", len(s.Documents))
	}
	for i, d := range s.Documents {
		if d.Drive != nil {
			t.Errorf("documents[%d].drive = %v, want nil", i, *d.Drive)
		}
	}
	if len(s.Processes) != 1 || len(s.Processes[0].Readings) != 2 {
		t.Fatalf("processes = %+v, want 1 process with 2 readings", s.Processes)
	}
	if s.Processes[0].Readings[0].LimitText != "" {
		t.Errorf("unexpected limit_text %q", s.Processes[0].Readings[0].LimitText)
	}
}

func TestOpenDocsDayWritesAMemoryExtractItReadsBack(t *testing.T) {
	usedRaw, err := os.ReadFile(filepath.Join("testdata", "opendocs", "monitoring-used-bytes.json"))
	if err != nil {
		t.Fatalf("read used_bytes: %v", err)
	}
	limitRaw, err := os.ReadFile(filepath.Join("testdata", "opendocs", "monitoring-limit-bytes.json"))
	if err != nil {
		t.Fatalf("read limit_bytes: %v", err)
	}
	restartRaw, err := os.ReadFile(filepath.Join("testdata", "opendocs", "monitoring-restart-count.json"))
	if err != nil {
		t.Fatalf("read restart_count: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f := r.URL.Query().Get("filter")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(f, "used_bytes"):
			_, _ = w.Write(usedRaw)
		case strings.Contains(f, "limit_bytes"):
			_, _ = w.Write(limitRaw)
		case strings.Contains(f, "restart_count"):
			_, _ = w.Write(restartRaw)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	linesPath := filepath.Join(dir, "lines.jsonl")
	memOutPath := filepath.Join(dir, "memory-extract.json")
	out1 := filepath.Join(dir, "out1")
	out2 := filepath.Join(dir, "out2")

	openDocsTestWriteExtract(t, linesPath, []openDocsExtractLine{
		{Timestamp: "2026-11-30T15:40:00Z", Time: "2026-11-30T15:40:00Z", Pod: "dispatch-pod-d", Room: "doc-1", Status: 101, ElapsedMS: 30000},
	}, false)

	var stdout bytes.Buffer
	if err := openDocsDayRunWith(context.Background(), []string{
		"-project", "example-project",
		"-from", "2026-11-30T15:38:00Z",
		"-to", "2026-11-30T15:48:00Z",
		"-api", srv.URL,
		"-lines", linesPath,
		"-memory-out", memOutPath,
		"-out", out1,
	}, openDocsDayDeps{stdout: &stdout, loggingPace: 0}); err != nil {
		t.Fatalf("run 1 (monitoring + -memory-out): %v", err)
	}

	if err := openDocsDayRunWith(context.Background(), []string{
		"-from", "2026-11-30T15:38:00Z",
		"-to", "2026-11-30T15:48:00Z",
		"-lines", linesPath,
		"-memory", memOutPath,
		"-out", out2,
	}, openDocsDayDeps{stdout: &stdout, loggingPace: 0}); err != nil {
		t.Fatalf("run 2 (-memory readback): %v", err)
	}

	s1, err := openDocsReadSeries(filepath.Join(out1, "series.json"))
	if err != nil {
		t.Fatalf("read series 1: %v", err)
	}
	s2, err := openDocsReadSeries(filepath.Join(out2, "series.json"))
	if err != nil {
		t.Fatalf("read series 2: %v", err)
	}

	if len(s1.Processes) == 0 {
		t.Fatal("expected non-empty processes from monitoring fixture")
	}
	b1, _ := json.Marshal(s1.Processes)
	b2, _ := json.Marshal(s2.Processes)
	if !bytes.Equal(b1, b2) {
		t.Fatalf("processes mismatch after -memory-out / -memory round-trip:\nrun1: %s\nrun2: %s", b1, b2)
	}
}

// TestOpenDocsDayRefusesASpanOfPartOfACadence: a day's readings run each 15 s from -from to one
// cadence before -to, which the judge takes for the day's end, so open-docs-day refuses, before it
// reads anything, a span from -from to -to that is not a whole number of 15 s cadences, naming the
// span; a span of whole cadences is not refused for its length.
func TestOpenDocsDayRefusesASpanOfPartOfACadence(t *testing.T) {
	for _, c := range []struct {
		to, span string
	}{
		{"2026-11-30T05:00:10Z", "1h0m10s"},
		{"2026-11-30T04:00:00.5Z", "500ms"},
	} {
		err := openDocsDayRunWith(context.Background(), []string{
			"-from", "2026-11-30T04:00:00Z", "-to", c.to, "-lines", filepath.Join(t.TempDir(), "absent.jsonl"), "-out", t.TempDir(),
		}, openDocsDayDeps{stdout: &bytes.Buffer{}})
		if err == nil || !strings.Contains(err.Error(), " is "+c.span+", which is not a whole number of the 15s cadence") {
			t.Errorf("-to %s: error %v, want a refusal naming the span %s and the 15s cadence", c.to, err, c.span)
		}
	}
	// A whole number of cadences passes the span's check and goes on to read -lines, which is absent.
	err := openDocsDayRunWith(context.Background(), []string{
		"-from", "2026-11-30T04:00:00Z", "-to", "2026-11-30T05:00:15Z", "-lines", filepath.Join(t.TempDir(), "absent.jsonl"), "-out", t.TempDir(),
	}, openDocsDayDeps{stdout: &bytes.Buffer{}})
	if err == nil || strings.Contains(err.Error(), "cadence") {
		t.Errorf("-to 05:00:15: error %v, want the read of the absent -lines file to fail, not the span", err)
	}
}
