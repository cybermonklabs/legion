//go:build testhooks

package legion_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

type listedHandoffs struct {
	Items []json.RawMessage `json:"items"`
	Total *int              `json:"total"`
	Left  []string          `json:"left"`
}

func handoffIDsOf(t *testing.T, items []json.RawMessage) []string {
	t.Helper()
	ids := make([]string, len(items))
	for index, item := range items {
		var held struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(item, &held); err != nil {
			t.Fatalf("decode a listed handoff %s: %v", item, err)
		}
		ids[index] = held.ID
	}
	return ids
}

func TestHandoffsListsAnIssuesHandoffsAsTheIssuesAddressDoes(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "LIST", "Listed handoffs", "spec").Key
	other := apitest.CreateInteractionIssue(t, handler, "ELSE", "Another issue's handoffs", "spec").Key
	foreign := apitest.RecordedHandoff(t, handler, other, "plan", `{"step":"another issue's"}`).ID
	var ids []string
	for index, phase := range []string{"plan", "implement", "implement", "review", "implement"} {
		ids = append(ids, apitest.RecordedHandoff(t, handler, issue, phase, fmt.Sprintf(`{"summary":"Shipped the **parser**, part %d."}`, index)).ID)
	}
	apitest.SeedExec(t, database, "give the phase's first version the newest time", `update handoffs set created_at = now() + interval '1 hour' where id = $1::uuid`, ids[1])
	for _, query := range []string{"", "phase=implement", "phase=implement&sort=-version&limit=1&include=body", "sort=created_at", "sort=version&phase=implement", "include=body", "limit=2", "phase=tested"} {
		for _, trees := range []bool{false, true} {
			old := apitest.DecodeBody[listedHandoffs](t, apitest.WantStatus(t, "the issue's list ?"+query, apitest.TreesRequest(t, handler, "/api/v2/issues/"+issue+"/handoffs?"+query, trees), http.StatusOK))
			final := apitest.DecodeBody[listedHandoffs](t, apitest.WantStatus(t, "/handoffs ?"+query, apitest.TreesRequest(t, handler, "/api/v2/handoffs?issue="+issue+"&"+query, trees), http.StatusOK))
			if final.Total == nil || *final.Total != *old.Total || len(final.Left) != 0 {
				t.Errorf("/handoffs?%s counts %v and leaves out %v, want the %d of the issue's address and none", query, final.Total, final.Left, *old.Total)
			}
			if !slices.EqualFunc(final.Items, old.Items, func(a, b json.RawMessage) bool { return string(a) == string(b) }) {
				t.Errorf("/handoffs?%s, trees %t, lists\n\t%s\nwant what the issue's address lists\n\t%s", query, trees, final.Items, old.Items)
			}
		}
	}
	read := func(query string) listedHandoffs {
		t.Helper()
		return apitest.DecodeBody[listedHandoffs](t, apitest.WantStatus(t, "/handoffs ?"+query, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/handoffs?issue="+issue+"&"+query, nil, "alice"), http.StatusOK))
	}
	if counted := read("limit=0"); counted.Items == nil || len(counted.Items) != 0 || *counted.Total != 5 {
		t.Errorf("limit=0 answers %s of %d, want no row and the count 5", counted.Items, *counted.Total)
	}
	if picked := read("ids=" + foreign + "," + ids[0] + "," + uuid.NewString() + "," + ids[3]); !slices.Equal(handoffIDsOf(t, picked.Items), []string{ids[3], ids[0]}) || *picked.Total != 2 {
		t.Errorf("ids= answers %s of %d, want the two that this issue holds", picked.Items, *picked.Total)
	}
	apitest.SeedExec(t, database, "give every handoff one time", `update handoffs set created_at = '2026-12-01T00:00:00Z' where issue_key = $1`, issue)
	want := slices.Sorted(slices.Values(ids))
	slices.Reverse(want)
	if got := handoffIDsOf(t, read("").Items); !slices.Equal(got, want) {
		t.Errorf("handoffs of one time are listed as %v, want them by id from the last, %v", got, want)
	}
	apitest.SeedExec(t, database, "more handoffs than one page holds", `insert into handoffs (issue_key, phase, version, body, author)
		select $1, 'retro', n, '{}', '{"kind":"session","id":"ses_many"}'::jsonb from generate_series(1, 50) n`, issue)
	if page := read(""); len(page.Items) != 50 || *page.Total != 55 {
		t.Errorf("a list with no limit holds %d of %d, want 50 of 55", len(page.Items), *page.Total)
	}
	if picked := read("limit=2&ids=" + strings.Join(ids, ",")); len(picked.Items) != 2 || *picked.Total != 5 {
		t.Errorf("limit=2 of five ids holds %d of %d, want 2 of 5", len(picked.Items), *picked.Total)
	}
}

func TestHandoffsLeavesOutTheTextsPastItsBoundAndNamesThem(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "LARGE", "Large handoffs", "spec").Key
	var ids []string
	for index := range 5 {
		ids = append([]string{apitest.RecordedHandoff(t, handler, issue, "large", handoffBodySentAs(t, fmt.Sprint(index), 250_000)).ID}, ids...)
	}
	list := apitest.DecodeBody[listedHandoffs](t, apitest.WantStatus(t, "five large texts", apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/handoffs?include=body&issue="+issue, nil, "alice"), http.StatusOK))
	if !slices.Equal(handoffIDsOf(t, list.Items), ids) || !slices.Equal(list.Left, ids[4:]) {
		t.Fatalf("five texts of which four fit are listed as %v and leave out %v, want all of %v and the last named", handoffIDsOf(t, list.Items), list.Left, ids)
	}
	for index, item := range list.Items {
		if holds := strings.Contains(string(item), `"body"`); holds != (index < 4) {
			t.Errorf("item %d holds its text: %t", index, holds)
		}
	}
	for range 16 {
		apitest.RecordedHandoff(t, handler, issue, "small", `{}`)
	}
	small := apitest.DecodeBody[listedHandoffs](t, apitest.WantStatus(t, "a page of texts", apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/handoffs?include=body&issue="+issue, nil, "alice"), http.StatusOK))
	if len(small.Items) != 20 || *small.Total != 21 {
		t.Errorf("a page of texts holds %d of %d, want 20 of 21", len(small.Items), *small.Total)
	}
}

func TestHandoffsRefusesWhatItDoesNotRead(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "LIST", "Refused lists", "spec").Key
	many := make([]string, 21)
	for index := range many {
		many[index] = uuid.NewString()
	}
	id := many[0]
	for _, refused := range []struct {
		query, code string
		status      int
		says        []string
	}{
		{"", "INVALID_QUERY", http.StatusBadRequest, []string{"issue is required"}},
		{"ids=" + id, "INVALID_QUERY", http.StatusBadRequest, []string{"issue is required"}},
		{"issue=LIST-999", "ISSUE_NOT_FOUND", http.StatusNotFound, []string{"LIST-999"}},
		{"issue=" + issue + "&phase=Plan", "HANDOFF_INPUT", http.StatusBadRequest, []string{"phase"}},
		{"issue=" + issue + "&limit=201", "INVALID_LIMIT", http.StatusBadRequest, []string{"200"}},
		{"issue=" + issue + "&include=body&limit=21", "INVALID_LIMIT", http.StatusBadRequest, []string{"20"}},
		{"issue=" + issue + "&sort=phase", "INVALID_QUERY", http.StatusBadRequest, []string{"created_at", "version"}},
		{"issue=" + issue + "&offset=1", "QUERY_KEY_UNKNOWN", http.StatusBadRequest, []string{"offset", "issue", "phase", "ids", "include", "sort", "limit"}},
		{"issue=" + issue + "&ids=" + strings.Join(many, ","), "INVALID_QUERY", http.StatusBadRequest, []string{"20"}},
		{"issue=" + issue + "&ids=" + id + "," + id, "INVALID_QUERY", http.StatusBadRequest, []string{"twice"}},
		{"issue=" + issue + "&ids=", "INVALID_QUERY", http.StatusBadRequest, []string{"ids"}},
		{"issue=" + issue + "&ids=first", "HANDOFF_ID_INPUT", http.StatusBadRequest, []string{"first"}},
	} {
		answer := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/handoffs?"+refused.query, nil, "alice")
		code, words := testserver.RefusalOf(t, answer)
		if answer.Code != refused.status || code != refused.code {
			t.Errorf("?%.80s answers %d %s, want %d %s", refused.query, answer.Code, answer.Body.String(), refused.status, refused.code)
		}
		for _, word := range refused.says {
			if !strings.Contains(words, word) {
				t.Errorf("?%.80s says %q, want it to name %s", refused.query, words, word)
			}
		}
	}
	const past = "as_of=2026-12-01T00:00:00Z"
	old := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"/handoffs?"+past, nil, "alice")
	answer := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/handoffs?issue="+issue+"&"+past, nil, "alice")
	oldCode, _ := testserver.RefusalOf(t, old)
	if code, _ := testserver.RefusalOf(t, answer); answer.Code != http.StatusBadRequest || answer.Code != old.Code || code != oldCode {
		t.Errorf("a past time answers %d %s, want the 400 of the issue's address, %d %s", answer.Code, code, old.Code, oldCode)
	}
}
