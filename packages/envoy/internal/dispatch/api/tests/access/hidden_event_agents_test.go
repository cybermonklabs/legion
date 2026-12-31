//go:build testhooks

package access_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// agentEvent is an event that names an agent: its payload as it is stored, as it reaches a reader who
// may not see that agent, and as it reaches one who sees the agent and not its conversation. HOLDER
// stands for the agent's id and TITLE for its title.
type agentEvent struct{ kind, stored, hidden, untitled string }

func (event agentEvent) of(agent string) agentEvent {
	named := strings.NewReplacer("HOLDER", agent, "TITLE", agentTitles[agent])
	return agentEvent{event.kind, named.Replace(event.stored), named.Replace(event.hidden), named.Replace(event.untitled)}
}

func (event agentEvent) readBy(login, agent string) string {
	switch {
	case login == apitest.SightControl:
		return event.stored
	case agent == secretAgent:
		return event.hidden
	}
	return event.untitled
}

const (
	eventPost      = `"5a660655-04ad-4ce0-8a9b-93dd03c412b7"`
	eventRole      = `"role:` + openRole + `"`
	eventSession   = `"session:HOLDER"`
	eventTime      = `"2026-12-27T10:00:00Z"`
	holderID       = `"HOLDER"`
	holderTitle    = `"TITLE"`
	holderEnvelope = `"envelope-for-the-holder"`
	unfitHolder    = `"session HOLDER (TITLE) does not advertise btw"`
	untitledUnfit  = `"session HOLDER does not advertise btw"`
	unclaimedRole  = `"no holder for role ` + openRole + `"`
	unknownSession = `"no live session HOLDER"`
	ownReport      = `"the tool stopped at step 3"`
	untoldReport   = `"the reason is not shown to you"`
	pastBound      = `"not sent: the relay could not send it within 24 hours of its write"`
)

