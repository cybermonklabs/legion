package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestSessionTransportCountsProverAndRequestWriterUse(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	storetest.CompleteSessionHistory(t, database)
	seedPeople(t, database, "alice", "bob@example.com", "carol@example.com", "dave")
	broker := ciphertokentest.NewStubBroker(t)
	caller := newBrokerCaller(t)
	source := agentstream.NewMemory()
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, agentStream: source, brokerTokens: stubBrokerTokens(t, broker),
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	issues := map[string]string{
		"OPEN":  createPlainIssue(t, rig.handler, "OPEN"),
		"VAULT": createPlainIssue(t, rig.handler, "VAULT"),
	}
	seedMember(t, database, rig.served.deps, "bob@example.com", "restricted", "OPEN")
	seedMember(t, database, rig.served.deps, "bob@example.com", "restricted", "VAULT")
	hideSocketProject(t, rig)
	type tokenKey struct {
		person, project string
		personScope     bool
	}
	tokens := make(map[tokenKey]string)
	for _, key := range []tokenKey{
		{person: "bob@example.com", project: "OPEN"},
		{person: "bob@example.com", project: "VAULT"},
		{person: "carol@example.com", project: "OPEN"},
		{person: "bob@example.com", project: "OPEN", personScope: true},
		{person: "bob@example.com", project: "VAULT", personScope: true},
		{person: "carol@example.com", project: "OPEN", personScope: true},
	} {
		scopes := []string{}
		if key.personScope {
			scopes = []string{model.ScopePerson}
		}
		response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{
			"name":     fmt.Sprintf("%s-%s-person-%t", key.person, key.project, key.personScope),
			"projects": []string{key.project}, "scopes": scopes,
		}, key.person)
		if response.Code != http.StatusCreated {
			t.Fatalf("mint the session writer's token: status=%d body=%s", response.Code, response.Body.String())
		}
		tokens[key] = decodeBody[agentTokenResponse](t, response).Token
	}
	notices := sessionAccessNotices(t, database)
	use := func(t *testing.T, operation, session, person, project string) {
		t.Helper()
		if operation == "prover" {
			answer := liveNamedToken(caller.jkt)
			if person == "" {
				answer = liveJobNamedToken(caller.jkt)
			}
			answer.Session, answer.Person, answer.Projects = session, person, []string{project}
			token := session + ":" + person + ":" + project
			broker.Says(token, answer)
			response := httptest.NewRecorder()
			rig.handler.ServeHTTP(response, caller.presenting(t, http.MethodGet, "/api/v1/whoami", token, nil))
			if response.Code != http.StatusOK {
				t.Fatalf("prove %s as %q held to %s: status=%d body=%s", session, person, project, response.Code, response.Body.String())
			}
			return
		}
		personScope := operation != "body writer"
		token := tokens[tokenKey{person: person, project: project, personScope: personScope}]
		if person == "" {
			token = "agent-token"
		}
		method, path := http.MethodPost, "/api/v1/issues/"+issues[project]+"/comments"
		body := map[string]any{"body": "A request written by this session.", "actor": model.Actor{Kind: "session", ID: session}}
		want := http.StatusCreated
		if personScope {
			method, path, want = http.MethodPut, "/api/v1/me/issues/"+issues[project]+"/state", http.StatusOK
			body = map[string]any{"pinned": true}
			if operation == "query writer" {
				path += "?session=" + session
			} else {
				body["actor"] = model.Actor{Kind: "session", ID: session}
			}
		}
		response := agentRequest(t, rig.handler, method, path, body, token)
		if response.Code != want {
			t.Fatalf("%s names %s as %q held to %s: status=%d body=%s", operation, session, person, project, response.Code, response.Body.String())
		}
	}
	sequence := 0
	nextSession := func() string {
		sequence++
		return fmt.Sprintf("00000000-0000-4000-8000-%012d", sequence)
	}
	const replay = `{"v":1,"kind":"replay","text":"the session's recorded turns"}`
	const afterAddress = `{"v":1,"kind":"turn","text":"addressing the session did not change its users"}`
	const afterUse = `{"v":1,"kind":"turn","text":"a frame after the next credential used this session"}`
	const updatedReplay = `{"v":1,"kind":"replay","text":"replay after the next credential used this session"}`
	for _, operation := range []string{"prover", "body writer", "query writer", "person-scope body writer"} {
		t.Run(operation, func(t *testing.T) {
			placedBy := "personal"
			if operation == "prover" {
				placedBy = "broker"
			}
			t.Run("another sole user is not this limited reader", func(t *testing.T) {
				session := nextSession()
				use(t, operation, session, "carol@example.com", "OPEN")
				source.SetReplay(session, agentstream.Frame(replay))
				sessionUseTransportReplay(t, rig, "bob@example.com", session, replay, false)
				sessionUseTransportReplay(t, rig, "alice", session, replay, true)
				page := sessionUseTransportPage(source, session)
				sessionUseTransportHistory(t, rig, "bob@example.com", session, page, false)
				sessionUseTransportHistory(t, rig, "alice", session, page, true)
				project, placement := "", ""
				if operation == "prover" {
					project, placement = "OPEN", "broker"
				}
				wantSessionUse(t, database, session, project, placement, "carol@example.com", "OPEN")
			})
			for _, scenario := range []struct {
				name, firstProject, nextProject, nextPerson string
				limitedStillReads                           bool
			}{
				{name: "second person", firstProject: "OPEN", nextProject: "OPEN", nextPerson: "carol@example.com"},
				{name: "personless credential", firstProject: "OPEN", nextProject: "OPEN"},
				{name: "public then private held project", firstProject: "OPEN", nextProject: "VAULT", nextPerson: "bob@example.com", limitedStillReads: true},
				{name: "private then public held project", firstProject: "VAULT", nextProject: "OPEN", nextPerson: "bob@example.com", limitedStillReads: true},
			} {
				if scenario.nextPerson == "" && operation != "prover" && operation != "body writer" {
					continue
				}
				t.Run(scenario.name, func(t *testing.T) {
					session := nextSession()
					use(t, operation, session, "bob@example.com", scenario.firstProject)
					source.SetReplay(session, agentstream.Frame(replay))
					limited := sessionUseTransportReplay(t, rig, "bob@example.com", session, replay, true)
					authorized := sessionUseTransportReplay(t, rig, "alice", session, replay, true)
					var outside *socketClient
					if scenario.limitedStillReads {
						outside = sessionUseTransportReplay(t, rig, "dave", session, replay, scenario.firstProject == "OPEN")
					}
					if scenario.firstProject == "OPEN" {
						addressed := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issues["OPEN"]+"/comments", map[string]any{
							"body": "A note addressed to another session.", "actor": model.Actor{Kind: "session", ID: nextSession()},
							"mentions": []map[string]string{{"target": "session:" + session}},
						}, tokens[tokenKey{person: "carol@example.com", project: "OPEN"}])
						if addressed.Code != http.StatusCreated {
							t.Fatalf("address the session without using it: status=%d body=%s", addressed.Code, addressed.Body.String())
						}
						source.Publish(session, agentstream.Frame(afterAddress))
						for _, client := range []*socketClient{limited, authorized} {
							if got := client.agentFrame(t, "agent", "frame"); got != afterAddress {
								t.Fatalf("frame after merely addressing the session = %s, want %s", got, afterAddress)
							}
						}
						if outside != nil {
							if got := outside.agentFrame(t, "agent", "frame"); got != afterAddress {
								t.Fatalf("outside full member's public frame = %s, want %s", got, afterAddress)
							}
						}
						page := sessionUseTransportPage(source, session)
						sessionUseTransportHistory(t, rig, "bob@example.com", session, page, true)
					}
					notices(t)
					use(t, operation, session, scenario.nextPerson, scenario.nextProject)
					if announced := notices(t); len(announced) == 0 || slices.ContainsFunc(announced, func(payload string) bool { return payload != "" }) {
						t.Errorf("the changed use sent the notices %q on %s, want at least one, each with the empty payload", announced, events.SessionAccessChannel)
					}
					source.SetReplay(session, agentstream.Frame(updatedReplay))
					source.Publish(session, agentstream.Frame(afterUse))
					if scenario.limitedStillReads {
						if got := limited.agentFrame(t, "agent", "frame"); got != afterUse {
							t.Fatalf("sole user's permitted frame = %s, want %s", got, afterUse)
						}
						if scenario.firstProject == "OPEN" {
							if reason := outside.endedAs(t, "agent"); reason != liveEndedBehind {
								t.Fatalf("outside full member's stream ended as %q, want %q", reason, liveEndedBehind)
							}
						}
					} else if reason := limited.endedAs(t, "agent"); reason != liveEndedBehind {
						t.Fatalf("shared session's stream ended as %q, want %q", reason, liveEndedBehind)
					}
					if got := authorized.agentFrame(t, "agent", "frame"); got != afterUse {
						t.Fatalf("authorized full member's frame = %s, want %s", got, afterUse)
					}
					sessionUseTransportReplay(t, rig, "bob@example.com", session, updatedReplay, scenario.limitedStillReads)
					sessionUseTransportReplay(t, rig, "alice", session, updatedReplay, true)
					page := sessionUseTransportPage(source, session)
					sessionUseTransportHistory(t, rig, "bob@example.com", session, page, scenario.limitedStillReads)
					sessionUseTransportHistory(t, rig, "alice", session, page, true)
					person := ""
					projects := []string{"OPEN"}
					if scenario.limitedStillReads {
						person, projects = "bob@example.com", []string{"OPEN", "VAULT"}
						sessionUseTransportReplay(t, rig, "dave", session, updatedReplay, false)
						sessionUseTransportHistory(t, rig, "dave", session, page, false)
					}
					wantSessionUse(t, database, session, scenario.firstProject, placedBy, person, projects...)
				})
			}
		})
	}
}

