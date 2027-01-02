//go:build testhooks

package delivery_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

func TestMergeWindowLabelsRouteAnswersTheRepositorysWritesOfTheDayOldestFirst(t *testing.T) {
	t.Parallel()
	handler, db, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	apitest.SeedPeople(t, db, "alice")
	apitest.SeedExec(t, db, "merge window label writes", `insert into merge_window_label_writes
		(repo, number, head, action, written_at, outcome) values
		('acme/widgets', 2, 'h2', 'remove', '2026-12-07T12:05:00Z', 'absent'),
		('acme/widgets', 1, 'h1', 'add', '2026-12-07T12:00:00Z', 'written'),
		('acme/widgets', 3, 'h3', 'add', '2026-12-07T12:10:00Z', 'failed'),
		('acme/widgets', 6, 'h6', 'add', '2026-12-07T12:00:00Z', 'unknown'),
		('acme/widgets', 4, 'h4', 'add', '2026-12-08T00:00:00Z', 'written'),
		('acme/other', 5, 'h5', 'add', '2026-12-07T12:00:00Z', 'written')`)

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-window/labels?repo=ACME/Widgets&day=2026-12-07", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("labels = %d %s", response.Code, response.Body.String())
	}
	var body struct {
		Writes []struct {
			Number    int       `json:"number"`
			Head      string    `json:"head"`
			Action    string    `json:"action"`
			WrittenAt time.Time `json:"written_at"`
			Outcome   string    `json:"outcome"`
		} `json:"writes"`
	}
	decoder := json.NewDecoder(bytes.NewReader(response.Body.Bytes()))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		t.Fatalf("decode %s: %v", response.Body.String(), err)
	}
	want := []struct {
		number       int
		head, action string
		at, outcome  string
	}{
		{1, "h1", "add", "2026-12-07T12:00:00Z", "written"},
		{6, "h6", "add", "2026-12-07T12:00:00Z", "unknown"},
		{2, "h2", "remove", "2026-12-07T12:05:00Z", "absent"},
		{3, "h3", "add", "2026-12-07T12:10:00Z", "failed"},
	}
	if len(body.Writes) != len(want) {
		t.Fatalf("%d writes, want the four of acme/widgets on 2026-12-07: %s", len(body.Writes), response.Body.String())
	}
	for i, w := range want {
		got := body.Writes[i]
		if got.Number != w.number || got.Head != w.head || got.Action != w.action || got.WrittenAt.Format(time.RFC3339) != w.at || got.Outcome != w.outcome {
			t.Fatalf("write %d = %+v, want %+v", i, got, w)
		}
	}

	const list, query = "/api/internal/merge-window/labels", "?repo=ACME/Widgets&day=2026-12-07"
	apitest.RequireListPagesTheWhole(t, handler, list+query, "/api/v2/merge-window/labels"+query, "writes", outsiderPerson(t, "alice"))
	apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, list+query, nil, ""), http.StatusUnauthorized, "NO_IDENTITY")
	for _, refused := range []struct{ query, code string }{
		{"?repo=acme&day=2026-12-07", "INVALID_REPOSITORY"}, {"?repo=acme/widgets&day=yesterday", "INVALID_QUERY"},
		{"?repo=acme/widgets", "INVALID_INPUT"}, {query + "&limit=201", "INVALID_INPUT"}, {query + "&number=7", "QUERY_KEY_UNKNOWN"},
	} {
		apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, list+refused.query, nil, "alice"), http.StatusBadRequest, refused.code)
	}

	empty := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-window/labels?repo=acme/widgets&day=2026-12-09", nil, "alice")
	if empty.Code != http.StatusOK || !bytes.Equal(bytes.TrimSpace(empty.Body.Bytes()), []byte(`{"writes":[]}`)) {
		t.Fatalf("a day with no writes = %d %s, want 200 {\"writes\":[]}", empty.Code, empty.Body.String())
	}
}

func TestMergeWindowLabelsRouteRefusesAsTheMergeBotDayReads(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, db, "alice")
	for _, query := range []string{"repo=acme/widgets&day=2026-12-07", "repo=acme/widgets&day=bad"} {
		apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-window/labels?"+query, nil, ""), http.StatusUnauthorized, "NO_IDENTITY")
	}
	for _, tc := range []struct{ query, code string }{
		{"day=2026-12-07", "INVALID_REPOSITORY"},
		{"repo=acme&day=2026-12-07", "INVALID_REPOSITORY"},
		{"repo=acme/widgets", "INVALID_QUERY"},
		{"repo=acme/widgets&day=2026-12-32", "INVALID_QUERY"},
		{"repo=acme/widgets&day=2026-12-07&number=7", "QUERY_KEY_UNKNOWN"},
	} {
		apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-window/labels?"+tc.query, nil, "alice"), http.StatusBadRequest, tc.code)
	}
}
