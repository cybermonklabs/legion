package envoyload

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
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
