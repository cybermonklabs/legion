//go:build testhooks

package access_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type messageCaller struct {
	who     string
	request func(t *testing.T, method, path string, body any) *http.Request
}

type messageConversation struct {
	name, word string
	// ids are the conversation's messages in the order in which they were written, and hidden the place of the hidden agent's.
	ids           []string
	hidden        int
	lastHoldsWord bool
	// answers maps each reader to what the first message, the hidden agent's and the last one answer it.
	answers map[string][]string
}

type broadcastCount struct {
	ID                  string
	Recipients, Replies int
}

const (
	whole, cut, none = "with the hidden agent's words", "without them", "as a message that nobody holds"
	visibleAgent     = apitest.TourRecipient
	visiblePerson    = "carol@example.com"
	limitedAgent     = "session-of-the-limited-member"
	anotherAgent     = "session-of-another-agent"
	askingAgent      = "session-of-an-outsider"
)

// TestADirectMessageIsHiddenWithTheAgentThatWroteItByV1: an agent of HIDDEN works for a person who is on the project's list, so
// Dispatch stores what it writes as that person's, with its session beside the name. The control makes the project public
// again, and everybody then reads every message whole, but the limited member the conversation of their own agent alone. An agent
// that answered in a conversation that the hidden agent began reads that conversation by its own answer only while the project is
// public. The comment reads of /api/v2 answer it its own words alone, and so do the history and the blocks of a comment at
// /api/v1, so no row asks for them there.
func TestADirectMessageIsHiddenWithTheAgentThatWroteItByV1(t *testing.T) {
	t.Parallel()
	readDirectMessagesOfAHiddenAgent(t, "v1", "/api/v1/messages/", "/api/v1/events/log", "/blocks", "/history")
}

func TestADirectMessageIsHiddenWithTheAgentThatWroteItByV2(t *testing.T) {
	t.Parallel()
	readDirectMessagesOfAHiddenAgent(t, "v2", "/api/v2/comments/", "/api/v2/events", "?include=blocks", "/corrections")
}

