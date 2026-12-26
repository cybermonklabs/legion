package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

func TestOutboxAndRoutesWithholdFromHiddenSessions(t *testing.T) {
	t.Parallel()
	const recipient = "recipient-outside-project"
	const hiddenRecipient = "recipient-in-hidden-project"
	const absentRecipient = "recipient-never-registered"
	var failAccess atomic.Bool
	listener, _ := newBroadcastListener(t, `[{"session_id":"`+recipient+`","title":"Recipient","capabilities":["steer","btw"],"last_seen":200},{"session_id":"`+hiddenRecipient+`","title":"Hidden","capabilities":["steer","btw"],"last_seen":200}]`, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Query().Get("view") != listenerwire.SessionAccessView {
			return false
		}
		if failAccess.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return true
		}
		sessionID := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
		switch sessionID {
		case recipient:
			WriteJSON(w, http.StatusOK, listenerwire.SessionAccessRegistration{
				SessionID:    recipient,
				Registration: "current-recipient",
				Credential:   &listenerwire.SessionCredential{Person: sightOutsider, Projects: []string{}, Broker: true},
			})
			return true
		case hiddenRecipient:
			WriteJSON(w, http.StatusOK, listenerwire.SessionAccessRegistration{
				SessionID:    hiddenRecipient,
				Registration: "current-hidden",
				Credential:   &listenerwire.SessionCredential{Person: sightOutsider, Projects: []string{}, Broker: true},
			})
			return true
		default:
			w.WriteHeader(http.StatusNotFound)
			return true
		}
	})
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{envoyURL: listener.URL}), nil)
	seedExec(t, f.rig.database, "record the visible addressed session", `insert into agent_sessions (id, person, project_key, placed_by_broker, target_project_keys) values ($1, $2, $3, true, array[$3::text])`, recipient, sightOutsider, sightSeen)
	seedExec(t, f.rig.database, "record the hidden addressed session", `insert into agent_sessions (id, person, project_key, placed_by_broker, target_project_keys) values ($1, $2, $3, true, array[$3::text])`, hiddenRecipient, sightControl, sightHidden)

	rows := []struct {
		name, method, pattern string
		path                  func(projectFixture) string
		body                  any
		accepted              int
	}{
		{"route", http.MethodPatch, "/api/v2/issues/{key}", func(p projectFixture) string { return "/api/v2/issues/" + p.issue }, map[string]any{"route": "session:" + recipient}, http.StatusOK},
		{"ask follower", http.MethodPut, "/api/v2/asks/{id}/followers/{session_id}", func(p projectFixture) string { return "/api/v2/asks/" + p.ask + "/followers/" + recipient }, nil, http.StatusOK},
		{"thread follower", http.MethodPut, "/api/v1/comments/{id}/followers/{session_id}", func(p projectFixture) string { return "/api/v1/comments/" + p.comment + "/followers/" + recipient }, nil, http.StatusNoContent},
		{"issue mention", http.MethodPost, "/api/v2/issues/{key}/comments", func(p projectFixture) string { return "/api/v2/issues/" + p.issue + "/comments" }, map[string]any{"body": "Please review.", "mentions": []map[string]string{{"target": "session:" + recipient}}}, http.StatusCreated},
		{"document mention", http.MethodPost, "/api/v2/artifacts/{id}/comments", func(p projectFixture) string { return "/api/v2/artifacts/" + p.document + "/comments" }, map[string]any{"body": "Please review this document.", "mentions": []map[string]string{{"target": "session:" + recipient}}}, http.StatusCreated},
		{"targeted message", http.MethodPost, "/api/v2/issues/{key}/messages", func(p projectFixture) string { return "/api/v2/issues/" + p.issue + "/messages" }, map[string]any{"body": "Please review this message.", "target": "session:" + recipient, "delivery": "btw"}, http.StatusCreated},
	}

	judged := map[string]string{
		"PATCH /api/v2/issues/{key}":                             "enforced above",
		"PATCH /api/v1/issues/{key}":                             "shared writeIssueAttempt handler",
		"PUT /api/v2/asks/{id}/followers/{session_id}":           "enforced above",
		"PUT /api/v1/asks/{id}/followers/{session_id}":           "shared writeAskFollower handler",
		"PUT /api/v1/comments/{id}/followers/{session_id}":       "enforced above",
		"PUT /api/v2/issues/{key}/claim":                         "shared claimIssueAs handler",
		"POST /api/v1/issues/{key}/claim":                        "shared claimIssueAs handler",
		"POST /api/v2/issues/{key}/comments":                     "enforced above",
		"POST /api/v1/issues/{key}/comments":                     "shared writeComment handler",
		"POST /api/v2/artifacts/{id}/comments":                   "enforced above",
		"POST /api/v1/artifacts/{id}/comments":                   "shared writeComment handler",
		"PATCH /api/v2/comments/{id}":                            "shared editCommentAs handler",
		"PATCH /api/v1/comments/{id}":                            "shared editCommentAs handler",
		"PUT /api/v2/comments/{id}/body":                         "shared editCommentAs handler",
		"POST /api/v2/comments/{id}/deliveries":                  "shared retryCommentMention handler",
		"POST /api/v1/comments/{id}/deliveries":                  "shared retryCommentMention handler",
		"POST /api/v2/comments/{id}/replies":                     "target selects an existing attempt for the replying session; no new recipient",
		"POST /api/v1/comments/{id}/reply":                       "shared answerCommentDelivery callback",
		"POST /api/v2/issues/{key}/messages":                     "enforced above",
		"POST /api/v1/issues/{key}/messages":                     "shared createStoredMessage handler",
		"POST /api/v2/messages/{id}/deliveries":                  "shared retryMessageDelivery handler",
		"POST /api/v1/messages/{id}/deliveries":                  "shared retryMessageDelivery handler",
		"POST /api/v2/issues/{key}/asks":                         "shared openAsk handler",
		"POST /api/v1/issues/{key}/asks":                         "shared openAsk handler",
		"POST /api/v2/artifacts/{id}/asks":                       "shared openAsk handler",
		"POST /api/v1/artifacts/{id}/asks":                       "shared openAsk handler",
		"POST /api/v2/agents/{session_id}/messages":              "no-project direct message; transport withholds nonparty",
		"POST /api/v1/agents/{session_id}/messages":              "no-project direct message; transport withholds nonparty",
		"POST /api/v2/broadcasts":                                "projectless unless writer held to project; guarded in writeBroadcast",
		"POST /api/v1/broadcasts":                                "projectless unless writer held to project; guarded in writeBroadcast",
		"POST /api/v2/session-groups":                            "delivery grouping metadata, no project item delivered",
		"POST /api/v1/delivery/session-groups":                   "delivery grouping metadata, no project item delivered",
		"PATCH /api/v2/session-groups/{id}":                      "delivery grouping metadata, no project item delivered",
		"PATCH /api/v1/delivery/session-groups/{id}":             "delivery grouping metadata, no project item delivered",
		"PUT /api/v2/issues/{key}/role-holder-set":               "daemon role record, not an outbox delivery destination",
		"PUT /api/v2/issues/{key}/role-holder-session-set":       "daemon role record, not an outbox delivery destination",
		"PUT /api/v1/issues/{key}/role-holders":                  "daemon role record, not an outbox delivery destination",
		"PUT /api/v2/issues/{key}/steps/{id}":                    "workflow run session records provenance, not a delivery destination",
		"PUT /api/v1/issues/{key}/steps/{id}":                    "shared putIssueStepFrom handler",
		"PUT /api/v2/issues/{key}/steps/{id}/experiment":         "workflow experiment records provenance, not a delivery destination",
		"PUT /api/v1/issues/{key}/steps/{id}/experiment":         "shared putIssueStepExperimentFrom handler",
		"PUT /api/v2/issues/{key}/steps/{id}/rating":             "workflow rating records provenance, not a delivery destination",
		"PUT /api/v1/issues/{key}/steps/{id}/rating":             "shared putIssueStepRatingFrom handler",
		"PUT /api/v2/projects/{key}/controller":                  "controller role claim governs delivery, not stored session id",
		"PUT /api/v1/projects/{key}/controller":                  "controller role claim governs delivery, not stored session id",
		"PUT /api/v2/settings/new-issue":                         "UI filing preference, not a project item delivery",
		"PUT /api/v1/settings/new-issue":                         "UI filing preference, not a project item delivery",
		"POST /api/v2/session-moves":                             "session move coordination, not a project item delivery",
		"POST /api/v2/session-moves/assign":                      "session move coordination, not a project item delivery",
		"POST /api/v2/session-moves/consume":                     "session move coordination, not a project item delivery",
		"POST /api/v2/agents/{session_id}/artifacts":             "conversation file upload, no project item delivered",
		"POST /api/v1/agents/{session_id}/artifacts":             "conversation file upload, no project item delivered",
		"POST /api/v2/agents/{session_id}/interrupts":            "agent interrupt control, no project item delivered",
		"POST /api/v1/agents/{session_id}/interrupts":            "shared createAgentInterrupt control handler",
		"PUT /api/v1/me/agents/{session_id}/state":               "viewer own agent UI state",
		"POST /api/v1/agents/{session_id}/stream/~test/publish":  "test hook",
		"DELETE /api/v2/asks/{id}/followers/{session_id}":        "removes follower",
		"DELETE /api/v1/asks/{id}/followers/{session_id}":        "removes follower",
		"DELETE /api/v1/comments/{id}/followers/{session_id}":    "removes follower",
		"DELETE /api/v2/issues/{key}/subscribers/{session_id}":   "removes subscriber",
		"DELETE /api/v1/issues/{key}/subscribers/{session_id}":   "removes subscriber",
		"DELETE /api/v2/artifacts/{id}/subscribers/{session_id}": "removes subscriber",
		"DELETE /api/v1/artifacts/{id}/subscribers/{session_id}": "removes subscriber",
	}

	mounted := map[string]bool{}
	for _, route := range f.rig.served.routes() {
		if route.Method == http.MethodGet || route.Method == http.MethodHead {
			continue
		}
		key := route.Method + " " + route.Pattern
		mounted[key] = true
		if routeNamesSessionRecipient(route) && judged[key] == "" {
			t.Errorf("mounted write route naming a session recipient has no R8 judgement: %s", key)
		}
	}

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if !mounted[row.method+" "+row.pattern] {
				t.Fatalf("recipient test does not name a mounted write: %s %s", row.method, row.pattern)
			}
			before := recipientWriteEffects(t, f)
			rejected := dispatchRequest(t, f.rig.handler, row.method, row.path(f.hidden), row.body, sightControl)
			if rejected.Code != http.StatusForbidden || gateRefusalOf(rejected).Code != "SESSION_OUTSIDE_PROJECT" {
				t.Errorf("%s to %s accepted unauthorized project write: %d %s; want 403 SESSION_OUTSIDE_PROJECT", row.name, recipient, rejected.Code, rejected.Body.String())
			}
			if after := recipientWriteEffects(t, f); after != before {
				t.Errorf("%s refusal changed durable rows: before=%s after=%s", row.name, before, after)
			}
			allowed := dispatchRequest(t, f.rig.handler, row.method, row.path(f.seen), row.body, sightControl)
			if allowed.Code != row.accepted {
				t.Errorf("%s visible control: %d %s; want %d", row.name, allowed.Code, allowed.Body.String(), row.accepted)
			}
		})
	}

	t.Run("lookup_failure_refuses_protected_write", func(t *testing.T) {
		failAccess.Store(true)
		defer failAccess.Store(false)
		before := recipientWriteEffects(t, f)
		answer := dispatchRequest(t, f.rig.handler, http.MethodPatch, "/api/v2/issues/"+f.hidden.issue, map[string]any{"route": "session:" + recipient}, sightControl)
		if answer.Code != http.StatusServiceUnavailable {
			t.Errorf("listener access failure authorized protected write: %d %s; want 503", answer.Code, answer.Body.String())
		}
		if after := recipientWriteEffects(t, f); after != before {
			t.Errorf("lookup failure changed durable rows: before=%s after=%s", before, after)
		}
	})

	t.Run("hidden_vs_missing_recipient_equivalence", func(t *testing.T) {
		for _, mode := range []struct {
			name string
			send func(session string) *httptest.ResponseRecorder
		}{
			{"ordinary route patch", func(session string) *httptest.ResponseRecorder {
				return dispatchRequest(t, f.rig.handler, http.MethodPatch, "/api/v2/issues/"+f.seen.issue, map[string]any{"route": "session:" + session}, sightOutsider)
			}},
			{"keyed issue message", func(session string) *httptest.ResponseRecorder {
				return keyedRequest(t, f.rig.handler, http.MethodPost, "/api/v2/issues/"+f.seen.issue+"/messages", map[string]any{"body": "Check visibility.", "target": "session:" + session, "delivery": "btw"}, sightOutsider, "idem-"+session)
			}},
			{"invalid body", func(session string) *httptest.ResponseRecorder {
				return dispatchRequest(t, f.rig.handler, http.MethodPost, "/api/v2/issues/"+f.seen.issue+"/messages", map[string]any{"body": "", "target": "session:" + session, "delivery": "btw"}, sightOutsider)
			}},
		} {
			t.Run(mode.name, func(t *testing.T) {
				hidden := mode.send(hiddenRecipient)
				missing := mode.send(absentRecipient)
				if hidden.Code != missing.Code {
					t.Errorf("%s status differed: hidden=%d missing=%d (%s vs %s)", mode.name, hidden.Code, missing.Code, hidden.Body.String(), missing.Body.String())
				}
			})
		}
	})

	t.Run("no_project_direct_message_not_403_outside_project", func(t *testing.T) {
		response := dispatchRequest(t, f.rig.handler, http.MethodPost, "/api/v2/agents/"+recipient+"/messages", map[string]any{"body": "Direct message without project.", "delivery": "btw"}, sightControl)
		if response.Code == http.StatusForbidden && gateRefusalOf(response).Code == "SESSION_OUTSIDE_PROJECT" {
			t.Errorf("no-project direct message returned 403 SESSION_OUTSIDE_PROJECT: %s", response.Body.String())
		}
	})
}

