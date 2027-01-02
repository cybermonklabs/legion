//go:build testhooks

package graph_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestTheReferencesReadTheirQuery(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	citing := apitest.CreateSearchIssue(t, handler, "CORE", "The issue that cites", "")
	target := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "The comment being cited.")
	ref := "dispatch://" + issue.Key + "/comment/" + target.ID
	to := "to=" + url.QueryEscape(ref)
	written := make([]string, 3)
	for index := range written {
		written[index] = "comment/" + apitest.CreateReferenceAPIComment(t, handler, citing, "It cites "+ref+" here.").ID + "#b1"
	}
	newest := slices.Clone(written)
	slices.Reverse(newest)

	type page struct {
		Items []struct {
			Kind      string `json:"kind"`
			SourceSeq *int64 `json:"source_seq"`
			Node      struct {
				ID string `json:"id"`
			} `json:"node"`
		} `json:"items"`
		UnknownKinds []string `json:"unknown_kinds"`
		Total        int      `json:"total"`
		Limit        int      `json:"limit"`
		Offset       int      `json:"offset"`
		Next         *string  `json:"next"`
	}
	read := func(t *testing.T, query string) page {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/references?"+query, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s, want 200", response.Code, response.Body)
		}
		return apitest.DecodeBody[page](t, response)
	}
	all := read(t, to)
	if len(all.Items) != len(written) || all.Items[0].SourceSeq == nil {
		t.Fatalf("the issue has the backlinks %+v, want one mention of each of %v", all.Items, written)
	}
	past := strconv.FormatInt(*all.Items[0].SourceSeq+1, 10)

	for _, test := range []struct {
		name, query   string
		want          []string
		total         int
		limit, offset int
		unknown       []string
	}{
		{"the first page", to, newest, 3, 50, 0, nil},
		{"a page", to + "&limit=1&offset=1", newest[1:2], 3, 1, 1, nil},
		{"a page past the end", to + "&offset=2147483647", nil, 3, 50, 2147483647, nil},
		{"only the node and the total", to + "&limit=0", nil, 3, 0, 0, nil},
		{"the oldest first", to + "&sort=created_at", written, 3, 50, 0, nil},
		{"the lowest position first", to + "&sort=source_seq", written, 3, 50, 0, nil},
		{"the highest position first", to + "&sort=-source_seq", newest, 3, 50, 0, nil},
		{"an after and no sort, which reads up", to + "&after=0", written, 3, 50, 0, nil},
		{"an after and the default sort by its name", to + "&after=0&sort=-created_at", newest, 3, 50, 0, nil},
		{"a before and no sort, which reads down", to + "&before=" + past, newest, 3, 50, 0, nil},
		{"a before and a sort", to + "&before=" + past + "&sort=created_at", written, 3, 50, 0, nil},
		{"a before below each", to + "&before=0", nil, 0, 50, 0, nil},
		{"no value for the other direction", to + "&from=", newest, 3, 50, 0, nil},
		{"no value for the kinds", to + "&kind=", newest, 3, 50, 0, nil},
		{"a kind", to + "&kind=mentions", newest, 3, 50, 0, nil},
		{"kinds with a blank beside one", to + "&kind=blocked_by,%20mentions", newest, 3, 50, 0, nil},
		{"kinds in two values", to + "&kind=blocked_by&kind=mentions", newest, 3, 50, 0, nil},
		{"a kind and a comma", to + "&kind=mentions,", newest, 3, 50, 0, []string{""}},
		{"a kind that no edge has", to + "&kind=greets", nil, 0, 50, 0, []string{"greets"}},
		{"within that is false", to + "&within=false", newest, 3, 50, 0, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := read(t, test.query)
			var ids []string
			for _, item := range got.Items {
				ids = append(ids, item.Node.ID)
			}
			if !slices.Equal(ids, test.want) || got.Total != test.total || got.Limit != test.limit || got.Offset != test.offset || !slices.Equal(got.UnknownKinds, test.unknown) {
				t.Errorf("read %v of %d, limit %d, offset %d, unknown kinds %q; want %v of %d, limit %d, offset %d, unknown kinds %q",
					ids, got.Total, got.Limit, got.Offset, got.UnknownKinds, test.want, test.total, test.limit, test.offset, test.unknown)
			}
			if got.Items == nil || test.limit == 0 && got.Next != nil {
				t.Errorf("read items=%+v next=%v, want an array and no next page with limit=0", got.Items, got.Next)
			}
		})
	}

	for query, want := range map[string][]string{
		"": newest, "&sort=created_at": written, "&sort=source_seq": written, "&sort=-source_seq": newest, "&after=0": written, "&before=" + past: newest,
		"&offset=1": newest[1:],
	} {
		t.Run("the pages of "+query, func(t *testing.T) {
			var ids []string
			pages := 0
			for address := new(to + "&limit=1" + query); address != nil; {
				got := read(t, *address)
				pages++
				if pages > len(written) {
					t.Fatalf("pages repeat an edge at %s", *address)
				}
				if len(got.Items) != 1 || got.Total != len(written) {
					t.Fatalf("a page holds %+v of %d, want one of %d", got.Items, got.Total, len(written))
				}
				ids, address = append(ids, got.Items[0].Node.ID), nil
				if got.Next != nil {
					address = new(strings.TrimPrefix(*got.Next, "/api/v2/references?"))
				}
			}
			if !slices.Equal(ids, want) {
				t.Errorf("the pages hold %v, want %v", ids, want)
			}
		})
	}
	first := read(t, to+"&limit=1")
	if first.Next == nil {
		t.Fatal("the first page of one edge names no next page")
	}
	moved := apitest.DispatchRequest(t, handler, http.MethodGet, *first.Next+"&kind=mentions", nil, "alice")
	apitest.RequireRefusal(t, "a token with another filter", moved, "PAGE_TOKEN_FILTERS", "page_token was made with other filters or other options: send the address in the next of the page before it as it stands, or read the list with these from its first page")

	for _, test := range []struct{ name, query, code, input string }{
		{"neither direction", "", "INVALID_REFERENCE", ""},
		{"both directions", to + "&from=" + url.QueryEscape("dispatch://"+citing), "INVALID_REFERENCE", ""},
		{"no reference", "to=CORE", "INVALID_REFERENCE", ""},
		{"within and no kind", to + "&within=true", "INVALID_REFERENCE", ""},
		{"an after of no value", to + "&after=", "POSITION_INVALID", ""},
		{"a before that is no number", to + "&before=x", "POSITION_INVALID", ""},
		{"an after that no event has reached", to + "&after=9223372036854775807", "POSITION_INVALID", ""},
		{"a key that the read does not have", to + "&since=0", "QUERY_KEY_UNKNOWN", "since"},
		{"a limit below 0", to + "&limit=-1", "INVALID_INPUT", "limit"},
		{"a token that is none", to + "&page_token=x", "PAGE_TOKEN_INVALID", "page_token"},
		{"an offset beside a token", to + "&page_token=x&offset=1", "PAGE_TOKEN_OFFSET", "offset"},
		{"too many rows", to + "&limit=201", "INVALID_INPUT", "limit"},
		{"a limit that is no number", to + "&limit=x", "INVALID_INPUT", "limit"},
		{"an offset below 0", to + "&offset=-1", "INVALID_INPUT", "offset"},
		{"a limit two times", to + "&limit=1&limit=2", "INVALID_INPUT", "limit"},
		{"a node two times", to + "&" + to, "INVALID_INPUT", "to"},
		{"a sort that the list does not have", to + "&sort=kind", "INVALID_INPUT", "sort"},
		{"a sort of no value", to + "&sort=", "INVALID_INPUT", "sort"},
		{"1 for true", to + "&within=1", "INVALID_INPUT", "within"},
		{"a dependency of no kind", to + "&dependency_kind=test", "INVALID_INPUT", "dependency_kind"},
		{"a NUL", to + "&kind=a%00", "INVALID_INPUT", "kind"},
		{"a byte that is not UTF-8", to + "&kind=%ff", "INVALID_INPUT", "kind"},
		{"a query that does not decode", to + "&kind=%zz", "INVALID_INPUT", ""},
	} {
		t.Run("refuses "+test.name, func(t *testing.T) {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/references?"+test.query, nil, "alice")
			var refusal struct{ Code, Error, Input string }
			if err := json.Unmarshal(response.Body.Bytes(), &refusal); err != nil {
				t.Fatalf("status=%d body=%s: %v", response.Code, response.Body, err)
			}
			if response.Code != http.StatusBadRequest || refusal.Code != test.code || refusal.Input != test.input || refusal.Error == "" {
				t.Errorf("status=%d body=%s, want 400 %s of the input %q", response.Code, response.Body, test.code, test.input)
			}
		})
	}
}
