package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOpenDocsDayReadsTheCapturedMonitoringSeries(t *testing.T) {
	usedRaw, err := os.ReadFile(filepath.Join("testdata", "opendocs", "monitoring-used-bytes.json"))
	if err != nil {
		t.Fatalf("read used_bytes fixture: %v", err)
	}
	limitRaw, err := os.ReadFile(filepath.Join("testdata", "opendocs", "monitoring-limit-bytes.json"))
	if err != nil {
		t.Fatalf("read limit_bytes fixture: %v", err)
	}
	restartRaw, err := os.ReadFile(filepath.Join("testdata", "opendocs", "monitoring-restart-count.json"))
	if err != nil {
		t.Fatalf("read restart_count fixture: %v", err)
	}
	pagedRaw, err := os.ReadFile(filepath.Join("testdata", "opendocs", "monitoring-used-bytes-paged.json"))
	if err != nil {
		t.Fatalf("read paged used_bytes fixture: %v", err)
	}
	var usedPages []struct {
		TimeSeries    json.RawMessage `json:"timeSeries"`
		NextPageToken string          `json:"nextPageToken"`
		Unit          string          `json:"unit"`
	}
	if err := json.Unmarshal(pagedRaw, &usedPages); err != nil {
		t.Fatalf("decode paged fixture: %v", err)
	}

	serveSeries := func(paged bool) *httptest.Server {
		pageIdx := 0
		wantToken := ""
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v3/projects/example-project/timeSeries" {
				t.Errorf("unexpected path %s", r.URL.Path)
				http.Error(w, "not found", http.StatusNotFound)
				return
			}
			if r.Header.Get("Authorization") != "" {
				t.Errorf("expected no Authorization header when -api is set")
			}
			filter := r.URL.Query().Get("filter")
			w.Header().Set("Content-Type", "application/json")
			switch {
			case strings.Contains(filter, "memory/used_bytes"):
				if !paged {
					_, _ = w.Write(usedRaw)
					return
				}
				gotToken := r.URL.Query().Get("pageToken")
				if gotToken != wantToken {
					t.Errorf("pageToken = %q, want %q", gotToken, wantToken)
					http.Error(w, "bad token", http.StatusBadRequest)
					return
				}
				p := usedPages[pageIdx]
				pageIdx++
				wantToken = p.NextPageToken
				_ = json.NewEncoder(w).Encode(p)
			case strings.Contains(filter, "memory/limit_bytes"):
				_, _ = w.Write(limitRaw)
			case strings.Contains(filter, "restart_count"):
				_, _ = w.Write(restartRaw)
			default:
				t.Errorf("unexpected filter %q", filter)
				http.Error(w, "bad filter", http.StatusBadRequest)
			}
		}))
	}

	from := openDocsTestMustTime(t, "2026-11-30T15:38:00Z")
	to := openDocsTestMustTime(t, "2026-11-30T15:48:00Z")

	unpagedSrv := serveSeries(false)
	defer unpagedSrv.Close()
	pagedSrv := serveSeries(true)
	defer pagedSrv.Close()

	unpagedClient := &openDocsMonitoringClient{API: unpagedSrv.URL}
	pagedClient := &openDocsMonitoringClient{API: pagedSrv.URL}

	params := openDocsMonitoringReadParams{
		Project:   "example-project",
		Namespace: "dispatch",
		Container: "envoy-dispatch",
		From:      from,
		To:        to,
	}
	unpaged, err := unpagedClient.read(context.Background(), params)
	if err != nil {
		t.Fatalf("read unpaged: %v", err)
	}
	paged, err := pagedClient.read(context.Background(), params)
	if err != nil {
		t.Fatalf("read paged: %v", err)
	}

	if len(unpaged.WorkingSet) != 4 || len(unpaged.Limit) != 4 || len(unpaged.RestartCount) != 4 {
		t.Fatalf("series pod counts: ws=%d limit=%d restart=%d, want 4 each",
			len(unpaged.WorkingSet), len(unpaged.Limit), len(unpaged.RestartCount))
	}
	if len(paged.WorkingSet) != len(unpaged.WorkingSet) {
		t.Fatalf("paged ws pods = %d, unpaged = %d", len(paged.WorkingSet), len(unpaged.WorkingSet))
	}
	for i := range unpaged.WorkingSet {
		u := unpaged.WorkingSet[i]
		p := paged.WorkingSet[i]
		if u.Pod != p.Pod {
			t.Fatalf("pod[%d]: paged=%s unpaged=%s", i, p.Pod, u.Pod)
		}
		if len(u.Points) != len(p.Points) {
			t.Fatalf("pod %s points: paged=%d unpaged=%d", u.Pod, len(p.Points), len(u.Points))
		}
		for j := range u.Points {
			if !u.Points[j].Time.Equal(p.Points[j].Time) || u.Points[j].Value != p.Points[j].Value {
				t.Errorf("pod %s point[%d]: paged=%+v unpaged=%+v", u.Pod, j, p.Points[j], u.Points[j])
			}
		}
	}
}

