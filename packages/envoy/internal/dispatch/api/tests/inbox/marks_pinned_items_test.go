//go:build testhooks

package inbox_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type pinnedItem struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// TestPinnedItemsAreNamedByKindAndIDAndKeepTheirStoredStrings pins things on one issue at /me/marks and at the old route. The
// marks name a message as a comment; the old route, the column and the event keep the word message. A write keeps the string
// of each item that the column holds, also of a message that the writer no longer reads, and behind them what the column holds
// that is no pinned item, which no mark lists and which stays when the list is emptied. A write of the list that the mark holds
// leaves the column in its order, and its event names no changed field. An item that the list names twice, in
// any form of its id, is pinned once. An id that no stored string holds is looked up once for the whole list, and a hidden
// message is stored as a missing one is.
func TestPinnedItemsAreNamedByKindAndIDAndKeepTheirStoredStrings(t *testing.T) {
	t.Parallel()
	sent := &storetest.SentStatements{}
	served := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Store: storetest.SentStore(t, storetest.Open(t), sent)})
	rig := seenRig{handler: served.Handler, database: served.Database, deps: served.Deps, agentOf: served.AgentOf}
	apitest.CreateTestProject(t, rig.handler, countsPublicProject, countsPrivateProject)
	issue, other, private := rig.issue(t, countsPublicProject), rig.issue(t, countsPublicProject), rig.issue(t, countsPrivateProject)
	message, later := rig.issueMessage(t, issue, "lamp"), rig.issueMessage(t, issue, "lamp")
	hidden, laterHidden, missing := rig.issueMessage(t, private, "lamp"), rig.issueMessage(t, private, "lamp"), uuid.NewString()
	comment := rig.comments(t, "/api/v1/issues/"+issue+"/comments", "lamp", map[string]any{})

	pin := func(seq int, items ...pinnedItem) *httptest.ResponseRecorder {
		t.Helper()
		return rig.send(t, http.MethodPatch, "/api/v2/me/marks/issue/"+issue, map[string]any{"pinned_items": append([]pinnedItem{}, items...), "seq": seq})
	}
	listed := func(what string, response *httptest.ResponseRecorder) []pinnedItem {
		t.Helper()
		return apitest.DecodeBody[struct {
			PinnedItems []pinnedItem `json:"pinned_items"`
		}](t, apitest.WantStatus(t, what, response, http.StatusOK)).PinnedItems
	}
	require := func(when string, items []pinnedItem, pins ...string) {
		t.Helper()
		if got := listed("read the mark", rig.send(t, http.MethodGet, "/api/v2/me/marks/issue/"+issue, nil)); !slices.Equal(got, items) {
			t.Errorf("%s, the mark lists %v, want %v", when, got, items)
		}
		states := apitest.WantStatus(t, "read the old states", rig.send(t, http.MethodGet, "/api/v1/me/state", nil), http.StatusOK)
		held := map[string][]string{"the old route": apitest.DecodeBody[map[string]model.UserIssueState](t, states)[issue].Dismissed}
		for where, query := range map[string]string{
			"the column": `select dismissed from user_issue_state where login = $1 and issue_key = $2`,
			"the event":  `select payload->'state'->'dismissed' from events where type = 'user_state.updated' and payload->>'login' = $1 and $2 <> '' order by id desc limit 1`,
		} {
			var stored []string
			if err := rig.database.Pool.QueryRow(t.Context(), query, seenReader, issue).Scan(&stored); err != nil {
				t.Fatalf("read %s: %v", where, err)
			}
			held[where] = stored
		}
		for where, got := range held {
			if !slices.Equal(got, pins) {
				t.Errorf("%s, %s holds %q, want %q", when, where, got, pins)
			}
		}
	}
	lookups := func(since int) (count int) {
		for _, statement := range sent.StatementsSince(since) {
			if strings.Contains(statement.SQL, "select m.id::text from messages m where m.id = any") {
				count++
			}
		}
		return count
	}

	before := sent.StatementCount()
	items := []pinnedItem{{"comment", message}, {"comment", comment}, {"comment", later}, {"ask", "a-1"}, {"handoff", "h-1"}, {"event", "7"}}
	again := []pinnedItem{{"comment", message}, {"comment", strings.ToUpper(later)}, {"event", "7"}}
	if answered := listed("pin at /me/marks", pin(1, slices.Concat(items, again)...)); !slices.Equal(answered, items) {
		t.Errorf("the write answers %v, want %v", answered, items)
	}
	if count := lookups(before); count != 1 {
		t.Errorf("three new comments take %d lookups, want 1", count)
	}
	require("after a pin at /me/marks", items, "pinned_items:message:"+message, "pinned_items:comment:"+comment, "pinned_items:message:"+later,
		"pinned_items:ask:a-1", "pinned_items:handoff:h-1", "pinned_items:event:7")

	others := []string{"kept", "pinned_items:note:1", "pinned_items:ask:", "ask:a-1", "pinned_items:event"}
	pinned := []string{"pinned_items:message:" + hidden, "pinned_items:comment:" + message, "pinned_items:message:" + message, "pinned_items:event:7"}
	apitest.WantStatus(t, "pin at the old route", rig.send(t, http.MethodPut, "/api/v1/me/issues/"+issue+"/state",
		map[string]any{"dismissed": slices.Concat(others, pinned), "seq": 2}), http.StatusOK)
	items = []pinnedItem{{"comment", hidden}, {"comment", message}, {"event", "7"}}
	require("after a pin at the old route", items, slices.Concat(others, pinned)...)

	rig.makePrivate(t)
	rig.revoke(t)
	before = sent.StatementCount()
	listed("repeat the list", pin(3, items...))
	if count := lookups(before); count != 0 {
		t.Errorf("a list whose items are all stored takes %d lookups, want none", count)
	}
	pinned = slices.Concat(others, pinned)
	require("after a write of the list that the mark held", items, pinned...)
	var changed []string
	if err := rig.database.Pool.QueryRow(t.Context(), `select payload->'changed' from events where type = 'user_state.updated' and payload->>'login' = $1
		and payload->'state'->>'seq' = '3' order by id desc limit 1`, seenReader).Scan(&changed); err != nil {
		t.Fatalf("read the event of the write of the list that the mark held: %v", err)
	}
	if len(changed) != 0 {
		t.Errorf("the event of the write of the list that the mark held names %v as changed, want none", changed)
	}

	if stale := apitest.DecodeBody[struct {
		Code  string
		State struct {
			PinnedItems []pinnedItem `json:"pinned_items"`
		}
	}](t, apitest.WantStatus(t, "a second tab's write at the same seq", pin(3, pinnedItem{"event", "8"}), http.StatusConflict)); stale.Code != "PRECONDITION_FAILED" || !slices.Equal(stale.State.PinnedItems, items) {
		t.Errorf("a second tab's write at the same seq answers %+v, want PRECONDITION_FAILED and the items %v", stale, items)
	}
	require("after a second tab's write at the same seq", items, pinned...)

	for refused, code := range map[string]string{
		`[{"kind":"event","id":"8"},{"kind":"note","id":"1"}]`: "INVALID_INPUT", `[{"kind":"message","id":"` + message + `"}]`: "INVALID_INPUT", `[{"id":"1"}]`: "INVALID_INPUT",
		`[{"kind":"event","id":"8"},{"kind":"ask","id":""}]`: "INVALID_INPUT", `[{"kind":"ask"}]`: "INVALID_INPUT", `["pinned_items:event:8"]`: "INVALID_JSON",
	} {
		for path, body := range map[string]map[string]any{
			"/api/v2/me/marks/issue/" + issue: {"pinned_items": json.RawMessage(refused), "seq": 4},
			"/api/v2/me/marks": {"items": []map[string]any{{"kind": "issue", "id": other, "pinned": true},
				{"kind": "issue", "id": issue, "pinned_items": json.RawMessage(refused), "seq": 4}}},
		} {
			code := code
			if path == "/api/v2/me/marks" {
				code = "INVALID_INPUT"
			}
			response := rig.send(t, http.MethodPatch, path, body)
			if got, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || got != code {
				t.Errorf("PATCH %s with pinned_items %s: %d %s, want 400 %s", path, refused, response.Code, response.Body.String(), code)
			}
		}
	}
	require("after the refused writes", items, pinned...)
	if _, marked := apitest.DecodeBody[map[string]model.UserIssueState](t, rig.send(t, http.MethodGet, "/api/v1/me/state", nil))[other]; marked {
		t.Errorf("a refused list wrote its mark on %s", other)
	}

	items = []pinnedItem{{"event", "7"}}
	listed("take the messages away", pin(4, items...))
	pinned = slices.Concat([]string{"pinned_items:event:7"}, others)
	require("after a write without the messages that the mark held", items, pinned...)
	listed("pin the same event again", pin(5, pinnedItem{"event", "7"}, pinnedItem{"event", "7"}))
	require("after a write that names its one item twice", items, pinned...)
	apitest.WantStatus(t, "pin the hidden message at the old route", rig.send(t, http.MethodPut, "/api/v1/me/issues/"+issue+"/state",
		map[string]any{"dismissed": append([]string{"pinned_items:message:" + hidden}, others...), "seq": 6}), http.StatusOK)

	items = []pinnedItem{{"comment", laterHidden}, {"comment", missing}, {"comment", "no-id"}, {"comment", hidden}, {"comment", later}}
	listed("pin a hidden message and a missing one", pin(7, append(slices.Clone(items), pinnedItem{"comment", hidden})...))
	require("after a pin of a hidden message and a missing one", items, slices.Concat([]string{"pinned_items:comment:" + laterHidden, "pinned_items:comment:" + missing,
		"pinned_items:comment:no-id", "pinned_items:message:" + hidden, "pinned_items:message:" + later}, others)...)

	listed("empty the list", pin(8))
	require("after a write that empties the list", nil, others...)
}
