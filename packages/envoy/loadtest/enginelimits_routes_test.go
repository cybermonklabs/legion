package main

import (
	"context"
	"encoding/json"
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
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/metrics" {
			if sample.Load() {
				_, _ = io.WriteString(w, "# TYPE envoy_dispatch_markdown_engine_calls gauge\nenvoy_dispatch_markdown_engine_calls "+strconv.FormatInt(calls.Load(), 10)+"\n")
			}
			return
		}
		if req.URL.Path == "/api/v1/markdown/round-trip" {
			calls.Add(2)
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	defer server.Close()
	r := &elRun{base: server.URL, client: server.Client(), pid: os.Getpid(), lg: log.New(io.Discard, "", 0)}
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

func TestTheRouteDriveMeasuresTheCensusEngineReads(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case req.Method == http.MethodPost && req.URL.Path == "/api/v1/issues":
			_, _ = io.WriteString(w, `{"key":"ELM-1","primary_artifact_id":"spec-id"}`)
		case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/artifacts"):
			_, _ = io.WriteString(w, `{"artifact":{"id":"guide-id","slug":"guide"}}`)
		case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/asks"):
			_, _ = io.WriteString(w, `{"id":"ask-id","edited_at":null}`)
		case req.Method == http.MethodPost && strings.Contains(req.URL.Path, "/handoffs/"):
			// The server takes a handoff body only as one JSON object (handoffs.go).
			var input struct {
				Body string `json:"body"`
			}
			if json.NewDecoder(req.Body).Decode(&input) != nil || !json.Valid([]byte(input.Body)) || !strings.HasPrefix(strings.TrimLeft(input.Body, " \t\r\n"), "{") {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"code":"HANDOFF_INPUT"}`)
				return
			}
			_, _ = io.WriteString(w, `{"id":"handoff-id"}`)
		case req.Method == http.MethodPost && req.URL.Path == "/api/v1/artifacts/spec-id/comments":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"code":"ARTIFACT_LINKED"}`)
		case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/comments"):
			_, _ = io.WriteString(w, `{"id":"comment-id"}`)
		case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/messages"):
			_, _ = io.WriteString(w, `{"id":"message-id"}`)
		case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/versions"):
			_, _ = io.WriteString(w, `{"number":2}`)
		case req.URL.Path == "/api/v1/artifacts/spec-id":
			_, _ = io.WriteString(w, `{"slug":"spec"}`)
		default:
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	defer server.Close()
	r := &elRun{base: server.URL, client: server.Client(), project: "ELM", lg: log.New(io.Discard, "", 0)}
	if err := r.routeDocument(context.Background(), 25_600, 1, 1); err != nil {
		t.Fatal(err)
	}
	for _, row := range r.file.Routes {
		if !strings.HasPrefix(row.Route, "GET ") && (row.First.Status != http.StatusOK || row.Statuses["200"] != row.N) {
			t.Errorf("%s answered first %d and %v, want every write taken", row.Route, row.First.Status, row.Statuses)
		}
	}
	measured := map[string]bool{}
	for _, row := range r.file.Routes {
		measured[row.Route] = true
	}
	for _, route := range []string{
		"GET /api/v1/references/questions", "GET /api/v1/issues/{key}/comments", "GET /api/v1/asks/{id}",
		"GET /api/v1/issues/{key}", "GET /api/v1/comments/{id}", "GET /api/v1/issues/{key}/events",
		"GET /api/v1/artifacts/{id}/text", "GET /api/v1/issues/{key}/coverage", "GET /api/v1/artifacts/{id}/versions/{number}",
		"GET /api/v1/me/replies", "GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}", "GET /api/v1/priorities",
		"GET /api/v1/inbox", "GET /api/v1/issues/{key}/asks", "GET /api/v1/issues/{key}/messages",
		"GET /api/v1/issues/{key}/artifacts/{slug}/text", "GET /api/v1/search", "GET /api/v1/issues/{key}/decisions",
		"GET /api/v1/artifacts/{id}/blocks", "GET /api/v1/issues/{key}/handoffs/{phase}/latest", "GET /api/v1/issues/{key}/results",
		"GET /api/v1/handoffs/{id}", "GET /api/v1/issues/{key}/messages/{id}", "GET /api/v1/messages/{id}",
		"GET /api/v1/search/results", "GET /api/v1/projects/{key}/artifacts/{slug}/blocks", "GET /api/v1/schema/blocks",
		"GET /api/v1/agents/{session_id}/messages", "GET /api/v1/artifacts/{id}/changes", "GET /api/v1/projects/{key}/artifacts/{slug}/text",
		"GET /auth/whoami", "GET unmatched", "GET /api/v1/settings/repo-projects", "GET /ws/live",
		"POST /api/v1/markdown/round-trip", "PUT /api/v1/issues/{key}/role-holders", "POST /api/v1/issues/{key}/results",
		"POST /api/v1/issues/{key}/comments", "POST /api/v1/issues/{key}/artifacts", "POST /api/v1/artifacts/{id}/edits",
		"PUT /api/v1/issues/{key}/steps/{id}", "POST /api/v1/markdown/file-round-trip", "PATCH /api/v1/issues/{key}",
		"POST /api/v1/issues/{key}/handoffs/{phase}", "PUT /api/v1/issues/{key}/design-gates", "PUT /api/v1/issues/{key}/plans/{id}",
		"POST /api/v1/issues/{key}/results/dry-run", "POST /api/v1/artifacts/{id}/plan-reviews", "PUT /api/v1/me/threads/{id}/read",
		"PUT /api/v1/me/issues/{key}/state", "POST /api/v1/issues", "POST /api/v1/me/inbox/dismiss",
		"POST /api/v1/issues/{key}/claim", "POST /api/v1/issues/{key}/asks", "POST /api/v1/issues/{key}/messages",
		"PATCH /api/v1/comments/{id}", "POST /api/v1/deploys", "POST /api/v1/results/{id}/retract",
		"POST /api/v1/asks/{id}/answer", "POST /api/v1/artifacts/{id}/approval-requests", "PUT /api/v1/me/documents/{id}/read",
		"POST /api/v1/artifacts/{id}/reviews", "POST /api/v1/projects/{key}/related", "POST /api/v1/asks/{id}/decline",
		"PUT /api/v1/issues/{key}/steps/{id}/rating", "PUT /api/v1/projects/{key}/gated-steps", "PATCH /api/v1/asks/{id}",
		"POST /api/v1/agents/{session_id}/messages", "POST /api/v1/projects/{key}/artifacts", "DELETE /api/v1/issues/{key}/claim",
		"POST /api/v1/artifacts/{id}/comments", "POST /api/v1/messages/{id}/reply",
	} {
		if !measured[route] {
			t.Errorf("the census found %s, which the busiest hour sends, but the route drive measured none", route)
		}
	}
}

