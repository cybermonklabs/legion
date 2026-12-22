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
