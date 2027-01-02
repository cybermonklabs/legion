//go:build testhooks

package conversations_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type liveCaller func(t *testing.T, method, path string, body any) *http.Request

func personCaller(login string) liveCaller {
	return func(t *testing.T, method, path string, body any) *http.Request {
		return apitest.NewDispatchRequest(t, method, path, body, login)
	}
}

func (rig *privacyRig) agentCaller(t *testing.T, agent, person, project string) liveCaller {
	t.Helper()
	caller, token := testserver.NewBrokerCaller(t), "token-of-"+agent
	answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
	answer.Session, answer.Person, answer.Projects = agent, person, []string{project}
	rig.tokens.Says(token, answer)
	return func(t *testing.T, method, path string, body any) *http.Request {
		return caller.Presenting(t, method, path, token, body)
	}
}

func (rig *privacyRig) postEvents(t *testing.T, post string) map[int64]string {
	t.Helper()
	rows, err := rig.Database.Pool.Query(t.Context(), `
		select id, type from events where type like 'comment.%' and coalesce(payload->>'comment_id', payload->>'id') = $1
	`, post)
	if err != nil {
		t.Fatalf("read the events of direct post %s: %v", post, err)
	}
	written := map[int64]string{}
	var id int64
	var kind string
	if _, err := pgx.ForEachRow(rows, []any{&id, &kind}, func() error {
		written[id] = kind
		return nil
	}); err != nil {
		t.Fatalf("read the events of direct post %s: %v", post, err)
	}
	return written
}

