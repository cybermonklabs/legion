package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

func TestOutboxAndRoutesWithholdFromHiddenSessions(t *testing.T) {
	t.Parallel()
	const (
		recipient           = "recipient-outside-project"
		unrecordedRecipient = "recipient-with-no-recorded-use"
		hiddenRecipient     = "recipient-in-hidden-project"
		absentRecipient     = "recipient-never-registered"
		nativeRecipient     = "recipient+native@example"
		limitedCaller       = "limited-on-hidden@example.com"
	)
	registered := []string{recipient, unrecordedRecipient, hiddenRecipient, nativeRecipient}
	everySession := []struct{ name, session string }{
		{"recorded session", recipient}, {"session with no row", unrecordedRecipient},
		{"session whose row the caller cannot see", hiddenRecipient}, {"session that never registered", absentRecipient},
	}
	var registryDown atomic.Bool
	var accessReads atomic.Int64
	listener, sends := newBroadcastListener(t, `[
		{"session_id":"`+recipient+`","title":"Recipient","capabilities":["steer","btw"],"last_seen":200},
		{"session_id":"`+unrecordedRecipient+`","title":"Unrecorded","capabilities":["steer","btw"],"last_seen":200},
		{"session_id":"`+hiddenRecipient+`","title":"Hidden","capabilities":["steer","btw"],"last_seen":200}
	]`, func(w http.ResponseWriter, r *http.Request) bool {
		accessRead := r.URL.Query().Get("view") == listenerwire.SessionAccessView
		if accessRead {
			accessReads.Add(1)
		}
		if registryDown.Load() && strings.HasPrefix(r.URL.Path, "/v1/registry/") {
			w.WriteHeader(http.StatusServiceUnavailable)
			return true
		}
		if !accessRead {
			return false
		}
		sessionID := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
		if !slices.Contains(registered, sessionID) {
			w.WriteHeader(http.StatusNotFound)
			return true
		}
		WriteJSON(w, http.StatusOK, listenerwire.SessionAccessRegistration{
			SessionID:    sessionID,
			Registration: "current-" + sessionID,
			Credential:   &listenerwire.SessionCredential{Person: sightOutsider, Projects: []string{}, Broker: true},
		})
		return true
	})
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{envoyURL: listener.URL}), nil)
	seedMember(t, f.rig.database, f.rig.deps, limitedCaller, "restricted", sightHidden)
	seedExec(t, f.rig.database, "a second private project", `insert into projects (key, name, default_assignee, owner, visibility) values ('SECOND', 'Second', 'alice', 'alice', 'private')`)
	seedExec(t, f.rig.database, "record the visible addressed session", `insert into agent_sessions (id, person, project_key, placed_by_broker, target_project_keys) values ($1, $2, $3, true, array[$3::text])`, recipient, sightOutsider, sightSeen)
	seedExec(t, f.rig.database, "record the hidden addressed session", `insert into agent_sessions (id, person, project_key, placed_by_broker, target_project_keys) values ($1, $2, 'SECOND', true, array['SECOND'])`, hiddenRecipient, sightOutsider)

	type recipientWrite struct {
		name, method, pattern string
		path                  func(p projectFixture, session string) string
		body                  func(session string) any
		accepted              int
	}
	rows := []recipientWrite{
		{"route", http.MethodPatch, "/api/v2/issues/{key}", func(p projectFixture, _ string) string { return "/api/v2/issues/" + p.issue }, func(session string) any { return map[string]any{"route": "session:" + session} }, http.StatusOK},
		{"ask follower", http.MethodPut, "/api/v2/asks/{id}/followers/{session_id}", func(p projectFixture, session string) string {
			return "/api/v2/asks/" + p.ask + "/followers/" + session
		}, func(string) any { return nil }, http.StatusOK},
		{"thread follower", http.MethodPut, "/api/v1/comments/{id}/followers/{session_id}", func(p projectFixture, session string) string {
			return "/api/v1/comments/" + p.comment + "/followers/" + session
		}, func(string) any { return nil }, http.StatusNoContent},
		{"issue mention", http.MethodPost, "/api/v2/issues/{key}/comments", func(p projectFixture, _ string) string { return "/api/v2/issues/" + p.issue + "/comments" }, func(session string) any {
			return map[string]any{"body": "Please review.", "mentions": []map[string]string{{"target": "session:" + session}}}
		}, http.StatusCreated},
		{"document mention", http.MethodPost, "/api/v2/artifacts/{id}/comments", func(p projectFixture, _ string) string { return "/api/v2/artifacts/" + p.document + "/comments" }, func(session string) any {
			return map[string]any{"body": "Please review this document.", "mentions": []map[string]string{{"target": "session:" + session}}}
		}, http.StatusCreated},
		{"targeted message", http.MethodPost, "/api/v2/issues/{key}/messages", func(p projectFixture, _ string) string { return "/api/v2/issues/" + p.issue + "/messages" }, func(session string) any {
			return map[string]any{"body": "Please review this message.", "target": "session:" + session, "delivery": "btw"}
		}, http.StatusCreated},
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
		"PUT /api/v2/issues/{key}/role-holder-set":               "daemon role record, not an outbox delivery destination",
		"PUT /api/v2/issues/{key}/role-holder-session-set":       "daemon role record, not an outbox delivery destination",
		"PUT /api/v1/issues/{key}/role-holders":                  "daemon role record, not an outbox delivery destination",
		"PUT /api/v2/issues/{key}/steps/{id}":                    "workflow run session records provenance, not a delivery destination",
		"PUT /api/v1/issues/{key}/steps/{id}":                    "shared putIssueStepFrom handler",
		"PUT /api/v2/issues/{key}/steps/{id}/experiment":         "workflow experiment records provenance, not a delivery destination",
		"PUT /api/v1/issues/{key}/steps/{id}/experiment":         "shared putIssueStepExperimentFrom handler",
		"PUT /api/v2/issues/{key}/steps/{id}/rating":             "workflow rating records provenance, not a delivery destination",
		"PUT /api/v1/issues/{key}/steps/{id}/rating":             "shared putIssueStepRatingFrom handler",
		"PUT /api/v2/issues/{key}/runs/{run}/launches/{number}":  "the issue's daemon records its own worker, not a delivery destination",
		"PUT /api/v2/issues/{key}/runs/{run}/report":             "names the reporting worker itself, not a delivery destination",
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

	addressed := everySession[:2]
	for _, to := range addressed {
		for _, row := range rows {
			t.Run("refused/"+to.name+"/"+row.name, func(t *testing.T) {
				if !mounted[row.method+" "+row.pattern] {
					t.Fatalf("recipient test does not name a mounted write: %s %s", row.method, row.pattern)
				}
				before := recipientWriteEffects(t, f)
				rejected := dispatchRequest(t, f.rig.handler, row.method, row.path(f.hidden, to.session), row.body(to.session), sightControl)
				if rejected.Code != http.StatusForbidden || gateRefusalOf(rejected).Code != "SESSION_OUTSIDE_PROJECT" {
					t.Errorf("%s to %s accepted unauthorized project write: %d %s; want 403 SESSION_OUTSIDE_PROJECT", row.name, to.session, rejected.Code, rejected.Body.String())
				}
				if after := recipientWriteEffects(t, f); after != before {
					t.Errorf("%s refusal changed durable rows: before=%s after=%s", row.name, before, after)
				}
				if targets := sends.targets(); len(targets) != 0 {
					t.Errorf("%s refusal sent to the listener sessions %v", row.name, targets)
				}
			})
		}
	}
	refusesUnread := func(t *testing.T, item projectFixture, row recipientWrite) {
		t.Helper()
		registryDown.Store(true)
		defer registryDown.Store(false)
		var first string
		for index, to := range everySession {
			before := recipientWriteEffects(t, f)
			answer := dispatchRequest(t, f.rig.handler, row.method, row.path(item, to.session), row.body(to.session), sightControl)
			if answer.Code != http.StatusServiceUnavailable || gateRefusalOf(answer).Code != "ENVOY_UNAVAILABLE" {
				t.Errorf("%s to a %s with its registration unread: %d %s; want 503 ENVOY_UNAVAILABLE", row.name, to.name, answer.Code, answer.Body.String())
			}
			if after := recipientWriteEffects(t, f); after != before {
				t.Errorf("%s to a %s with its registration unread changed durable rows: before=%s after=%s", row.name, to.name, before, after)
			}
			body := withoutGenerated(answer.Body.String(), to.session)
			if index == 0 {
				first = body
			} else if body != first {
				t.Errorf("%s with the registration unread tells a %s from a %s: %s, not %s", row.name, to.name, everySession[0].name, body, first)
			}
		}
	}
	for _, item := range []projectFixture{f.hidden, f.seen} {
		for _, row := range rows {
			t.Run("lookup_failure_refuses_protected_write/"+item.key+"/"+row.name, func(t *testing.T) {
				refusesUnread(t, item, row)
			})
		}
	}
	for _, to := range addressed {
		for _, row := range rows {
			t.Run("accepted/"+to.name+"/"+row.name, func(t *testing.T) {
				allowed := dispatchRequest(t, f.rig.handler, row.method, row.path(f.seen, to.session), row.body(to.session), sightControl)
				if allowed.Code != row.accepted {
					t.Errorf("%s visible control: %d %s; want %d", row.name, allowed.Code, allowed.Body.String(), row.accepted)
				}
			})
		}
	}

	t.Run("literal_follower_session_tokens_keep_recipient_checks", func(t *testing.T) {
		for _, row := range rows[1:3] {
			t.Run(row.name, func(t *testing.T) {
				for _, lookupFails := range []bool{false, true} {
					registryDown.Store(lookupFails)
					before := recipientWriteEffects(t, f)
					answer := dispatchRequest(t, f.rig.handler, row.method, row.path(f.hidden, nativeRecipient), row.body(nativeRecipient), sightControl)
					wantStatus, wantCode := http.StatusForbidden, "SESSION_OUTSIDE_PROJECT"
					if lookupFails {
						wantStatus, wantCode = http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE"
					}
					if answer.Code != wantStatus || gateRefusalOf(answer).Code != wantCode {
						t.Errorf("literal follower session with lookup failure=%t answered %d %s, want %d %s", lookupFails, answer.Code, answer.Body.String(), wantStatus, wantCode)
					}
					if after := recipientWriteEffects(t, f); after != before {
						t.Errorf("refused literal-session follow changed rows: before=%s after=%s", before, after)
					}
				}
				registryDown.Store(false)
				answer := dispatchRequest(t, f.rig.handler, row.method, row.path(f.seen, nativeRecipient), row.body(nativeRecipient), sightControl)
				if answer.Code != row.accepted {
					t.Errorf("permitted literal-session follow answered %d %s, want %d", answer.Code, answer.Body.String(), row.accepted)
				}
			})
		}
	})

	t.Run("hidden_vs_missing_recipient_equivalence", func(t *testing.T) {
		for _, unseen := range []struct{ name, session, caller string }{
			{"hidden row to a full member", hiddenRecipient, sightControl},
			{"hidden row to a limited member", hiddenRecipient, limitedCaller},
			{"no row to a limited member", unrecordedRecipient, limitedCaller},
		} {
			for _, mode := range []struct {
				name     string
				accepted int
				send     func(t *testing.T, issue, session string) *httptest.ResponseRecorder
			}{
				{"ordinary route patch", http.StatusOK, func(t *testing.T, issue, session string) *httptest.ResponseRecorder {
					return dispatchRequest(t, f.rig.handler, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"route": "session:" + session}, unseen.caller)
				}},
				{"keyed issue message", http.StatusCreated, func(t *testing.T, issue, session string) *httptest.ResponseRecorder {
					return keyedRequest(t, f.rig.handler, http.MethodPost, "/api/v2/issues/"+issue+"/messages", map[string]any{"body": "Check visibility.", "target": "session:" + session, "delivery": "btw"}, unseen.caller, "idem-"+issue)
				}},
				{"invalid body", http.StatusBadRequest, func(t *testing.T, issue, session string) *httptest.ResponseRecorder {
					return dispatchRequest(t, f.rig.handler, http.MethodPost, "/api/v2/issues/"+issue+"/messages", map[string]any{"body": "", "target": "session:" + session, "delivery": "btw"}, unseen.caller)
				}},
			} {
				for _, failing := range []bool{false, true} {
					lookup := "lookup answers"
					if failing {
						lookup = "lookup fails"
					}
					t.Run(unseen.name+"/"+mode.name+"/"+lookup, func(t *testing.T) {
						registryDown.Store(failing)
						defer registryDown.Store(false)
						answer := func(session string) (response *httptest.ResponseRecorder, body, effects string) {
							created := createdIssue(t, "file an issue of HIDDEN", f.rig.asPerson(t, http.MethodPost, "/api/v1/issues",
								map[string]any{"project": sightHidden, "title": "An addressed issue", "force": true}))
							issue := created.Key
							before := recipientEffectsOn(t, f, issue)
							response = mode.send(t, issue, session)
							after := recipientEffectsOn(t, f, issue)
							if response.Code >= http.StatusBadRequest && after != before {
								t.Errorf("the refused write to %s changed durable rows: before=%s after=%s", session, before, after)
							}
							body = response.Body.String()
							if mode.name == "ordinary route patch" && response.Code == http.StatusOK {
								identity := decodeBody[map[string]json.RawMessage](t, response)
								var key string
								var number int
								if err := json.Unmarshal(identity["key"], &key); err != nil || key != created.Key {
									t.Fatalf("patched issue key = %q (%v), want %s", key, err, created.Key)
								}
								if err := json.Unmarshal(identity["number"], &number); err != nil || number != created.Number {
									t.Fatalf("patched issue number = %d (%v), want %d", number, err, created.Number)
								}
								identity["number"] = json.RawMessage(`"<number>"`)
								encoded, err := json.Marshal(identity)
								if err != nil {
									t.Fatal(err)
								}
								body = string(encoded)
							}
							return response, withoutGenerated(strings.ReplaceAll(body, created.Key, "<issue>"), session), strings.ReplaceAll(after, session, "<session>")
						}
						hidden, hiddenBody, hiddenEffects := answer(unseen.session)
						missing, missingBody, missingEffects := answer(absentRecipient)
						if hidden.Code != missing.Code || hiddenBody != missingBody {
							t.Errorf("an unseen session answered %d %s; a session that never registered %d %s", hidden.Code, hiddenBody, missing.Code, missingBody)
						}
						if hiddenEffects != missingEffects {
							t.Errorf("a write to an unseen session left %s; to a session that never registered %s", hiddenEffects, missingEffects)
						}
						if !failing && missing.Code != mode.accepted {
							t.Errorf("the write to a session that never registered answered %d %s, want %d", missing.Code, missingBody, mode.accepted)
						}
						if failing && mode.accepted < http.StatusBadRequest &&
							(missing.Code != http.StatusServiceUnavailable || gateRefusalOf(missing).Code != "ENVOY_UNAVAILABLE") {
							t.Errorf("the write under a failed lookup answered %d %s, want 503 ENVOY_UNAVAILABLE", missing.Code, missingBody)
						}
					})
				}
			}
		}
	})

	t.Run("no_project_direct_message_not_403_outside_project", func(t *testing.T) {
		for _, to := range addressed {
			response := dispatchRequest(t, f.rig.handler, http.MethodPost, "/api/v2/agents/"+to.session+"/messages", map[string]any{"body": "Direct message without project.", "delivery": "btw"}, sightControl)
			if response.Code == http.StatusForbidden && gateRefusalOf(response).Code == "SESSION_OUTSIDE_PROJECT" {
				t.Errorf("no-project direct message to a %s returned 403 SESSION_OUTSIDE_PROJECT: %s", to.name, response.Body.String())
			}
		}
	})

	for _, restriction := range []struct{ name, change string }{
		{"a private project alone", `update people set member_kind = 'full'`},
		{"a limited member alone", `update projects set visibility = 'public'; update people set member_kind = 'restricted' where email = '` + limitedCaller + `'`},
	} {
		t.Run("lookup_failure_refuses_with/"+restriction.name, func(t *testing.T) {
			seedExec(t, f.rig.database, "leave "+restriction.name, restriction.change)
			refusesUnread(t, f.hidden, rows[0])
		})
	}
	t.Run("known_public_write_reads_no_registration", func(t *testing.T) {
		seedExec(t, f.rig.database, "leave every project public and every person a full member", `update people set member_kind = 'full'`)
		registryDown.Store(true)
		defer registryDown.Store(false)
		for _, row := range rows {
			for _, to := range everySession {
				t.Run(row.name+"/"+to.name, func(t *testing.T) {
					before := countRows(t, f.rig.database, writesAddressedTo, to.session)
					accessReads.Store(0)
					allowed := dispatchRequest(t, f.rig.handler, row.method, row.path(f.hidden, to.session), row.body(to.session), sightControl)
					if reads := accessReads.Load(); reads != 0 {
						t.Errorf("%s read the receiving registration %d times while everything is public, want 0", row.name, reads)
					}
					if allowed.Code != row.accepted {
						t.Errorf("%s while everything is public: %d %s; want %d", row.name, allowed.Code, allowed.Body.String(), row.accepted)
					}
					if wrote := countRows(t, f.rig.database, writesAddressedTo, to.session) - before; wrote != 1 {
						t.Errorf("%s while everything is public addressed the session in %d new rows, want 1", row.name, wrote)
					}
				})
			}
		}
	})

	if recorded := countRows(t, f.rig.database, `select count(*) from agent_sessions where id = any($1)`, []string{unrecordedRecipient, absentRecipient}); recorded != 0 {
		t.Errorf("addressing the sessions with no row recorded %d of them, so those cases tested a recorded session", recorded)
	}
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

