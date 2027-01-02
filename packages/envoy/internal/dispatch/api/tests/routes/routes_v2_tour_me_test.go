//go:build testhooks

package routes_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/inbox"
)

// If this test fails because it is brittle, delete it.
func TestV2MarksAnswerWhatEachKindStores(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	alice := testserver.TourPerson("alice")
	patch, get := tour.RequireMounted(t, http.MethodPatch, "/me/marks/{kind}/{id}"), tour.RequireMounted(t, http.MethodGet, "/me/marks/{kind}/{id}")
	list := tour.RequireMounted(t, http.MethodGet, "/me/marks")
	write := func(kind, id string, body any) inbox.MarkV2ForTest {
		t.Helper()
		response := tour.Send(t, patch, testserver.TourRequest{Path: map[string]string{"kind": kind, "id": id}, Body: body, As: alice}, "")
		if response.Code != http.StatusOK {
			t.Fatalf("write the %s mark on %s: %d %s", kind, id, response.Code, response.Body.String())
		}
		written := apitest.DecodeBody[inbox.MarkV2ForTest](t, response)
		recipients := apitest.DecodeBody[map[string]json.RawMessage](t, response)["write_recipients"]
		read := tour.Send(t, get, testserver.TourRequest{Path: map[string]string{"kind": kind, "id": id}, As: alice}, "")
		if want := strings.TrimSuffix(read.Body.String(), "}\n") + `,"write_recipients":` + string(recipients) + "}\n"; recipients == nil || response.Body.String() != want {
			t.Fatalf("the %s mark on %s answered %s and reads back %d %s", kind, id, response.Body.String(), read.Code, read.Body.String())
		}
		return written
	}

	issue := tour.Issue(t).Key
	if fresh := apitest.DecodeBody[inbox.MarkV2ForTest](t, tour.Send(t, get, testserver.TourRequest{Path: map[string]string{"kind": "issue", "id": issue}, As: alice}, "")); fresh.Pinned == nil || *fresh.Pinned ||
		fresh.Seq == nil || *fresh.Seq != 0 || fresh.PinnedItems == nil || len(*fresh.PinnedItems) != 0 {
		t.Fatalf("an issue mark nobody wrote reads %+v, want the default: unpinned, seq 0, no pinned items", fresh)
	}
	pinned := write("issue", issue, map[string]any{"pinned": true, "last_read_seq": 3, "pinned_items": []map[string]any{{"kind": "event", "id": "7"}}, "seq": 5})
	if !*pinned.Pinned || *pinned.LastReadSeq != 3 || *pinned.Seq != 5 || len(*pinned.PinnedItems) != 1 || (*pinned.PinnedItems)[0].Kind != "event" || (*pinned.PinnedItems)[0].ID != "7" {
		t.Fatalf("the issue mark written answered %+v", pinned)
	}
	for route, stale := range map[string]*httptest.ResponseRecorder{
		"one mark": tour.Send(t, patch, testserver.TourRequest{Path: map[string]string{"kind": "issue", "id": issue}, Body: map[string]any{"pinned": false, "seq": 5}, As: alice}, ""),
		"a list": tour.Send(t, tour.RequireMounted(t, http.MethodPatch, "/me/marks"), testserver.TourRequest{Body: map[string]any{
			"items": []map[string]any{{"kind": "issue", "id": issue, "pinned": false, "seq": 5}}}, As: alice}, ""),
	} {
		refusal := apitest.DecodeBody[inbox.MarkStaleV2ForTest](t, stale)
		if stale.Code != http.StatusConflict || refusal.Code != "PRECONDITION_FAILED" || refusal.State.Seq == nil || *refusal.State.Seq != 5 || !*refusal.State.Pinned {
			t.Fatalf("an issue mark at a seq not above the stored one, as %s: %d %s, want 409 PRECONDITION_FAILED with the stored mark", route, stale.Code, stale.Body.String())
		}
	}

	document := tour.Document(t)
	if read := write("artifact", document, map[string]any{"read_version": 2}); read.ReadVersion == nil || *read.ReadVersion != 2 || read.ReadAt == nil {
		t.Fatalf("the artifact mark written answered %+v, want read_version 2 and its read_at", read)
	}
	if agent := write("agent", apitest.TourRecipient, map[string]any{"pinned": true}); !*agent.Pinned || agent.PinnedAt == nil || *agent.UnreadReplies != 0 {
		t.Fatalf("the agent mark written answered %+v, want the session pinned", agent)
	}

	ask := tour.Ask(t, tour.Issue(t))
	until := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	snoozed := write("ask", ask, map[string]any{"snoozed_until": until.Format(time.RFC3339)})
	if at, err := time.Parse(time.RFC3339, *snoozed.SnoozedUntil); err != nil || !at.Equal(until) {
		t.Fatalf("the ask mark snoozed answered %+v, want snoozed_until %s", snoozed, until)
	}
	if woken := write("ask", ask, map[string]any{"snoozed_until": nil}); woken.SnoozedUntil != nil {
		t.Fatalf("the ask mark un-snoozed answered %+v, want no snooze", woken)
	}

	thread := tour.Comment(t, tour.Issue(t))
	if dismissed := write("thread", thread, map[string]any{"dismissed": true, "version": tour.ThreadVersion(t, thread)}); !*dismissed.Dismissed || dismissed.DismissedAt == nil {
		t.Fatalf("the thread mark dismissed under its version answered %+v, want it dismissed", dismissed)
	}
	if restored := write("thread", thread, map[string]any{"dismissed": false}); *restored.Dismissed || restored.DismissedAt != nil {
		t.Fatalf("the thread mark put back answered %+v, want it in the Inbox again", restored)
	}

	for _, query := range []url.Values{{"kind": {"issue"}, "ids": {issue}}, {"ids": {issue}}} {
		listed := apitest.DecodeBody[core.PageForTest[inbox.MarkV2ForTest]](t, tour.Send(t, list, testserver.TourRequest{Query: query, As: alice}, ""))
		if listed.Total != 1 || len(listed.Items) != 1 || listed.Items[0].Kind != "issue" || listed.Items[0].ID != issue || !*listed.Items[0].Pinned {
			t.Fatalf("GET /api/v2/me/marks?%s answered %+v, want the one issue mark written", query.Encode(), listed)
		}
	}
}