func deliveryEvents() []agentEvent {
	messageReceipt := func(target, session, title, outcome string) string {
		return `{"message_id":` + eventPost + `,"attempt":1,"delivery":"btw","session_id":` + session + `,"target":` + target + `,"title":` + title + `,` + outcome + `}`
	}
	commentReceipt := func(target, session, outcome string) string {
		return `{"comment_id":` + eventPost + `,"ask_id":null,"target":` + target + `,"attempt":1,"delivery":"btw","session_id":` + session + `,"reply_id":null,` + outcome + `}`
	}
	accepted := func(target, session string) string {
		return `{"message_id":` + eventPost + `,"attempt":1,"session_id":` + session + `,"accepted_as":"user_turn","target":` + target + `}`
	}
	withdrawn := func(target, session string) string {
		return `{"message_id":` + eventPost + `,"attempt":1,"session_id":` + session + `,"target":` + target + `,"turn_id":"turn-1"}`
	}
	removal := func(session, rest string) string {
		return `{` + session + `"by":{"kind":"user","id":"` + apitest.SightControl + `"},"topics":["notifications.dispatch.issue.` + apitest.SightSeen + `.>"],` + rest + `}`
	}
	const sent, failed = `"state":"sent"`, `"state":"failed","error":`
	events := []agentEvent{
		{"message.delivery", messageReceipt(eventRole, holderID, holderTitle, sent), messageReceipt(eventRole, `""`, `""`, sent), messageReceipt(eventRole, holderID, `""`, sent)},
		{"message.delivery", messageReceipt(eventRole, holderID, holderTitle, failed+unfitHolder),
			messageReceipt(eventRole, `""`, `""`, failed+unclaimedRole), messageReceipt(eventRole, holderID, `""`, failed+untitledUnfit)},
		{"message.delivery", messageReceipt(eventSession, holderID, holderTitle, failed+unfitHolder),
			messageReceipt(eventSession, holderID, `""`, failed+unknownSession), messageReceipt(eventSession, holderID, `""`, failed+untitledUnfit)},
		{"message.delivery", messageReceipt(eventRole, `""`, `""`, failed+unfitHolder),
			messageReceipt(eventRole, `""`, `""`, failed+unclaimedRole), messageReceipt(eventRole, `""`, `""`, failed+untitledUnfit)},
		{"message.delivery", messageReceipt(eventRole, holderID, holderTitle, failed+ownReport),
			messageReceipt(eventRole, `""`, `""`, failed+unclaimedRole), messageReceipt(eventRole, holderID, `""`, failed+untoldReport)},
		{"message.delivery", messageReceipt(eventRole, holderID, holderTitle, failed+pastBound),
			messageReceipt(eventRole, `""`, `""`, failed+pastBound), messageReceipt(eventRole, holderID, `""`, failed+pastBound)},
		{"comment.delivery", commentReceipt(eventRole, holderID, sent), commentReceipt(eventRole, `null`, sent), commentReceipt(eventRole, holderID, sent)},
		{"comment.delivery", commentReceipt(eventRole, holderID, failed+unfitHolder),
			commentReceipt(eventRole, `null`, failed+unclaimedRole), commentReceipt(eventRole, holderID, failed+untitledUnfit)},
		{"comment.delivery", commentReceipt(eventSession, holderID, failed+unfitHolder),
			commentReceipt(eventSession, `null`, failed+unknownSession), commentReceipt(eventSession, holderID, failed+untitledUnfit)},
		{"message.accepted", accepted(eventRole, holderID), accepted(eventRole, `""`), accepted(eventRole, holderID)},
		{"message.accepted", accepted(eventSession, holderID), accepted(eventSession, holderID), accepted(eventSession, holderID)},
		{"message.withdrawn", withdrawn(eventRole, holderID), withdrawn(eventRole, `""`), withdrawn(eventRole, holderID)},
		{"subscription.remove_requested", removal(`"session_id":"HOLDER",`, `"pending":true`), removal(``, `"pending":true`), removal(`"session_id":"HOLDER",`, `"pending":true`)},
		{"subscription.removed", removal(`"session_id":"HOLDER",`, `"request_event_id":1`), removal(``, `"request_event_id":1`), removal(`"session_id":"HOLDER",`, `"request_event_id":1`)},
	}

	outcome := func(session, envelope, state, failure string) string {
		return `"attempt":1,"delivery":"btw","session_id":` + session + `,"envelope_id":` + envelope + `,"duplicate":false,"state":"` + state + `","error":` + failure + `,"reply_id":null,"created_at":` + eventTime
	}
	comment := func(mentioned, envelope, failure string) string {
		attempt := func(outcome, resolution string) string {
			return `{"comment_id":` + eventPost + `,"target":` + eventRole + `,"resolve_error":` + resolution + `,` + outcome + `}`
		}
		return `{"id":` + eventPost + `,"body":"Readable","mentions":[{"target":` + eventRole + `,"delivery":"btw","session_id":` + mentioned + `},` +
			`{"target":"session:` + seenAgent + `","delivery":"btw","session_id":"` + seenAgent + `"}],"deliveries":[` +
			attempt(outcome(mentioned, envelope, "sent", `null`), `null`) + `,` + attempt(outcome(mentioned, `null`, "failed", failure), failure) + `]}`
	}
	for _, kind := range []string{
		"comment.created", "comment.answered", "comment.edited", "comment.deleted", "comment.resolved", "comment.reopened", "comment.anchor_refreshed",
		"suggestion.accepted", "suggestion.rejected",
	} {
		events = append(events, agentEvent{kind, comment(holderID, holderEnvelope, unfitHolder), comment(`null`, `null`, unclaimedRole), comment(holderID, holderEnvelope, untitledUnfit)})
	}
	message := func(session, envelope, failure string) string {
		attempt := func(outcome string) string {
			return `{"message_id":` + eventPost + `,"requested_by":null,` + outcome + `}`
		}
		return `{"id":` + eventPost + `,"body":"Readable","target":` + eventRole + `,"deliveries":[` +
			attempt(outcome(session, envelope, "sent", `null`)) + `,` + attempt(outcome(session, `null`, "failed", failure)) + `]}`
	}
	for _, kind := range []string{"message.created", "message.answered", "message.edited", "message.deleted"} {
		events = append(events, agentEvent{kind, message(holderID, holderEnvelope, unfitHolder), message(`""`, `null`, unclaimedRole), message(holderID, holderEnvelope, untitledUnfit)})
	}
	claim := func(holder string) string { return `{"actor":` + holder + `,"at":` + eventTime + `}` }
	const system, session = `{"kind":"system","id":"dispatch"}`, `{"kind":"session","id":"HOLDER"}`
	const placed = `{"kind":"session","id":"HOLDER","origin":{"session_title":"TITLE","cwd":"/srv/TITLE"}}`
	claimed := func(holder, previous string) string {
		return `{"status":"in_progress","claim":` + holder + `,"previous_claim":` + previous + `,"reason":"takeover"}`
	}
	return append(events,
		agentEvent{"issue.claimed", claimed(claim(placed), `null`), claimed(claim(system), `null`), claimed(claim(session), `null`)},
		agentEvent{"issue.released", claimed(`null`, claim(placed)), claimed(`null`, claim(system)), claimed(`null`, claim(session))},
	)
}

