//go:build testhooks

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
)

type eventPagesTestPage struct {
	IssueKey string                       `json:"issue_key"`
	Events   []map[string]json.RawMessage `json:"events"`
	Error    *errorBody                   `json:"error"`
}

type eventPagesTestAnswer struct {
	Pages       []eventPagesTestPage `json:"pages"`
	EventsLimit int                  `json:"events_limit"`
}

func eventPagesTestQuery(keys []string, before map[string]string, limit int) url.Values {
	query := url.Values{"issue": keys, "events_limit": {strconv.Itoa(limit)}}
	for _, key := range keys {
		if cursor, held := before[key]; held {
			query.Add("issue_before", key+":"+cursor)
		}
	}
	return query
}

func readEventPagesTestAnswer(t *testing.T, response *httptest.ResponseRecorder) eventPagesTestAnswer {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("read event pages: %d %s, want 200", response.Code, response.Body.String())
	}
	answer := decodeBody[eventPagesTestAnswer](t, response)
	outer := decodeBody[map[string]json.RawMessage](t, response)
	if len(outer) != 2 || outer["pages"] == nil || outer["events_limit"] == nil {
		t.Fatalf("event pages carry fields outside pages and events_limit: %s", response.Body.String())
	}
	var pages []map[string]json.RawMessage
	if err := json.Unmarshal(outer["pages"], &pages); err != nil {
		t.Fatal(err)
	}
	for index, page := range pages {
		if len(page) != 3 || page["issue_key"] == nil || page["events"] == nil || page["error"] == nil {
			t.Fatalf("page %d carries fields outside issue_key, events and error: %s", index, outer["pages"])
		}
		if answer.Pages[index].Events == nil {
			t.Fatalf("page %d has null events, want an array", index)
		}
		for _, event := range answer.Pages[index].Events {
			if len(event) != 4 || event["seq"] == nil || event["type"] == nil || event["created_at"] == nil || event["actor"] == nil {
				t.Fatalf("event carries fields outside seq, type, created_at and actor: %v", event)
			}
		}
	}
	return answer
}

func equalEventPagesToIssueRoute(t *testing.T, get func(string) *httptest.ResponseRecorder, keys []string, before map[string]string, limit int, response *httptest.ResponseRecorder) eventPagesTestAnswer {
	t.Helper()
	answer := readEventPagesTestAnswer(t, response)
	if answer.EventsLimit != limit || len(answer.Pages) != len(keys) {
		t.Fatalf("event pages: limit %d, %d pages; want %d, %d", answer.EventsLimit, len(answer.Pages), limit, len(keys))
	}
	for index, key := range keys {
		got := answer.Pages[index]
		if got.IssueKey != key || got.Error != nil {
			t.Fatalf("page %d: key %q, error %+v; want %s and no error", index, got.IssueKey, got.Error, key)
		}
		query := url.Values{"sort": {"-seq"}, "limit": {strconv.Itoa(limit)}}
		if cursor, held := before[key]; held {
			query.Set("before", cursor)
		}
		old := get("/api/v2/issues/" + url.PathEscape(key) + "/events?" + query.Encode())
		if old.Code != http.StatusOK {
			t.Fatalf("read %s through the issue route: %d %s", key, old.Code, old.Body.String())
		}
		want := decodeBody[struct {
			Items []map[string]json.RawMessage `json:"items"`
		}](t, old).Items
		if len(got.Events) != len(want) {
			t.Fatalf("%s before %q: %d events, want the issue route's %d", key, before[key], len(got.Events), len(want))
		}
		previous := maxIntegerColumn + 1
		for at, event := range got.Events {
			for _, field := range []string{"seq", "type", "created_at", "actor"} {
				if !jsonEqual(t, event[field], string(want[at][field])) {
					t.Fatalf("%s before %q event %d %s: %s, want %s", key, before[key], at, field, event[field], want[at][field])
				}
			}
			var seq int
			if err := json.Unmarshal(event["seq"], &seq); err != nil {
				t.Fatal(err)
			}
			if seq >= previous {
				t.Fatalf("%s events are not descending: seq %d follows %d", key, seq, previous)
			}
			previous = seq
		}
	}
	return answer
}
