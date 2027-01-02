//go:build testhooks

package asks_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestTheNextPageOfAsksGoesOnBehindTheLastAskOfThePage follows next from page to page of 201 open asks, while
// one ask of the first page is answered before the second is read. Each other ask comes once. A list in an
// order that moves has no next, and a token is taken only for the list that made it.
func TestTheNextPageOfAsksGoesOnBehindTheLastAskOfThePage(t *testing.T) {
	t.Parallel()
	const session = "ses_c9c9c9c9c9c9"
	world, takeCut := testserver.NewAsOfThreadWorld(t, "NEXTPG")
	asked := make([]string, 201)
	for index := range asked {
		asked[index] = testserver.OpenAskAs(t, world.Handler, world.Issue, session, fmt.Sprintf("Is it number %d?", index))
	}
	cut := takeCut()
	type page struct {
		ids   []string
		total int
		next  *string
		named bool
	}
	read := func(address string) page {
		t.Helper()
		answer := apitest.DispatchRequest(t, world.Handler, http.MethodGet, address, nil, "alice")
		apitest.RequireTaken(t, "GET "+address, answer, http.StatusOK)
		var members map[string]json.RawMessage
		var body struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
			Total int     `json:"total"`
			Next  *string `json:"next"`
		}
		if err := json.Unmarshal(answer.Body.Bytes(), &members); err != nil {
			t.Fatalf("GET %s: %v", address, err)
		}
		if err := json.Unmarshal(answer.Body.Bytes(), &body); err != nil {
			t.Fatalf("GET %s: %v", address, err)
		}
		of := page{total: body.Total, next: body.Next}
		_, of.named = members["next"]
		for _, item := range body.Items {
			of.ids = append(of.ids, item.ID)
		}
		return of
	}
	follow := func(address string, between func()) (ids []string, pages int) {
		t.Helper()
		for address != "" && pages < 10 {
			of := read(address)
			if !of.named {
				t.Fatalf("GET %s names no next", address)
			}
			ids, address, pages = append(ids, of.ids...), "", pages+1
			if of.next != nil {
				address = *of.next
			}
			if pages == 1 {
				between()
			}
		}
		return ids, pages
	}
	newestFirst := slices.Clone(asked)
	slices.Reverse(newestFirst)
	for address, want := range map[string][]string{
		"/api/v2/asks?issue=" + world.Issue:                                                 asked,
		"/api/v2/asks?limit=100&sort=-created_at&issue=" + world.Issue:                      newestFirst,
		"/api/v2/asks?limit=100&sort=created_at&author_session=" + session:                  asked,
		testserver.WithAsOf(t, "/api/v2/asks?limit=100&state=open&issue="+world.Issue, cut): asked,
	} {
		if ids, pages := follow(address, func() {}); !slices.Equal(ids, want) || pages < 3 {
			t.Errorf("%s gives %d asks on %d pages, want all %d in their order", address, len(ids), pages, len(want))
		}
	}
	open := "/api/v2/asks?state=open&issue=" + world.Issue
	ids, _ := follow(open+"&limit=200", func() {
		apitest.AnswerAskV2(t, world.Handler, asked[7], "alice", map[string]any{"text": "It is."})
	})
	if !slices.Equal(ids, asked) {
		t.Errorf("with one ask of the first page answered before the second, next leads to %d asks, want all %d", len(ids), len(asked))
	}
	if last := read("/api/v2/asks?limit=200&state=answered&issue=" + world.Issue); last.total != 1 || !last.named || last.next != nil {
		t.Errorf("the one page of one answered ask counts %d, and its next is there %t and %v, want null", last.total, last.named, last.next)
	}
	for _, order := range []string{"", "&sort=priority", "&sort=-priority"} {
		if moving := read("/api/v2/asks?limit=2&author_session=" + session + order); moving.named {
			t.Errorf("the list in the order %q names a next, want no such member", order)
		}
	}
	second := read(open).next
	if second == nil {
		t.Fatal("the first page of 200 open asks has no next")
	}
	for _, refused := range []struct{ address, code string }{
		{"/api/v2/asks?page_token=AA&issue=" + world.Issue, "PAGE_TOKEN_INVALID"},
		{*second + "&offset=1", "PAGE_TOKEN_OFFSET"},
		{*second + "&waiting_on=alice", "PAGE_TOKEN_FILTERS"},
	} {
		apitest.RequireRefused(t, apitest.DispatchRequest(t, world.Handler, http.MethodGet, refused.address, nil, "alice"), http.StatusBadRequest, refused.code)
	}
	apitest.RequireRefused(t, apitest.DispatchRequest(t, world.Handler, http.MethodGet, "/api/v2/asks?page_token=AA&author_session="+session, nil, "alice"),
		http.StatusBadRequest, "INVALID_QUERY", "page_token")
}