type agentLog struct {
	agent  string
	ids    []int64
	events []agentEvent
}

func (w *agentWorld) logged(t *testing.T, agent string) agentLog {
	t.Helper()
	log := agentLog{agent: agent}
	apitest.AccessWrite(t, w.Rig.Database, "store the events", func(tx pgx.Tx) error {
		for _, event := range deliveryEvents() {
			event = event.of(agent)
			var id int64
			if err := tx.QueryRow(context.Background(), `
				with next as (update issues set last_seq = last_seq + 1 where key = $1 returning last_seq)
				insert into events (issue_key, seq, type, actor, payload, notify)
				select $1, next.last_seq, $2, jsonb_build_object('kind', 'user', 'id', $3::text), $4::text::jsonb, false from next returning id
			`, w.Seen.Issue, event.kind, apitest.SightControl, event.stored).Scan(&id); err != nil {
				return err
			}
			log.ids, log.events = append(log.ids, id), append(log.events, event)
		}
		return nil
	})
	return log
}

func (log agentLog) requireReadBy(t *testing.T, how, login string, read, stored map[int64]apitest.FeedEvent) {
	t.Helper()
	for index, id := range log.ids {
		event := log.events[index]
		want, what := event.readBy(login, log.agent), fmt.Sprintf("%s of %s in %s as %s", event.kind, log.agent, how, login)
		var got, expected any
		if err := json.Unmarshal([]byte(want), &expected); err != nil {
			t.Fatalf("decode the payload that %s is held to, %s: %v", what, want, err)
		}
		if err := json.Unmarshal(read[id].Payload, &got); err != nil || !reflect.DeepEqual(got, expected) {
			t.Errorf("%s reads\n%s, want\n%s", what, read[id].Payload, want)
		}
		if want == event.stored && !bytes.Equal(read[id].Payload, stored[id].Payload) {
			t.Errorf("%s reads\n%s, want the stored bytes\n%s", what, read[id].Payload, stored[id].Payload)
		}
	}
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

func (w *agentWorld) questionsOf(ask func()) (sights, pages int) {
	from := w.statements.Count()
	ask()
	for _, statement := range w.statements.Since(from) {
		if strings.Contains(statement.Sql, "asked(id)") {
			sights++
		}
		if strings.Contains(statement.Sql, "'previous_claim', p.payload") {
			pages++
		}
	}
	return sights, pages
}

func TestAnEventTellsOfItsAgentOnlyToWhoMaySeeIt(t *testing.T) {
	t.Parallel()
	var logs []agentLog
	var since int64
	openly := map[string]map[int64]apitest.FeedEvent{}
	w := newAgentWorld(t, func(w *agentWorld) {
		since = apitest.EventHead(t, w.Rig.Database)
		logs = []agentLog{w.logged(t, secretAgent), w.logged(t, seenAgent)}
		for name, path := range w.eventPaths(since) {
			sights, pages := w.questionsOf(func() { openly[name] = eventsRead(t, path, w.as(t, apitest.SightOutsider, http.MethodGet, path, nil)) })
			if sights+pages != 0 {
				t.Errorf("%s of a public deployment asks %d times for the agents of a page and %d times of its reader's sight, want no question", name, pages, sights)
			}
		}
	})
	for name, path := range w.eventPaths(since) {
		for _, login := range []string{apitest.SightControl, apitest.SightOutsider, apitest.SightRestricted} {
			if login == apitest.SightRestricted && !strings.Contains(path, "/issues/") {
				if response := w.as(t, login, http.MethodGet, path, nil); response.Code != http.StatusForbidden {
					t.Errorf("%s as %s: %d, want 403 for a limited member", name, login, response.Code)
				}
				continue
			}
			var read map[int64]apitest.FeedEvent
			if sights, _ := w.questionsOf(func() { read = eventsRead(t, path, w.as(t, login, http.MethodGet, path, nil)) }); sights != 1 {
				t.Errorf("%s as %s asks %d times what its reader may be told of agents, want once for the page", name, login, sights)
			}
			for _, log := range logs {
				log.requireReadBy(t, name, login, read, openly[name])
			}
		}
	}
}

func eventsThrough(t *testing.T, client *testserver.SocketClient, last int64) map[int64]apitest.FeedEvent {
	t.Helper()
	read := map[int64]apitest.FeedEvent{}
	for {
		_, event := testserver.NextEvent(t, client, "events")
		read[event.ID] = event
		if event.ID >= last {
			return read
		}
	}
}

func TestALivePageTellsOfAnEventsAgentOnlyToWhoMaySeeIt(t *testing.T) {
	t.Parallel()
	w := newAgentWorld(t, func(*agentWorld) {})
	dial := accessCaseLiveSockets(t, w.Rig.Handler, w.Rig.Database)
	live := map[string]*testserver.SocketClient{}
	for _, login := range []string{apitest.SightControl, apitest.SightOutsider} {
		live[login] = dial(apitest.AsUser(login))
		testserver.SubscribeEvents(t, live[login], "events", nil)
	}
	since := apitest.EventHead(t, w.Rig.Database)
	path := w.eventPaths(since)["the event log of version 1"]
	var logs []agentLog
	var stored map[int64]apitest.FeedEvent
	for _, agent := range []string{secretAgent, seenAgent} {
		log := w.logged(t, agent)
		stored = eventsRead(t, path, w.as(t, apitest.SightControl, http.MethodGet, path, nil))
		for login, client := range live {
			log.requireReadBy(t, "the live page", login, eventsThrough(t, client, log.ids[len(log.ids)-1]), stored)
		}
		logs = append(logs, log)
	}
	for login := range live {
		var read map[int64]apitest.FeedEvent
		sights, _ := w.questionsOf(func() {
			client := dial(apitest.AsUser(login))
			if start := testserver.SubscribeEventsStart(t, client, "events", &since); !start.ReplayComplete {
				t.Fatalf("the replay of %s leaves out events: %+v", login, start)
			}
			read = eventsThrough(t, client, logs[1].ids[len(logs[1].ids)-1])
		})
		if sights != 1 {
			t.Errorf("the replay of %s asks %d times what its reader may be told of agents, want once for the page", login, sights)
		}
		for _, log := range logs {
			log.requireReadBy(t, "the replay", login, read, stored)
		}
	}
}

func TestAKeptEventListForgetsAnAgentThatBecomesHidden(t *testing.T) {
	t.Parallel()
	var log agentLog
	w := newAgentWorld(t, func(w *agentWorld) { log = w.logged(t, seenAgent) })
	w.tie(t, seenAgent, apitest.SightOutsider)
	read := func(path, etag string) *httptest.ResponseRecorder {
		request := apitest.NewDispatchRequest(t, http.MethodGet, path, nil, apitest.SightOutsider)
		if etag != "" {
			request.Header.Set("If-None-Match", etag)
		}
		response := httptest.NewRecorder()
		w.Rig.Handler.ServeHTTP(response, request)
		return response
	}
	paths, etags := w.eventPaths(log.ids[0]-1), map[string]string{}
	for name, path := range paths {
		first := read(path, "")
		log.requireReadBy(t, name+", before,", apitest.SightControl, eventsRead(t, path, first), eventsRead(t, path, w.as(t, apitest.SightControl, http.MethodGet, path, nil)))
		if etags[path] = first.Header().Get("ETag"); strings.Contains(path, "/issues/") {
			if again := read(path, etags[path]); again.Code != http.StatusNotModified {
				t.Errorf("%s answers %d while nothing changes, want 304", name, again.Code)
			}
		}
	}
	w.place(t, seenAgent, apitest.SightHidden)
	feed := paths["the event log of version 1"]
	stored := eventsRead(t, feed, w.as(t, apitest.SightControl, http.MethodGet, feed, nil))
	for name, path := range paths {
		for _, etag := range []string{etags[path], ""} {
			shown := eventsRead(t, path, read(path, etag))
			for index, id := range log.ids {
				event := log.events[index]
				event.hidden = strings.ReplaceAll(event.hidden, `"session_id":"`+seenAgent+`"}]`, `"session_id":null}]`)
				hidden := agentLog{agent: secretAgent, ids: []int64{id}, events: []agentEvent{event}}
				hidden.requireReadBy(t, name+", after,", apitest.SightOutsider, shown, stored)
			}
		}
	}
}

func TestAnEventAndTheReadOfItsPostTellTheSame(t *testing.T) {
	t.Parallel()
	posts := map[string]string{}
	w := newAgentWorld(t, func(w *agentWorld) {
		for _, kind := range []string{"comment", "message"} {
			for _, target := range []string{"session:" + secretAgent, "role:" + openRole, "session:" + seenAgent} {
				for _, delivery := range []string{"steer", "btw"} {
					posts[w.posted(t, kind, target, delivery)] = kind
				}
			}
		}
	})
	type receipt struct {
		CommentID string  `json:"comment_id"`
		MessageID string  `json:"message_id"`
		Attempt   int     `json:"attempt"`
		SessionID *string `json:"session_id"`
		Error     *string `json:"error"`
	}
	told := func(read receipt) string {
		return fmt.Sprintf("attempt %d to %q: %q", read.Attempt, core.Deref(read.SessionID), core.Deref(read.Error))
	}
	for _, login := range []string{apitest.SightControl, apitest.SightOutsider, apitest.SightRestricted} {
		history := w.eventPaths(0)["the issue's history of version 2"]
		inEvents := map[string]string{}
		events := eventsRead(t, history, w.as(t, login, http.MethodGet, history, nil))
		for _, id := range slices.Sorted(maps.Keys(events)) {
			event := events[id]
			if event.Type != "comment.delivery" && event.Type != "message.delivery" {
				continue
			}
			var read receipt
			if err := json.Unmarshal(event.Payload, &read); err != nil {
				t.Fatal(err)
			}
			inEvents[fmt.Sprint(read.CommentID, read.MessageID, read.Attempt)] = told(read)
		}
		for id, kind := range posts {
			path := "/api/v1/" + kind + "s/" + id
			read := apitest.DecodeBody[map[string]json.RawMessage](t, w.as(t, login, http.MethodGet, path, nil))
			var post struct {
				Deliveries []receipt `json:"deliveries"`
			}
			if err := json.Unmarshal(read[kind], &post); err != nil || len(post.Deliveries) == 0 {
				t.Errorf("%s as %s holds no attempt: %v %s", path, login, err, read[kind])
			}
			for _, attempt := range post.Deliveries {
				if got := inEvents[fmt.Sprint(id, attempt.Attempt)]; got != told(attempt) {
					t.Errorf("the event of %s tells %s of %s, want what the read of its post tells: %s", path, login, got, told(attempt))
				}
			}
		}
	}
}
