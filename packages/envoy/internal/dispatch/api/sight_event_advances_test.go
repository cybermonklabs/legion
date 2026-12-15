package api

// sight_event_advances_test.go holds the advances an issue event's payload carries to the rule the
// issue read holds them to (holdInheritedAdvances): a priority an issue inherits only through an
// issue its reader does not see is none to that reader, in every event read that carries the issue.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// sightAdvancesEvent is what the test reads of one event: its type and its payload.
type sightAdvancesEvent struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

// inherits reports whether event is an issue event of the issue key whose advances say it
// inherits priority.
func (event sightAdvancesEvent) inherits(t *testing.T, key, priority string) bool {
	t.Helper()
	if !strings.HasPrefix(event.Type, "issue.") {
		return false
	}
	var payload struct {
		Key      string               `json:"key"`
		Advances []model.IssueAdvance `json:"advances"`
	}
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		t.Fatalf("read the payload of a %s event: %v: %.600s", event.Type, err, event.Payload)
	}
	return payload.Key == key && slices.Contains(payload.Advances, model.IssueAdvance{ID: priority, Inherited: true})
}

// TestAnEventInheritsNoPriorityThroughAHiddenIssue: while every project is public, a HIDDEN issue
// advances one priority and a SEEN issue another; under, a SEEN issue whose parent is the HIDDEN
// one, and underSeen, a SEEN issue whose parent is the SEEN one, are each renamed, so each has an
// issue.updated whose advances say it inherits its parent's priority. Once HIDDEN is private,
// sightOutsider's reads of under's feed (/api/v1, read twice so the second is answered from the
// kept page, and /api/v2) and of the event log (/api/v1/events/log and /api/v2/events) hold no
// event of under whose advances name the HIDDEN issue's priority, and the event log still holds
// underSeen's events naming the SEEN issue's; sightControl, who sees HIDDEN, reads under's inherited
// priority in each read.
//
// Control: change leftOutHiddenNames's `if left = leaveOutInheritedAdvances(…) || left; !left` to
// `if !left`, and every read sightOutsider makes names the priority under inherits through HIDDEN's
// issue.
func TestAnEventInheritsNoPriorityThroughAHiddenIssue(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{testHooks: true})
	var hiddenPriority, seenPriority, under, underSeen string
	sightFixtureOn(t, rig, func(*sightFixture) {
		priority := func(id, title string) string {
			t.Helper()
			return createTestPriority(t, rig.handler, map[string]any{"id": id, "title": title, "owner": "alice"}, "alice").ID
		}
		file := func(body map[string]any) string {
			t.Helper()
			body["force"] = true
			return createAdvancingIssue(t, rig.handler, body, "alice").Key
		}
		hiddenPriority = priority("sight-event-hidden", "A priority a HIDDEN issue advances")
		seenPriority = priority("sight-event-seen", "A priority a SEEN issue advances")
		above := file(map[string]any{"project": sightHidden, "title": "A HIDDEN issue that advances a priority", "advances": []string{hiddenPriority}})
		seenAbove := file(map[string]any{"project": sightSeen, "title": "A SEEN issue that advances a priority", "advances": []string{seenPriority}})
		under = file(map[string]any{"project": sightSeen, "title": "A SEEN issue under HIDDEN's", "parent": above})
		underSeen = file(map[string]any{"project": sightSeen, "title": "A SEEN issue under SEEN's", "parent": seenAbove})
		for _, key := range []string{under, underSeen} {
			if renamed := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+key,
				map[string]any{"title": "Renamed " + key}, "alice"); renamed.Code != http.StatusOK {
				t.Fatalf("rename %s: %d %s", key, renamed.Code, renamed.Body.String())
			}
		}
		awaitBackgroundWrites(t, rig.served)
	})
	events := func(path, login string) []sightAdvancesEvent {
		t.Helper()
		response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s as %s: %d %.600s", path, login, response.Code, response.Body.String())
		}
		var listed []sightAdvancesEvent
		if json.Unmarshal(response.Body.Bytes(), &listed) == nil {
			return listed
		}
		var paged struct {
			Items []sightAdvancesEvent `json:"items"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &paged); err != nil {
			t.Fatalf("read the events of %s as %s: %v: %.600s", path, login, err, response.Body.String())
		}
		return paged.Items
	}
	count := func(listed []sightAdvancesEvent, key, priority string) int {
		t.Helper()
		inheriting := 0
		for _, event := range listed {
			if event.inherits(t, key, priority) {
				inheriting++
			}
		}
		return inheriting
	}
	feedV1 := "/api/v1/issues/" + under + "/events"
	logs := []string{fmt.Sprintf("/api/v1/events/log?limit=%d", maxEventReplay), fmt.Sprintf("/api/v2/events?limit=%d", maxEventReplay)}
	for _, login := range []string{sightOutsider, sightControl} {
		for _, read := range slices.Concat([]string{feedV1, feedV1, "/api/v2/issues/" + under + "/events"}, logs) {
			listed := events(read, login)
			inherited := count(listed, under, hiddenPriority)
			switch {
			case login == sightOutsider && inherited != 0:
				t.Errorf("%s as %s holds %d events of %s whose advances inherit %s through HIDDEN's issue, want none",
					read, login, inherited, under, hiddenPriority)
			case login == sightControl && inherited == 0:
				t.Errorf("%s as %s, who sees HIDDEN, holds no event of %s whose advances inherit %s", read, login, under, hiddenPriority)
			}
			if slices.Contains(logs, read) && count(listed, underSeen, seenPriority) == 0 {
				t.Errorf("%s as %s holds no event of %s whose advances inherit %s through SEEN's issue", read, login, underSeen, seenPriority)
			}
		}
	}
}
