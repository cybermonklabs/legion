package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func jsonOfCalls(t *testing.T, calls *mixRouteCalls) string {
	t.Helper()
	b, err := json.Marshal(calls)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func hourCallsOf(t *testing.T, path, name string) *mixRouteCalls {
	t.Helper()
	for _, r := range readTestJSON[mixHourDocument](t, path).Routes {
		if r.Method+" "+r.Route == name {
			return r.Calls
		}
	}
	t.Fatalf("%s holds no route %s", path, name)
	return nil
}

//nolint:paralleltest // it runs mix-fetch, whose client sends on http.DefaultTransport.
func TestAWholeHourGivesEachRoutesCallsOverItsSuccesses(t *testing.T) {
	logging := &fakeLogging{}
	add := func(fixture string, minute, n int, status, more, without string, scale int) {
		for i := range n {
			e := lineWith(t, fixture, agentsTestHour.Add(time.Duration(minute)*time.Minute+time.Duration(i)*time.Second),
				map[string]string{"status": status, "db_calls": fmt.Sprint(scale * (i + 1)), "bytes": fmt.Sprint(100 * scale * (i + 1))})
			if without != "" {
				before, after, found := strings.Cut(e.TextPayload, " "+without+"=")
				if !found {
					t.Fatalf("%s has no field %s", fixture, without)
				}
				_, rest, _ := strings.Cut(after, " ")
				e.TextPayload = before + " " + rest
			}
			e.TextPayload += more
			logging.entries = append(logging.entries, e)
		}
	}
	add("issue-read", 1, 38, "200", "", "", 1)
	add("issue-read", 2, 2, "304", "", "", 50)
	add("issue-read", 3, 30, "404", "", "", 1000)
	add("issue-read", 4, 30, "503", "", "", 1000)
	add("issue-read", 5, 30, "200", " aborted=true", "", 1000)
	add("write-post", 6, 19, "201", "", "", 1)
	add("priorities-summary", 7, 20, "200", "", "db_calls", 1)
	add("key-hole", 8, 20, "200", "", "bytes", 1)
	add("question-map", 9, 3, "400", "", "", 1)
	dir := t.TempDir()
	if err := mixFetchOf(t, dir, logging, "-whole-hour", agentsTestHour.Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"GET /api/v1/issues/{key}":           `{"succeeded":40,"db_calls":{"lines":40,"p50":20,"p95":38},"answer_bytes":{"lines":40,"p50":2000,"p95":3800}}`,
		"POST /api/v1/issues/{key}/comments": `{"succeeded":19,"db_calls":{"lines":19,"p50":10},"answer_bytes":{"lines":19,"p50":1000}}`,
		"GET /api/v1/priorities":             `{"succeeded":20,"answer_bytes":{"lines":20,"p50":1000,"p95":1900}}`,
		"GET /api/v1/issues/{key}/events":    `{"succeeded":20,"db_calls":{"lines":20,"p50":10,"p95":19}}`,
		"GET /api/v1/references/questions":   `{"succeeded":0}`,
	} {
		if got := jsonOfCalls(t, hourCallsOf(t, filepath.Join(dir, "mix-hour-2026-11-30T22.json"), name)); got != want {
			t.Errorf("the hour's calls of %s are %s, want %s", name, got, want)
		}
	}
}

//nolint:paralleltest // it runs mix-fetch, whose client sends on http.DefaultTransport.
func TestTheMixByAgentsCarriesTheHoursCalls(t *testing.T) {
	path, err := newAgentsTestInputs(t).derive(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	doc, _, err := readMixFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"succeeded":8,"db_calls":{"lines":8,"p50":13},"answer_bytes":{"lines":8,"p50":10954}}`
	if got := jsonOfCalls(t, agentsMixRoute(t, doc, "GET /api/v1/issues/{key}").Calls); got != want {
		t.Errorf("the mix file's calls are %s, want the hour's %s", got, want)
	}
	if calls := agentsMixRoute(t, doc, "GET /api/v1/issues/{key}/events").Calls; calls != nil {
		t.Errorf("a route with no line in the hour has the calls %+v, want none", *calls)
	}
}

func TestTheReplayNamesItselfInEachRequest(t *testing.T) {
	t.Parallel()
	agents := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { agents <- r.UserAgent() }))
	t.Cleanup(srv.Close)
	a := newAPI(srv.URL, "", 1)
	t.Cleanup(a.client.CloseIdleConnections)
	s := mixTestSetup(t, mixReplayOptions{only: "GET /api/v1/issues/{key}/events", hour: "22"})
	newMixRun(s, newLogger("test", io.Discard)).send(t.Context(), a, mixRequest{entry: s.entries[0], method: http.MethodGet, path: "/api/v1/issues/FIXT-1/events"},
		true, &requestLoad{recs: newCollector[reqRec](1)})
	if agent := <-agents; agent != "loadgen-replay" {
		t.Errorf("a replayed request's User-Agent is %q, want loadgen-replay, by which the judge finds it in Dispatch's log", agent)
	}
}
