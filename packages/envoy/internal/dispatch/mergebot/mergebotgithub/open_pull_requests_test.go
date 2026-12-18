package mergebotgithub_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
)

// The start sweep's list of open pull requests is every page GitHub answers, each pull request by
// its number and head. A page GitHub answers with an error, or a cursor that does not advance,
// gives no list, since a sweep over part of the open pull requests would call itself done.
func TestOpenPullRequestsListsEveryPage(t *testing.T) {
	pages := []string{
		`{"data":{"repository":{"pullRequests":{"nodes":[{"number":3,"headRefOid":"head-3"},{"number":5,"headRefOid":"head-5"}],"pageInfo":{"hasNextPage":true,"endCursor":"c1"}}}}}`,
		`{"data":{"repository":{"pullRequests":{"nodes":[{"number":8,"headRefOid":"head-8"}],"pageInfo":{"hasNextPage":false,"endCursor":"c2"}}}}}`,
	}
	serve := func(t *testing.T, answer func(cursor string) string) mergebotgithub.Reads {
		return mergebotgithub.New(landClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/graphql" {
				t.Errorf("unexpected %s %s", r.Method, r.URL)
				w.WriteHeader(http.StatusNotFound)
				return
			}
			var body struct {
				Query     string         `json:"query"`
				Variables map[string]any `json:"variables"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !strings.Contains(body.Query, "pullRequests(states:OPEN") ||
				body.Variables["owner"] != "acme" || body.Variables["name"] != "widgets" {
				t.Errorf("query = %+v, %v", body, err)
			}
			cursor, _ := body.Variables["cursor"].(string)
			_, _ = fmt.Fprint(w, answer(cursor))
		}))
	}
	paged := func(cursor string) string {
		if cursor == "c1" {
			return pages[1]
		}
		return pages[0]
	}
	got, err := serve(t, paged).OpenPullRequests(t.Context(), repo)
	want := []mergebot.MergeLayer{{Number: 3, Head: "head-3"}, {Number: 5, Head: "head-5"}, {Number: 8, Head: "head-8"}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("open pull requests = %v, %v; want %v", got, err, want)
	}
	for name, answer := range map[string]func(string) string{
		"an error on the second page": func(cursor string) string {
			if cursor == "c1" {
				return `{"data":null,"errors":[{"type":"INTERNAL","message":"Something went wrong while executing your query."}]}`
			}
			return pages[0]
		},
		"a cursor that does not advance": func(string) string { return pages[0] },
	} {
		if got, err := serve(t, answer).OpenPullRequests(t.Context(), repo); err == nil {
			t.Errorf("with %s the list = %v, want an error", name, got)
		}
	}
}
