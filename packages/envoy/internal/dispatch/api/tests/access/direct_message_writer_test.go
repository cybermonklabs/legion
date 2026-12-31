//go:build testhooks

package access_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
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
)

// TestADirectMessageIsHiddenWithTheAgentThatWroteIt: an agent of HIDDEN works for a person who is on the project's list, so
// Dispatch stores what it writes as that person's, with its session beside the name. The control makes the project public
// again, and everybody but the limited member, who reads no conversation of others, then reads every message whole.
func TestADirectMessageIsHiddenWithTheAgentThatWroteIt(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTourServing(t, apptest.RegisterModules)
	f := testserver.SightFixtureOn(t, sightTourRig(tour), nil)
	testserver.SeedMember(t, f.Rig.Database, f.Rig.Deps, visiblePerson, "full", "")
	apitest.SeedExec(t, f.Rig.Database, "place the visible agent in SEEN", `insert into session_projects (session_id, project_key) values ($1, $2)`, visibleAgent, apitest.SightSeen)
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
	member, outsider := person(apitest.SightControl), person(apitest.SightOutsider)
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
	conversations := []messageConversation{begunByHidden, joinedByHidden, askedByOutsider}

	limited := person(apitest.SightRestricted)
	readers := []messageCaller{member, hidden, visible, outsider, person(visiblePerson), agent("session-of-another-agent", apitest.SightControl, apitest.SightSeen), limited}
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
	read("while HIDDEN is private", func(conversation messageConversation, reader messageCaller) []string {
		if reader.who == limited.who {
			return []string{none, none, none}
		}
		if reader.who == "session-of-another-agent" {
			return conversation.answers[outsider.who]
		}
		return conversation.answers[reader.who]
	})
	if err := pgx.BeginFunc(t.Context(), f.Rig.Database.Pool, func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, f.Rig.Deps.Events, apitest.SightHidden, model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
		return err
	}); err != nil {
		t.Fatalf("make HIDDEN public again: %v", err)
	}
	readers = slices.DeleteFunc(readers, func(reader messageCaller) bool { return reader.who == limited.who })
	read("control: once HIDDEN is public", func(messageConversation, messageCaller) []string { return []string{whole, whole, whole} })
}