func TestOpenDocsDayMarksEachPodsEnd(t *testing.T) {
	from := openDocsTestMustTime(t, "2026-11-30T04:00:00Z")
	to := openDocsTestMustTime(t, "2026-11-30T04:10:00Z")
	const lim = int64(22548578304)

	extract := openDocsMemoryExtract{
		WorkingSet: []openDocsPodMemorySeries{
			{
				Pod: "dispatch-pod-restarted",
				Points: []openDocsMemoryPoint{
					{Time: openDocsTestMustTime(t, "2026-11-30T04:09:30Z"), Value: 500},
					{Time: openDocsTestMustTime(t, "2026-11-30T04:08:30Z"), Value: 400},
				},
			},
			{
				Pod: "dispatch-pod-rollout",
				Points: []openDocsMemoryPoint{
					{Time: openDocsTestMustTime(t, "2026-11-30T04:05:30Z"), Value: 500},
					{Time: openDocsTestMustTime(t, "2026-11-30T04:04:30Z"), Value: 400},
				},
			},
			{
				Pod: "dispatch-pod-running",
				Points: []openDocsMemoryPoint{
					{Time: openDocsTestMustTime(t, "2026-11-30T04:09:20Z"), Value: 500},
					{Time: openDocsTestMustTime(t, "2026-11-30T04:08:20Z"), Value: 400},
				},
			},
			{
				Pod: "dispatch-pod-steady-nonzero-restart",
				Points: []openDocsMemoryPoint{
					{Time: openDocsTestMustTime(t, "2026-11-30T04:09:10Z"), Value: 500},
					{Time: openDocsTestMustTime(t, "2026-11-30T04:08:10Z"), Value: 400},
				},
			},
		},
		Limit: []openDocsPodMemorySeries{
			{Pod: "dispatch-pod-restarted", Points: []openDocsMemoryPoint{
				{Time: openDocsTestMustTime(t, "2026-11-30T04:09:28Z"), Value: lim},
				{Time: openDocsTestMustTime(t, "2026-11-30T04:08:28Z"), Value: lim},
			}},
			{Pod: "dispatch-pod-rollout", Points: []openDocsMemoryPoint{
				{Time: openDocsTestMustTime(t, "2026-11-30T04:05:28Z"), Value: lim},
				{Time: openDocsTestMustTime(t, "2026-11-30T04:04:28Z"), Value: lim},
			}},
			{Pod: "dispatch-pod-running", Points: []openDocsMemoryPoint{
				{Time: openDocsTestMustTime(t, "2026-11-30T04:09:18Z"), Value: lim},
				{Time: openDocsTestMustTime(t, "2026-11-30T04:08:18Z"), Value: lim},
			}},
			{Pod: "dispatch-pod-steady-nonzero-restart", Points: []openDocsMemoryPoint{
				{Time: openDocsTestMustTime(t, "2026-11-30T04:09:08Z"), Value: lim},
				{Time: openDocsTestMustTime(t, "2026-11-30T04:08:08Z"), Value: lim},
			}},
		},
		RestartCount: []openDocsPodMemorySeries{
			{
				Pod: "dispatch-pod-restarted",
				// Newest first: rose from 0 to 1 inside the day.
				Points: []openDocsMemoryPoint{
					{Time: openDocsTestMustTime(t, "2026-11-30T04:09:28Z"), Value: 1},
					{Time: openDocsTestMustTime(t, "2026-11-30T04:08:28Z"), Value: 0},
				},
			},
			{
				Pod: "dispatch-pod-rollout",
				Points: []openDocsMemoryPoint{
					{Time: openDocsTestMustTime(t, "2026-11-30T04:05:28Z"), Value: 0},
					{Time: openDocsTestMustTime(t, "2026-11-30T04:04:28Z"), Value: 0},
				},
			},
			{
				Pod: "dispatch-pod-running",
				Points: []openDocsMemoryPoint{
					{Time: openDocsTestMustTime(t, "2026-11-30T04:09:18Z"), Value: 0},
					{Time: openDocsTestMustTime(t, "2026-11-30T04:08:18Z"), Value: 0},
				},
			},
			{
				Pod: "dispatch-pod-steady-nonzero-restart",
				// Stayed at 2 across the day; did not rise inside the day.
				Points: []openDocsMemoryPoint{
					{Time: openDocsTestMustTime(t, "2026-11-30T04:09:08Z"), Value: 2},
					{Time: openDocsTestMustTime(t, "2026-11-30T04:08:08Z"), Value: 2},
				},
			},
		},
	}

	procs := openDocsBuildDayProcesses(extract, from, to, 60*time.Second)
	got := map[string]string{}
	for _, p := range procs {
		got[p.Name] = p.Ended
	}
	want := map[string]string{
		"dispatch-pod-restarted":              openDocsEndedRestart,
		"dispatch-pod-rollout":                openDocsEndedRollout,
		"dispatch-pod-running":                openDocsEndedRunning,
		"dispatch-pod-steady-nonzero-restart": openDocsEndedRunning,
	}
	for pod, w := range want {
		if got[pod] != w {
			t.Errorf("pod %s ended = %q, want %q", pod, got[pod], w)
		}
	}
}

