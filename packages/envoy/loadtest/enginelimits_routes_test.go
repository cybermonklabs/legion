package main

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

// TestARouteBatchCountsEveryAnswerApartFromItsFirstRequest: the first request is recorded alone,
// and the batch counts each of its n answers by status, so a 304 a tagged poll answers is told from
// a 200. Against a server that is gone, every request of the batch counts as no answer.
func TestARouteBatchCountsEveryAnswerApartFromItsFirstRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("If-None-Match") == `"tag"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"tag"`)
		_, _ = io.WriteString(w, `{"questions":[]}`)
	}))
	r := &elRun{base: server.URL, client: server.Client(), pid: os.Getpid(), lg: log.New(io.Discard, "", 0)}
	doc := elDocument{Name: "routes-1", Bytes: 1}
	send := func(ctx context.Context, i int) elAnswer {
		var headers map[string]string
		if i%2 == 0 {
			headers = map[string]string{"If-None-Match": `"tag"`}
		}
		return r.request(ctx, http.MethodGet, "/api/v1/references/questions?kind=artifact&id=a", "person-0", nil, headers)
	}
	r.routeCost(context.Background(), doc, elRoute{"GET /api/v1/references/questions", "mixed", send}, 4)
	if len(r.file.Routes) != 1 {
		t.Fatalf("recorded %d route batches, want 1", len(r.file.Routes))
	}
	got := r.file.Routes[0]
	if got.N != 4 || got.Statuses["200"] != 2 || got.Statuses["304"] != 2 || got.First.Status != http.StatusNotModified {
		t.Errorf("the batch recorded n %d, answers %v and a first request of %d; want 4, two 200 and two 304, and a first 304",
			got.N, got.Statuses, got.First.Status)
	}
	if markdown := elMarkdown(r.file); !strings.Contains(markdown, "| GET /api/v1/references/questions | mixed | routes-1 | 1 | 4 | 200 ×2, 304 ×2 |") {
		t.Errorf("the route table holds no row of the batch:\n%s", markdown)
	}

	server.Close()
	gone := &elRun{base: server.URL, client: server.Client(), pid: os.Getpid(), lg: log.New(io.Discard, "", 0)}
	gone.routeCost(context.Background(), doc, elRoute{"GET /api/v1/whoami", "", func(ctx context.Context, _ int) elAnswer {
		return gone.request(ctx, http.MethodGet, "/api/v1/whoami", "", nil, nil)
	}}, 3)
	if answers := gone.file.Routes[0].Statuses; answers["no answer"] != 3 || len(answers) != 1 {
		t.Errorf("a batch against a closed server recorded %v, want 3 with no answer", answers)
	}
}

// TestARouteBatchReadsEachRequestsEngineCalls: each request's engine calls are the rise of
// Dispatch's metric across it. A scrape that holds no sample leaves each count unknown, never 0.
func TestARouteBatchReadsEachRequestsEngineCalls(t *testing.T) {
	var calls atomic.Int64
	var sample atomic.Bool
	sample.Store(true)
	metrics := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if sample.Load() {
			_, _ = io.WriteString(w, "# TYPE envoy_dispatch_markdown_engine_calls gauge\nenvoy_dispatch_markdown_engine_calls "+strconv.FormatInt(calls.Load(), 10)+"\n")
		}
	}))
	defer metrics.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/api/v1/markdown/round-trip" {
			calls.Add(2)
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	defer server.Close()
	r := &elRun{base: server.URL, client: server.Client(), metrics: metrics.URL, pid: os.Getpid(), lg: log.New(io.Discard, "", 0)}
	doc := elDocument{Name: "routes-1", Bytes: 1}
	send := func(path string) func(context.Context, int) elAnswer {
		return func(ctx context.Context, _ int) elAnswer {
			return r.request(ctx, http.MethodPost, path, "", map[string]string{"markdown": "x"}, nil)
		}
	}
	r.routeCost(context.Background(), doc, elRoute{"POST /api/v1/markdown/round-trip", "", send("/api/v1/markdown/round-trip")}, 3)
	r.routeCost(context.Background(), doc, elRoute{"GET /api/v1/whoami", "", send("/api/v1/whoami")}, 2)
	sample.Store(false)
	r.routeCost(context.Background(), doc, elRoute{"POST /api/v1/markdown/round-trip", "no sample", send("/api/v1/markdown/round-trip")}, 1)
	trip, whoami, unknown := r.file.Routes[0], r.file.Routes[1], r.file.Routes[2]
	if trip.FirstEngineCalls == nil || *trip.FirstEngineCalls != 2 || trip.EngineCallsPerRequest == nil || *trip.EngineCallsPerRequest != 2 {
		t.Errorf("the round trip recorded first %s and %s calls per request, want 2 and 2", elCalls(trip.FirstEngineCalls), elCalls(trip.EngineCallsPerRequest))
	}
	for index, each := range trip.EngineCalls {
		if each == nil || *each != 2 {
			t.Errorf("round trip request %d recorded %s engine calls, want 2", index+1, elCalls(each))
		}
	}
	if whoami.EngineCallsPerRequest == nil || *whoami.EngineCallsPerRequest != 0 {
		t.Errorf("whoami recorded %s engine calls per request, want 0", elCalls(whoami.EngineCallsPerRequest))
	}
	if unknown.FirstEngineCalls != nil || unknown.EngineCallsPerRequest != nil || len(unknown.EngineCalls) != 1 || unknown.EngineCalls[0] != nil {
		t.Errorf("a batch with no metric sample recorded %s, %s and %v, want every count unknown",
			elCalls(unknown.FirstEngineCalls), elCalls(unknown.EngineCallsPerRequest), unknown.EngineCalls)
	}
}
