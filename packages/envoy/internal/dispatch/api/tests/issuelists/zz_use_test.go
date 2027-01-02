//go:build testhooks

package issuelists_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestZZUseDeliveryRank(t *testing.T) {
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateTestProject(t, handler, "USE", "OTH")
	server := httptest.NewServer(handler)
	defer server.Close()
	get := func(target string) []byte {
		request, err := http.NewRequest(http.MethodGet, server.URL+target, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("X-Dispatch-User", "alice")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Printf("USE %s -> %d: %.3500s\n", target, response.StatusCode, body)
		return body
	}
	plain := apitest.CreateIssue(t, handler, map[string]any{"project": "USE", "title": "Plain", "force": true}, "alice").Key
	borrows := apitest.CreateIssue(t, handler, map[string]any{"project": "USE", "title": "Borrows", "force": true}, "alice").Key
	lends := apitest.CreateIssue(t, handler, map[string]any{"project": "OTH", "title": "Lends", "blocked_by": []string{borrows}, "force": true}, "alice").Key
	apitest.SetBoardRank(t, database, lends, "1")
	fmt.Printf("USE plain=%s borrows=%s lends=%s\n", plain, borrows, lends)
	var page struct {
		Next *string `json:"next"`
	}
	if err := json.Unmarshal(get("/api/v2/projects/USE/issues?sort=delivery_rank&limit=1"), &page); err != nil || page.Next == nil {
		t.Fatalf("the first page names no next page: %v", err)
	}
	get(*page.Next)
	get("/api/v2/issues?sort=delivery_ranks")
	t.Error("red on purpose: a target that passes prints none of the answers above")
}