func TestOpenDocsDayKeepsEachPodsLife(t *testing.T) {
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

	from := openDocsTestMustTime(t, "2026-11-30T15:38:00Z")
	to := openDocsTestMustTime(t, "2026-11-30T15:48:00Z")
	extract, err := (&openDocsMonitoringClient{API: srv.URL}).read(context.Background(), openDocsMonitoringReadParams{
		Project:   "example-project",
		Namespace: "dispatch",
		Container: "envoy-dispatch",
		From:      from,
		To:        to,
	})
	if err != nil {
		t.Fatalf("read monitoring: %v", err)
	}

	procs := openDocsBuildDayProcesses(extract, from, to, 60*time.Second)
	if len(procs) != 4 {
		t.Fatalf("processes = %d, want 4", len(procs))
	}

	wantCounts := map[string]struct {
		readings int
		ended    string
	}{
		"dispatch-pod-c": {readings: 3, ended: openDocsEndedRollout},
		"dispatch-pod-d": {readings: 4, ended: openDocsEndedRollout},
		"dispatch-pod-f": {readings: 7, ended: openDocsEndedRunning},
		"dispatch-pod-g": {readings: 7, ended: openDocsEndedRunning},
	}
	for _, p := range procs {
		w, ok := wantCounts[p.Name]
		if !ok {
			t.Errorf("unexpected pod %s", p.Name)
			continue
		}
		if len(p.Readings) != w.readings {
			t.Errorf("pod %s readings = %d, want %d", p.Name, len(p.Readings), w.readings)
		}
		if p.Ended != w.ended {
			t.Errorf("pod %s ended = %q, want %q", p.Name, p.Ended, w.ended)
		}
		first := openDocsTestMustTime(t, p.First)
		last := openDocsTestMustTime(t, p.Last)
		for _, r := range p.Readings {
			at := openDocsTestMustTime(t, r.At)
			// Interval (at-60s, at] must overlap [first, last].
			if first.After(at) || !at.Add(-60*time.Second).Before(last) {
				t.Errorf("pod %s reading at %s outside life [%s, %s]", p.Name, r.At, p.First, p.Last)
			}
			if r.WorkingSet == nil {
				t.Errorf("pod %s reading at %s has nil working_set", p.Name, r.At)
			}
			if r.Limit == nil || *r.Limit != 22548578304 {
				t.Errorf("pod %s reading at %s limit = %v, want 22548578304", p.Name, r.At, r.Limit)
			}
		}
	}
}
