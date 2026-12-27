package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func init() { sightWalkSeeds = append(sightWalkSeeds, seedConfiguredHiddenSession) }

func seedConfiguredHiddenSession(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	requireTaken(t, "configure HIDDEN's agent as the new-issue session", dispatchRequest(t, tour.handler, http.MethodPut,
		"/api/v1/settings/new-issue", map[string]any{"label": "", "session": f.hiddenSession}, "alice"), http.StatusOK)
}

const (
	sightHiddenRole = "night-watch"
	// typedHiddenAgent is HIDDEN's agent as somebody types it for a route or a target.
	typedHiddenAgent = "session:" + sightHiddenSession
	// sightHiddenFailure is what Dispatch writes where the agent cannot take a post.
	sightHiddenFailure = "session " + sightHiddenSession + " (HIDDEN's session) does not advertise btw"
)

// hiddenAgentTexts are the agent's id, its title, and the two forms of its last_seen, as seedHiddenSession gives them.
var hiddenAgentTexts = []string{sightHiddenSession, "HIDDEN's session", "2027-01-15T08:00:00", "1800000000000"}

// seedHiddenAgentInSeen gives HIDDEN's agent each place in SEEN's rows where an answer can name an agent. SEEN's issue
// and its posts name the agent itself, as somebody typed it. The issue that the returned fixture holds and its posts
// name only the agent's role.
func seedHiddenAgentInSeen(t *testing.T, tour *routeTour, f *sightFixture) projectFixture {
	t.Helper()
	tour.listener.mu.Lock()
	for _, session := range tour.listener.sessions {
		if session["session_id"] == f.hiddenSession {
			session["roles"], session["state"] = []string{sightHiddenRole}, envoy.StateLive
			session["capabilities"] = []string{"btw"}
		}
	}
	tour.listener.interests[f.hiddenSession] = []string{
		issueSubscriberBase(f.seen.issue) + ".>",
		documentSubscriberBase(sightSeen, f.lookup(`select slug from artifacts where id::text = $1`, f.seen.document)) + ".>",
	}
	tour.listener.mu.Unlock()
	expireStoredRoster(t, tour.served)

	const token = "a-token-of-the-agent-of-HIDDEN"
	caller := newBrokerCaller(t)
	proves := liveNamedToken(caller.jkt)
	proves.Session, proves.Projects = f.hiddenSession, []string{sightHidden}
	tour.brokerSays(token, proves)
	idOf := func(response *httptest.ResponseRecorder) string {
		t.Helper()
		return decodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID
	}
	agent := func(path string, body map[string]any, status int) *httptest.ResponseRecorder {
		t.Helper()
		body["actor"] = map[string]any{"kind": "session", "id": f.hiddenSession}
		response := tour.serve(caller.presenting(t, http.MethodPost, path, token, body))
		requireTaken(t, "POST "+path+" as HIDDEN's agent", response, status)
		return response
	}
	person := func(method, path string, body any, status int) *httptest.ResponseRecorder {
		t.Helper()
		response := dispatchRequest(t, tour.handler, method, path, body, "alice")
		requireTaken(t, method+" "+path+" as alice", response, status)
		return response
	}

	named := tourIssue{Key: f.seen.issue}
	at := "/api/v1/issues/" + named.Key
	tour.publishRoleHolders(t, named, []issueRoleHolder{{Role: "implementer", Session: f.hiddenSession}})
	tour.writePlan(t, named, uuid.NewString(), tourDefaultPlan())
	step := tourStepStart()
	step["session"] = f.hiddenSession
	tour.writeStep(t, named, uuid.NewString(), step)
	seedExec(t, tour.database, "hand on the step of HIDDEN's agent", `insert into handoffs (issue_key, phase, version, body, author, step_session)
		values ($1, $2, 1, '{}', jsonb_build_object('kind', 'session', 'id', $3::text), $4)`,
		named.Key, sightHandoffPhase, legionDaemonSessionOf(named.Key), f.hiddenSession)
	seedExec(t, tour.database, "name HIDDEN's agent as SEEN's controller", `insert into project_controllers
		(project_key, session, status_session, written_at, publication_revision, published_session, published_status_session)
		values ($1, $2, $2, now(), 1, $2, $2)`, sightSeen, f.hiddenSession)
	agent(at+"/claim", map[string]any{}, http.StatusOK)
	uploadDocument(t, tour.handler, at, "verification.md", twoChecks)
	agent(at+"/results", resultBody("k1", "pass", headCommit, nil), http.StatusCreated)
	agent(at+"/comments", map[string]any{"body": "A remark of the agent."}, http.StatusCreated)

	seedExec(t, tour.database, "place the tour's recipient in SEEN", `insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys)
		values ($1, $2, true, array[$2::text])`, tourRecipient, sightSeen)
	broadcast := idOf(person(http.MethodPost, "/api/v1/broadcasts", map[string]any{
		"body": "A word to both agents.", "delivery": "btw", "session_ids": []string{tourRecipient, f.hiddenSession},
	}, http.StatusCreated))
	for _, version := range []string{"/api/v1", "/api/v2"} {
		f.seenValues["GET "+version+"/broadcasts/{id} {id}"] = broadcast
	}

	byRole := f.seen
	byRole.ask = idOf(agent(at+"/asks", map[string]any{"question": "Which way does the agent go?"}, http.StatusCreated))
	person(http.MethodPut, "/api/v1/asks/"+f.seen.ask+"/followers/"+f.hiddenSession, nil, http.StatusNoContent)
	person(http.MethodPatch, at, map[string]any{"route": typedHiddenAgent}, http.StatusOK)
	f.seen.comment = idOf(person(http.MethodPost, at+"/comments", map[string]any{
		"body": "A word to the agent.", "mentions": []map[string]any{{"target": typedHiddenAgent}},
	}, http.StatusCreated))
	person(http.MethodPut, "/api/v1/comments/"+f.seen.comment+"/followers/"+f.hiddenSession, nil, http.StatusNoContent)
	f.seen.message = idOf(person(http.MethodPost, at+"/messages", map[string]any{
		"body": "A note to the agent.", "target": typedHiddenAgent, "delivery": "btw",
	}, http.StatusCreated))

	const role = "role:" + sightHiddenRole
	byRole.issue = f.seenWaiting
	at = "/api/v1/issues/" + byRole.issue
	person(http.MethodPatch, at, map[string]any{"route": role}, http.StatusOK)
	byRole.comment = idOf(person(http.MethodPost, at+"/comments", map[string]any{
		"body": "A word to the night watch.", "mentions": []map[string]any{{"target": role}},
	}, http.StatusCreated))
	byRole.message = idOf(person(http.MethodPost, at+"/messages", map[string]any{
		"body": "A note to the night watch.", "target": role, "delivery": "btw",
	}, http.StatusCreated))
	seedExec(t, tour.database, "resolve the comment's role", `update comment_mentions set resolved_session_id = $2 where comment_id = $1::uuid`,
		byRole.comment, f.hiddenSession)
	seedExec(t, tour.database, "fail the comment's delivery", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error, resolve_error)
		values ($1::uuid, $2, 1, 'btw', $3, 'failed', $4, $4)
		on conflict (comment_id, target, attempt) do update set session_id = excluded.session_id, state = excluded.state,
			error = excluded.error, resolve_error = excluded.resolve_error`,
		byRole.comment, role, f.hiddenSession, sightHiddenFailure)
	seedExec(t, tour.database, "fail the message's delivery", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, error)
		values ($1::uuid, 1, 'btw', $2, 'failed', $3)
		on conflict (message_id, attempt) do update set session_id = excluded.session_id, state = excluded.state, error = excluded.error`,
		byRole.message, f.hiddenSession, sightHiddenFailure)
	accessWrite(t, tour.database, "append the events of both deliveries", func(tx pgx.Tx) error {
		for kind, payload := range map[string]any{
			"comment.delivery": model.CommentDeliveryEventPayload{CommentID: byRole.comment, Target: role, Attempt: 1,
				Delivery: "btw", SessionID: &f.hiddenSession, State: model.DeliveryStateFailed, Error: sightHiddenFailure},
			"message.delivery": model.MessageDeliveryEventPayload{MessageID: byRole.message, Attempt: 1, Delivery: "btw",
				SessionID: f.hiddenSession, Target: role, Title: "HIDDEN's session", State: model.DeliveryStateFailed, Error: sightHiddenFailure},
			"message.accepted": model.MessageAcceptedEventPayload{MessageID: byRole.message, Attempt: 1,
				SessionID: f.hiddenSession, AcceptedAs: acceptedAsUserTurn, Target: role},
			"message.withdrawn": model.MessageWithdrawnEventPayload{MessageID: byRole.message, Attempt: 1,
				SessionID: f.hiddenSession, Target: role, TurnID: "turn-1"},
		} {
			if _, err := f.rig.deps.Events.Append(t.Context(), tx, model.Event{
				IssueKey: &byRole.issue, Type: kind, Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: payload,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	return byRole
}

// shownAgentText is a text of an answer that shows something of HIDDEN's agent.
type shownAgentText struct {
	field, value string
	// targeted is whether an object around the text names the agent as the target that somebody typed.
	targeted bool
	// event is the kind of the event whose payload holds the text.
	event string
}

func (text shownAgentText) is(members ...string) bool {
	return slices.Contains(members, text.field[strings.LastIndex(text.field, ".")+1:])
}

func (text shownAgentText) endsIn(fields ...string) bool {
	return slices.ContainsFunc(fields, func(field string) bool {
		return text.field == field || strings.HasSuffix(text.field, "."+field) || strings.HasSuffix(text.field, "]."+field)
	})
}

func shownAgentTexts(body string) []shownAgentText {
	names := func(text string) bool {
		return slices.ContainsFunc(hiddenAgentTexts, func(name string) bool { return strings.Contains(text, name) })
	}
	if !names(body) {
		return nil
	}
	decoder := json.NewDecoder(strings.NewReader(body))
	decoder.UseNumber()
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		return []shownAgentText{{field: "(body)", value: body}}
	}
	var found []shownAgentText
	var walk func(at shownAgentText, value any)
	walk = func(at shownAgentText, value any) {
		switch value := value.(type) {
		case map[string]any:
			at.targeted = at.targeted || value["target"] == typedHiddenAgent
			if kind, typed := value["type"].(string); typed && value["payload"] != nil {
				at.event = kind
			}
			for _, key := range slices.Sorted(maps.Keys(value)) {
				inner := at
				inner.field = strings.TrimPrefix(at.field+"."+key, ".")
				if names(key) {
					found = append(found, shownAgentText{field: inner.field + " (the member's name)", value: key, event: at.event})
				}
				walk(inner, value[key])
			}
		case []any:
			at.field += "[]"
			for _, inner := range value {
				walk(at, inner)
			}
		case string:
			if names(value) {
				at.value = value
				found = append(found, at)
			}
		case json.Number:
			if names(value.String()) {
				at.value = value.String()
				found = append(found, at)
			}
		}
	}
	walk(shownAgentText{}, decoded)
	return found
}

type agentTextRule struct {
	what   string
	reason string
	holds  func(route string, text shownAgentText) bool
}

// hiddenAgentExceptions are the texts that show HIDDEN's agent to a reader who may not see it. The walk fails for one
// that no answer needs, so an exception that waits for another change goes with that change.
func hiddenAgentExceptions() []agentTextRule {
	const receiver = "INFRA-10021 hides the receiver of a delivery: remove this once that is in"
	delivery := func(text shownAgentText) bool {
		return slices.Contains([]string{"comment.delivery", "message.delivery", "message.accepted", "message.withdrawn"}, text.event)
	}
	return []agentTextRule{
		{"a route or a target", "somebody typed it, and typed text stays as it was typed", func(_ string, text shownAgentText) bool {
			return text.value == typedHiddenAgent && text.is("route", "suppressed_route", "target", "thread_target")
		}},
		{"the session of a delivery whose own target names it", "every reader reads the target, so a blank would tell a hidden agent from one that does not exist",
			func(_ string, text shownAgentText) bool { return text.targeted && text.is("session_id") }},
		{"the session that a post reached through its role", receiver, func(_ string, text shownAgentText) bool {
			return !text.targeted && text.endsIn("mentions[].session_id", "deliveries[].session_id")
		}},
		{"the error of a delivery", receiver, func(_ string, text shownAgentText) bool {
			return text.endsIn("deliveries[].error", "deliveries[].resolve_error")
		}},
		{"the session in a delivery's event", receiver, func(_ string, text shownAgentText) bool {
			return !text.targeted && delivery(text) && text.endsIn("payload.session_id")
		}},
		{"the error in a delivery's event", receiver, func(_ string, text shownAgentText) bool {
			return delivery(text) && text.endsIn("payload.error")
		}},
		{"the agent's title in a delivery's event", receiver, func(_ string, text shownAgentText) bool {
			return delivery(text) && text.endsIn("payload.title")
		}},
		{"a subscriber", "INFRA-10021 leaves a hidden subscriber out: remove this once that is in", func(route string, text shownAgentText) bool {
			return strings.HasSuffix(route, "/subscribers") && text.is("session_id", "title", "last_seen")
		}},
	}
}

// hiddenAgentPlaces are the places that seedHiddenAgentInSeen fills and that a reader outside HIDDEN must find empty.
func hiddenAgentPlaces() []agentTextRule {
	in := func(fields ...string) func(string, shownAgentText) bool {
		return func(_ string, text shownAgentText) bool { return text.endsIn(fields...) }
	}
	on := func(suffix string, fields ...string) func(string, shownAgentText) bool {
		return func(route string, text shownAgentText) bool {
			return strings.HasSuffix(route, suffix) && text.endsIn(fields...)
		}
	}
	return []agentTextRule{
		{what: "the holder of a claim", holds: in("claim.actor.id")},
		{what: "the claim holder's last sign of life", holds: on("/issues/{key}", "last_seen")},
		{what: "the claimant of a question's issue", holds: in("claimant")},
		{what: "the session that an issue's route reaches", holds: in("route_holder")},
		{what: "the recorder of a check result", holds: in("results[].session")},
		{what: "the holder of a role", holds: in("holders[].session")},
		{what: "the agent of a step", holds: on("/steps", "steps[].session", "items[].session")},
		{what: "the agent of a handoff's step", holds: in("step_session")},
		{what: "the controller of a project", holds: on("/controller", "session")},
		{what: "a project's controller for status writes", holds: in("status_session")},
		{what: "a follower of a question", holds: in("followers[].session_id")},
		{what: "a recipient of a broadcast", holds: on("/broadcasts/{id}", "recipients[].session_id")},
		{what: "the session that a comment's route reached", holds: in("payload.suppressed_route_session_id")},
		{what: "the configured new-issue session", holds: on("/settings/new-issue", "session")},
	}
}

// TestNoAnswerNamesAHiddenProjectsAgent walks every GET row that the server mounts, at the values of SEEN's rows, which
// name HIDDEN's agent in each place where a row can (seedHiddenAgentInSeen). No answer shows a reader outside HIDDEN the
// agent's id, title or last_seen, in any field, but for hiddenAgentExceptions. sightControl, who sees HIDDEN, finds the
// agent in each of hiddenAgentPlaces, so the walk can see each of them leak. Once every project is public, a full member
// finds it there again.
func TestNoAnswerNamesAHiddenProjectsAgent(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	var byRole projectFixture
	f := sightFixtureOn(t, sightTourRig(tour), func(f *sightFixture) {
		seedHiddenSession(t, tour, f)
		seedConfiguredHiddenSession(t, tour, f)
		byRole = seedHiddenAgentInSeen(t, tour, f)
	})
	awaitBackgroundWrites(t, f.rig.served)
	walk := func(login string, found func(route apiRoute, call sightCall, text shownAgentText)) {
		t.Helper()
		answered := 0
		for _, route := range f.rig.served.routes() {
			if route.Method != http.MethodGet || strings.Contains(route.Pattern, "~test") || strings.Contains(route.Pattern, "/_test") ||
				route.Sight == sightUntilPrivate && login != sightRestricted {
				continue
			}
			for _, of := range []projectFixture{f.seen, byRole} {
				for _, call := range f.calls(route, of) {
					response := f.serve(route, call, login)
					if response.Code == http.StatusOK {
						answered++
					}
					for _, text := range shownAgentTexts(response.Body.String()) {
						found(route, call, text)
					}
				}
			}
		}
		if answered == 0 {
			t.Fatalf("no GET row answered %s, so the walk shows nothing", login)
		}
	}
	nameOf := func(route apiRoute) string { return route.Method + " " + route.Pattern }

	type answer struct {
		route apiRoute
		call  sightCall
	}
	places, foundAt := hiddenAgentPlaces(), map[string]answer{}
	walk(sightControl, func(route apiRoute, call sightCall, text shownAgentText) {
		for _, place := range places {
			if _, found := foundAt[place.what]; !found && place.holds(nameOf(route), text) {
				foundAt[place.what] = answer{route, call}
			}
		}
	})
	for _, place := range places {
		if _, found := foundAt[place.what]; !found {
			t.Errorf("no answer shows %s %s, so the walk could not see it leak", sightControl, place.what)
		}
	}

	exceptions, needed, reported := hiddenAgentExceptions(), map[string]bool{}, map[string]bool{}
	for _, login := range []string{sightOutsider, sightRestricted} {
		walk(login, func(route apiRoute, call sightCall, text shownAgentText) {
			name := nameOf(route)
			if at := slices.IndexFunc(exceptions, func(exception agentTextRule) bool { return exception.holds(name, text) }); at >= 0 {
				needed[exceptions[at].what] = true
				return
			}
			if key := login + " " + name + " " + text.event + " " + text.field; !reported[key] {
				reported[key] = true
				t.Errorf("%s at %s as %s: the field %q shows HIDDEN's agent: %.300q (event %q)", name, call.target, login, text.field, text.value, text.event)
			}
		})
	}
	for _, exception := range exceptions {
		if !needed[exception.what] {
			t.Errorf("no answer shows %s any more, so its exception is not needed: remove it from hiddenAgentExceptions (%s)", exception.what, exception.reason)
		}
	}

	f.hiddenNoLonger(t)
	for _, place := range places {
		at, found := foundAt[place.what]
		if !found {
			continue
		}
		response := f.serve(at.route, at.call, sightOutsider)
		if !slices.ContainsFunc(shownAgentTexts(response.Body.String()), func(text shownAgentText) bool { return place.holds(nameOf(at.route), text) }) {
			t.Errorf("with every project public, %s at %s does not show %s %s: %d %.600s", nameOf(at.route), at.call.target,
				sightOutsider, place.what, response.Code, response.Body.String())
		}
	}
}
