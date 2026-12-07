package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheReplayScrapesMetricsBeforeItsFirstActionAndAfterItsLast(t *testing.T) {
	// The created spec's index lag histogram's count, a series the scrape keeps (metricsPrefixes).
	const counter = "envoy_dispatch_created_spec_index_lag_seconds_count"
	const actions = 2
	for _, tc := range []struct {
		name       string
		failScrape int64
		wantSent   int64
		wantError  string
	}{
		{name: "both scrapes", wantSent: actions},
		{name: "before fails", failScrape: 1, wantError: "metrics before actions"},
		{name: "after fails", failScrape: 2, wantSent: actions, wantError: "metrics after actions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var answered, scrapes atomic.Int64
			mux := http.NewServeMux()
			mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
				if scrapes.Add(1) == tc.failScrape {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				_, _ = fmt.Fprintf(w, "%s %d\n", counter, answered.Load())
			})
			mux.HandleFunc("POST /test-action", func(w http.ResponseWriter, r *http.Request) {
				answered.Add(1)
				w.WriteHeader(http.StatusNoContent)
			})
			mux.HandleFunc("GET /debug/pprof/heap", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			})
			srv := httptest.NewUnstartedServer(mux)
			l, err := testport.ListenLoopback()
			if err != nil {
				t.Fatal(err)
			}
			_ = srv.Listener.Close()
			srv.Listener = l
			srv.Start()
			t.Cleanup(srv.Close)

			plan := &replayPlan{}
			for range actions {
				plan.Actions = append(plan.Actions, &replayAction{Kind: rkIssueCreate, Write: true,
					Stages: [][]*replayReq{{{Method: http.MethodPost, Path: "/test-action"}}}})
			}
			rr := &replayRun{setup: &replaySetup{plan: plan}, pprof: srv.URL, out: t.TempDir(),
				lg: log.New(io.Discard, "", 0), writes: map[string]*replayWriteCount{rkIssueCreate: {}}, endRead: make(chan struct{})}
			now := time.Now()
			st := &step{replay: rr, start: now, winStart: now, winEnd: now}
			_, done := st.runReplay(t.Context(), newAPI(srv.URL, "", 1))
			testwait.Receive(t, "the replay to finish", done)
			if got := answered.Load(); got != tc.wantSent {
				t.Errorf("%d actions answered, want %d", got, tc.wantSent)
			}
			wantScrapes := int64(2)
			if tc.failScrape == 1 {
				wantScrapes = 1
			}
			if got := scrapes.Load(); got != wantScrapes {
				t.Errorf("%d scrapes, want %d", got, wantScrapes)
			}
			path := filepath.Join(rr.out, "metrics-bracket.json")
			if tc.wantError != "" {
				if rr.metricsErr == nil || !strings.Contains(rr.metricsErr.Error(), tc.wantError) {
					t.Errorf("runReplay error = %v, want %q", rr.metricsErr, tc.wantError)
				}
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Errorf("stat metrics bracket after a failed scrape: %v, want no file", err)
				}
				return
			}
			if rr.metricsErr != nil {
				t.Fatal(rr.metricsErr)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var bracket replayMetricsBracket
			if err := json.Unmarshal(data, &bracket); err != nil {
				t.Fatal(err)
			}
			if before, ok := bracket.Before.Metrics[counter]; !ok || before != 0 || bracket.After.Metrics[counter] != actions {
				t.Errorf("bracket metrics = %v then %v, want 0 then %d actions answered", bracket.Before.Metrics, bracket.After.Metrics, actions)
			}
			if bracket.Before.At.IsZero() || bracket.After.At.IsZero() || bracket.After.At.Before(bracket.Before.At) {
				t.Errorf("bracket timestamps = %s then %s, want two ordered timestamps", bracket.Before.At, bracket.After.At)
			}
		})
	}
}
