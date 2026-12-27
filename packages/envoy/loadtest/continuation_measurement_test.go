package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type peakMeasurementDB struct {
	*fakeWindowDB
	requests int
	sampled  []int
}

func (d *peakMeasurementDB) sizes(_ context.Context, sent int) (continuationSizes, error) {
	d.sampled = append(d.sampled, sent)
	return continuationSizes{Sent: sent, Total: int64(d.requests)}, nil
}

func TestContinuationMeasurementsRefuseAnIncompleteFreshWalk(t *testing.T) {
	for _, c := range []struct{ mismatch, want string }{
		{"missing later link", "read 500 keys of the expected 600"},
		{"short later pages", "read 450 keys of the expected 600"},
	} {
		t.Run(c.mismatch, func(t *testing.T) {
			var later atomic.Int32
			var calls []string
			at := time.Now()
			db := &fakeWindowDB{
				calls: &calls, counts: []continuationProjectCount{{Key: "P01", Issues: 500}, {Key: "P02", Issues: 100}},
				size: continuationSize{Total: 600, ChunkRowBytes: 2600}, windows: []counterWindow{counterFixture(t)["second"]},
				pages: []relationVisibility{{Pages: 10000, AllVisible: 8950}}, dirtied: 1000,
				autovacuums: []autovacuumReading{{Count: 7}, {Count: 8, Last: &at}},
			}
			fake := newFakeContinuationLists(map[string]int{"/api/v2/issues": 600, "/api/v2/projects/P01/issues": 500})
			cost := issuesCost(t, db, fake)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("User-Agent") == continuationAgent+"measure-walk-issues" && r.URL.Query().Get("page_token") != "" {
					size := 250
					if c.mismatch == "short later pages" {
						size = 100
						if later.Add(1) == 1 {
							w.Header().Set("Link", "<"+r.URL.Path+"?"+r.URL.RawQuery+"&part=2>; rel=\"next\"")
						}
					}
					w.Header().Set("Content-Type", "application/json")
					items := make([]map[string]string, size)
					for i := range items {
						items[i] = map[string]string{"key": "K"}
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "total": 600})
					return
				}
				fake.ServeHTTP(w, r)
			}))
			t.Cleanup(server.Close)
			cost.client = newContinuationClient(server.URL, "fixture-token")
			cost.project = "P01"
			cost.log = filepath.Join(t.TempDir(), "dispatch.log")
			if err := os.WriteFile(cost.log, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			err := cost.run(context.Background(), 0)
			if err == nil || !strings.Contains(err.Error(), "measure-walk-issues") || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("measurement walk returned %v, want its incompleteness refused: %s", err, c.want)
			}
			for _, call := range calls {
				if call == callVacuum || strings.HasPrefix(call, "counters:") {
					t.Fatalf("incomplete fresh walk reached a measurement window: %s", call)
				}
			}
			if _, err := os.Stat(filepath.Join(cost.out, "table-counters.tsv")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("incomplete walk wrote counter evidence: %v", err)
			}
		})
	}
}

func TestContinuationPeakSamplingIncludesTheLimitedCaller(t *testing.T) {
	var calls []string
	at := time.Now()
	db := &peakMeasurementDB{fakeWindowDB: &fakeWindowDB{
		calls: &calls, counts: []continuationProjectCount{{Key: "P01", Issues: 500}, {Key: "P02", Issues: 1000}},
		size: continuationSize{Total: 1500, ChunkRowBytes: 2600}, windows: []counterWindow{counterFixture(t)["second"]},
		pages: []relationVisibility{{Pages: 10000, AllVisible: 8950}}, dirtied: 1000,
		autovacuums: []autovacuumReading{{Count: 7}, {Count: 8, Last: &at}},
	}}
	fake := newFakeContinuationLists(map[string]int{"/api/v2/issues": 1500, "/api/v2/projects/P01/issues": 500})
	cost := issuesCost(t, db.fakeWindowDB, fake)
	cost.db = db
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if form := strings.TrimPrefix(r.Header.Get("User-Agent"), continuationAgent); !strings.HasPrefix(form, "preflight-") &&
			!strings.HasPrefix(form, "choose-") && !strings.HasPrefix(form, "count-") && form != "limited-count" {
			db.requests++
		}
		if r.Header.Get("Authorization") == "Bearer limited-fixture" {
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}, "total": 500})
			return
		}
		fake.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	cost.client = newContinuationClient(server.URL, "full-fixture")
	cost.limited = newContinuationClient(server.URL, "limited-fixture")
	cost.summary.Limited = &continuationLimitedCaller{Caller: "limited"}
	cost.project = "P01"
	cost.log = filepath.Join(t.TempDir(), "dispatch.log")
	if err := os.WriteFile(cost.log, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cost.run(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	want := db.requests
	if cost.requests != want || len(db.sampled) == 0 || db.sampled[len(db.sampled)-1] != want/continuationSizeEvery*continuationSizeEvery {
		t.Fatalf("sampled %v with count %d after %d HTTP requests, want shared count %d", db.sampled, cost.requests, db.requests, want)
	}
	if cost.limited.sent != 101 {
		t.Fatalf("limited caller sent %d requests, want its count and both 50-page groups", cost.limited.sent)
	}
	for i, sent := range db.sampled {
		if sent != (i+1)*continuationSizeEvery {
			t.Fatalf("sample %d follows request %d, want %d", i, sent, (i+1)*continuationSizeEvery)
		}
	}
}
