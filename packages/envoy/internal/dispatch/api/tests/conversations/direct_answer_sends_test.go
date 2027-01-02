//go:build testhooks

package conversations_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func TestAnAnswerToADirectMessageIsSentToNoOtherSession(t *testing.T) {
	t.Parallel()
	for name, byLookup := range map[string]bool{"recipients recorded at the write": false, "recipients looked up at the send": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requireAnswersReachNoOtherSession(t, byLookup)
		})
	}
}

func requireAnswersReachNoOtherSession(t *testing.T, byLookup bool) {
	t.Helper()
	published := &apitest.RecordingOutboxPublisher{}
	f := testserver.NewAnswersFixtureServing(t, testserver.TestServerOptions{OutboxPublisher: published, RecipientsByLookup: byLookup})
	tokens := map[string]string{
		apitest.AnswersSession: apitest.MintPersonalToken(t, f.Handler, "alice", "asker", []string{model.ScopePerson}).Token,
		apitest.AnswersOther:   apitest.MintPersonalToken(t, f.Handler, "bob", "answerer", []string{model.ScopePerson}).Token,
	}
	asker, answerer := contracts.LegacyAgentSubject(apitest.AnswersSession), contracts.LegacyAgentSubject(apitest.AnswersOther)
	send := func(t *testing.T, from, to, body, inReplyTo string) string {
		t.Helper()
		input := map[string]any{"body": body, "delivery": "btw"}
		if inReplyTo != "" {
			input["in_reply_to"] = inReplyTo
		}
		id := testserver.CreatedID(t, apitest.AgentRequest(t, f.Handler, http.MethodPost,
			"/api/v1/agents/"+to+"/messages?session="+from, input, tokens[from]))
		testserver.AwaitIntentsSettled(t, f.Database, id)
		return id
	}
	reply := func(t *testing.T, root, query, body string) string {
		t.Helper()
		return testserver.CreatedID(t, apitest.BearerRequest(t, f.Handler, http.MethodPost, "/api/v1/messages/"+root+"/reply"+query, map[string]any{
			"actor": apitest.AnswersActor(apitest.AnswersOther), "attempt": 1, "body": body,
		}))
	}
	places := func(words string) []string {
		found := []string{}
		published.Mu.Lock()
		for _, item := range published.Items {
			if strings.Contains(item.Payload, words) {
				found = append(found, item.Topic)
			}
		}
		published.Mu.Unlock()
		f.Listener.Lock()
		defer f.Listener.Unlock()
		for _, sent := range f.Listener.Sends {
			if strings.Contains(sent.Body, words) {
				found = append(found, contracts.LegacyAgentSubject(sent.Target))
			}
		}
		return found
	}
	wantPlaces := func(t *testing.T, words string, want ...string) {
		t.Helper()
		if got := places(words); !slices.Equal(got, want) {
			t.Errorf("%q was sent to %v, want %v", words, got, want)
		}
	}

	for _, question := range []struct{ name, author string }{
		{"a question written as the asker's person", ""},
		{"a question written under the asker's own name", `{"kind":"session","id":"` + apitest.AnswersSession + `"}`},
	} {
		t.Run(question.name, func(t *testing.T) {
			words := func(part string) string { return part + " to " + question.name + "." }
			asked := "Here is " + question.name + "."
			root := send(t, apitest.AnswersSession, apitest.AnswersOther, asked, "")
			wantPlaces(t, asked, answerer)
			if question.author != "" {
				facts.ExecItems(t, f.Database.Pool, `update comments set author = $2::jsonb where id = $1`, root, question.author)
			}
			first := reply(t, root, "", words("The answer"))
			second := reply(t, root, "?follow_up=true", words("A second answer"))
			if intents := testserver.IntentsOf(t, f.Database, first, second); len(intents) != 0 {
				t.Errorf("the two answers have delivery intents %+v, want none", intents)
			}
			send(t, apitest.AnswersOther, apitest.AnswersOther, words("An answer sent as a message"), root)
			f.PublishOutbox(t)
			wantPlaces(t, words("The answer"))
			wantPlaces(t, words("A second answer"))
			wantPlaces(t, words("An answer sent as a message"), answerer)
		})
	}

	t.Run("what the answerer addresses to the asker arrives", func(t *testing.T) {
		send(t, apitest.AnswersOther, apitest.AnswersSession, "The answerer writes first.", "")
		wantPlaces(t, "The answerer writes first.", asker)
	})
	t.Run("a person's answer on an issue arrives", func(t *testing.T) {
		root := f.Message(t, map[string]any{"body": "The deploy waits for a review."}, apitest.AnswersSession)
		f.Message(t, map[string]any{"body": "The review starts now.", "in_reply_to": root}, "alice")
		f.PublishOutbox(t)
		if got := places("The review starts now."); !slices.Contains(got, asker) {
			t.Errorf("the answer on the issue was sent to %v, want %s among them", got, asker)
		}
	})
}
