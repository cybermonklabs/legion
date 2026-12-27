package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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
	if cost.limited.sent != 103 {
		t.Fatalf("limited caller sent %d requests, want the count of its issues, the count of each group's keys and both 50-page groups", cost.limited.sent)
	}
	for i, sent := range db.sampled {
		if sent != (i+1)*continuationSizeEvery {
			t.Fatalf("sample %d follows request %d, want %d", i, sent, (i+1)*continuationSizeEvery)
		}
	}
}

// TestAContinuationWalkIsRefusedWhereItMissesOrRepeatsAKey holds each refusal of
// continuationWalk.complete, a walk of the right count that read one key twice among them.
func TestAContinuationWalkIsRefusedWhereItMissesOrRepeatsAKey(t *testing.T) {
	keys := make([]string, 600)
	for i := range keys {
		keys[i] = "K-" + strconv.Itoa(i)
	}
	whole := continuationWalk{Total: 600, Keys: keys, Pages: 3, Second: "second", Last: "last"}
	if err := whole.complete(600); err != nil {
		t.Fatalf("a whole walk was refused: %v", err)
	}
	for _, c := range []struct {
		name, want string
		change     func(w *continuationWalk)
	}{
		{"another total", "a total of 599, expected 600", func(w *continuationWalk) { w.Total = 599 }},
		{"a missing key", "599 keys of the expected 600", func(w *continuationWalk) { w.Keys = keys[:599] }},
		{"a repeated key", "read K-3 twice", func(w *continuationWalk) {
			w.Keys = slices.Clone(keys)
			w.Keys[599] = "K-3"
		}},
		{"a missing page", "2 pages of the expected 3", func(w *continuationWalk) { w.Pages = 2 }},
		{"no later page's target", "no second or last page target", func(w *continuationWalk) { w.Second = "" }},
		{"one target for two pages", "the same target", func(w *continuationWalk) { w.Last = "second" }},
	} {
		walk := whole
		c.change(&walk)
		if err := walk.complete(600); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: the walk's refusal is %v, want it to say %q", c.name, err, c.want)
		}
	}
}

// TestAWindowWhoseCountersDidNotMoveIsMeasuredAgain holds counterWindow.measure to a later page's
// reads: a window whose counters after the request equal those before it, and one whose counters
// moved for the header row alone or for the key rows alone, measured no page, so each is measured
// again and the growth judge refuses it.
func TestAWindowWhoseCountersDidNotMoveIsMeasuredAgain(t *testing.T) {
	for _, c := range []struct {
		name   string
		frozen []string
	}{
		{"every counter frozen", []string{headerTable, keysTable}},
		{"the header row alone read", []string{keysTable}},
		{"the key rows alone read", []string{headerTable}},
	} {
		window := cloneWindow(counterFixture(t)["second"])
		before := window.Before[len(window.Before)-1]
		for _, reading := range window.After {
			for _, name := range c.frozen {
				reading.Tables[name] = before.Tables[name]
			}
		}
		read, again, err := window.measure()
		if err != nil || !strings.Contains(again, "hold no row read of "+c.frozen[0]) || read != (pageRead{}) {
			t.Errorf("%s: measured %+v, again %q (%v), want it measured again for %s", c.name, read, again, err, c.frozen[0])
		}
		var windows []counterWindow
		for _, name := range []string{"measure-second-issues", "measure-last-issues", "measure-second-project", "measure-last-project"} {
			good := counterFixture(t)["second"]
			good.Name = name
			windows = append(windows, good)
		}
		if _, err := judgeContinuationGrowth(windows, 2600); err != nil {
			t.Fatalf("four windows that each read a page were refused: %v", err)
		}
		for i, good := range windows {
			frozen := window
			frozen.Name = good.Name
			windows[i] = frozen
			if growth, err := judgeContinuationGrowth(windows, 2600); err == nil || !strings.Contains(err.Error(), good.Name) {
				t.Errorf("%s in %s alone: the growth judge answered %+v (%v), want a refusal that names the window", c.name, good.Name, growth, err)
			}
			windows[i] = good
		}
	}
}
