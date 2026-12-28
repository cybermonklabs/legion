package envoyload

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestTheRouteProbeRecordsEachRouteABuildAnswers404AsNotServed(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var called []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		called = append(called, r.Method+" "+r.URL.Path)
		mu.Unlock()
		if r.URL.Path == "/api/v1/references/questions" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	routes := []RouteProbeSpec{{Method: "GET", Path: "/api/v1/references/questions"}, {Method: "GET", Path: "/api/v2/references/questions"}}
	results, err := ProbeRoutes(context.Background(), server.Client(), server.URL, routes)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 || results[0].Status != 404 || results[0].Served || !results[0].NotServed || results[1].Status != 200 || !results[1].Served || results[1].NotServed {
		t.Fatalf("route answers: %+v", results)
	}
	route, err := ResolveQuestionMapRoute(results)
	if err != nil || route != routes[1].Path {
		t.Fatalf("fallback = %q, %v", route, err)
	}
	if _, err := ResolveQuestionMapRoute(results[:1]); err == nil {
		t.Fatal("an absent route was selected")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(called) != 2 || called[0] != "GET "+routes[0].Path || called[1] != "GET "+routes[1].Path {
		t.Fatalf("calls: %v", called)
	}
}

func TestADispatchBuildThatServesEitherQuestionMapRouteLacksNone(t *testing.T) {
	t.Parallel()
	const current, successor = "/api/v1/references/questions", "/api/v2/references/questions"
	for _, row := range []struct {
		name           string
		served         []string
		beforeCounters bool
		use            string
		lacks          []string
		refused        bool
	}{
		{"the current form", []string{current}, false, current, nil, false},
		{"the successor", []string{successor}, false, successor, nil, false},
		{"both", []string{current, successor}, false, current, nil, false},
		{"neither, before the counters", nil, true, "", []string{current, successor}, false},
		{"neither, at the head", nil, false, "", []string{current, successor}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var asked atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				asked.Add(1)
				if !slices.Contains(row.served, r.URL.Path) {
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			dispatch := RunProgram{Program: programDispatch, Generations: []RunGeneration{{InstanceID: "dispatch-a", Address: strings.TrimPrefix(server.URL, "http://")}}}
			run := &ObserverContext{Recorder: startedRecorder(t, newMemoryStore(), "load-routes", "pod-1", time.Now().UTC(), ExecutorLoad),
				Run: &EffectiveRun{Run: RunFile{Programs: []RunProgram{dispatch}}}}
			w := newLoadWorkload(run, WorkloadRuntimeOptions{HTTP: server.Client()})
			w.children = map[string]*ProcessSpool{"dispatch-a": {}}
			w.beforeCounters, w.dispatchURL = map[string]bool{programDispatch: row.beforeCounters}, server.URL
			if err := w.probeRoutes(t.Context()); (err != nil) != row.refused {
				t.Fatalf("the route probe: %v, want it refused: %t", err, row.refused)
			}
			want := ""
			if row.use != "" {
				want = server.URL + row.use
			}
			if w.questionURL != want {
				t.Errorf("the question map is read at %q, want %q", w.questionURL, want)
			}
			probes := asked.Load()
			if err := w.questionMap(t.Context()); (err == nil) != (row.use != "") || row.beforeCounters != errors.Is(err, errRouteNotServed) {
				t.Errorf("a question-map request ended with %v, want it sent only where a route is served", err)
			}
			if sent := asked.Load() - probes; (sent == 1) != (row.use != "") {
				t.Errorf("the harness sent Dispatch %d question-map requests, want one only where a route is served", sent)
			}
			var lacks []string
			for _, n := range w.notRun {
				lacks = append(lacks, n["route"].(string))
			}
			if !slices.Equal(lacks, row.lacks) || len(w.routes) != 2 {
				t.Errorf("the record lists %v as not served, of %d routes asked, want %v of 2", lacks, len(w.routes), row.lacks)
			}
		})
	}
}