func TestAnAskMarkSnoozesUntilATimeWakesOnNullAndRefusesTheRest(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	alice, ask := testserver.TourPerson("alice"), tour.Ask(t, tour.Issue(t))
	patch, get := tour.RequireMounted(t, http.MethodPatch, "/me/marks/{kind}/{id}"), tour.RequireMounted(t, http.MethodGet, "/me/marks/{kind}/{id}")
	path := map[string]string{"kind": "ask", "id": ask}
	until := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	const (
		required  = "snoozed_until is required: the time to snooze the ask until, or null to un-snooze it"
		malformed = "snoozed_until must be an RFC3339 timestamp, or null to un-snooze the ask"
	)
	for _, row := range []struct {
		name    string
		body    map[string]any
		refusal string
		snoozed bool
	}{
		{name: "a time", body: map[string]any{"snoozed_until": until.Format(time.RFC3339)}, snoozed: true},
		{name: "no snoozed_until", body: map[string]any{}, refusal: required, snoozed: true},
		{name: "an empty text", body: map[string]any{"snoozed_until": ""}, refusal: malformed, snoozed: true},
		{name: "a word", body: map[string]any{"snoozed_until": "tomorrow"}, refusal: malformed, snoozed: true},
		{name: "a number", body: map[string]any{"snoozed_until": 5}, refusal: malformed, snoozed: true},
		{name: "null", body: map[string]any{"snoozed_until": nil}},
	} {
		response := tour.Send(t, patch, testserver.TourRequest{Path: path, Body: row.body, As: alice}, "")
		if row.refusal == "" && response.Code != http.StatusOK {
			t.Fatalf("%s: %d %s, want 200", row.name, response.Code, response.Body.String())
		}
		if row.refusal != "" {
			if code, text := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != "SNOOZE_INPUT" || text != row.refusal {
				t.Errorf("%s: %d %s, want 400 SNOOZE_INPUT %q", row.name, response.Code, response.Body.String(), row.refusal)
			}
		}
		read := apitest.WantStatus(t, "the mark after "+row.name, tour.Send(t, get, testserver.TourRequest{Path: path, As: alice}, ""), http.StatusOK)
		stored := apitest.DecodeBody[inbox.MarkV2ForTest](t, read).SnoozedUntil
		if !row.snoozed {
			if stored != nil {
				t.Errorf("%s: the ask is snoozed until %s, want no snooze", row.name, *stored)
			}
			continue
		}
		if stored == nil {
			t.Fatalf("%s: the ask has no snooze, want %s", row.name, until)
		}
		if at, err := time.Parse(time.RFC3339, *stored); err != nil || !at.Equal(until) {
			t.Errorf("%s: the ask is snoozed until %s, want %s", row.name, *stored, until)
		}
	}
}