func TestSessionTransportRecipientDeliveryErrorStaysInProject(t *testing.T) {
	t.Parallel()
	const recipient = "recipient-outside-project"
	listener, state := newBroadcastListener(t, `[{"session_id":"`+recipient+`","title":"Recipient","capabilities":["steer","btw"],"last_seen":200}]`, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Query().Get("view") != listenerwire.SessionAccessView {
			return false
		}
		WriteJSON(w, http.StatusOK, listenerwire.SessionAccessRegistration{
			SessionID:    recipient,
			Registration: "current-recipient",
			Credential:   &listenerwire.SessionCredential{Person: sightOutsider, Projects: []string{}, Broker: true},
		})
		return true
	})
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{envoyURL: listener.URL}), nil)
	seedExec(t, f.rig.database, "record the addressed session", `insert into agent_sessions (id, person, project_key, placed_by_broker, target_project_keys) values ($1, $2, $3, true, array[$3::text])`, recipient, sightOutsider, sightSeen)
	var messageID string
	if err := f.rig.database.Pool.QueryRow(t.Context(), `
		insert into messages (issue_key, author, body, target)
		values ($1, '{"kind":"user","id":"alice"}', 'Private message body', $2)
		returning id::text
	`, f.hidden.issue, "session:"+recipient).Scan(&messageID); err != nil {
		t.Fatal(err)
	}
	outcome := f.rig.served.sendResolvedDelivery(t.Context(), resolvedDelivery{
		target: ResolvedMention{Target: "session:" + recipient, Delivery: "steer", SessionID: new(recipient)},
		route:  "session:" + recipient,
		post:   listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: messageID},
		body:   "Private message body",
		frame:  json.RawMessage(`{"event":{"type":"message.created","payload":{"id":"` + messageID + `"}}}`),
	})
	if outcome.failure == "" || len(state.targets()) != 0 {
		t.Fatalf("withheld direct send reached listener or succeeded: outcome=%+v targets=%v", outcome, state.targets())
	}
}

func routeNamesSessionRecipient(route apiRoute) bool {
	if strings.Contains(route.Pattern, "{session_id}") {
		return true
	}
	for _, candidate := range []any{route.Body.Type, route.Shape.Request} {
		if candidate == nil {
			continue
		}
		members := membersDeclaredBy(reflect.TypeOf(candidate))
		for _, field := range []string{"session", "sessions", "session_id", "session_ids", "target", "route", "mentions", "holders"} {
			if _, ok := members[field]; ok {
				return true
			}
		}
	}
	return false
}

func recipientWriteEffects(t *testing.T, f *sightFixture) string {
	t.Helper()
	var value string
	if err := f.rig.database.Pool.QueryRow(t.Context(), `select jsonb_build_array(
		(select count(*) from comments), (select count(*) from messages),
		(select count(*) from ask_followers), (select count(*) from comment_deliveries),
		(select count(*) from message_deliveries), (select count(*) from delivery_intents),
		(select count(*) from events), (select route from issues where key = $1))::text`, f.hidden.issue).Scan(&value); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(value)
}