func sessionAccessNotices(t *testing.T, database *store.Store) func(t *testing.T) []string {
	t.Helper()
	conn, err := database.Pool.Listener(t.Context())
	if err != nil {
		t.Fatalf("open the LISTEN connection: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(t.Context(), `listen `+events.SessionAccessChannel); err != nil {
		t.Fatalf("listen on %s: %v", events.SessionAccessChannel, err)
	}
	reads := 0
	return func(t *testing.T) []string {
		t.Helper()
		reads++
		marker := fmt.Sprintf("marker-%d", reads)
		if _, err := database.Pool.Exec(t.Context(), `select pg_notify($1, $2)`, events.SessionAccessChannel, marker); err != nil {
			t.Fatalf("send the marker: %v", err)
		}
		ctx := testwait.Context(t)
		var payloads []string
		for {
			notification, err := conn.WaitForNotification(ctx)
			if err != nil {
				t.Fatalf("wait for a notice on %s: %v", events.SessionAccessChannel, err)
			}
			if notification.Payload == marker {
				return payloads
			}
			payloads = append(payloads, notification.Payload)
		}
	}
}

func sessionUseTransportReplay(t *testing.T, rig *liveSocketRig, person, session, replay string, allowed bool) *socketClient {
	t.Helper()
	client := rig.dialBuild(t, "dev", asUser(person))
	client.subscribeAgent(t, "agent", session)
	want := `{"v":1,"responding":false}`
	if allowed {
		want = `{"v":1,"responding":true}`
	}
	if got := client.agentFrame(t, "agent", "responder"); got != want {
		t.Fatalf("%s's responder for %s = %s, want %s", person, session, got, want)
	}
	if allowed {
		if got := client.agentFrame(t, "agent", "replay"); got != replay {
			t.Fatalf("%s's replay for %s = %s, want %s", person, session, got, replay)
		}
	}
	return client
}

func sessionUseTransportPage(source *agentstream.Memory, session string) string {
	page := `{"v":1,"kind":"history","session_id":"` + session + `","frames":[{"kind":"turn","text":"the session's historical content"}]}`
	source.SetHistory(session, "cursor", agentstream.Frame(page))
	return page
}

func sessionUseTransportHistory(t *testing.T, rig *liveSocketRig, person, session, page string, allowed bool) {
	t.Helper()
	for _, version := range []string{"v1", "v2"} {
		response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/"+version+"/agents/"+session+"/stream/history?before=cursor", nil, person)
		if allowed {
			requireHistoryPage(t, response, page)
		} else {
			requireHistoryRefusal(t, response, apicode.AgentHistoryNoAnswer)
		}
	}
}