const writesAddressedTo = `select
	(select count(*) from issues where route = 'session:' || $1::text) +
	(select count(*) from ask_followers where session_id = $1) +
	(select count(*) from comment_thread_follows where session_id = $1 and follows) +
	(select count(*) from comment_mentions where target = 'session:' || $1) +
	(select count(*) from messages where target = 'session:' || $1)`

func recipientWriteEffects(t *testing.T, f *sightFixture) string {
	t.Helper()
	var value string
	if err := f.rig.database.Pool.QueryRow(t.Context(), `select jsonb_build_array(
		(select count(*) from comments), (select count(*) from messages),
		(select count(*) from ask_followers), (select count(*) from comment_thread_follows),
		(select count(*) from comment_deliveries), (select count(*) from message_deliveries),
		(select count(*) from delivery_intents), (select count(*) from events),
		(select jsonb_object_agg(key, route) from issues where route is not null))::text`).Scan(&value); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(value)
}

func recipientEffectsOn(t *testing.T, f *sightFixture, issue string) string {
	t.Helper()
	var value string
	if err := f.rig.database.Pool.QueryRow(t.Context(), `select jsonb_build_object(
		'route', (select route from issues where key = $1),
		'events', (select coalesce(jsonb_agg(type order by id), '[]'::jsonb) from events where issue_key = $1),
		'messages', (select coalesce(jsonb_agg(target order by created_at), '[]'::jsonb) from messages where issue_key = $1),
		'deliveries', (select coalesce(jsonb_agg(jsonb_build_array(d.attempt, d.session_id, d.state) order by d.attempt), '[]'::jsonb)
			from message_deliveries d join messages m on m.id = d.message_id where m.issue_key = $1),
		'intents', (select count(*) from delivery_intents d join messages m on m.id = d.post_id where m.issue_key = $1))::text`, issue).Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

var generatedResponseSequence = regexp.MustCompile(`("opened_event_id":)[0-9]+`)
var generatedRecipientEventIDs = regexp.MustCompile(`"event_ids":\[[0-9,]*\]`)
var generatedEventIDNumber = regexp.MustCompile(`[0-9]+`)
var generatedRank = regexp.MustCompile(`"rank":"[^"]*"`)

func withoutGenerated(text, session string) string {
	text = generatedMentionValue.ReplaceAllString(strings.ReplaceAll(text, session, "<session>"), "<generated>")
	text = generatedRank.ReplaceAllString(text, `"rank":"<rank>"`)
	text = generatedRecipientEventIDs.ReplaceAllStringFunc(text, func(ids string) string {
		return generatedEventIDNumber.ReplaceAllString(ids, `"<event id>"`)
	})
	return generatedResponseSequence.ReplaceAllString(text, `${1}"<sequence>"`)
}