func TestARouteFixtureRequiresTheCreatedDocumentsSlug(t *testing.T) {
	for _, each := range []struct {
		name, body string
		status     int
		slug       string
	}{
		{"created", `{"artifact":{"id":"guide-id","slug":"guide"}}`, http.StatusCreated, "guide"},
		{"refused", `{"error":{"code":"INVALID_INPUT"}}`, http.StatusBadRequest, ""},
		{"malformed", `not json`, http.StatusCreated, ""},
		{"no slug", `{"artifact":{"id":"guide-id"}}`, http.StatusCreated, ""},
		{"no id", `{"artifact":{"slug":"guide"}}`, http.StatusCreated, ""},
	} {
		t.Run(each.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method != http.MethodPost || req.URL.Path != "/api/v1/projects/ELM/artifacts" {
					t.Errorf("fixture sent %s %s", req.Method, req.URL.Path)
				}
				w.WriteHeader(each.status)
				_, _ = io.WriteString(w, each.body)
			}))
			defer server.Close()
			r := &elRun{base: server.URL, client: server.Client()}
			_, slug, err := r.routeUpload(context.Background(), "/api/v1/projects/ELM", "guide.md", "# Guide\n")
			if slug != each.slug || (err == nil) != (each.slug != "") {
				t.Fatalf("upload answered slug %q, error %v; want slug %q and error=%t", slug, err, each.slug, each.slug == "")
			}
		})
	}
}
