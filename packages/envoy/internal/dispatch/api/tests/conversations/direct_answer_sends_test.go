//go:build testhooks

package conversations_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type sentWords struct {
	published *apitest.RecordingOutboxPublisher
	mu        sync.Mutex
	listener  []struct{ session, words string }
}

func (s *sentWords) record(_ http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" {
		return false
	}
	raw, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(raw))
	var send struct {
		Session string `json:"target_session"`
	}
	_ = json.Unmarshal(raw, &send)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listener = append(s.listener, struct{ session, words string }{send.Session, string(raw)})
	return false
}

func (s *sentWords) places(words string) []string {
	places := []string{}
	s.published.Mu.Lock()
	for _, item := range s.published.Items {
		if strings.Contains(item.Payload, words) {
			places = append(places, item.Topic)
		}
	}
	s.published.Mu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, send := range s.listener {
		if strings.Contains(send.words, words) {
			places = append(places, contracts.LegacyAgentSubject(send.session))
		}
	}
	return places
}

func TestAnAnswerToADirectMessageIsSentToNoOtherSession(t *testing.T) {
	t.Parallel()
	sent := &sentWords{published: &apitest.RecordingOutboxPublisher{}}
	f := testserver.NewAnswersFixtureWith(t, nil, sent.published, sent.record)
	tokens := map[string]string{
		apitest.AnswersSession: apitest.MintPersonalToken(t, f.Handler, "alice", "asker", []string{model.ScopePerson}).Token,
		apitest.AnswersOther:   apitest.MintPersonalToken(t, f.Handler, "bob", "answerer", []string{model.ScopePerson}).Token,
	}
	asker, answerer := contracts.LegacyAgentSubject(apitest.AnswersSession), contracts.LegacyAgentSubject(apitest.AnswersOther)
	created := func(what string, response *httptest.ResponseRecorder) string {
		t.Helper()
		if response.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID
	}
	send := func(from, to, body, inReplyTo string) string {
		t.Helper()
		input := map[string]any{"body": body, "delivery": "btw"}
		if inReplyTo != "" {
			input["in_reply_to"] = inReplyTo
		}
		id := created(from+" writes to "+to, apitest.AgentRequest(t, f.Handler, http.MethodPost,
			"/api/v1/agents/"+to+"/messages?session="+from, input, tokens[from]))
		testserver.AwaitIntentsSettled(t, f.Database, id)
		return id
	}
	reply := func(root, query, body string) string {
		t.Helper()
		return created("answer "+root, apitest.BearerRequest(t, f.Handler, http.MethodPost, "/api/v1/messages/"+root+"/reply"+query, map[string]any{
			"actor": apitest.AnswersActor(apitest.AnswersOther), "attempt": 1, "body": body,
		}))
	}

	for _, question := range []struct{ name, author string }{
		{"a question written as the asker's person", ""},
		{"a question written under the asker's own name", `{"kind":"session","id":"` + apitest.AnswersSession + `"}`},
	} {
		t.Run(question.name, func(t *testing.T) {
			words := func(part string) string { return part + " to " + question.name + "." }
			root := send(apitest.AnswersSession, apitest.AnswersOther, words("The question"), "")
			if question.author != "" {
				apitest.SeedExec(t, f.Database, "name the asker as the author", `update messages set author = $2::jsonb where id = $1`, root, question.author)
			}
			first := reply(root, "", words("The answer"))
			second := reply(root, "?follow_up=true", words("A second answer"))
			third := send(apitest.AnswersOther, apitest.AnswersOther, words("A note"), root)
			f.PublishOutbox(t)
			for id, want := range map[string]struct {
				words  string
				places []string
			}{
				root:   {words("The question"), []string{answerer}},
				first:  {words("The answer"), []string{}},
				second: {words("A second answer"), []string{}},
				third:  {words("A note"), []string{answerer}},
			} {
				var kind, author string
				var notify bool
				if err := f.Database.Pool.QueryRow(context.Background(), `
					select e.type, e.notify, (select author::text from messages where id = $1::uuid) from events e
					where e.type in ('message.created', 'message.answered') and e.payload->>'id' = $1::text
				`, id).Scan(&kind, &notify, &author); err != nil {
					t.Fatalf("read the event of %q: %v", want.words, err)
				}
				t.Logf("%q: %s notify=%t destinations=%v author=%s", want.words, kind, notify, f.Destinations(t, kind, id), author)
				if places := sent.places(want.words); !slices.Equal(places, want.places) {
					t.Errorf("%q (%s) was sent to %v, want %v", want.words, kind, places, want.places)
				}
			}
		})
	}

	t.Run("what the answerer addresses to the asker arrives", func(t *testing.T) {
		send(apitest.AnswersOther, apitest.AnswersSession, "The answerer writes first.", "")
		if places := sent.places("The answerer writes first."); !slices.Equal(places, []string{asker}) {
			t.Errorf("the addressed message was sent to %v, want %s", places, asker)
		}
	})
	t.Run("a person's answer on an issue arrives", func(t *testing.T) {
		root := f.Message(t, map[string]any{"body": "The deploy waits for a review."}, apitest.AnswersSession)
		f.Message(t, map[string]any{"body": "The review starts now.", "in_reply_to": root}, "alice")
		f.PublishOutbox(t)
		if places := sent.places("The review starts now."); !slices.Contains(places, asker) {
			t.Errorf("the answer on the issue was sent to %v, want %s among them", places, asker)
		}
	})
}
