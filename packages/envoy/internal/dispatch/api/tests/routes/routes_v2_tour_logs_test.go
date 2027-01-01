//go:build testhooks

package routes_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
)

type logAnswer struct {
	Items []struct {
		ID  int64 `json:"id"`
		Seq int64 `json:"seq"`
	} `json:"items"`
	Total  json.RawMessage `json:"total"`
	Limit  int             `json:"limit"`
	Offset int             `json:"offset"`
}

// TestV2LogPositions is c-log-position of dispatch://INFRA-4071 (R5), with c-unknown-keys' offset
// case: a log names the field its after and before read in its index entry; an after above the
// last written position of a log but GET /api/v2/events, which answers an empty page, or one that
// is no position at all, is 400 POSITION_INVALID; a
// before past the end answers the newest page; the global event log and the dismissed threads
// answer a null total, and the
// other logs an exact one; and an offset of a long log answers the page it names.
func TestV2LogPositions(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	alice := testserver.TourPerson("alice")
	get := func(t *testing.T, pattern string, path map[string]string, query url.Values) *http.Response {
		t.Helper()
		route := tour.RequireMounted(t, http.MethodGet, pattern)
		return tour.Send(t, route, testserver.TourRequest{Path: path, Query: query, As: alice}, "").Result()
	}
	read := func(t *testing.T, pattern string, path map[string]string, query url.Values) logAnswer {
		t.Helper()
		response := get(t, pattern, path, query)
		defer response.Body.Close()
		var answer logAnswer
		if err := json.NewDecoder(response.Body).Decode(&answer); err != nil || response.StatusCode != http.StatusOK {
			t.Fatalf("GET %s %v: %d (%v), want 200", pattern, query, response.StatusCode, err)
		}
		return answer
	}
	refused := func(t *testing.T, pattern string, path map[string]string, query url.Values) {
		t.Helper()
		response := get(t, pattern, path, query)
		defer response.Body.Close()
		var refusal apitest.RefusalAnswer
		if err := json.NewDecoder(response.Body).Decode(&refusal); err != nil {
			t.Fatalf("decode the refusal: %v", err)
		}
		if response.StatusCode != http.StatusBadRequest || refusal.Code != "POSITION_INVALID" {
			t.Fatalf("GET %s %v: %d %s %q, want 400 POSITION_INVALID", pattern, query, response.StatusCode, refusal.Code, refusal.Error)
		}
	}
	seqs := func(answer logAnswer) []int64 {
		read := make([]int64, len(answer.Items))
		for index, item := range answer.Items {
			read[index] = item.Seq
		}
		return read
	}
	forty := map[string]string{"key": tour.IssueOfEvents(t, 40)}

	t.Run("an issue's after above its last seq", func(t *testing.T) {
		refused(t, "/issues/{key}/events", forty, url.Values{"after": {"41000"}})
		if answer := read(t, "/issues/{key}/events", forty, url.Values{"after": {"40"}}); len(answer.Items) != 0 || string(answer.Total) != "0" {
			t.Fatalf("after the last seq itself: %d items, total %s, want none and 0", len(answer.Items), answer.Total)
		}
	})

	t.Run("a position that is no integer of 0 or more", func(t *testing.T) {
		refused(t, "/issues/{key}/events", forty, url.Values{"after": {"abc"}})
		refused(t, "/issues/{key}/events", forty, url.Values{"before": {"-1"}})
		refused(t, "/events", nil, url.Values{"before": {"x1"}})
	})

	t.Run("the global log's after above the highest id written", func(t *testing.T) {
		testserver.AwaitBackgroundWrites(t, tour.Served)
		var highest int64
		if err := tour.Database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&highest); err != nil {
			t.Fatalf("read the highest event id: %v", err)
		}
		above := strconv.FormatInt(highest+1, 10)
		if past := read(t, "/events", nil, url.Values{"after": {above}}); len(past.Items) != 0 || string(past.Total) != "null" {
			t.Fatalf("after one past the highest id: %d items, total %s, want none and null", len(past.Items), past.Total)
		}
		refused(t, "/references", nil, url.Values{"to": {"dispatch://" + forty["key"]}, "after": {above}})
		if answer := read(t, "/events", nil, url.Values{"after": {strconv.FormatInt(highest, 10)}}); string(answer.Total) != "null" {
			t.Fatalf("after the highest id itself: total %s, want null", answer.Total)
		}
	})

	t.Run("a before past the end answers the newest page", func(t *testing.T) {
		answer := read(t, "/issues/{key}/events", forty, url.Values{"before": {"41000"}, "limit": {"10"}})
		want := []int64{40, 39, 38, 37, 36, 35, 34, 33, 32, 31}
		if got := seqs(answer); !slices.Equal(got, want) || string(answer.Total) != "40" {
			t.Fatalf("before=41000: seqs %v, total %s, want %v and 40", got, answer.Total, want)
		}
		if whole := read(t, "/issues/{key}/events", forty, url.Values{"before": {"41000"}}); len(whole.Items) != 40 || whole.Items[0].Seq != 40 {
			t.Fatalf("before=41000 at the default limit: %d items from seq %v, want all 40 from the newest", len(whole.Items), seqs(whole))
		}
	})

	t.Run("the dismissed threads read forward from an after", func(t *testing.T) {
		mark := tour.RequireMounted(t, http.MethodPatch, "/me/marks/{kind}/{id}")
		for index := range 2 {
			issue := tour.Issue(t)
			thread := tour.Comment(t, issue)
			if index == 0 {
				if reply := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
					map[string]any{"body": "An answer in alice's thread.", "reply_to": thread}, "bob"); reply.Code != http.StatusCreated {
					t.Fatalf("bob answers thread %s: %d %s", thread, reply.Code, reply.Body.String())
				}
			}
			if dismissed := tour.Send(t, mark, testserver.TourRequest{
				Path: map[string]string{"kind": "thread", "id": thread},
				Body: map[string]any{"dismissed": true, "version": tour.ThreadVersion(t, thread)}, As: alice,
			}, ""); dismissed.Code != http.StatusOK {
				t.Fatalf("dismiss thread %s: %d %s", thread, dismissed.Code, dismissed.Body.String())
			}
		}
		type dismissedThreads struct {
			Items []struct {
				ThreadID    string    `json:"thread_id"`
				DismissedAt time.Time `json:"dismissed_at"`
			} `json:"items"`
			Total *int `json:"total"`
		}
		threads := func(t *testing.T, query url.Values) dismissedThreads {
			t.Helper()
			query.Set("state", "dismissed")
			response := tour.Send(t, tour.RequireMounted(t, http.MethodGet, "/me/threads"), testserver.TourRequest{Query: query, As: alice}, "")
			if response.Code != http.StatusOK {
				t.Fatalf("GET /api/v2/me/threads %v: %d %s", query, response.Code, response.Body.String())
			}
			return apitest.DecodeBody[dismissedThreads](t, response)
		}
		newestFirst := threads(t, url.Values{})
		if len(newestFirst.Items) < 2 || newestFirst.Total != nil {
			t.Fatalf("the dismissed threads answered %d rows, total %v, want the two dismissed and total null", len(newestFirst.Items), newestFirst.Total)
		}
		position := func(index int) string {
			row := newestFirst.Items[index]
			return row.DismissedAt.UTC().Format(time.RFC3339Nano) + "," + row.ThreadID
		}
		newest, older := newestFirst.Items[0].ThreadID, newestFirst.Items[1].ThreadID
		if above := threads(t, url.Values{"after": {position(1)}}); len(above.Items) != 1 || above.Items[0].ThreadID != newest || above.Total != nil {
			t.Fatalf("after the older dismissal: %+v, want the newest alone, total null", above)
		}
		if between := threads(t, url.Values{"after": {position(1)}, "before": {position(0)}}); len(between.Items) != 0 || between.Total != nil {
			t.Fatalf("between the two dismissals: %+v, want none, total null", between)
		}
		if below := threads(t, url.Values{"before": {position(0)}, "limit": {"1"}}); len(below.Items) != 1 || below.Items[0].ThreadID != older {
			t.Fatalf("before the newest dismissal: %+v, want the older first", below)
		}
		urn := newestFirst.Items[0].DismissedAt.UTC().Format(time.RFC3339Nano) + ",urn:uuid:" + newest
		if below := threads(t, url.Values{"before": {urn}, "limit": {"1"}}); len(below.Items) != 1 || below.Items[0].ThreadID != older {
			t.Fatalf("before the newest dismissal, its thread id a urn: %+v, want the older first", below)
		}
		if atTheNewest := threads(t, url.Values{"after": {position(0)}}); len(atTheNewest.Items) != 0 || atTheNewest.Total != nil {
			t.Fatalf("after the newest dismissal itself: %+v, want none, total null", atTheNewest)
		}
		later := newestFirst.Items[0].DismissedAt.Add(time.Hour).UTC().Format(time.RFC3339Nano)
		refused(t, "/me/threads", nil, url.Values{"state": {"dismissed"}, "after": {later + "," + uuid.NewString()}})
		refused(t, "/me/threads", nil, url.Values{"state": {"dismissed"}, "after": {later + ",urn:uuid:" + uuid.NewString()}})
		refused(t, "/me/threads", nil, url.Values{"state": {"dismissed"}, "after": {"abc"}})
	})

	t.Run("an offset of a long log answers the page it names", func(t *testing.T) {
		long := map[string]string{"key": tour.IssueOfEvents(t, 250)}
		answer := read(t, "/issues/{key}/events", long, url.Values{"offset": {"200"}})
		got := seqs(answer)
		if len(got) != 50 || got[0] != 201 || got[49] != 250 || string(answer.Total) != "250" {
			t.Fatalf("offset=200 of 250 events: %d items from %v, total %s, want items 201 to 250 and total 250", len(got), got, answer.Total)
		}
	})

	t.Run("the global log's total and the dismissed threads' are null and every other log's a number", func(t *testing.T) {
		if global := read(t, "/events", nil, url.Values{"limit": {"3"}}); string(global.Total) != "null" || len(global.Items) != 3 {
			t.Fatalf("GET /api/v2/events: %d items, total %s, want 3 and null", len(global.Items), global.Total)
		}
		if dismissed := read(t, "/me/threads", nil, url.Values{"state": {"dismissed"}}); string(dismissed.Total) != "null" {
			t.Fatalf("GET /api/v2/me/threads?state=dismissed: total %s, want null", dismissed.Total)
		}
		for name, log := range map[string]struct {
			pattern string
			path    map[string]string
			query   url.Values
		}{
			"an issue's":               {"/issues/{key}/events", forty, nil},
			"a document's":             {"/artifacts/{id}/events", map[string]string{"id": tour.Document(t)}, nil},
			"the references":           {"/references", nil, url.Values{"to": {"dispatch://" + forty["key"]}}},
			"the threads' unread":      {"/me/threads", nil, nil},
			"the threads' whole inbox": {"/me/threads", nil, url.Values{"state": {"inbox"}}},
		} {
			answer := read(t, log.pattern, log.path, log.query)
			if _, err := strconv.Atoi(string(answer.Total)); err != nil {
				t.Errorf("%s log answered total %s, want an integer", name, answer.Total)
			}
		}
	})

	t.Run("the index entries name each log's position", func(t *testing.T) {
		response := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v2", nil, "")
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/v2: %d %s", response.Code, response.Body.String())
		}
		entries := map[string]core.RouteIndexV2EntryForTest{}
		for _, entry := range apitest.DecodeBody[requestkit.RouteIndexV2ForTest](t, response).Items {
			entries[entry.Method+" "+entry.Path] = entry
		}
		for route, want := range map[string]api.RouteIndexPositionForTest{
			"GET /api/v2/issues/{key}/events":          {Field: "seq", Type: "integer"},
			"GET /api/v2/artifacts/{id}/events":        {Field: "seq", Type: "integer"},
			"GET /api/v2/events":                       {Field: "id", Type: "integer"},
			"GET /api/v2/references":                   {Field: "source_seq", Type: "integer"},
			"GET /api/v2/me/threads":                   {Field: "dismissed_at,thread_id", Type: "time,id"},
			"GET /api/v2/issues/{key}/ask-threads":     {Field: "last_activity_at,id", Type: "time,id"},
			"GET /api/v2/issues/{key}/comment-threads": {Field: "last_activity_at,id", Type: "time,id"},
			"GET /api/v2/issues/{key}/message-threads": {Field: "last_activity_at,id", Type: "time,id"},
			"GET /api/v2/comments/{id}/corrections":    {Field: "edited_at,id", Type: "time,id"},
			"GET /api/v2/messages/{id}/corrections":    {Field: "edited_at,id", Type: "time,id"},
		} {
			entry, listed := entries[route]
			switch {
			case !listed:
				t.Errorf("the index lists no %s", route)
			case entry.Position == nil || *entry.Position != want || entry.Kind != string(core.KindLogForTest):
				t.Errorf("%s: kind %q, position %+v, want a log read by %+v", route, entry.Kind, entry.Position, want)
			}
		}
	})
}
