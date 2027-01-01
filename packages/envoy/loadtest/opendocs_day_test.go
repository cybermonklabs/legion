package main

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func openDocsTestWriteExtract(t *testing.T, path string, lines []openDocsExtractLine) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create %s: %v", path, err)
	}
	defer f.Close()
	for _, l := range lines {
		b, err := json.Marshal(l)
		if err != nil {
			t.Fatalf("marshal line: %v", err)
		}
		if _, err := f.Write(append(b, '\n')); err != nil {
			t.Fatalf("write line: %v", err)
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

func TestOpenDocsDayWritesTheMixFile(t *testing.T) {
	artFile, err := os.ReadFile(filepath.Join("testdata", "opendocs", "artifact-versions.json"))
	if err != nil {
		t.Fatalf("read artifact fixture: %v", err)
	}
	var artFixture struct {
		Versions []map[string]any `json:"versions"`
	}
	if err := json.Unmarshal(artFile, &artFixture); err != nil {
		t.Fatalf("decode artifact fixture: %v", err)
	}
	const fixtureID = "490fe638-da20-4710-bcf8-977d6062ada9"
	const wantToken = "test-bearer-secret"

	var gotAuth []string
	dispatchSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = append(gotAuth, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		versions := func(rows ...map[string]any) {
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			_ = json.NewEncoder(w).Encode(map[string]any{"items": rows[min(offset, len(rows)):min(offset+limit, len(rows))], "total": len(rows)})
		}
		switch r.URL.Path {
		case "/api/v2/artifacts/" + fixtureID + "/versions":
			versions(artFixture.Versions...)
		case "/api/v2/artifacts/doc-big/versions":
			later := make([]map[string]any, 230)
			for i := range later {
				later[i] = map[string]any{"number": len(later) + 1 - i, "created_at": "2026-12-01T00:00:00Z", "size": 1}
			}
			versions(append(later, map[string]any{"number": 1, "created_at": "2026-11-30T20:00:00Z", "size": 300000})...)
		case "/api/v2/artifacts/doc-zero/versions":
			versions(map[string]any{"number": 1, "created_at": "2026-11-30T20:00:00Z", "size": 0})
		case "/api/v2/artifacts/doc-future/versions":
			versions(map[string]any{"number": 1, "created_at": "2026-12-01T00:00:00Z", "size": 100})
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
	openDocsTestWriteExtract(t, linesPath, lines)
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
	if len(gotAuth) != 4 {
		t.Fatalf("dispatch requests = %d, want 4, two of them for the document of 231 versions", len(gotAuth))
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

	badLinesPath := filepath.Join(dir, "bad-lines.jsonl")
	openDocsTestWriteExtract(t, badLinesPath, []openDocsExtractLine{
		{Timestamp: "2026-11-30T23:14:00Z", Time: "2026-11-30T23:14:00Z", Pod: "dispatch-pod-a", Room: "doc-future", Status: 101, ElapsedMS: 30000},
	})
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
