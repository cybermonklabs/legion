//go:build testhooks

package access_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// agentEvent is an event that names an agent: its payload as it is stored, as it reaches a reader who
// may not see that agent, and as it reaches one who sees the agent and not its conversation. HOLDER
// stands for the agent's id and TITLE for its title.
type agentEvent struct{ kind, stored, hidden, untitled string }

func (event agentEvent) of(agent string) agentEvent {
	named := strings.NewReplacer("HOLDER", agent, "TITLE", agentTitles[agent])
	return agentEvent{event.kind, named.Replace(event.stored), named.Replace(event.hidden), named.Replace(event.untitled)}
}

const (
	eventPost     = `"5a660655-04ad-4ce0-8a9b-93dd03c412b7"`
	eventRole     = `"role:` + openRole + `"`
	holderID      = `"HOLDER"`
	unfitHolder   = `"session HOLDER (TITLE) does not advertise btw"`
	untitledUnfit = `"session HOLDER does not advertise btw"`
	unclaimedRole = `"no holder for role ` + openRole + `"`
	ownReport     = `"the tool stopped at step 3"`
	untoldReport  = `"the reason is not shown to you"`
)

func deliveryEvents() []agentEvent {
	messageReceipt := func(target, session, title, outcome string) string {
		return `{"message_id":` + eventPost + `,"attempt":1,"delivery":"btw","session_id":` + session + `,"target":` + target + `,"title":` + title + `,` + outcome + `}`
	}
	return []agentEvent{
		{"message.delivery", messageReceipt(eventRole, holderID, `"TITLE"`, `"state":"failed","error":`+unfitHolder),
			messageReceipt(eventRole, `""`, `""`, `"state":"failed","error":`+unclaimedRole),
			messageReceipt(eventRole, holderID, `""`, `"state":"failed","error":`+untitledUnfit)},
	}
}

func (w *agentWorld) record(t *testing.T, events []agentEvent) (ids []int64) {
	t.Helper()
	apitest.AccessWrite(t, w.Rig.Database, "append the events", func(tx pgx.Tx) error {
		for _, event := range events {
			written, err := w.Rig.Deps.Events.Append(context.Background(), tx, model.Event{
				IssueKey: &w.Seen.Issue, Type: event.kind, Actor: model.Actor{Kind: "user", ID: apitest.SightControl}, Payload: json.RawMessage(event.stored),
			})
			if err != nil {
				return err
			}
			ids = append(ids, written.ID)
		}
		return nil
	})
	return ids
}

func (w *agentWorld) eventPaths(since int64) map[string]string {
	return map[string]string{
		"the event log of version 1":       fmt.Sprintf("/api/v1/events/log?after=%d&limit=200", since),
		"the event log of version 2":       fmt.Sprintf("/api/v2/events?after=%d&limit=200", since),
		"the issue's history of version 1": "/api/v1/issues/" + w.Seen.Issue + "/events?limit=200",
		"the issue's history of version 2": "/api/v2/issues/" + w.Seen.Issue + "/events?limit=200",
	}
}

func eventsRead(t *testing.T, path string, response *httptest.ResponseRecorder) map[int64]apitest.FeedEvent {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", path, response.Code, response.Body)
	}
	var listed []apitest.FeedEvent
	if strings.HasPrefix(path, "/api/v2/") {
		listed = apitest.DecodeBody[core.LogPage[apitest.FeedEvent]](t, response).Items
	} else {
		listed = apitest.DecodeBody[[]apitest.FeedEvent](t, response)
	}
	events := make(map[int64]apitest.FeedEvent, len(listed))
	for _, event := range listed {
		events[event.ID] = event
	}
	return events
}

func requirePayload(t *testing.T, what string, got json.RawMessage, want string) {
	t.Helper()
	var read, expected any
	if err := json.Unmarshal([]byte(want), &expected); err != nil {
		t.Fatalf("decode the payload that %s is held to, %s: %v", what, want, err)
	}
	if err := json.Unmarshal(got, &read); err != nil || !reflect.DeepEqual(read, expected) {
		t.Errorf("%s reads\n%s, want\n%s", what, got, want)
	}
}

func TestAnEventTellsOfItsAgentOnlyToWhoMaySeeIt(t *testing.T) {
	t.Parallel()
	var events []agentEvent
	var ids []int64
	openly := map[string]map[int64]apitest.FeedEvent{}
	w := newAgentWorld(t, func(w *agentWorld) {
		for _, agent := range []string{secretAgent, seenAgent} {
			for _, event := range deliveryEvents() {
				events = append(events, event.of(agent))
			}
		}
		ids = w.record(t, events)
		for name, path := range w.eventPaths(ids[0] - 1) {
			openly[name] = eventsRead(t, path, w.as(t, apitest.SightOutsider, http.MethodGet, path, nil))
		}
	})
	asStored := func(what string, read, want map[int64]apitest.FeedEvent) {
		t.Helper()
		for _, id := range ids {
			if !bytes.Equal(read[id].Payload, want[id].Payload) || len(want[id].Payload) == 0 {
				t.Errorf("%s of event %d reads\n%s, want what a public deployment reads:\n%s", what, id, read[id].Payload, want[id].Payload)
			}
		}
	}
	for name, path := range w.eventPaths(ids[0] - 1) {
		asStored(name+" as who sees the agents", eventsRead(t, path, w.as(t, apitest.SightControl, http.MethodGet, path, nil)), openly[name])
		for _, login := range []string{apitest.SightOutsider, apitest.SightRestricted} {
			if login == apitest.SightRestricted && !strings.Contains(path, "/issues/") {
				if response := w.as(t, login, http.MethodGet, path, nil); response.Code != http.StatusForbidden {
					t.Errorf("%s as %s: %d, want 403 for a limited member", name, login, response.Code)
				}
				continue
			}
			read := eventsRead(t, path, w.as(t, login, http.MethodGet, path, nil))
			for index, id := range ids {
				want := events[index].hidden
				if index >= len(ids)/2 {
					want = events[index].untitled
				}
				requirePayload(t, fmt.Sprintf("%s of %s as %s", events[index].kind, name, login), read[id].Payload, want)
			}
		}
	}
}

func TestAnIssueNamesItsHolderOnlyToWhoMaySeeIt(t *testing.T) {
	t.Parallel()
	w := newAgentWorld(t, func(w *agentWorld) { w.claimedBy(t, w.Seen.Issue, secretAgent) })
	testserver.SeedMember(t, w.Rig.Database, w.Rig.Deps, apitest.SightControl, "full", apitest.SightHidden)
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/issues/" + w.Seen.Issue
		type issueRead struct {
			Claim *model.IssueClaim `json:"claim"`
		}
		told := apitest.DecodeBody[issueRead](t, w.as(t, apitest.SightControl, http.MethodGet, path, nil))
		if told.Claim == nil || told.Claim.Actor.ID != secretAgent || told.Claim.Actor.Origin == nil {
			t.Errorf("GET %s as who sees the holder: %+v, want the holder and its place", path, told.Claim)
		}
		response := w.as(t, apitest.SightOutsider, http.MethodGet, path, nil)
		requireNamesNoSecret(t, "GET "+path, response.Body.String())
		if shown := apitest.DecodeBody[issueRead](t, response); shown.Claim == nil || shown.Claim.Actor != (model.Actor{Kind: "system", ID: "dispatch"}) {
			t.Errorf("GET %s as an outsider: %+v, want the system as the holder", path, shown.Claim)
		}
	}
}