func (rig *privacyRig) appendAsMessage(t *testing.T, post string) int64 {
	t.Helper()
	var event int64
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		insert into events (seq, type, actor, payload, notify)
		select 0, 'message.created', author, jsonb_build_object('id', id, 'target', 'session:' || direct_session_id, 'body', body), false from comments
		where id = $1 returning id`, post).Scan(&event); err != nil {
		t.Fatalf("write the message event of direct post %s: %v", post, err)
	}
	return event
}

func TestAnOpenPageHidesADirectMessageWithTheAgentThatWroteIt(t *testing.T) {
	t.Parallel()
	rig := newPrivacyRig(t, nil, false)
	const hiddenReporter = "01a0e090-4848-7473-acc5-0000000000dd"
	apitest.SeedSession(t, rig.Database, hiddenReporter, "VAULT")
	hidden, visible := rig.agentCaller(t, vaultAgent, bob, "VAULT"), rig.agentCaller(t, openAgent, carol, "OPEN")
	pages := map[string]*feedPage{bob: rig.open(t, bob), carol: rig.open(t, carol), openAgent: {
		client: rig.DialBuild(t, "dev", apitest.PresentedHeaders(visible(t, http.MethodGet, core.LiveSocketPatternForTest, nil))), rig: rig.lostProjectRig,
	}}
	limit := time.AfterFunc(time.Minute, func() {
		for _, page := range pages {
			_ = page.client.Conn.Close()
		}
	})
	defer limit.Stop()
	for _, page := range pages {
		page.subscribe(t, nil)
	}
	names, readers := map[int64]string{}, map[int64][]string{}
	post := func(what string, by liveCaller, to, answers string, may ...string) string {
		t.Helper()
		input := map[string]any{"body": vaultWords, "delivery": "btw"}
		if slices.Contains(may, carol) {
			input["body"] = "hello"
		}
		if answers != "" {
			input["in_reply_to"] = answers
		}
		request := by(t, http.MethodPost, "/api/v1/agents/"+to+"/messages", input)
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		response := httptest.NewRecorder()
		rig.Handler.ServeHTTP(response, request)
		id := apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, apitest.WantStatus(t, what, response, http.StatusCreated)).ID
		for event, kind := range rig.postEvents(t, id) {
			names[event], readers[event] = "the "+kind+" of "+what, may
		}
		event := rig.appendAsMessage(t, id)
		names[event], readers[event] = "an older build's event of "+what, may
		return id
	}
	became := func(what, post, to string, may ...string) {
		t.Helper()
		stored, err := rig.Database.Pool.Exec(t.Context(), `
			insert into events (seq, type, actor, payload, notify)
			select seq, became.type, actor, jsonb_build_object('comment_id', $1::text, 'attempt', 1, 'delivery', 'btw', 'state', 'sent',
				'session_id', $2::text, 'direct_session_id', $2::text, 'target', 'session:' || $2::text, 'accepted_as', 'user_turn', 'turn_id', 'turn'), false
			from events cross join (values ('comment.delivery'), ('comment.accepted'), ('comment.withdrawn')) became(type)
			where events.type = 'comment.created' and events.payload->>'id' = $1`, post, to)
		if err != nil || stored.RowsAffected() != 3 {
			t.Fatalf("write what became of %s: %s, %v, want three events", what, stored, err)
		}
		for event, kind := range rig.postEvents(t, post) {
			if kind != model.CommentCreated.Type() {
				names[event], readers[event] = "the "+kind+" of "+what, may
			}
		}
	}
	asked := post("a person's message to the visible agent", personCaller("alice"), openAgent, "", bob, carol, openAgent)
	begun := post("the hidden agent's first message", hidden, openAgent, "", bob, openAgent)
	post("a reply to the hidden agent's first message", personCaller(bob), openAgent, begun, bob, openAgent)
	joined := post("the hidden agent's message in the visible agent's conversation", hidden, openAgent, asked, bob, openAgent)
	question := post("the visible agent's message to the hidden agent", visible, vaultAgent, "", bob, openAgent)
	const hiddenTitle = "The hidden agent's title"
	for what, delivery := range map[string]model.Event{
		"the failed delivery of the visible agent's message to the hidden agent": directCommentDelivery(question, vaultAgent, hiddenTitle),
		"an older build's event of the delivery":                                 directDelivery(question, vaultAgent, hiddenTitle),
	} {
		delivered := rig.append(t, delivery)
		names[delivered], readers[delivered] = what, []string{bob}
	}
	post("the hidden agent's answer to the visible agent", hidden, vaultAgent, question, bob)
	became("a person's message to the visible agent", asked, openAgent, bob, carol, openAgent)
	became("the hidden agent's first message", begun, openAgent, bob, openAgent)
	became("the hidden agent's message in the visible agent's conversation", joined, openAgent, bob, openAgent)
	became("the visible agent's message to the hidden agent", question, vaultAgent, bob)
	const hiddenReason = "The reason that a hidden agent gave for the visible one"
	reported := directCommentDelivery(asked, openAgent, hiddenReason)
	reported.Actor = model.Actor{Kind: "session", ID: hiddenReporter}
	rig.write(t, "report a failed delivery in the visible agent's place", func(tx pgx.Tx, broker *events.Broker, _ model.Actor) (err error) {
		reported, err = broker.Append(t.Context(), tx, reported)
		return err
	})
	names[reported.ID], readers[reported.ID] = "the failure that a hidden agent reported in the visible agent's place", []string{bob, carol, openAgent}
	last := apitest.SeedEvents(t, rig.Database, rig.public, 1, 0)
	for reader, page := range pages {
		got := page.through(t, last)
		for id, name := range names {
			if gets, may := slices.Contains(got, id), slices.Contains(readers[id], reader); gets != may {
				t.Errorf("%s got %s: %t, want %t", reader, name, gets, may)
			}
		}
		if page.names(vaultWords) != (reader != carol) {
			t.Errorf("%s got the hidden agent's words: %t, want them for all but carol", reader, page.names(vaultWords))
		}
	}
	for reader, page := range pages {
		if page.names(hiddenTitle) != (reader == bob) {
			t.Errorf("%s got the hidden agent's title: %t, want it for bob alone", reader, page.names(hiddenTitle))
		}
		if page.names(hiddenReason) != (reader == bob) || page.names(contracts.HiddenDeliveryCause) == (reader == bob) {
			t.Errorf("%s got why a hidden agent says that the delivery failed: %t, want it for bob alone, and %q for the others", reader, page.names(hiddenReason), contracts.HiddenDeliveryCause)
		}
	}
	if pages[carol].names(vaultAgent) {
		t.Error("carol's page names the hidden agent")
	}
}