func TestV2BulkMarksWriteAllOrNothing(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	alice := testserver.TourPerson("alice")
	bulk, get := tour.RequireMounted(t, http.MethodPatch, "/me/marks"), tour.RequireMounted(t, http.MethodGet, "/me/marks/{kind}/{id}")
	pinnedNow := func(t *testing.T, key string) bool {
		t.Helper()
		response := tour.Send(t, get, testserver.TourRequest{Path: map[string]string{"kind": "issue", "id": key}, As: alice}, "")
		if response.Code != http.StatusOK {
			t.Fatalf("read the issue mark on %s: %d %s", key, response.Code, response.Body.String())
		}
		return *apitest.DecodeBody[inbox.MarkV2ForTest](t, response).Pinned
	}
	for _, refused := range []struct {
		name   string
		second func(t *testing.T) map[string]any
		code   string
		taken  func(t *testing.T) map[string]any
	}{
		{
			name: "a snooze already past",
			second: func(t *testing.T) map[string]any {
				return map[string]any{"kind": "ask", "id": tour.Ask(t, tour.Issue(t)), "snoozed_until": time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)}
			},
			code: "SNOOZE_INPUT",
			taken: func(t *testing.T) map[string]any {
				return map[string]any{"kind": "ask", "id": tour.Ask(t, tour.Issue(t)), "snoozed_until": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
			},
		},
		{
			name: "a reply id that is no message of the session",
			second: func(*testing.T) map[string]any {
				return map[string]any{"kind": "agent", "id": apitest.TourRecipient, "read_replies": []string{uuid.NewString()}}
			},
			code: "INVALID_STATE",
			taken: func(*testing.T) map[string]any {
				return map[string]any{"kind": "agent", "id": apitest.TourRecipient, "read_through": time.Now().UTC().Format(time.RFC3339Nano)}
			},
		},
	} {
		t.Run(refused.name, func(t *testing.T) {
			issue, second := tour.Issue(t).Key, refused.second(t)
			events := tour.EventCount(t, "", "")
			first := map[string]any{"kind": "issue", "id": issue, "pinned": true}
			response := tour.Send(t, bulk, testserver.TourRequest{Body: map[string]any{"items": []map[string]any{first, second}}, As: alice}, "")
			if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != refused.code {
				t.Fatalf("a bulk write whose second item the database refuses: %d %s, want 400 %s", response.Code, response.Body.String(), refused.code)
			}
			if pinnedNow(t, issue) {
				t.Fatalf("the refused bulk write left its first item written: issue %s is pinned", issue)
			}
			if after := tour.EventCount(t, "", ""); after != events {
				t.Fatalf("the refused bulk write appended %d events, want none", after-events)
			}
			written := tour.Send(t, bulk, testserver.TourRequest{Body: map[string]any{"items": []map[string]any{first, refused.taken(t)}}, As: alice}, "")
			if updated := apitest.DecodeBody[inbox.MarkUpdatesV2ForTest](t, written); written.Code != http.StatusOK || updated.Updated != 2 || !pinnedNow(t, issue) {
				t.Fatalf("the same bulk write with a second item the database takes: %d %s, want 200 {updated: 2} and the issue pinned",
					written.Code, written.Body.String())
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestV2BulkMarksOfOnePersonAtOnceBothLand(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	bulk := tour.RequireMounted(t, http.MethodPatch, "/me/marks")
	issues := []string{tour.Issue(t).Key, tour.Issue(t).Key}
	threads := []string{tour.Comment(t, tour.Issue(t)), tour.Comment(t, tour.Issue(t))}
	for round := range 10 {
		marks := func(order ...int) testserver.TourRequest {
			var items []map[string]any
			for _, at := range order {
				items = append(items,
					map[string]any{"kind": "issue", "id": issues[at], "pinned": round%2 == at},
					map[string]any{"kind": "thread", "id": threads[at], "read_through": time.Now().UTC().Format(time.RFC3339Nano)},
				)
			}
			return testserver.TourRequest{Body: map[string]any{"items": items}, As: testserver.TourPerson("alice")}
		}
		requests := []*http.Request{tour.Request(t, bulk, marks(0, 1), ""), tour.Request(t, bulk, marks(1, 0), "")}
		responses := make([]*httptest.ResponseRecorder, len(requests))
		var sending sync.WaitGroup
		for index, request := range requests {
			sending.Go(func() { responses[index] = tour.Serve(request) })
		}
		sending.Wait()
		for index, response := range responses {
			if response.Code != http.StatusOK {
				t.Fatalf("round %d: the bulk write %d of two sent at once answered %d %s, want 200", round, index, response.Code, response.Body.String())
			}
		}
	}
}
