//go:build testhooks

package issuelists_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestZZUseDeliveryRank(t *testing.T) {
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateTestProject(t, handler, "USE", "OTH")
	server := httptest.NewServer(handler)
	defer server.Close()
	get := func(target string) (int, string, time.Duration) {
		request, err := http.NewRequest(http.MethodGet, server.URL+target, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("X-Dispatch-User", "alice")
		start := time.Now()
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body := make([]byte, 0, 1<<20)
		buffer := make([]byte, 1<<16)
		for {
			n, err := response.Body.Read(buffer)
			body = append(body, buffer[:n]...)
			if err != nil {
				break
			}
		}
		return response.StatusCode, string(body), time.Since(start)
	}
	a := apitest.CreateIssue(t, handler, map[string]any{"project": "USE", "title": "Borrows", "force": true}, "alice").Key
	apitest.CreateIssue(t, handler, map[string]any{"project": "USE", "title": "Plain", "force": true}, "alice")
	b := apitest.CreateIssue(t, handler, map[string]any{"project": "OTH", "title": "Lends", "blocked_by": []string{a}, "force": true}, "alice").Key
	apitest.SetBoardRank(t, database, b, "1")
	for _, target := range []string{
		"/api/v2/projects/USE/issues?sort=delivery_rank&limit=1",
		"/api/v2/issues?sort=delivery_ranks", "/api/v2/issues?sort=delivery_rank&limit=251", "/api/v2/issues?sort=delivery_rank&page_token=x",
		"/api/v2/issues?sort=delivery_rank&project=NOSUCH",
	} {
		status, body, took := get(target)
		fmt.Printf("USE %s -> %d in %s: %.3500s\n", target, status, took, body)
	}
	apitest.SeedExec(t, database, "2000 issues", `insert into issues (key, project_key, number, title, created_by, rank, status)
		select 'USE-' || n, 'USE', n, 'Issue ' || n, '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0'), 'todo' from generate_series(1001, 2998) n`)
	apitest.SeedExec(t, database, "links", `insert into issue_links (issue_key, kind, target_key)
		select 'USE-' || n, 'blocked_by', 'USE-' || (n + 1) from generate_series(1001, 2997) n where n % 3 <> 0`)
	apitest.SeedExec(t, database, "statistics", `analyze issues, issue_links`)
	for range 3 {
		for _, sort := range []string{"status", "delivery_rank"} {
			for _, limit := range []int{1, 50, 250} {
				target := fmt.Sprintf("/api/v2/projects/USE/issues?status=todo&status=triage&sort=%s&limit=%d", sort, limit)
				status, body, took := get(target)
				fmt.Printf("TIME %s -> %d in %s, %d bytes\n", target, status, took, len(body))
			}
		}
	}
}
