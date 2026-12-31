//go:build testhooks

package access_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type messageCaller struct {
	who     string
	request func(t *testing.T, method, path string, body any) *http.Request
}

type messageConversation struct {
	name, word string
	// ids are the conversation's messages in the order in which they were written, and hidden the place of the hidden agent's.
	ids    []string
	hidden int
	// answers maps each reader to what the first message, the hidden agent's and the last one answer it.
	answers map[string][]string
}

const (
	whole, cut, none = "with the hidden agent's words", "without them", "as a message that nobody holds"
	visibleAgent     = "session-of-a-visible-agent"
	visiblePerson    = "carol@example.com"
	limitedAgent     = "session-of-the-limited-member"
	anotherAgent     = "session-of-another-agent"
	askingAgent      = "session-of-an-outsider"
)

// TestADirectMessageIsHiddenWithTheAgentThatWroteIt: an agent of HIDDEN works for a person who is on the project's list, so
// Dispatch stores what it writes as that person's, with its session beside the name. The control makes the project public
// again, and everybody then reads every message whole, but the limited member the conversation of their own agent alone.
func TestADirectMessageIsHiddenWithTheAgentThatWroteIt(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTourServing(t, apptest.RegisterModules)
	f := testserver.SightFixtureOn(t, sightTourRig(tour), nil)
	testserver.SeedMember(t, f.Rig.Database, f.Rig.Deps, visiblePerson, "full", "")
	apitest.SeedExec(t, f.Rig.Database, "place the visible agents in SEEN", `insert into session_projects (session_id, project_key) select unnest($1::text[]), $2`,
		[]string{visibleAgent, limitedAgent, anotherAgent, askingAgent}, apitest.SightSeen)
	if err := access.TieSession(t.Context(), f.Rig.Database.Pool, limitedAgent, apitest.SightRestricted); err != nil {
		t.Fatal(err)
	}
	person := func(login string) messageCaller {
		return messageCaller{login, func(t *testing.T, method, path string, body any) *http.Request {
			return apitest.NewDispatchRequest(t, method, path, body, login)
		}}
	}
	agent := func(session, login, project string) messageCaller {
		caller := testserver.NewBrokerCaller(t)
		answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
		answer.Session, answer.Person, answer.Projects = session, login, []string{project}
		token := "token-of-" + session
		tour.BrokerSays(token, answer)
		return messageCaller{session, func(t *testing.T, method, path string, body any) *http.Request {
			return caller.Presenting(t, method, path, token, body)
		}}
	}
	member, outsider, limited := person(apitest.SightControl), person(apitest.SightOutsider), person(apitest.SightRestricted)
	hidden, visible := agent(apitest.SightHiddenSession, apitest.SightControl, apitest.SightHidden), agent(visibleAgent, visiblePerson, apitest.SightSeen)
	serve := func(request *http.Request) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		f.Rig.Handler.ServeHTTP(response, request)
		return response
	}
	write := func(by messageCaller, path string, body map[string]any) string {
		t.Helper()
		request := by.request(t, http.MethodPost, path, body)
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		response := serve(request)
		var made struct {
			ID string `json:"id"`
		}
		if response.Code != http.StatusCreated || json.Unmarshal(response.Body.Bytes(), &made) != nil || made.ID == "" {
			t.Fatalf("%s writes to %s: %d %.500s, want 201 and an id", by.who, path, response.Code, response.Body.String())
		}
		return made.ID
	}
	post := func(by messageCaller, session, body, answers string) string {
		t.Helper()
		input := map[string]any{"body": body, "delivery": "btw"}
		if answers != "" {
			input["in_reply_to"], input["in_reply_to_block"] = answers, "b1"
		}
		return write(by, "/api/v1/agents/"+session+"/messages", input)
	}
	answer := func(by messageCaller, message, body string) string {
		t.Helper()
		return write(by, "/api/v1/messages/"+message+"/reply", map[string]any{"actor": map[string]any{"kind": "session", "id": by.who}, "attempt": 1, "body": body})
	}

	begun := post(hidden, visibleAgent, "The start: hiddenwordone.", "")
	begunByHidden := messageConversation{name: "the hidden agent writes to the visible one, which answers", word: "hiddenwordone",
		ids: []string{begun, answer(visible, begun, "Heard.")}, answers: map[string][]string{
			member.who: {whole, whole, whole}, hidden.who: {whole, whole, whole}, visible.who: {whole, whole, whole},
			outsider.who: {none, none, none}, visiblePerson: {none, none, none},
		}}
	asked := post(member, visibleAgent, "What stands there?", "")
	joined := post(hidden, visibleAgent, "It stands: hiddenwordtwo.", asked)
	joinedByHidden := messageConversation{name: "the hidden agent writes in the visible one's conversation, and the member answers", word: "hiddenwordtwo",
		ids: []string{asked, joined, post(member, visibleAgent, "Good.", joined)}, hidden: 1, answers: map[string][]string{
			member.who: {whole, whole, whole}, hidden.who: {whole, whole, whole}, visible.who: {whole, whole, whole},
			outsider.who: {cut, none, cut}, visiblePerson: {cut, none, cut},
		}}
	from := post(outsider, apitest.SightHiddenSession, "Is it done?", "")
	askedByOutsider := messageConversation{name: "an outsider writes to the hidden agent, which answers", word: "hiddenwordthree",
		ids: []string{from, answer(hidden, from, "It is: hiddenwordthree.")}, hidden: 1, answers: map[string][]string{
			member.who: {whole, whole, whole}, hidden.who: {whole, whole, whole},
			outsider.who: {none, none, none}, visible.who: {none, none, none}, visiblePerson: {none, none, none},
		}}
	asking := agent(askingAgent, apitest.SightOutsider, apitest.SightSeen)
	question := post(asking, apitest.SightHiddenSession, "Which port is it?", "")
	askedByAgent := messageConversation{name: "an outsider's agent writes to the hidden agent, which answers", word: "hiddenwordfive",
		ids: []string{question, answer(hidden, question, "It is: hiddenwordfive.")}, hidden: 1, answers: map[string][]string{
			member.who: {whole, whole, whole}, hidden.who: {whole, whole, whole}, asking.who: {cut, none, none},
			outsider.who: {none, none, none}, visible.who: {none, none, none}, visiblePerson: {none, none, none},
		}}
	listed := agent(anotherAgent, apitest.SightControl, apitest.SightSeen)
	request := post(listed, apitest.SightHiddenSession, "Which name is it?", "")
	askedByListed := messageConversation{name: "a member's agent for another project writes to the hidden agent, which answers", word: "hiddenwordsix",
		ids: []string{request, answer(hidden, request, "It is: hiddenwordsix.")}, hidden: 1, answers: map[string][]string{
			member.who: {whole, whole, whole}, hidden.who: {whole, whole, whole}, listed.who: {cut, none, none},
			outsider.who: {none, none, none}, visible.who: {none, none, none}, visiblePerson: {none, none, none},
		}}
	var own string
	if err := f.Rig.Database.Pool.QueryRow(t.Context(), `with stored as (
			insert into messages (target, author, body) values ('session:' || $1::text, jsonb_build_object('kind', 'user', 'id', $2::text), 'What do you do?') returning id, author, created_at
		), node as (
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, parties)
			select 'message', id::text, 'message', 'project', 'live', created_at, author, 0, array['person:' || $2::text, 'session:' || $1::text] from stored
		) select id::text from stored`, limitedAgent, limited.who).Scan(&own); err != nil {
		t.Fatalf("plant the limited member's message to their own agent: %v", err)
	}
	joinedForLimited := messageConversation{name: "the hidden agent writes in the conversation of a limited member's own agent", word: "hiddenwordfour",
		ids: []string{own, post(hidden, limitedAgent, "It does: hiddenwordfour.", own), post(member, limitedAgent, "Go on.", own)}, hidden: 1, answers: map[string][]string{
			member.who: {whole, whole, whole}, hidden.who: {whole, whole, whole}, limited.who: {cut, none, cut},
			outsider.who: {cut, none, cut}, visible.who: {cut, none, cut}, visiblePerson: {cut, none, cut},
		}}
	conversations := []messageConversation{begunByHidden, joinedByHidden, askedByOutsider, joinedForLimited, askedByAgent, askedByListed}

	readers := []messageCaller{member, hidden, visible, outsider, person(visiblePerson), listed, asking, limited}
	read := func(when string, want func(messageConversation, messageCaller) []string) {
		t.Helper()
		for _, conversation := range conversations {
			for _, reader := range readers {
				expected := want(conversation, reader)
				for at, id := range []string{conversation.ids[0], conversation.ids[conversation.hidden], conversation.ids[len(conversation.ids)-1]} {
					for _, version := range []string{"v1", "v2"} {
						path := "/api/" + version + "/messages/"
						response, missing := serve(reader.request(t, http.MethodGet, path+id, nil)), serve(reader.request(t, http.MethodGet, path+uuid.NewString(), nil))
						got := whole
						switch held := strings.Contains(response.Body.String(), conversation.word); {
						case response.Code == http.StatusOK && !held:
							got = cut
						case response.Code == missing.Code && response.Body.String() == missing.Body.String():
							got = none
						case response.Code != http.StatusOK:
							got = response.Body.String()
						}
						if got != expected[at] {
							t.Errorf("%s, %s: %s gets message %d by %s %q, want %q", when, conversation.name, reader.who, at, version, got, expected[at])
						}
					}
				}
			}
		}
	}
	expected := func(conversation messageConversation, reader messageCaller) []string {
		if answers, held := conversation.answers[reader.who]; held {
			return answers
		}
		if reader.who == listed.who || reader.who == asking.who {
			return conversation.answers[outsider.who]
		}
		return []string{none, none, none}
	}
	read("while HIDDEN is private", expected)
	below := map[string][]string{"v1": {"/blocks", "/history"}, "v2": {"?include=blocks", "/corrections"}}
	for version, routes := range below {
		for _, route := range routes {
			for _, conversation := range conversations {
				path := "/api/" + version + "/messages/" + conversation.ids[conversation.hidden] + route
				if response := serve(member.request(t, http.MethodGet, path, nil)); response.Code != http.StatusOK || strings.HasSuffix(route, "blocks") && !strings.Contains(response.Body.String(), conversation.word) {
					t.Errorf("%s: the member's read of %s answers %d %.300s", conversation.name, path, response.Code, response.Body.String())
				}
				if response := serve(outsider.request(t, http.MethodGet, path, nil)); response.Code != http.StatusNotFound || strings.Contains(response.Body.String(), conversation.word) {
					t.Errorf("%s: the outsider's read of %s answers %d %.300s, want 404", conversation.name, path, response.Code, response.Body.String())
				}
			}
		}
	}
	answerTo := func(message string) *httptest.ResponseRecorder {
		request := outsider.request(t, http.MethodPost, "/api/v1/agents/"+visibleAgent+"/messages", map[string]any{
			"body": "What was that?", "delivery": "btw", "in_reply_to": message, "in_reply_to_block": "b1"})
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		return serve(request)
	}
	if response, missing := answerTo(joined), answerTo(uuid.NewString()); response.Code != http.StatusBadRequest || response.Code != missing.Code || response.Body.String() != missing.Body.String() {
		t.Errorf("an outsider's answer to the hidden agent's message is refused with %d %s, and one to no message with %d %s", response.Code, response.Body.String(), missing.Code, missing.Body.String())
	}
	withSharedToken := func(message string) *httptest.ResponseRecorder {
		return apitest.BearerRequest(t, f.Rig.Handler, http.MethodGet, "/api/v1/messages/"+message+"?session="+visibleAgent, nil)
	}
	if response := withSharedToken(asked); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "Good.") || strings.Contains(response.Body.String(), joinedByHidden.word) {
		t.Errorf("the shared token's read of the visible agent's conversation answers %d %s, want it without the hidden agent's words", response.Code, response.Body.String())
	}
	if response := withSharedToken(joined); response.Code == http.StatusOK {
		t.Errorf("the shared token reads the hidden agent's message: %s", response.Body.String())
	}

	if err := pgx.BeginFunc(t.Context(), f.Rig.Database.Pool, func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, f.Rig.Deps.Events, apitest.SightHidden, model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
		return err
	}); err != nil {
		t.Fatalf("make HIDDEN public again: %v", err)
	}
	read("control: once HIDDEN is public", func(conversation messageConversation, reader messageCaller) []string {
		if reader.who == limited.who && conversation.word != joinedForLimited.word {
			return []string{none, none, none}
		}
		return []string{whole, whole, whole}
	})
	if response := withSharedToken(asked); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), joinedByHidden.word) {
		t.Errorf("control: once HIDDEN is public, the shared token's read of the conversation answers %d %s, want it whole", response.Code, response.Body.String())
	}
	if response := answerTo(joined); response.Code != http.StatusCreated {
		t.Errorf("control: once HIDDEN is public, an outsider's answer to the hidden agent's message gets %d %s, want 201", response.Code, response.Body.String())
	}
}
