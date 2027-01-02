//go:build testhooks

package sight_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type begunConversation struct {
	root, answer, word string
}

type agentUnread struct {
	Replies int `json:"unread_replies"`
}

// TestAnAgentFindsNoConversationWhoseAnswersItMayNotRead: an agent writes to an agent of HIDDEN as its person, and that one answers.
// The asking agent reads its own message, and its person's lists hold no such conversation for it, whether the person is on the
// project's list or not. The agent that a conversation is addressed to keeps it there, also where an agent of HIDDEN began it.
func TestAnAgentFindsNoConversationWhoseAnswersItMayNotRead(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTourServing(t, apptest.RegisterModules)
	f := routedrives.SightFixtureOn(t, sightTourRig(tour), nil)
	const outsidersAgent, membersAgent, addressedAgent = "session-that-asks-for-the-outsider", "session-that-asks-for-the-member", "session-that-a-hidden-one-asks"
	type caller struct {
		name    string
		request func(method, path string, body any) *http.Request
	}
	person := func(login string) caller {
		return caller{login, func(method, path string, body any) *http.Request {
			return apitest.NewDispatchRequest(t, method, path, body, login)
		}}
	}
	agent := func(session, login, project string) caller {
		if project != apitest.SightHidden {
			apitest.SeedExec(t, f.Rig.Database, "place a visible agent in SEEN", `insert into session_projects (session_id, project_key) values ($1, $2)`, session, project)
		}
		if _, err := access.TieSession(t.Context(), f.Rig.Database.Pool, session, login, access.ProofHeld); err != nil {
			t.Fatal(err)
		}
		broker := testserver.NewBrokerCaller(t)
		answer := apitest.PersonScopedTokenAnswer(broker.Jkt)
		answer.Session, answer.Person, answer.Projects = session, login, []string{project}
		tour.BrokerSays("token-of-"+session, answer)
		return caller{session, func(method, path string, body any) *http.Request {
			return broker.Presenting(t, method, path, "token-of-"+session, body)
		}}
	}
	outsider, member := person(apitest.SightOutsider), person(apitest.SightControl)
	asking, listed := agent(outsidersAgent, apitest.SightOutsider, apitest.SightSeen), agent(membersAgent, apitest.SightControl, apitest.SightSeen)
	addressed, hidden := agent(addressedAgent, apitest.SightControl, apitest.SightSeen), agent(apitest.SightHiddenSession, apitest.SightControl, apitest.SightHidden)

	serve := func(by caller, method, path string, body any) *httptest.ResponseRecorder {
		request := by.request(method, path, body)
		if method != http.MethodGet {
			request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		}
		response := httptest.NewRecorder()
		f.Rig.Handler.ServeHTTP(response, request)
		return response
	}
	write := func(by caller, path string, body map[string]any) string {
		t.Helper()
		response := serve(by, http.MethodPost, path, body)
		var made struct {
			ID string `json:"id"`
		}
		if response.Code != http.StatusCreated || json.Unmarshal(response.Body.Bytes(), &made) != nil || made.ID == "" {
			t.Fatalf("%s writes to %s: %d %.500s, want 201 and an id", by.name, path, response.Code, response.Body.String())
		}
		return made.ID
	}
	begin := func(by, to caller, word string) begunConversation {
		t.Helper()
		root := write(by, "/api/v1/agents/"+to.name+"/messages", map[string]any{"body": "Which port is it?", "delivery": "btw"})
		return begunConversation{root, write(to, "/api/v1/messages/"+root+"/reply", map[string]any{
			"actor": map[string]any{"kind": "session", "id": to.name}, "attempt": 1, "body": "It is: " + word + "."}), word}
	}
	countUnread := func(by caller) int {
		t.Helper()
		var read struct {
			Counts struct {
				ThreadsUnread int `json:"threads_unread"`
			} `json:"counts"`
		}
		const path = "/api/v2/me/inbox?shape=counts"
		if response := serve(by, http.MethodGet, path, nil); response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &read) != nil {
			t.Fatalf("%s reads %s: %d %.500s, want 200 and counts", by.name, path, response.Code, response.Body.String())
		}
		return read.Counts.ThreadsUnread
	}
	unreadBefore := map[string]int{}
	for _, reader := range []caller{asking, outsider, listed, addressed, hidden, member} {
		unreadBefore[reader.name] = countUnread(reader)
	}
	askedForTheOutsider := begin(asking, hidden, "answeredtotheoutsider")
	askedForTheMember := begin(listed, hidden, "answeredtothemember")
	askedByHidden := begin(hidden, addressed, "answeredtothehiddenone")
	conversations := []begunConversation{askedForTheOutsider, askedForTheMember, askedByHidden}

	readers := []struct {
		caller
		finds []begunConversation
	}{
		{asking, nil},
		{outsider, nil},
		{listed, nil},
		{addressed, []begunConversation{askedByHidden}},
		{hidden, []begunConversation{askedForTheMember, askedByHidden}},
		{member, []begunConversation{askedForTheMember, askedByHidden}},
	}
	wantIn := func(paths ...string) {
		t.Helper()
		for _, reader := range readers {
			for _, path := range paths {
				response := serve(reader.caller, http.MethodGet, path, nil)
				if response.Code != http.StatusOK {
					t.Fatalf("%s reads %s: %d %.500s, want 200", reader.name, path, response.Code, response.Body.String())
				}
				held := map[string]bool{}
				for _, conversation := range reader.finds {
					held[conversation.root] = true
				}
				for _, conversation := range conversations {
					for what, text := range map[string]string{"first message": conversation.root, "answer": conversation.answer, "answer's words": conversation.word} {
						if strings.Contains(response.Body.String(), text) != held[conversation.root] {
							t.Errorf("%s reads %s, which holds the %s %s: %t, want %t", reader.name, path, what, text, !held[conversation.root], held[conversation.root])
						}
					}
				}
			}
		}
	}
	for asker, conversation := range map[*caller]begunConversation{&asking: askedForTheOutsider, &listed: askedForTheMember} {
		if own := serve(*asker, http.MethodGet, "/api/v1/messages/"+conversation.root, nil); own.Code != http.StatusOK {
			t.Errorf("%s reads the message that it wrote: %d %s, want 200", asker.name, own.Code, own.Body.String())
		}
	}
	for _, state := range []string{"inbox", "unread"} {
		wantIn("/api/v1/me/replies?kind=agent&state="+state, "/api/v2/me/threads?kind=agent&state="+state, "/api/v2/me/inbox?state="+state)
	}
	for _, reader := range readers {
		if got := countUnread(reader.caller) - unreadBefore[reader.name]; got != len(reader.finds) {
			t.Errorf("the Inbox counts %d more unread conversations for %s, want %d", got, reader.name, len(reader.finds))
		}
		knowsHidden := reader.name == hidden.name || reader.name == member.name
		if read := serve(reader.caller, http.MethodGet, "/api/v1/me/agents/state", nil); strings.Contains(read.Body.String(), hidden.name) != knowsHidden {
			t.Errorf("%s reads the state of the hidden agent: %t, want %t: %s", reader.name, !knowsHidden, knowsHidden, read.Body.String())
		}
		unreadOfAddressed := 0
		if slices.Contains(reader.finds, askedByHidden) {
			unreadOfAddressed = 1
		}
		var states map[string]agentUnread
		var mark agentUnread
		for path, into := range map[string]any{"/api/v1/me/agents/state": &states, "/api/v2/me/marks/agent/" + addressed.name: &mark} {
			if response := serve(reader.caller, http.MethodGet, path, nil); response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), into) != nil {
				t.Fatalf("%s reads %s: %d %.500s, want 200 and its counts", reader.name, path, response.Code, response.Body.String())
			}
		}
		if inStates := states[addressed.name].Replies; inStates != unreadOfAddressed || mark.Replies != unreadOfAddressed {
			t.Errorf("%s has %d unread answers of the agent that the hidden one asked in its state and %d in its mark, want %d", reader.name, inStates, mark.Replies, unreadOfAddressed)
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	const nothing = "00000000-0000-4000-8000-0000000000ff"
	marks := func(table, column, id string) (held bool) {
		t.Helper()
		if err := f.Rig.Database.Pool.QueryRow(t.Context(), `select exists (select 1 from `+table+` where `+column+` = $1)`, id).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	markByID := func(reader caller, conversation begunConversation, restore bool) {
		t.Helper()
		for _, by := range []struct {
			method, path string
			body         func(root, newest string) any
		}{
			{http.MethodPost, "/api/v1/me/inbox/dismiss", func(root, newest string) any {
				row := "agent:" + root
				if restore {
					return map[string]any{"threads": []string{row}, "restore": true}
				}
				return map[string]any{"threads": []string{row}, "seen_replies": map[string]any{row: map[string]any{"newest_reply": newest, "unread_replies": []string{newest}}}}
			}},
			{http.MethodPatch, "/api/v2/me/marks", func(root, newest string) any {
				mark := map[string]any{"kind": "message", "id": root, "dismissed": !restore}
				if !restore {
					mark["newest_reply"], mark["unread_replies"] = newest, []string{newest}
				}
				return map[string]any{"items": []any{mark}}
			}},
			{http.MethodGet, "/api/v2/me/marks/message/", nil},
			{http.MethodGet, "/api/v2/me/marks/thread/", nil},
		} {
			answer := func(root, newest string) string {
				path, body := by.path, any(nil)
				if by.body == nil {
					path += root
				} else {
					body = by.body(root, newest)
				}
				response := serve(reader, by.method, path, body)
				return fmt.Sprintf("%d %s", response.Code, strings.ReplaceAll(response.Body.String(), root, "<the conversation>"))
			}
			missing := answer(nothing, nothing)
			for what, newest := range map[string]string{"its answer": conversation.answer, "another answer": nothing} {
				if got := answer(conversation.root, newest); got != missing {
					t.Errorf("%s, %s %s (restore %t) with %s as the newest: %s, want what it answers for no conversation: %s", reader.name, by.method, by.path, restore, what, got, missing)
				}
			}
		}
	}
	markAll := func(reader caller, path string, body map[string]any) {
		t.Helper()
		if response := serve(reader, http.MethodPost, path, body); response.Code != http.StatusOK {
			t.Fatalf("%s, POST %s: %d %s, want 200", reader.name, path, response.Code, response.Body.String())
		}
	}
	mayNotRead := []struct {
		caller
		conversation begunConversation
	}{{asking, askedForTheOutsider}, {outsider, askedForTheOutsider}, {listed, askedForTheMember}, {addressed, askedForTheMember}}
	for _, asker := range mayNotRead {
		markByID(asker.caller, asker.conversation, false)
		markAll(asker.caller, "/api/v1/me/inbox/read", map[string]any{"read_through": now, "kind": []string{"agent"}})
		markAll(asker.caller, "/api/v1/me/inbox/dismiss", map[string]any{"dismiss_through": now, "kind": []string{"agent"}})
		if marks("user_agent_reply_read", "reply_id", asker.conversation.answer) || marks("user_agent_comment_thread_dismissed", "comment_id", asker.conversation.root) {
			t.Errorf("%s has marked a conversation whose answers it may not read", asker.name)
		}
	}
	if !marks("user_agent_reply_read", "reply_id", askedByHidden.answer) || !marks("user_agent_comment_thread_dismissed", "comment_id", askedByHidden.root) {
		t.Errorf("%s has not marked the conversation that is addressed to it", addressed.name)
	}
	markAll(member, "/api/v1/me/inbox/dismiss", map[string]any{"threads": []string{"agent:" + askedForTheMember.root},
		"seen_replies": map[string]any{"agent:" + askedForTheMember.root: map[string]any{"newest_reply": askedForTheMember.answer, "unread_replies": []string{askedForTheMember.answer}}}})
	if !marks("user_agent_comment_thread_dismissed", "comment_id", askedForTheMember.root) {
		t.Errorf("%s has not dismissed the conversation that the agent began for them", member.name)
	}

	fromTheStart := func(reader caller) string {
		t.Helper()
		response := serve(reader, http.MethodGet, "/api/v2/me/threads?kind=agent&state=dismissed&after=2000-01-01T00:00:00Z,00000000-0000-4000-8000-000000000000", nil)
		return fmt.Sprintf("%d %s", response.Code, response.Body.String())
	}
	apitest.SeedExec(t, f.Rig.Database, "take each dismissal of the conversations back", `delete from user_agent_comment_thread_dismissed where comment_id = any($1::uuid[])`,
		[]string{askedForTheOutsider.root, askedForTheMember.root, askedByHidden.root})
	withoutThem := map[string]string{}
	for _, reader := range readers {
		withoutThem[reader.name] = fromTheStart(reader.caller)
	}
	for login, begun := range map[string][]string{
		apitest.SightOutsider: {askedForTheOutsider.root},
		apitest.SightControl:  {askedForTheMember.root, askedByHidden.root},
	} {
		apitest.SeedExec(t, f.Rig.Database, "dismiss the conversations of "+login, `insert into user_agent_comment_thread_dismissed (login, comment_id, dismissed_at) select $1, unnest($2::uuid[]), now() on conflict do nothing`,
			model.CanonicalLogin(login), begun)
	}
	wantIn("/api/v1/me/replies?kind=agent&state=dismissed", "/api/v2/me/threads?kind=agent&state=dismissed")
	for _, reader := range readers {
		stored, newer := serve(reader.caller, http.MethodGet, "/api/v2/me/marks?kind=message", nil), fromTheStart(reader.caller)
		if len(reader.finds) == 0 && newer != withoutThem[reader.name] {
			t.Errorf("a dismissal that %s may not read changes what it gets of the newer dismissals: %.500s, want %.500s", reader.name, newer, withoutThem[reader.name])
		}
		for _, conversation := range conversations {
			finds := slices.Contains(reader.finds, conversation)
			if strings.Contains(stored.Body.String(), conversation.root) != finds {
				t.Errorf("%s reads the dismissal of %s: %t, want %t: %d %.500s", reader.name, conversation.root, !finds, finds, stored.Code, stored.Body.String())
			}
			for what, text := range map[string]string{"first message": conversation.root, "answer": conversation.answer, "answer's words": conversation.word} {
				if strings.Contains(newer, text) != finds {
					t.Errorf("%s reads the %s %s among the newer dismissals: %t, want %t: %.500s", reader.name, what, text, !finds, finds, newer)
				}
			}
		}
	}
	for _, asker := range mayNotRead {
		markByID(asker.caller, asker.conversation, true)
		markAll(asker.caller, "/api/v1/me/inbox/dismiss", map[string]any{"dismiss_through": now, "restore": true, "kind": []string{"agent"}})
		if !marks("user_agent_comment_thread_dismissed", "comment_id", asker.conversation.root) {
			t.Errorf("%s has taken back the dismissal of a conversation whose answers it may not read", asker.name)
		}
	}
}

// TestAnAgentLearnsNothingOfWhatBecameOfItsMessageToAHiddenAgent: an outsider's agent writes to an agent of HIDDEN, which takes the
// message and answers it, and to an agent that nobody knows. What it gets of the two differs in their ids alone: the two reads, the
// thread with and without its blocks, who follows it, the repeat of the write, one more attempt and the event lists. A repeated
// attempt whose kept answer names the hidden agent gives it as it was committed. The member reads what became of it, and once HIDDEN is
// public everybody does. An agent of HIDDEN also writes into a visible agent's conversation, and an event list gives the outsider nothing
// of that message. The shared token that names that agent's session at the conversation is refused as with a session that is not in it.
func TestAnAgentLearnsNothingOfWhatBecameOfItsMessageToAHiddenAgent(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTourServing(t, apptest.RegisterModules)
	f := routedrives.SightFixtureOn(t, sightTourRig(tour), nil)
	const askingAgent, unknownAgent, title = "session-that-asks-for-the-outsider", "session-that-nobody-knows", "The hidden agent's title"
	apitest.SeedExec(t, f.Rig.Database, "place the asking agent in SEEN", `insert into session_projects (session_id, project_key) values ($1, $2)`, askingAgent, apitest.SightSeen)
	if _, err := access.TieSession(t.Context(), f.Rig.Database.Pool, askingAgent, apitest.SightOutsider, access.ProofHeld); err != nil {
		t.Fatal(err)
	}
	if _, err := access.TieSession(t.Context(), f.Rig.Database.Pool, apitest.SightHiddenSession, apitest.SightControl, access.ProofHeld); err != nil {
		t.Fatal(err)
	}
	broker := testserver.NewBrokerCaller(t)
	for session, by := range map[string][2]string{
		askingAgent: {apitest.SightOutsider, apitest.SightSeen}, apitest.SightHiddenSession: {apitest.SightControl, apitest.SightHidden},
	} {
		says := apitest.PersonScopedTokenAnswer(broker.Jkt)
		says.Session, says.Person, says.Projects = session, by[0], []string{by[1]}
		tour.BrokerSays("token-of-"+session, says)
	}
	serve := func(request *http.Request, key string) *httptest.ResponseRecorder {
		if request.Method != http.MethodGet {
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		response := httptest.NewRecorder()
		f.Rig.Handler.ServeHTTP(response, request)
		return response
	}
	asking := func(method, path, key string, body any) *httptest.ResponseRecorder {
		return serve(broker.Presenting(t, method, path, "token-of-"+askingAgent, body), key)
	}
	type sent struct{ id, session, key string }
	write := func(session string) sent {
		t.Helper()
		key := uuid.NewString()
		response := asking(http.MethodPost, "/api/v1/agents/"+session+"/messages", key, map[string]any{"body": "Which port is it?", "delivery": "btw"})
		var made struct {
			ID string `json:"id"`
		}
		if response.Code != http.StatusCreated || json.Unmarshal(response.Body.Bytes(), &made) != nil {
			t.Fatalf("the agent writes to %s: %d %s, want 201", session, response.Code, response.Body.String())
		}
		return sent{made.ID, session, key}
	}
	before := apitest.EventHead(t, f.Rig.Database)
	toHidden, toNobody := write(apitest.SightHiddenSession), write(unknownAgent)
	testserver.AwaitBackgroundWrites(t, tour.Served)
	reply := serve(broker.Presenting(t, http.MethodPost, "/api/v1/messages/"+toHidden.id+"/reply", "token-of-"+apitest.SightHiddenSession, map[string]any{
		"actor": map[string]any{"kind": "session", "id": apitest.SightHiddenSession}, "attempt": 1, "body": "It is 80."}), uuid.NewString())
	var answer struct {
		ID string `json:"id"`
	}
	if reply.Code != http.StatusCreated || json.Unmarshal(reply.Body.Bytes(), &answer) != nil {
		t.Fatalf("the hidden agent answers: %d %s, want 201", reply.Code, reply.Body.String())
	}
	apitest.SeedExec(t, f.Rig.Database, "let the hidden agent have taken the message", `
		update comment_deliveries set state = 'sent', accepted_at = now(), accepted_as = 'user_turn', envelope_id = 'the-hidden-envelope' where comment_id = $1`, toHidden.id)
	apitest.SeedExec(t, f.Rig.Database, "let the message to nobody have failed", `
		update comment_deliveries set state = 'failed', error = 'no live session' where comment_id = $1`, toNobody.id)
	person := func(login, method, path string, body any) *httptest.ResponseRecorder {
		return serve(apitest.NewDispatchRequest(t, method, path, body, login), uuid.NewString())
	}
	inVisible := func(response *httptest.ResponseRecorder) sent {
		t.Helper()
		var made struct {
			ID string `json:"id"`
		}
		if response.Code != http.StatusCreated || json.Unmarshal(response.Body.Bytes(), &made) != nil {
			t.Fatalf("a message to a visible agent: %d %s, want 201", response.Code, response.Body.String())
		}
		return sent{id: made.ID, session: askingAgent}
	}
	begun := inVisible(person(apitest.SightOutsider, http.MethodPost, "/api/v1/agents/"+askingAgent+"/messages", map[string]any{"body": "Which way?", "delivery": "btw"}))
	joined := inVisible(serve(broker.Presenting(t, http.MethodPost, "/api/v1/agents/"+askingAgent+"/messages", "token-of-"+apitest.SightHiddenSession,
		map[string]any{"body": "This way.", "delivery": "btw", "in_reply_to": begun.id}), uuid.NewString()))
	became := []string{"comment.delivery", "comment.accepted", "comment.withdrawn", "comment.of-a-later-release"}
	for _, message := range []sent{toHidden, joined} {
		stored, err := f.Rig.Database.Pool.Exec(t.Context(), `
		insert into events (project_key, issue_key, artifact_id, seq, type, actor, payload, notify)
		select project_key, issue_key, artifact_id, seq, became.type, actor, jsonb_build_object('comment_id', $1::text, 'direct_session_id', $2::text, 'attempt', 1, 'delivery', 'btw',
			'session_id', $2::text, 'target', 'session:' || $2::text, 'title', $3::text, 'state', 'sent', 'accepted_as', 'user_turn', 'turn_id', 'turn'), false
		from events cross join unnest($4::text[]) became(type)
		where events.type = 'comment.created' and events.payload->>'id' = $1`, message.id, message.session, title, became)
		if err != nil || stored.RowsAffected() != int64(len(became)) {
			t.Fatalf("write what became of message %s: %s, %v, want %d events", message.id, stored, err, len(became))
		}
	}
	apitest.SeedExec(t, f.Rig.Database, "let the hidden agent have answered in the visible agent's conversation as itself", `
		insert into comments (direct_session_id, author, body, reply_to, answers)
		values ($1, jsonb_build_object('kind', 'session', 'id', $2::text), 'This way too.', $3::uuid, $3::uuid)`, askingAgent, apitest.SightHiddenSession, begun.id)
	readAs := func(session string) *httptest.ResponseRecorder {
		return apitest.BearerRequest(t, f.Rig.Handler, http.MethodGet, "/api/v1/messages/"+begun.id+"?session="+session, nil)
	}

	times := regexp.MustCompile(`\d{4}-\d\d-\d\dT[0-9:.]+Z`)
	aside := func(text string, of sent) string {
		return times.ReplaceAllString(strings.NewReplacer(of.id, "<id>", of.session, "<session>", of.key, "<key>").Replace(text), "<time>")
	}
	reads := map[string]func(sent) *httptest.ResponseRecorder{
		"the repeat of the write": func(of sent) *httptest.ResponseRecorder {
			return asking(http.MethodPost, "/api/v1/agents/"+of.session+"/messages", of.key, map[string]any{"body": "Which port is it?", "delivery": "btw"})
		},
	}
	for name, path := range map[string]string{"v1": "/api/v1/messages/", "v2": "/api/v2/messages/"} {
		reads["the read by "+name] = func(of sent) *httptest.ResponseRecorder { return asking(http.MethodGet, path+of.id, "", nil) }
	}
	for name, after := range map[string]string{"thread": "", "thread with its blocks": "?include=blocks", "followers": "/followers"} {
		reads["the read of its "+name] = func(of sent) *httptest.ResponseRecorder {
			return asking(http.MethodGet, "/api/v2/comments/"+of.id+after, "", nil)
		}
	}
	alike := func(what string) {
		t.Helper()
		hidden, nobody := reads[what](toHidden), reads[what](toNobody)
		if hidden.Code/100 != 2 || hidden.Code != nobody.Code || aside(hidden.Body.String(), toHidden) != aside(nobody.Body.String(), toNobody) {
			t.Errorf("%s of the message to the hidden agent answers %d %s\nand of the one to nobody %d %s", what, hidden.Code, hidden.Body.String(), nobody.Code, nobody.Body.String())
		}
	}
	member := func(path string) *httptest.ResponseRecorder {
		return person(apitest.SightControl, http.MethodGet, path, nil)
	}
	eventsOf := func(response *httptest.ResponseRecorder, path string, of sent) []string {
		t.Helper()
		apitest.RequireTaken(t, path, response, http.StatusOK)
		var types []string
		for _, row := range eventItems(t, path, response) {
			var event struct {
				Type    string `json:"type"`
				Payload struct {
					ID        string `json:"id"`
					CommentID string `json:"comment_id"`
					ReplyTo   string `json:"reply_to"`
				} `json:"payload"`
			}
			if err := json.Unmarshal(row, &event); err != nil {
				t.Fatal(err)
			}
			if slices.Contains([]string{event.Payload.ID, event.Payload.CommentID, event.Payload.ReplyTo}, of.id) {
				types = append(types, event.Type)
			}
		}
		return types
	}
	after := fmt.Sprintf("?after=%d&limit=200", before)
	logs := []string{"/api/v1/events/log" + after, "/api/v2/events" + after}
	for what := range reads {
		alike(what)
	}
	for _, path := range logs {
		if got := eventsOf(asking(http.MethodGet, path, "", nil), path, toHidden); !slices.Equal(got, []string{"comment.created"}) {
			t.Errorf("%s gives the agent %v of its message to the hidden agent, want its own comment.created alone", path, got)
		}
		got := eventsOf(member(path), path, toHidden)
		for _, kind := range append([]string{"comment.created"}, became...) {
			if !slices.Contains(got, kind) {
				t.Errorf("%s gives the member %v, want %s too", path, got, kind)
			}
		}
		if got := eventsOf(member(path), path, sent{id: answer.ID}); !slices.Contains(got, "comment.answered") {
			t.Errorf("%s gives the member %v of the hidden agent's answer, want its comment.answered", path, got)
		}
		if got := eventsOf(person(apitest.SightOutsider, http.MethodGet, path, nil), path, joined); len(got) != 0 {
			t.Errorf("%s gives the outsider %v of the hidden agent's message to a visible agent, want nothing", path, got)
		}
		got = eventsOf(member(path), path, joined)
		for _, kind := range append([]string{"comment.created"}, became...) {
			if !slices.Contains(got, kind) {
				t.Errorf("%s gives the member %v of the hidden agent's message to a visible agent, want %s too", path, got, kind)
			}
		}
	}
	readWhole := func(who string, response *httptest.ResponseRecorder) {
		t.Helper()
		for _, held := range []string{answer.ID, "the-hidden-envelope", "user_turn"} {
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), held) {
				t.Errorf("%s reads the attempt: %d %s, want %s in it", who, response.Code, response.Body.String(), held)
			}
		}
	}
	readWhole("the member", member("/api/v1/messages/"+toHidden.id))
	reads["one more attempt"] = func(of sent) *httptest.ResponseRecorder {
		return asking(http.MethodPost, "/api/v1/messages/"+of.id+"/deliveries", uuid.NewString(), map[string]any{"delivery": "btw"})
	}
	alike("one more attempt")
	testserver.AwaitBackgroundWrites(t, tour.Served)
	alike("the read by v1")

	asHidden, asNobody := readAs(apitest.SightHiddenSession), readAs(unknownAgent)
	if asHidden.Code != http.StatusForbidden || apitest.GateRefusalOf(asHidden).Code != "THREAD_FORBIDDEN" || asHidden.Code != asNobody.Code ||
		strings.ReplaceAll(asHidden.Body.String(), apitest.SightHiddenSession, "<session>") != strings.ReplaceAll(asNobody.Body.String(), unknownAgent, "<session>") {
		t.Errorf("the shared token reads the visible agent's conversation as the hidden agent that wrote in it: %d %s\nand as one that nobody knows: %d %s, want 403 THREAD_FORBIDDEN for both",
			asHidden.Code, asHidden.Body.String(), asNobody.Code, asNobody.Body.String())
	}

	waiting := write(apitest.SightHiddenSession)
	testserver.AwaitBackgroundWrites(t, tour.Served)
	apitest.SeedChange(t, f.Rig.Database, "let a message to the hidden agent wait still", `
		update comment_deliveries set state = 'pending', error = null, envelope_id = null, claimed_at = now() - interval '1 hour' where comment_id = $1`, waiting.id)
	if resumed, added := reads["one more attempt"](waiting), reads["one more attempt"](toHidden); resumed.Code != http.StatusCreated || aside(resumed.Body.String(), waiting) != aside(added.Body.String(), toHidden) {
		t.Errorf("one more attempt answers %d %s where the first still waits, and %d %s where it has ended", resumed.Code, resumed.Body.String(), added.Code, added.Body.String())
	}
	testserver.AwaitBackgroundWrites(t, tour.Served)

	itself := map[string]any{"kind": "session", "id": askingAgent}
	for what, probe := range map[string]func(attempt int) *httptest.ResponseRecorder{
		"the accept of": func(attempt int) *httptest.ResponseRecorder {
			return asking(http.MethodPost, fmt.Sprintf("/api/v1/messages/%s/deliveries/%d/accept", toHidden.id, attempt), uuid.NewString(), map[string]any{"actor": itself})
		},
		"the state of": func(attempt int) *httptest.ResponseRecorder {
			return asking(http.MethodPut, fmt.Sprintf("/api/v2/messages/%s/deliveries/%d/state", toHidden.id, attempt), uuid.NewString(), map[string]any{"actor": itself, "state": "accepted"})
		},
		"the answer to": func(attempt int) *httptest.ResponseRecorder {
			return asking(http.MethodPost, "/api/v1/messages/"+toHidden.id+"/reply", uuid.NewString(), map[string]any{"actor": itself, "attempt": attempt, "body": "Mine."})
		},
	} {
		if first := probe(1); first.Code != http.StatusForbidden {
			t.Errorf("%s the first attempt is refused with %d %s, want 403", what, first.Code, first.Body.String())
		}
		stored, missing := probe(2), probe(999)
		unnamed := func(answer *httptest.ResponseRecorder, attempt string) string {
			return strings.ReplaceAll(strings.ReplaceAll(answer.Body.String(), toHidden.id, "the message"), attempt, "the attempt")
		}
		if stored.Code != http.StatusForbidden || missing.Code != stored.Code || unnamed(missing, "attempt 999") != unnamed(stored, "attempt 2") {
			t.Errorf("%s the second attempt is refused with %d %s, and of one that there never was with %d %s", what, stored.Code, stored.Body.String(), missing.Code, missing.Body.String())
		}
	}

	at := func(who, moment string) string {
		var cut time.Time
		if err := f.Rig.Database.Pool.QueryRow(t.Context(), moment, toHidden.id).Scan(&cut); err != nil {
			t.Fatal(err)
		}
		path := "/api/v1/messages/" + toHidden.id + "?as_of=" + cut.UTC().Format(time.RFC3339Nano)
		response := person(apitest.SightControl, http.MethodGet, path, nil)
		if who == askingAgent {
			response = asking(http.MethodGet, path, "", nil)
		}
		if response.Code != http.StatusOK {
			t.Fatalf("%s reads the message at a past time: %d %s", who, response.Code, response.Body.String())
		}
		return response.Body.String()
	}
	const written, since = `select created_at from comments where id = $1`, `select max(created_at) from events where payload->>'comment_id' = $1`
	if early, late := at(askingAgent, written), at(askingAgent, since); early != late {
		t.Errorf("the agent reads its message to the hidden agent as it was written as %s\nand as it was once the hidden agent had it as %s", early, late)
	}
	if early, late := at(apitest.SightControl, written), at(apitest.SightControl, since); early == late {
		t.Errorf("the member reads the message at both times as %s, want what became of it in the later one", early)
	}

	turn := func(visibility string) {
		t.Helper()
		if err := pgx.BeginFunc(t.Context(), f.Rig.Database.Pool, func(tx pgx.Tx) error {
			_, _, err := access.SetVisibility(t.Context(), tx, f.Rig.Deps.Events, apitest.SightHidden, visibility, model.Actor{Kind: "user", ID: "alice"})
			return err
		}); err != nil {
			t.Fatalf("make HIDDEN %s: %v", visibility, err)
		}
	}
	turn(model.ProjectPublic)
	readWhole("once HIDDEN is public, the agent", asking(http.MethodGet, "/api/v1/messages/"+toHidden.id, "", nil))
	if response := readAs(apitest.SightHiddenSession); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "This way too.") {
		t.Errorf("once HIDDEN is public, the shared token reads the conversation as the agent that wrote in it: %d %s, want 200 and its words", response.Code, response.Body.String())
	}
	for _, path := range logs {
		got := eventsOf(asking(http.MethodGet, path, "", nil), path, toHidden)
		for _, kind := range became {
			if !slices.Contains(got, kind) {
				t.Errorf("once HIDDEN is public, %s gives the agent %v, want %s too", path, got, kind)
			}
		}
	}

	keys := map[string]string{
		"/api/v1/messages/": uuid.NewString(), "/api/v2/messages/": uuid.NewString(),
		"/api/v1/comments/": uuid.NewString(), "/api/v2/comments/": uuid.NewString(),
	}
	type retried struct {
		model.CommentDelivery
		MessageID  string                 `json:"message_id"`
		Recipients *model.WriteRecipients `json:"write_recipients"`
	}
	retry := func(path string) (*httptest.ResponseRecorder, retried) {
		t.Helper()
		response := asking(http.MethodPost, path+toHidden.id+"/deliveries", keys[path], map[string]any{"delivery": "btw", "actor": map[string]any{"kind": "session", "id": askingAgent}})
		var attempt retried
		if response.Code != http.StatusCreated || json.Unmarshal(response.Body.Bytes(), &attempt) != nil || attempt.Recipients == nil {
			t.Fatalf("one more attempt by %s: %d %s, want 201 and its recipients", path, response.Code, response.Body.String())
		}
		return response, attempt
	}
	for path, key := range keys {
		retry(path)
		stored, err := f.Rig.Database.Pool.Exec(t.Context(), `
			update request_keys set response = convert_to((convert_from(response, 'UTF8')::jsonb || jsonb_build_object(
				'state', 'failed', 'error', $2::text, 'session_id', $3::text, 'envelope_id', 'the-hidden-envelope', 'write_recipients', jsonb_build_object(
					'known', true, 'items', '[]'::jsonb, 'event_ids', (select jsonb_agg(id) from events where type = 'comment.created' and payload->>'id' = $4))))::text || E'\n', 'UTF8')
			where idempotency_key = $1`, key, title+" did not take it", apitest.SightHiddenSession, toHidden.id)
		if err != nil || stored.RowsAffected() != 1 {
			t.Fatalf("keep an answer that names the hidden agent: %s, %v, want one", stored, err)
		}
		if response, whole := retry(path); !strings.Contains(response.Body.String(), title) || len(whole.Recipients.EventIDs) != 1 {
			t.Errorf("once HIDDEN is public, the repeat by %s answers %s, want the kept answer whole", path, response.Body.String())
		}
		turn(model.ProjectPrivate)
		response, again := retry(path)
		held := keys[path]
		keys[path] = uuid.NewString()
		fresh, now := retry(path)
		var kept retried
		var whole bool
		if err := f.Rig.Database.Pool.QueryRow(t.Context(), `
			select convert_from(response, 'UTF8')::jsonb, recovery is null from request_keys where idempotency_key = $1`, keys[path]).Scan(&kept, &whole); err != nil {
			t.Fatal(err)
		}
		if _, repeated := retry(path); !whole || !reflect.DeepEqual(kept, now) || !reflect.DeepEqual(repeated, now) {
			t.Errorf("HIDDEN is private: the key of one more attempt by %s holds %+v, whole %t, and its repeat answers %+v, want the first attempt whole in both: %+v", path, kept, whole, repeated, now)
		}
		keys[path] = held
		if response.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" || !reflect.DeepEqual(again, now) || now.Attempt != 1 || len(now.Recipients.Items)+len(now.Recipients.EventIDs) != 0 {
			t.Errorf("HIDDEN is private again: the repeat by %s answers %s, and another attempt %s, want the first attempt as it was committed and no recipient", path, response.Body.String(), fresh.Body.String())
		}
		if !strings.HasSuffix(response.Body.String(), "}\n") {
			t.Errorf("HIDDEN is private again: the repeat by %s ends with %q, want the kept answer's end, %q", path, response.Body.String()[max(0, response.Body.Len()-2):], "}\n")
		}
		turn(model.ProjectPublic)
	}

	toHidden, toNobody = write(apitest.SightHiddenSession), write(unknownAgent)
	testserver.AwaitBackgroundWrites(t, tour.Served)
	stored, err := f.Rig.Database.Pool.Exec(t.Context(), `
		with failed as (update comment_deliveries set state = 'failed', error = $2::text where comment_id = $3 returning comment_id)
		update request_keys set response = convert_to(jsonb_set(convert_from(response, 'UTF8')::jsonb, '{deliveries,0,error}', to_jsonb($2::text))::text || E'\n', 'UTF8')
		where idempotency_key = $1 and exists (select from failed)`, toHidden.key, title+" did not take it", toHidden.id)
	if err != nil || stored.RowsAffected() != 1 {
		t.Fatalf("keep a first answer that names the hidden agent: %s, %v, want one", stored, err)
	}
	if response := reads["the repeat of the write"](toHidden); !strings.Contains(response.Body.String(), title) {
		t.Errorf("once HIDDEN is public, the repeat of the write answers %s, want what became of it", response.Body.String())
	}
	turn(model.ProjectPrivate)
	alike("the repeat of the write")

	turn(model.ProjectPublic)
	broadcast := func() ([]string, *model.WriteRecipients) {
		t.Helper()
		response := apitest.PostBroadcastKeyed(t, f.Rig.Handler, map[string]any{"body": "To all.", "delivery": "btw", "session_ids": []string{apitest.TourRecipient}}, apitest.SightOutsider, "the-broadcast-s-key")
		var made struct {
			Recipients []struct {
				SessionID string `json:"session_id"`
			} `json:"recipients"`
			Named *model.WriteRecipients `json:"write_recipients"`
		}
		if response.Code != http.StatusCreated || json.Unmarshal(response.Body.Bytes(), &made) != nil || made.Named == nil {
			t.Fatalf("the outsider's broadcast: %d %s, want 201 and its recipients", response.Code, response.Body.String())
		}
		var copies []string
		for _, copied := range made.Recipients {
			copies = append(copies, copied.SessionID)
		}
		return copies, made.Named
	}
	broadcast()
	if copies, named := broadcast(); len(copies) != 1 || len(named.EventIDs) != 1 {
		t.Errorf("once HIDDEN is public, the repeat of the broadcast names %v and %+v, want its one copy in both", copies, named)
	}
	apitest.SeedChange(t, f.Rig.Database, "let the broadcast's agent begin to work on HIDDEN", `insert into session_projects (session_id, project_key) values ($1, $2)`, apitest.TourRecipient, apitest.SightHidden)
	turn(model.ProjectPrivate)
	if copies, named := broadcast(); len(copies) != 0 || named.Known || len(named.Items)+len(named.EventIDs) != 0 {
		t.Errorf("HIDDEN is private again: the repeat of the broadcast names %v and %+v, want nobody", copies, named)
	}
}