func readDirectMessagesOfAHiddenAgent(t *testing.T, version, item, events string, below ...string) {
	t.Helper()
	tour := testserver.NewRouteTourServing(t, apptest.RegisterModules)
	f := testserver.SightFixtureOn(t, sightTourRig(tour), nil)
	testserver.SeedMember(t, f.Rig.Database, f.Rig.Deps, visiblePerson, "full", "")
	apitest.SeedExec(t, f.Rig.Database, "place the visible agents in SEEN", `insert into session_projects (session_id, project_key) select unnest($1::text[]), $2`,
		[]string{visibleAgent, limitedAgent, anotherAgent, askingAgent}, apitest.SightSeen)
	for session, login := range map[string]string{visibleAgent: visiblePerson, limitedAgent: apitest.SightRestricted, anotherAgent: apitest.SightControl, askingAgent: apitest.SightOutsider} {
		if _, err := access.TieSession(t.Context(), f.Rig.Database.Pool, session, login, access.ProofHeld); err != nil {
			t.Fatal(err)
		}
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

	broadcast := func() *httptest.ResponseRecorder {
		return apitest.PostBroadcastKeyed(t, f.Rig.Handler, map[string]any{"body": "To all.", "delivery": "btw", "session_ids": []string{visibleAgent}}, apitest.SightOutsider, "the-broadcast-s-key")
	}
	const broadcastWord, visibleAnswer = "hiddenwordseven", "Everybody may read this."
	var sent apitest.BroadcastResponse
	if response := broadcast(); response.Code != http.StatusCreated || json.Unmarshal(response.Body.Bytes(), &sent) != nil || len(sent.Recipients) != 1 {
		t.Fatalf("the outsider's broadcast: %d %s, want 201 and one recipient", response.Code, response.Body.String())
	}
	copied := sent.Recipients[0].Message.ID
	post(member, visibleAgent, visibleAnswer, copied)
	post(hidden, visibleAgent, "To the broadcast: "+broadcastWord+".", copied)
	asking := agent(askingAgent, apitest.SightOutsider, apitest.SightSeen)
	// Dispatch sends no broadcast to an agent that its sender may not see. This one stands for a broadcast from before the project was private.
	askedCopy := post(asking, apitest.SightHiddenSession, "Who is done?", "")
	answer(hidden, askedCopy, "I am.")
	var askedOfAll string
	if err := f.Rig.Database.Pool.QueryRow(t.Context(), `with sent as (
			insert into broadcasts (id, author, body, delivery, created_at)
			select gen_random_uuid(), author, body, 'btw', created_at from comments where id = $1 returning id)
		update comments set broadcast_id = (select id from sent) where id = $1 returning broadcast_id::text`, askedCopy).Scan(&askedOfAll); err != nil {
		t.Fatalf("make the message a copy of a broadcast: %v", err)
	}
	readBroadcasts := func(when string, holds bool) {
		t.Helper()
		for _, reader := range []messageCaller{asking, member} {
			counted := broadcastCount{ID: askedOfAll, Recipients: 1}
			if holds || reader.who == member.who {
				counted.Replies = 1
			}
			response := serve(reader.request(t, http.MethodGet, "/api/v2/broadcasts", nil))
			var page struct{ Items []broadcastCount }
			if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &page) != nil || !slices.Contains(page.Items, counted) {
				t.Errorf("%s, %s lists the broadcasts: %d %s, want %+v", when, reader.who, response.Code, response.Body.String(), counted)
			}
		}
		for what, response := range map[string]*httptest.ResponseRecorder{
			"the repeat under its key": broadcast(),
			"the read":                 serve(outsider.request(t, http.MethodGet, "/api/v1/broadcasts/"+sent.ID, nil)),
		} {
			if body := response.Body.String(); response.Code/100 != 2 || !strings.Contains(body, visibleAnswer) || strings.Contains(body, broadcastWord) != holds {
				t.Errorf("%s, %s of the outsider's broadcast answers %d %s, want the visible answer, and the hidden agent's: %t", when, what, response.Code, body, holds)
			}
		}
	}

	before := apitest.EventHead(t, f.Rig.Database)
	begun := post(hidden, visibleAgent, "The start: hiddenwordone.", "")
	begunByHidden := messageConversation{name: "the hidden agent writes to the visible one, which answers", word: "hiddenwordone",
		ids: []string{begun, answer(visible, begun, "Heard.")}, answers: map[string][]string{
			member.who: {whole, whole, whole}, hidden.who: {whole, whole, whole}, visible.who: {whole, whole, whole},
			outsider.who: {none, none, none}, visiblePerson: {none, none, none},
		}}
	asked := post(member, visibleAgent, "What stands there?", "")
	joined := post(hidden, visibleAgent, "It stands: hiddenwordtwo.", asked)
	joinedByHidden := messageConversation{name: "the hidden agent writes in the visible one's conversation, and the member answers", word: "hiddenwordtwo",
		ids: []string{asked, joined, post(member, visibleAgent, "Good.", joined)}, hidden: 1, lastHoldsWord: true, answers: map[string][]string{
			member.who: {whole, whole, whole}, hidden.who: {whole, whole, whole}, visible.who: {whole, whole, whole},
			outsider.who: {cut, none, cut}, visiblePerson: {cut, none, cut},
		}}
	from := post(outsider, apitest.SightHiddenSession, "Is it done?", "")
	askedByOutsider := messageConversation{name: "an outsider writes to the hidden agent, which answers", word: "hiddenwordthree",
		ids: []string{from, answer(hidden, from, "It is: hiddenwordthree.")}, hidden: 1, answers: map[string][]string{
			member.who: {whole, whole, whole}, hidden.who: {whole, whole, whole},
			outsider.who: {none, none, none}, visible.who: {none, none, none}, visiblePerson: {none, none, none},
		}}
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
	if err := f.Rig.Database.Pool.QueryRow(t.Context(), `
		insert into comments (direct_session_id, author, body) values ($1, jsonb_build_object('kind', 'user', 'id', $2::text), 'What do you do?') returning id::text`,
		limitedAgent, limited.who).Scan(&own); err != nil {
		t.Fatalf("plant the limited member's message to their own agent: %v", err)
	}
	joinedForLimited := messageConversation{name: "the hidden agent writes in the conversation of a limited member's own agent", word: "hiddenwordfour",
		ids: []string{own, post(hidden, limitedAgent, "It does: hiddenwordfour.", own), post(member, limitedAgent, "Go on.", own)}, hidden: 1, answers: map[string][]string{
			member.who: {whole, whole, whole}, hidden.who: {whole, whole, whole}, limited.who: {cut, none, cut},
			outsider.who: {cut, none, cut}, visible.who: {cut, none, cut}, visiblePerson: {cut, none, cut},
		}}
	begunBefore := messageConversation{name: "the older build stored what the hidden agent writes to the visible one, which answers, and the copy moved it", word: "hiddenwordten",
		ids: []string{uuid.NewString(), uuid.NewString()}, lastHoldsWord: true, answers: begunByHidden.answers}
	plantMovedConversation(t, f, begunBefore, visibleAgent)
	for what, conversation := range map[string]struct {
		id    string
		moved bool
	}{"a post of this build": {begun, false}, "a message that the copy moved": {begunBefore.ids[0], true}} {
		var session string
		var moved bool
		if err := f.Rig.Database.Pool.QueryRow(t.Context(), `select author->'act'->>'session', moved from comments where id = $1`, conversation.id).Scan(&session, &moved); err != nil ||
			session != apitest.SightHiddenSession || moved != conversation.moved {
			t.Fatalf("precheck: %s is by the agent %q, moved %t (%v), want by the hidden agent, moved %t", what, session, moved, err, conversation.moved)
		}
	}
	conversations := []messageConversation{begunByHidden, begunBefore, joinedByHidden, askedByOutsider, joinedForLimited, askedByAgent, askedByListed}

	personal := apitest.MintPersonalToken(t, f.Rig.Handler, visiblePerson, "the visible agent's reader", []string{model.ScopeIssueCreate})
	withoutSession := messageCaller{"a personal token of " + visiblePerson, func(t *testing.T, method, path string, body any) *http.Request {
		request := apitest.JsonRequest(t, method, path, body, nil)
		request.Header.Set("Authorization", "Bearer "+personal.Token)
		return request
	}}
	deliver := func() {
		t.Helper()
		testserver.AwaitBackgroundWrites(t, tour.Served)
		apitest.SeedExec(t, f.Rig.Database, "deliver every message to the visible agent", `
			update comment_deliveries d set session_id = $1, state = 'sent' from comments c
			where c.id = d.comment_id and c.direct_session_id = $1`, visibleAgent)
	}
	answersOf := func(reader messageCaller, version, query string) (string, string) {
		t.Helper()
		response := serve(reader.request(t, http.MethodGet, "/api/"+version+"/agents/"+visibleAgent+"/answers"+query, nil))
		var read struct {
			Cursor string `json:"cursor"`
		}
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &read) != nil {
			t.Fatalf("%s reads the visible agent's answers by %s: %d %s", reader.who, version, response.Code, response.Body.String())
		}
		return response.Body.String(), read.Cursor
	}
	readAnswers := func(when string, everybody bool, words ...string) {
		t.Helper()
		deliver()
		for _, reader := range []messageCaller{member, visible, outsider, listed, withoutSession} {
			holds := everybody || reader.who == member.who || reader.who == visible.who
			body, _ := answersOf(reader, version, "")
			if !strings.Contains(body, "What stands there?") {
				t.Errorf("%s, %s misses the member's question in the visible agent's answers by %s: %s", when, reader.who, version, body)
			}
			for _, word := range words {
				if strings.Contains(body, word) != holds {
					t.Errorf("%s, %s reads %s in the visible agent's answers by %s: %t, want %t", when, reader.who, word, version, !holds, holds)
				}
			}
		}
	}

	readers := []messageCaller{member, hidden, visible, outsider, person(visiblePerson), listed, asking, limited}
	read := func(when string, want func(messageConversation, messageCaller) []string) {
		t.Helper()
		nobodys, answers := uuid.NewString(), map[string]*httptest.ResponseRecorder{}
		get := func(reader messageCaller, path string) *httptest.ResponseRecorder {
			asked := reader.who + " " + path
			if answers[asked] == nil {
				answers[asked] = serve(reader.request(t, http.MethodGet, path, nil))
			}
			return answers[asked]
		}
		for _, conversation := range conversations {
			for _, reader := range readers {
				expected := want(conversation, reader)
				for at, id := range []string{conversation.ids[0], conversation.ids[conversation.hidden], conversation.ids[len(conversation.ids)-1]} {
					want := expected[at]
					if want == whole && version == "v2" && at == 2 && !conversation.lastHoldsWord && conversation.hidden != len(conversation.ids)-1 {
						want = cut
					}
					response, missing := get(reader, item+id), get(reader, item+nobodys)
					got := whole
					switch held := strings.Contains(response.Body.String(), conversation.word); {
					case response.Code == http.StatusOK && !held:
						got = cut
					case response.Code == missing.Code && response.Body.String() == strings.ReplaceAll(missing.Body.String(), nobodys, id):
						got = none
					case response.Code != http.StatusOK:
						got = response.Body.String()
					}
					if got != want {
						t.Errorf("%s, %s: %s gets message %d by %s %q, want %q", when, conversation.name, reader.who, at, version, got, want)
					}
				}
			}
		}
	}
	eventsOf := func(reader messageCaller, path string) map[string]bool {
		t.Helper()
		response := serve(reader.request(t, http.MethodGet, fmt.Sprintf("%s?after=%d&limit=200", path, before), nil))
		apitest.RequireTaken(t, path+" as "+reader.who, response, http.StatusOK)
		shown := map[string]bool{}
		for _, row := range eventItems(t, path, response) {
			var event struct {
				Type    string `json:"type"`
				Payload struct {
					ID string `json:"id"`
				} `json:"payload"`
			}
			if err := json.Unmarshal(row, &event); err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(event.Type, "comment.") || strings.HasPrefix(event.Type, "message.") {
				shown[event.Payload.ID] = true
			}
		}
		return shown
	}
	readEvents := func(when string, want func(messageConversation, messageCaller) []string) {
		t.Helper()
		logged := eventsOf(member, events)
		for _, reader := range readers {
			if reader.who == limited.who {
				continue
			}
			shown := eventsOf(reader, events)
			for _, conversation := range conversations {
				expected := want(conversation, reader)
				for at, id := range []string{conversation.ids[0], conversation.ids[conversation.hidden], conversation.ids[len(conversation.ids)-1]} {
					if id == own {
						continue
					}
					if !logged[id] {
						t.Errorf("%s, %s: %s gives the member no event of message %d", when, conversation.name, events, at)
					}
					if reads := expected[at] != none; shown[id] != reads {
						t.Errorf("%s, %s: %s gives %s the event of message %d: %t, want %t", when, conversation.name, events, reader.who, at, shown[id], reads)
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
	readEvents("while HIDDEN is private", expected)
	readBroadcasts("while HIDDEN is private", false)
	for _, route := range below {
		for _, conversation := range conversations {
			path := item + conversation.ids[conversation.hidden] + route
			if response := serve(member.request(t, http.MethodGet, path, nil)); response.Code != http.StatusOK || strings.HasSuffix(route, "blocks") && conversation.name != begunBefore.name && !strings.Contains(response.Body.String(), conversation.word) {
				t.Errorf("%s: the member's read of %s answers %d %.300s", conversation.name, path, response.Code, response.Body.String())
			}
			if response := serve(outsider.request(t, http.MethodGet, path, nil)); response.Code != http.StatusNotFound || strings.Contains(response.Body.String(), conversation.word) {
				t.Errorf("%s: the outsider's read of %s answers %d %.300s, want 404", conversation.name, path, response.Code, response.Body.String())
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

	readAnswers("while HIDDEN is private", false, begunByHidden.word, joinedByHidden.word)
	cursors := map[string]string{}
	for _, reader := range []messageCaller{visible, outsider} {
		_, cursors[reader.who] = answersOf(reader, "v1", "")
	}
	post(member, visibleAgent, "Later, for everybody.", asked)
	later := post(hidden, visibleAgent, "Later: hiddenwordeight.", asked)
	deliver()
	for _, reader := range []messageCaller{visible, outsider} {
		changes, _ := answersOf(reader, "v1", "?after="+url.QueryEscape(cursors[reader.who]))
		if holds := reader.who == visible.who; !strings.Contains(changes, "Later, for everybody.") || strings.Contains(changes, "hiddenwordeight") != holds || strings.Contains(changes, later) != holds {
			t.Errorf("%s reads what changed in the visible agent's answers: %s, want the member's message, and the hidden agent's: %t", reader.who, changes, holds)
		}
	}
	apitest.SeedExec(t, f.Rig.Database, "let the hidden agent have answered the member's question for the visible one",
		`update comment_deliveries set reply_id = $2::uuid where comment_id = $1::uuid and attempt = 1`, asked, joined)
	reportAgain := func(key string) *httptest.ResponseRecorder {
		request := apitest.JsonRequest(t, http.MethodPost, "/api/v1/messages/"+asked+"/reply",
			map[string]any{"actor": map[string]any{"kind": "session", "id": visibleAgent}, "attempt": 1, "body": "Heard."}, nil)
		request.Header.Set("Authorization", "Bearer agent-token")
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return serve(request)
	}
	if response := reportAgain("while-hidden-is-private"); response.Code != http.StatusNotFound || strings.Contains(response.Body.String(), joinedByHidden.word) {
		t.Errorf("a repeated report of the delivery that the hidden agent answered gets %d %s, want 404", response.Code, response.Body.String())
	}

	setVisibility := func(visibility string) {
		t.Helper()
		if err := pgx.BeginFunc(t.Context(), f.Rig.Database.Pool, func(tx pgx.Tx) error {
			_, _, err := access.SetVisibility(t.Context(), tx, f.Rig.Deps.Events, apitest.SightHidden, visibility, model.Actor{Kind: "user", ID: "alice"})
			return err
		}); err != nil {
			t.Fatalf("make HIDDEN %s: %v", visibility, err)
		}
	}
	setVisibility(model.ProjectPublic)
	everybody := func(conversation messageConversation, reader messageCaller) []string {
		if reader.who == limited.who && conversation.word != joinedForLimited.word {
			return []string{none, none, none}
		}
		return []string{whole, whole, whole}
	}
	read("control: once HIDDEN is public", everybody)
	readEvents("control: once HIDDEN is public", everybody)
	readBroadcasts("control: once HIDDEN is public", true)
	if response := withSharedToken(asked); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), joinedByHidden.word) {
		t.Errorf("control: once HIDDEN is public, the shared token's read of the conversation answers %d %s, want it whole", response.Code, response.Body.String())
	}
	if response := answerTo(joined); response.Code != http.StatusCreated {
		t.Errorf("control: once HIDDEN is public, an outsider's answer to the hidden agent's message gets %d %s, want 201", response.Code, response.Body.String())
	}
	if response := reportAgain("while-hidden-is-public"); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), joinedByHidden.word) {
		t.Errorf("control: once HIDDEN is public, a repeated report of that delivery gets %d %s, want the answer", response.Code, response.Body.String())
	}
	post(hidden, visibleAgent, "While all is public: hiddenwordnine.", asked)
	readAnswers("control: once HIDDEN is public", true, begunByHidden.word, joinedByHidden.word, "hiddenwordnine")

	ownAnswer := post(asking, visibleAgent, "I know it too.", begun)
	readOwn := func(route, id string) *httptest.ResponseRecorder {
		return serve(asking.request(t, http.MethodGet, "/api/"+strings.Replace(route, "{id}", id, 1), nil))
	}
	if response := readOwn("v1/messages/{id}", ownAnswer); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), begunByHidden.word) {
		t.Errorf("control: once HIDDEN is public, an agent that answered in the hidden agent's conversation reads %d %s there", response.Code, response.Body.String())
	}
	ofTheConversation, ofTheAnswer := []string{"v1/messages/{id}", "v1/messages/{id}/blocks", "v1/messages/{id}/history", "v1/comments/{id}/followers"}, []string(nil)
	if version == "v2" {
		ofTheConversation = []string{"v2/comments/{id}/followers"}
		ofTheAnswer = []string{"v2/comments/{id}", "v2/comments/{id}?include=blocks", "v2/comments/{id}/corrections"}
	}
	for _, route := range slices.Concat(ofTheConversation, ofTheAnswer) {
		if response := readOwn(route, ownAnswer); response.Code != http.StatusOK {
			t.Errorf("control: once HIDDEN is public, by its own answer there an agent gets %d %s at %s, want 200", response.Code, response.Body.String(), route)
		}
	}
	setVisibility(model.ProjectPrivate)
	for _, route := range ofTheConversation {
		nobodys := uuid.NewString()
		response, missing := readOwn(route, ownAnswer), readOwn(route, nobodys)
		same := response.Body.String() == strings.ReplaceAll(missing.Body.String(), nobodys, ownAnswer)
		if strings.HasSuffix(route, "/followers") {
			same = apitest.GateRefusalOf(response).Code == apitest.GateRefusalOf(missing).Code
		}
		if response.Code != http.StatusNotFound || response.Code != missing.Code || !same {
			t.Errorf("HIDDEN is private again: by its own answer an agent reads the hidden agent's conversation at %s: %d %s, want %d %s", route, response.Code, response.Body.String(), missing.Code, missing.Body.String())
		}
	}
	for _, route := range ofTheAnswer {
		if response := readOwn(route, ownAnswer); response.Code != http.StatusOK || strings.Contains(response.Body.String(), begunByHidden.word) {
			t.Errorf("HIDDEN is private again: an agent reads its own answer at %s: %d %s, want 200 without the hidden agent's words", route, response.Code, response.Body.String())
		}
	}
	if response := reportAgain("while-hidden-is-public"); response.Code != http.StatusNotFound || strings.Contains(response.Body.String(), joinedByHidden.word) {
		t.Errorf("HIDDEN is private again: a report repeated under its key from before gets %d %s, want 404", response.Code, response.Body.String())
	}
	readAnswers("HIDDEN is private again", false, begunByHidden.word, joinedByHidden.word, "hiddenwordnine")
}

// plantMovedConversation stores conversation's first message, by the hidden agent, and its answer as the older build did, and runs
// the copy that keeps both as comments.
func plantMovedConversation(t *testing.T, f *testserver.SightFixture, conversation messageConversation, session string) {
	t.Helper()
	execute := func(what, statement string, args ...any) {
		apitest.SeedExec(t, f.Rig.Database, what, statement, args...)
	}
	execute("no bridge for a message", `alter table messages disable trigger write_comment_of_message`)
	execute(conversation.name, `insert into messages (id, author, body, target, in_reply_to, created_at) values
			($1, jsonb_build_object('kind', 'user', 'id', $3::text, 'act', jsonb_build_object('session', $4::text)), 'The start: ' || $6, 'session:' || $5::text, null, now() - interval '2 minutes'),
			($2, jsonb_build_object('kind', 'session', 'id', $5::text), 'Heard: ' || $6, 'session:' || $5::text, $1, now() - interval '1 minute')`,
		conversation.ids[0], conversation.ids[1], apitest.SightControl, apitest.SightHiddenSession, session, conversation.word)
	execute("the events of "+conversation.name, `insert into events (seq, type, actor, payload, notify)
		select 0, case when in_reply_to is null then 'message.created' else 'message.answered' end, author, jsonb_build_object('id', id, 'target', target, 'body', body), false
		from messages where id = any($1::uuid[]) order by created_at`, conversation.ids)
	execute("the bridge for a message", `alter table messages enable trigger write_comment_of_message`)
	execute("the copy, not yet run", `update moved_posts_copy set step = '', cursor = null, done = false`)
	storetest.CopyMovedPosts(t, f.Rig.Database)
}
