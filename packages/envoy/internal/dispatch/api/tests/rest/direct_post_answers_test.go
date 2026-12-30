//go:build testhooks

package rest_test

import (
	"cmp"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type directReplyRow struct {
	name   string
	call   func(t *testing.T) *httptest.ResponseRecorder
	status int
	code   string
}

// TestTheDirectReplyRouteAdmitsEachCredentialAndRefusesAsTheSpecSays: POST
// /comments/{id}/direct-replies takes an answer from each credential the message reply route
// takes - the shared agent token naming the session in actor, and a broker token proving the
// session - and refuses with each code its section of the spec lists, at each version; an answer
// after the attempt's answer is answered the first reply, marked a duplicate, or posted as a
// follow-up; an error report fails the attempt; a definition's id is answered as the definition
// keeps its answer (rows red until the definition's answer is served there). Each refusal stores
// nothing. A route that took a credential of another session's, or refused none of these, fails a
// row.
func TestTheDirectReplyRouteAdmitsEachCredentialAndRefusesAsTheSpecSays(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	answer := func(version, post string, body map[string]any) *httptest.ResponseRecorder {
		return apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/"+version+"/comments/"+post+"/direct-replies", body)
	}
	of := func(session string, members map[string]any) map[string]any {
		body := map[string]any{"actor": apitest.SessionActorOf(session), "attempt": 1}
		for key, value := range members {
			body[key] = value
		}
		return body
	}
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			fresh := func(t *testing.T) string {
				t.Helper()
				return rig.Post(t, "v1", apitest.DirectSession, apitest.DirectText("A direct post answered at "+version))
			}
			issueComment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, rig.Handler, rig.Issue, map[string]any{
				"body": apitest.DirectText("An issue comment"), "mentions": []map[string]any{{"target": "session:" + apitest.DirectSession}},
			}))
			testserver.AwaitIntentsSettled(t, rig.Database, issueComment.ID)
			wrongRoute := "POST /api/v2/comments/{id}/replies"
			if version == "v1" {
				wrongRoute = "POST /api/v1/comments/{id}/reply"
			}
			rows := []directReplyRow{
				{"the shared agent token naming S", func(t *testing.T) *httptest.ResponseRecorder {
					return answer(version, fresh(t), of(apitest.DirectSession, map[string]any{"body": "An answer."}))
				}, http.StatusCreated, ""},
				{"a broker token proving S", func(t *testing.T) *httptest.ResponseRecorder {
					return rig.AsSession(t, rig.SessionToken(apitest.DirectSession, false), http.MethodPost,
						"/api/"+version+"/comments/"+fresh(t)+"/direct-replies", map[string]any{"attempt": 1, "body": "An answer."})
				}, http.StatusCreated, ""},
				{"a broker token proving T naming S", func(t *testing.T) *httptest.ResponseRecorder {
					return rig.AsSession(t, rig.SessionToken(apitest.StrangerSession, false), http.MethodPost,
						"/api/"+version+"/comments/"+fresh(t)+"/direct-replies", of(apitest.DirectSession, map[string]any{"body": "An answer."}))
				}, http.StatusForbidden, "ACTOR_SESSION_MISMATCH"},
				{"a person's cookie", func(t *testing.T) *httptest.ResponseRecorder {
					return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/"+version+"/comments/"+fresh(t)+"/direct-replies",
						of(apitest.DirectSession, map[string]any{"body": "An answer."}), "alice")
				}, http.StatusForbidden, "REPLY_FORBIDDEN"},
				{"a session outside the conversation", func(t *testing.T) *httptest.ResponseRecorder {
					return answer(version, fresh(t), of(apitest.StrangerSession, map[string]any{"body": "Not mine."}))
				}, http.StatusForbidden, "REPLY_FORBIDDEN"},
				{"neither body nor error", func(t *testing.T) *httptest.ResponseRecorder {
					return answer(version, fresh(t), of(apitest.DirectSession, nil))
				}, http.StatusForbidden, "REPLY_FORBIDDEN"},
				{"both body and error", func(t *testing.T) *httptest.ResponseRecorder {
					return answer(version, fresh(t), of(apitest.DirectSession, map[string]any{"body": "An answer.", "error": "and an error"}))
				}, http.StatusForbidden, "REPLY_FORBIDDEN"},
				{"an attempt below 1", func(t *testing.T) *httptest.ResponseRecorder {
					return answer(version, fresh(t), map[string]any{"actor": apitest.SessionActorOf(apitest.DirectSession), "attempt": 0, "body": "An answer."})
				}, http.StatusForbidden, "REPLY_FORBIDDEN"},
				{"an outcome on a post with no command", func(t *testing.T) *httptest.ResponseRecorder {
					post := fresh(t)
					if took := rig.Take(t, "v1", post, 1, apitest.DirectSession, nil); took.Code != http.StatusOK {
						t.Fatalf("S's take: status=%d body=%s", took.Code, took.Body.String())
					}
					return answer(version, post, of(apitest.DirectSession, map[string]any{"body": "Done.", "command_outcome": "ran"}))
				}, http.StatusForbidden, "REPLY_FORBIDDEN"},
				{"an outcome on an attempt no session took", func(t *testing.T) *httptest.ResponseRecorder {
					post := rig.Post(t, "v1", apitest.DirectSession, "/compact "+apitest.DirectText(version))
					return answer(version, post, of(apitest.DirectSession, map[string]any{"body": "Done.", "command_outcome": "ran"}))
				}, http.StatusForbidden, "REPLY_FORBIDDEN"},
				{"an outcome outside its values", func(t *testing.T) *httptest.ResponseRecorder {
					return answer(version, fresh(t), of(apitest.DirectSession, map[string]any{"body": "Done.", "command_outcome": "maybe"}))
				}, http.StatusBadRequest, ""},
				{"follow_up outside its values", func(t *testing.T) *httptest.ResponseRecorder {
					return apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/"+version+"/comments/"+fresh(t)+"/direct-replies?follow_up=maybe",
						of(apitest.DirectSession, map[string]any{"body": "An answer."}))
				}, http.StatusBadRequest, ""},
				{"an actor that is no session", func(t *testing.T) *httptest.ResponseRecorder {
					return answer(version, fresh(t), map[string]any{"actor": map[string]any{"kind": "user", "id": "alice"}, "attempt": 1, "body": "An answer."})
				}, http.StatusBadRequest, "ACTOR_KIND"},
				{"an id no comment has", func(t *testing.T) *httptest.ResponseRecorder {
					return answer(version, uuid.NewString(), of(apitest.DirectSession, map[string]any{"body": "An answer."}))
				}, http.StatusNotFound, "COMMENT_NOT_FOUND"},
				{"an attempt the post does not have", func(t *testing.T) *httptest.ResponseRecorder {
					return answer(version, fresh(t), map[string]any{"actor": apitest.SessionActorOf(apitest.DirectSession), "attempt": 7, "body": "An answer."})
				}, http.StatusNotFound, "COMMENT_NOT_FOUND"},
				{"an issue's comment", func(t *testing.T) *httptest.ResponseRecorder {
					response := answer(version, issueComment.ID, of(apitest.DirectSession, map[string]any{"body": "An answer."}))
					if !strings.Contains(response.Body.String(), wrongRoute) {
						t.Errorf("the refusal %s names no %s", response.Body.String(), wrongRoute)
					}
					return response
				}, http.StatusBadRequest, "COMMENT_NOT_DIRECT"},
				{"an empty body", func(t *testing.T) *httptest.ResponseRecorder {
					return answer(version, fresh(t), of(apitest.DirectSession, map[string]any{"body": "   "}))
				}, http.StatusBadRequest, "MENTION_INPUT"},
				{"a block named by an error report", func(t *testing.T) *httptest.ResponseRecorder {
					return answer(version, fresh(t), of(apitest.DirectSession, map[string]any{"error": "failed", "reply_to_block": "b1"}))
				}, http.StatusBadRequest, "INVALID_COMMENT"},
				{"a block past its bound", func(t *testing.T) *httptest.ResponseRecorder {
					return answer(version, fresh(t), of(apitest.DirectSession, map[string]any{"body": strings.Repeat("a", 200_000)}))
				}, http.StatusBadRequest, "CAP_EXCEEDED"},
				{"an ask block in the body", func(t *testing.T) *httptest.ResponseRecorder {
					return answer(version, fresh(t), of(apitest.DirectSession, map[string]any{
						"body": ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n:::\n"}))
				}, http.StatusBadRequest, "DECISION_BLOCK_IN_BODY"},
				{"a block the post does not hold", func(t *testing.T) *httptest.ResponseRecorder {
					return answer(version, fresh(t), of(apitest.DirectSession, map[string]any{"body": "An answer.", "reply_to_block": "b-missing"}))
				}, http.StatusBadRequest, "INVALID_COMMENT"},
				{"a quote the block does not hold", func(t *testing.T) *httptest.ResponseRecorder {
					return answer(version, fresh(t), of(apitest.DirectSession, map[string]any{"body": "An answer.", "reply_to_block": "b1", "quote": "words it never held"}))
				}, http.StatusNotFound, "TARGET_NOT_FOUND"},
				{"a quote the block holds twice", func(t *testing.T) *httptest.ResponseRecorder {
					post := rig.Post(t, "v1", apitest.DirectSession, "twice and twice "+apitest.DirectText(""))
					return answer(version, post, of(apitest.DirectSession, map[string]any{"body": "An answer.", "reply_to_block": "b1", "quote": "twice"}))
				}, http.StatusConflict, "TARGET_AMBIGUOUS"},
				{"a deleted post", func(t *testing.T) *httptest.ResponseRecorder {
					post := fresh(t)
					apitest.SeedExec(t, rig.Database, "delete the post", `update comments set deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1`, post)
					return answer(version, post, of(apitest.DirectSession, map[string]any{"body": "An answer."}))
				}, http.StatusConflict, "POST_DELETED"},
				{"a successor the listener cannot name", func(t *testing.T) *httptest.ResponseRecorder {
					post := fresh(t)
					rig.Listener.NameSuccessors(apitest.DirectSession, apitest.ReadAsBeforeSuccessors{Unavailable: true})
					defer rig.Listener.NameSuccessors(apitest.DirectSession, apitest.ReadAsBeforeSuccessors{})
					return answer(version, post, of(apitest.SuccessorSession, map[string]any{"body": "An answer."}))
				}, http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE"},
				{"an error report", func(t *testing.T) *httptest.ResponseRecorder {
					return answer(version, fresh(t), of(apitest.DirectSession, map[string]any{"error": "the host refused it"}))
				}, http.StatusOK, ""},
				{"a repeat of the answer", func(t *testing.T) *httptest.ResponseRecorder {
					post := fresh(t)
					if first := answer(version, post, of(apitest.DirectSession, map[string]any{"body": "An answer."})); first.Code != http.StatusCreated {
						t.Fatalf("the first answer: status=%d body=%s", first.Code, first.Body.String())
					}
					response := answer(version, post, of(apitest.DirectSession, map[string]any{"body": "An answer again."}))
					if !strings.Contains(response.Body.String(), `"duplicate":true`) {
						t.Errorf("the repeat answered %s, want the first reply marked duplicate", response.Body.String())
					}
					return response
				}, http.StatusOK, ""},
				{"a follow-up", func(t *testing.T) *httptest.ResponseRecorder {
					post := fresh(t)
					if first := answer(version, post, of(apitest.DirectSession, map[string]any{"body": "An answer."})); first.Code != http.StatusCreated {
						t.Fatalf("the first answer: status=%d body=%s", first.Code, first.Body.String())
					}
					return apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/"+version+"/comments/"+post+"/direct-replies?follow_up=true",
						of(apitest.DirectSession, map[string]any{"body": "And one more thing."}))
				}, http.StatusCreated, ""},
				{"a definition's id", func(t *testing.T) *httptest.ResponseRecorder {
					return answer(version, rig.DefinitionFor(t, apitest.DirectSession, true), of(apitest.DirectSession, map[string]any{"body": "It means a rule."}))
				}, http.StatusAccepted, ""},
				{"a definition's id whose wait ended", func(t *testing.T) *httptest.ResponseRecorder {
					return answer(version, rig.DefinitionFor(t, apitest.DirectSession, false), of(apitest.DirectSession, map[string]any{"body": "It means a rule."}))
				}, http.StatusConflict, "DEFINITION_ANSWER_LATE"},
			}
			if version == "v2" {
				rows = append(rows, directReplyRow{"a query key the route does not read", func(t *testing.T) *httptest.ResponseRecorder {
					return apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v2/comments/"+fresh(t)+"/direct-replies?shout=true",
						of(apitest.DirectSession, map[string]any{"body": "An answer."}))
				}, http.StatusBadRequest, "QUERY_KEY_UNKNOWN"})
			}
			for _, row := range rows {
				t.Run(row.name, func(t *testing.T) {
					before := testserver.AnswersStored(t, rig)
					response := row.call(t)
					if response.Code != row.status || (row.code != "" && apitest.RefusalCode(response.Body.Bytes()) != row.code) {
						t.Errorf("status=%d body=%s, want %d %s", response.Code, response.Body.String(), row.status, row.code)
					}
					if response.Code >= 400 && strings.HasPrefix(refusalMessage(response), "no route for ") {
						t.Errorf("the refusal %s reads as no route", response.Body.String())
					}
					if response.Code >= 400 && row.status >= 400 {
						if after := testserver.AnswersStored(t, rig); after != before {
							t.Errorf("the refused answer stored an answer: %s, then %s", before, after)
						}
					}
				})
			}
		})
	}
}

// TestTheDirectReplyRouteTakesADelegatedTokenOnlyForItsSessionsAnswer: POST
// /comments/{id}/direct-replies takes the subject's answer to its own direct post through the token
// a real broker delegated to it, at each version, and refuses that token with the delegated-token
// code for an error report, a command outcome, a follow-up (at this route and at the comment reply
// route), another session's post and a definition's id. It is a test of its own, beside
// TestTheDirectReplyRouteAdmitsEachCredentialAndRefusesAsTheSpecSays, so the broker it starts
// starts while that test makes its rows. A route that took the delegated token for any other
// answer, or refused the subject's own, fails a row.
func TestTheDirectReplyRouteTakesADelegatedTokenOnlyForItsSessionsAnswer(t *testing.T) {
	t.Parallel()
	delegated := testserver.NewDelegationAPIRig(t)
	post := func(t *testing.T, session string) string {
		t.Helper()
		response := apitest.DispatchRequest(t, delegated.Handler, http.MethodPost, "/api/v1/agents/"+session+"/comments",
			map[string]any{"body": apitest.DirectText("A direct post to " + session), "delivery": "steer"}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("alice's post to %s: status=%d body=%s", session, response.Code, response.Body.String())
		}
		id := apitest.DecodeBody[model.Comment](t, response).ID
		testserver.RelaySeededIntents(t, delegated.Served, delegated.Database, id)
		return id
	}
	for _, version := range []string{"v1", "v2"} {
		own := post(t, delegated.Subject)
		other := post(t, "another-subject")
		definition := uuid.NewString()
		apitest.SeedExec(t, delegated.Database, "write a definition for the subject", `
			insert into definitions (id, person, artifact_id, words, writer, agent_question)
			select $1::uuid, 'alice', a.id, '{a word}', $2, 'What does it mean?' from artifacts a order by a.created_at limit 1`,
			definition, delegated.Subject)
		for _, row := range []struct {
			name   string
			path   string
			body   map[string]any
			status int
			code   string
		}{
			{"its session's own post", "/api/" + version + "/comments/" + own + "/direct-replies", map[string]any{"attempt": 1, "body": "The subject's answer."}, http.StatusCreated, ""},
			{"an error report", "/api/" + version + "/comments/" + own + "/direct-replies", map[string]any{"attempt": 1, "error": "failed"}, http.StatusForbidden, apitest.DelegationOnlyCode},
			{"a command outcome", "/api/" + version + "/comments/" + own + "/direct-replies", map[string]any{"attempt": 1, "body": "Ran.", "command_outcome": "ran"}, http.StatusForbidden, apitest.DelegationOnlyCode},
			{"a follow-up", "/api/" + version + "/comments/" + own + "/direct-replies?follow_up=true", map[string]any{"attempt": 1, "body": "More."}, http.StatusForbidden, apitest.DelegationOnlyCode},
			{"a follow-up at the comment reply route", "/api/" + version + "/comments/" + own + map[string]string{"v1": "/reply", "v2": "/replies"}[version] + "?follow_up=true",
				map[string]any{"attempt": 1, "body": "More."}, http.StatusForbidden, apitest.DelegationOnlyCode},
			{"another session's post", "/api/" + version + "/comments/" + other + "/direct-replies", map[string]any{"attempt": 1, "body": "Not mine."}, http.StatusForbidden, apitest.DelegationOnlyCode},
			{"a definition's id", "/api/" + version + "/comments/" + definition + "/direct-replies", map[string]any{"attempt": 1, "body": "It means a rule."}, http.StatusForbidden, apitest.DelegationOnlyCode},
		} {
			t.Run(version+" "+row.name, func(t *testing.T) {
				response := delegated.Send(t, http.MethodPost, row.path, row.body, "")
				if response.Code != row.status || (row.code != "" && apitest.RefusalCode(response.Body.Bytes()) != row.code) {
					t.Errorf("status=%d body=%s, want %d %s", response.Code, response.Body.String(), row.status, row.code)
				}
			})
		}
	}
}

func TestADelegatedWriteOfAnotherSessionsDirectPostIsRefused(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDelegationAPIRig(t)
	onIssue := testserver.SeedProject(t, rig.BrokerTokenRig, "ACME", "Delegated writes").Issue
	text := apitest.DirectText("A direct post to another session")
	written := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/agents/another-subject/comments",
		map[string]any{"body": text, "delivery": "steer"}, "alice")
	if written.Code != http.StatusCreated {
		t.Fatalf("alice's direct post: status=%d body=%s, want 201", written.Code, written.Body.String())
	}
	post := testserver.PostID(t, written)
	testserver.RelaySeededIntents(t, rig.Served, rig.Database, post)
	comment := testserver.SeededID(t, rig.BrokerTokenRig, "comment", "/api/v1/issues/"+onIssue+"/comments", map[string]any{"body": "A remark on the issue."})
	gated := 0
	for _, route := range api.ServerRoutesForTest(rig.Served) {
		if route.Delegation == "" || route.IDs == nil || (route.IDs.Kind != "comment" && route.IDs.Kind != "message") {
			continue
		}
		gated++
		name := route.Method + " " + route.Pattern
		body := map[string]any{"attempt": 1, "body": "Not mine."}
		if route.Delegation == core.DelegationResolveForTest {
			body = map[string]any{}
			if route.DelegationState != "" {
				body["state"] = route.DelegationState
			}
		}
		apitest.RequireDirectRefusal(t, name+" of another session's direct post",
			rig.Send(t, route.Method, strings.Replace(route.Pattern, "{id}", post, 1), body, ""), http.StatusForbidden, apitest.DelegationOnlyCode, text)
		request := rig.Caller.Presenting(t, route.Method, strings.Replace(route.Pattern, "{id}", comment, 1), rig.Token, nil)
		request.Body, request.ContentLength = io.NopCloser(strings.NewReader("{")), 1
		request.Header.Set("Content-Type", "application/json")
		if control := rig.Serve(request); control.Code != http.StatusBadRequest || apitest.RefusalCode(control.Body.Bytes()) != "INVALID_JSON" {
			t.Errorf("%s of the comment on the issue: status=%d body=%s, want 400 INVALID_JSON", name, control.Code, control.Body.String())
		}
	}
	if gated == 0 {
		t.Fatal("the delegated-write gate holds no route of a comment or a message")
	}
}

// TestNoSessionIsAnsweredFromAnotherSessionsKey: session S sends its answer to a direct post, or
// its take of one, under an Idempotency-Key, and session T, whose token proves the same person,
// sends that request under the same key. At each version T gets the refusal it gets with no key,
// whether the body names S, T or no one, with neither the answer's text and id nor the post's
// text. S's own repeat is answered from its key wherever the route takes one, so each row meets
// a key that holds an answer. gateDeliveryAnswer refuses T before the key is looked up, so the rows
// do not say whose the key is.
func TestNoSessionIsAnsweredFromAnotherSessionsKey(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	for _, write := range directSessionWrites {
		for _, named := range []struct{ name, first, second, code string }{
			{"naming S", apitest.DirectSession, apitest.DirectSession, "ACTOR_SESSION_MISMATCH"},
			{"naming T", apitest.DirectSession, apitest.StrangerSession, write.forbidden},
			{"naming no one", "", "", write.forbidden},
		} {
			t.Run(write.version+" "+write.name+" "+named.name, func(t *testing.T) {
				text, answer := apitest.DirectText("A direct post to S"), apitest.DirectText("S's answer")
				path := write.On(rig.Post(t, "v1", apitest.DirectSession, text))
				send := func(t *testing.T, session, method, path, key string, body map[string]any) *httptest.ResponseRecorder {
					return rig.SendUnderKey(t, rig.SessionToken(session, false), method, path, key, body)
				}
				as := func(session string) map[string]any { return write.As(session, answer) }
				key := uuid.NewString()
				first := send(t, apitest.DirectSession, write.method, path, key, as(named.first))
				if first.Code != write.stored {
					t.Fatalf("S's request: status=%d body=%s, want %d", first.Code, first.Body.String(), write.stored)
				}
				if again := send(t, apitest.DirectSession, write.method, path, key, as(named.first)); !write.keyed {
					apitest.RequireDirectRefusal(t, "S's repeat, whose route takes no key", again, http.StatusConflict, "ACCEPT_ALREADY_ACCEPTED", text)
				} else if again.Code != write.stored || !apitest.Replayed(again) {
					t.Fatalf("S's repeat: status=%d replayed=%t body=%s, want %d from its key", again.Code, apitest.Replayed(again), again.Body.String(), write.stored)
				}
				secrets := []string{text, answer}
				if write.stored == http.StatusCreated {
					secrets = append(secrets, apitest.DecodeBody[struct {
						ID string `json:"id"`
					}](t, first).ID)
				}
				for _, secret := range secrets {
					apitest.RequireDirectRefusal(t, "T's request with no key", send(t, apitest.StrangerSession, write.method, path, "", as(named.second)), http.StatusForbidden, named.code, secret)
					apitest.RequireDirectRefusal(t, "T's request under S's key", send(t, apitest.StrangerSession, write.method, path, key, as(named.second)), http.StatusForbidden, named.code, secret)
				}
			})
		}
	}
}

// TestARepeatOfASessionsOwnAnswerOrTakeStoresNothing: session S sends its answer to a direct post,
// or its take of one, under an Idempotency-Key, and sends it again under that key, as after a lost
// answer. With the same token and with one renewed since, S is answered what the first request
// was, from the key. The take of /api/v1 takes no key, so its repeat is 409 ACCEPT_ALREADY_ACCEPTED,
// and so is a second take under another key, which a session sends whose record of the first was
// lost. The session the listener confirms as S's successor gets no answer from the key: S's own
// request from it, naming S, is 403 ACTOR_SESSION_MISMATCH. Naming itself under a key of its own,
// it is answered 200 with S's answer, marked duplicate, and its take is 403 ACCEPT_FORBIDDEN. No
// repeat stores a post, a take or an event. A key that no second request of the session finds
// fails S's rows.
func TestARepeatOfASessionsOwnAnswerOrTakeStoresNothing(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	named := ciphertoken.Caller{Person: apitest.BrokerTestPerson, ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{apitest.BrokerTestProject}}.Principal()
	rig.Listener.NameSuccessors(apitest.DirectSession, apitest.ReadAsBeforeSuccessors{Successors: []string{apitest.SuccessorSession}, Principal: named})
	renewed := apitest.LiveNamedToken(rig.Caller.Jkt)
	renewed.Session = apitest.DirectSession
	rig.Broker.Says("renewed-"+apitest.DirectSession, renewed)
	type answered struct {
		ID         string `json:"id"`
		CommentID  string `json:"comment_id"`
		Body       string `json:"body"`
		AcceptedAt string `json:"accepted_at"`
		Duplicate  bool   `json:"duplicate"`
	}
	for _, write := range directSessionWrites {
		t.Run(write.version+" "+write.name, func(t *testing.T) {
			text, answer, key := apitest.DirectText("A direct post to S"), apitest.DirectText("S's answer"), uuid.NewString()
			post := rig.Post(t, "v1", apitest.DirectSession, text)
			send := func(token, session, key string) *httptest.ResponseRecorder {
				return rig.SendUnderKey(t, token, write.method, write.On(post), key, write.As(session, answer))
			}
			stored := func() string {
				var counted string
				if err := rig.Database.Pool.QueryRow(t.Context(), `
					select concat_ws(' ', (select count(*) from comments where reply_to = $1),
					                      (select count(*) from comment_deliveries where comment_id = $1 and accepted_at is not null),
					                      (select count(*) from events where type in ('comment.answered', 'comment.accepted')))`, post).Scan(&counted); err != nil {
					t.Fatalf("count what post %s holds: %v", post, err)
				}
				return counted
			}
			response := send(rig.SessionToken(apitest.DirectSession, false), apitest.DirectSession, key)
			if response.Code != write.stored {
				t.Fatalf("S's request: status=%d body=%s, want %d", response.Code, response.Body.String(), write.stored)
			}
			first, held := apitest.DecodeBody[answered](t, response), stored()
			for _, repeat := range []struct{ name, token string }{
				{"S's repeat with the same token", rig.SessionToken(apitest.DirectSession, false)},
				{"S's repeat with a renewed token", "renewed-" + apitest.DirectSession},
			} {
				again := send(repeat.token, apitest.DirectSession, key)
				if !write.keyed {
					apitest.RequireDirectRefusal(t, repeat.name, again, http.StatusConflict, "ACCEPT_ALREADY_ACCEPTED", text)
				} else if again.Code != write.stored || !apitest.Replayed(again) || apitest.DecodeBody[answered](t, again) != first {
					t.Errorf("%s: status=%d replayed=%t body=%s, want %d from its key, as %+v", repeat.name, again.Code, apitest.Replayed(again), again.Body.String(), write.stored, first)
				}
			}
			if write.stored == http.StatusOK {
				apitest.RequireDirectRefusal(t, "S's second take under another key",
					send(rig.SessionToken(apitest.DirectSession, false), apitest.DirectSession, uuid.NewString()), http.StatusConflict, "ACCEPT_ALREADY_ACCEPTED", text)
			}
			successor := rig.SessionToken(apitest.SuccessorSession, false)
			apitest.RequireDirectRefusal(t, "the successor's repeat naming S", send(successor, apitest.DirectSession, key), http.StatusForbidden, "ACTOR_SESSION_MISMATCH", text)
			if again := send(successor, apitest.SuccessorSession, uuid.NewString()); write.stored == http.StatusCreated {
				want := first
				want.Duplicate = true
				if again.Code != http.StatusOK || apitest.Replayed(again) || apitest.DecodeBody[answered](t, again) != want {
					t.Errorf("the successor's repeat: status=%d replayed=%t body=%s, want 200 with S's answer %+v", again.Code, apitest.Replayed(again), again.Body.String(), want)
				}
			} else {
				apitest.RequireDirectRefusal(t, "the successor's repeat", again, http.StatusForbidden, write.forbidden, text)
			}
			if now := stored(); now != held {
				t.Errorf("after the repeats the post's answers, its takes and their events count %s, want %s", now, held)
			}
		})
	}
}

// TestARepeatUnderThePersonsKeyIsAnsweredToTheConversationAlone: every keyed route of a comment's or
// a message's id that a direct post's rule lets succeed (directPostRoutes) gives another session of
// the same person none of the stored answer's text: session S sends its answer, its error report or
// its take under an Idempotency-Key, and session T, whose token proves the same person, sends the
// same request under that key, the body naming S or no one. S gets its own answer again. T gets the
// refusal it gets with no key - of another session named, or of an answer or a take - with neither
// text. A route the table keys and no check in front of the key holds answers T with S's. A Retry
// stores no such answer: it writes in a project, a direct post has none, and a token that proves a
// session names one, so S and T are each refused 403 PROJECT_SCOPE.
func TestARepeatUnderThePersonsKeyIsAnsweredToTheConversationAlone(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	refusals := map[apitest.DirectPostRule]string{apitest.RuleReply: "REPLY_FORBIDDEN", apitest.RuleTake: "ACCEPT_FORBIDDEN"}
	for _, route := range api.ServerRoutesForTest(rig.Served) {
		name := route.Method + " " + route.Pattern
		row, listed := apitest.DirectPostRoutes[name]
		if !listed || !core.KeyedMethodForTest(route) || row.Rule == apitest.RuleRefusedWrite {
			continue
		}
		kinds := []string{"the request"}
		if row.Rule == apitest.RuleReply {
			kinds = []string{"body", "error"}
		}
		for _, kind := range kinds {
			for _, named := range []string{apitest.DirectSession, ""} {
				t.Run(strings.ReplaceAll(name, "/", ".")+" "+kind+" naming "+cmp.Or(named, "no one"), func(t *testing.T) {
					text, answer, key := apitest.DirectText("A direct post to S"), apitest.DirectText("S's answer"), uuid.NewString()
					path := directPath(route.Pattern, rig.Post(t, "v1", apitest.DirectSession, text), rig.Issue)
					send := func(session string) *httptest.ResponseRecorder {
						body := row.Body(answer)
						if kind == "error" {
							delete(body, "body")
							body["error"] = answer
						}
						if named != "" {
							body["actor"] = apitest.SessionActorOf(named)
						}
						return rig.SendUnderKey(t, rig.SessionToken(session, false), route.Method, path, key, body)
					}
					if row.Rule == apitest.RuleRetry {
						for _, session := range []string{apitest.DirectSession, apitest.StrangerSession} {
							apitest.RequireDirectRefusal(t, session+"'s Retry by its own token", send(session), http.StatusForbidden, "PROJECT_SCOPE", text)
						}
						return
					}
					first := send(apitest.DirectSession)
					if first.Code < 200 || first.Code > 299 {
						t.Fatalf("S's request: status=%d body=%s, want it stored", first.Code, first.Body.String())
					}
					if again := send(apitest.DirectSession); again.Code != first.Code || !apitest.Replayed(again) {
						t.Errorf("S's repeat: status=%d replayed=%t body=%s, want its %d again", again.Code, apitest.Replayed(again), again.Body.String(), first.Code)
					}
					other := send(apitest.StrangerSession)
					for _, secret := range []string{text, answer} {
						if strings.Contains(other.Body.String(), secret) {
							t.Errorf("T's same request: status=%d body=%s, which holds %q", other.Code, other.Body.String(), secret)
						}
					}
					want := refusals[row.Rule]
					if named != "" {
						want = "ACTOR_SESSION_MISMATCH"
					}
					if want != "" {
						apitest.RequireDirectRefusal(t, "T's same request", other, http.StatusForbidden, want, "")
					}
				})
			}
		}
	}
}

// TestAReplyOnAnIssueThatNamesADirectPostNamesTheCommandToItsSession: a comment on an issue or a
// document whose reply_to names a direct post is refused 400 INVALID_COMMENT and stores nothing.
// The session of the conversation, by its own token or named in actor, and a session that wrote in it
// are told the command that answers the post; every other caller, a session of the same person, a
// person at a browser and a session the listener cannot answer for among them, is told what an id no
// comment holds is. A refusal that names the command to anyone tells a stranger that the post exists.
func TestAReplyOnAnIssueThatNamesADirectPostNamesTheCommandToItsSession(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	const writer = "s-delta"
	post := rig.Post(t, "v1", apitest.DirectSession, apitest.DirectText("A direct post answered on an issue"))
	rig.Listener.NameSuccessors(apitest.DirectSession, apitest.ReadAsBeforeSuccessors{Successors: []string{writer}})
	if answered := rig.DirectAnswer(t, "v1", post, writer, map[string]any{"attempt": 1, "body": "W answers."}); answered.Code != http.StatusCreated {
		t.Fatalf("W's answer in the conversation: status=%d body=%s, want 201", answered.Code, answered.Body.String())
	}
	rig.Listener.NameSuccessors(apitest.DirectSession, apitest.ReadAsBeforeSuccessors{Unavailable: true})
	document := testserver.CreateProjectDocument(t, rig.Handler, "REL", "Reply notes", "# Reply notes\n").ID
	byToken := func(session string) func(t *testing.T, path string, body map[string]any) *httptest.ResponseRecorder {
		return func(t *testing.T, path string, body map[string]any) *httptest.ResponseRecorder {
			return rig.AsSession(t, rig.SessionToken(session, false), http.MethodPost, path, body)
		}
	}
	named := func(session string) func(t *testing.T, path string, body map[string]any) *httptest.ResponseRecorder {
		return func(t *testing.T, path string, body map[string]any) *httptest.ResponseRecorder {
			body["actor"] = apitest.SessionActorOf(session)
			return apitest.BearerRequest(t, rig.Handler, http.MethodPost, path, body)
		}
	}
	const unknown = "reply_to must identify a comment on this owner"
	for _, place := range []struct{ noun, path string }{
		{"issue", "/api/v1/issues/" + rig.Issue + "/comments"},
		{"issue", "/api/v2/issues/" + rig.Issue + "/comments"},
		{"document", "/api/v1/artifacts/" + document + "/comments"},
	} {
		command := post + " is a direct post to your session, not a comment on this " + place.noun +
			": answer it with dispatch message --in-reply-to " + post + " --body ..."
		for _, row := range []struct {
			name    string
			send    func(t *testing.T, path string, body map[string]any) *httptest.ResponseRecorder
			replyTo string
			want    string
		}{
			{"S by its own token", byToken(apitest.DirectSession), post, command},
			{"S as the shared agent token names it", named(apitest.DirectSession), post, command},
			{"W, which wrote in the conversation", named(writer), post, command},
			{"T, a session of the same person", byToken(apitest.StrangerSession), post, unknown},
			{"T as the shared agent token names it", named(apitest.StrangerSession), post, unknown},
			{"alice at a browser", func(t *testing.T, path string, body map[string]any) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path, body, "alice")
			}, post, unknown},
			{"S naming an id no comment has", byToken(apitest.DirectSession), uuid.NewString(), unknown},
		} {
			t.Run(strings.ReplaceAll(place.path[:7], "/", ".")+" "+place.noun+" "+row.name, func(t *testing.T) {
				before := directPostCount(t, rig)
				response := row.send(t, place.path, map[string]any{"body": "An answer.", "reply_to": row.replyTo})
				apitest.RequireDirectRefusal(t, "a reply_to of "+row.name, response, http.StatusBadRequest, "INVALID_COMMENT", "")
				if got := refusalMessage(response); got != row.want {
					t.Errorf("the refusal says %q, want %q", got, row.want)
				}
				if after := directPostCount(t, rig); after != before {
					t.Errorf("the refused comment stored rows: %s, then %s", before, after)
				}
			})
		}
	}
}

type directSessionWrite struct {
	name, version, method, path string
	members                     map[string]any
	stored                      int
	keyed                       bool
	forbidden                   string
}

var directSessionWrites = []directSessionWrite{
	{"the answer", "v1", http.MethodPost, "direct-replies", map[string]any{"attempt": 1}, http.StatusCreated, true, "REPLY_FORBIDDEN"},
	{"the answer", "v2", http.MethodPost, "direct-replies", map[string]any{"attempt": 1}, http.StatusCreated, true, "REPLY_FORBIDDEN"},
	{"the take", "v1", http.MethodPut, "deliveries/1/state", map[string]any{"state": "accepted"}, http.StatusOK, false, "ACCEPT_FORBIDDEN"},
	{"the take", "v2", http.MethodPut, "deliveries/1/state", map[string]any{"state": "accepted"}, http.StatusOK, true, "ACCEPT_FORBIDDEN"},
}

func (write directSessionWrite) On(post string) string {
	return "/api/" + write.version + "/comments/" + post + "/" + write.path
}

func (write directSessionWrite) As(session, answer string) map[string]any {
	body := maps.Clone(write.members)
	if write.stored == http.StatusCreated {
		body["body"] = answer
	}
	if session != "" {
		body["actor"] = apitest.SessionActorOf(session)
	}
	return body
}

func refusalMessage(response *httptest.ResponseRecorder) string {
	return decodeBodyLoose(response).Error
}

func decodeBodyLoose(response *httptest.ResponseRecorder) apitest.ApiErrorBody {
	var body apitest.ApiErrorBody
	_ = json.Unmarshal(response.Body.Bytes(), &body)
	return body
}

// TestEachAnswerRouteOfADirectPostChecksTheSessionRule: each answer route of a direct post - the
// two comment reply routes and direct-replies, at each version - takes S's answer and refuses
// T's, under a credential that names no project (the shared agent token) and under a broker token
// that names one: the project check never reads a post that has no project. A successor's body is
// taken and its command outcome refused; a broadcast copy's answer is kept; a definition's id is
// answered as the definition keeps its answer (rows red until it is served there). A route that
// ran the project check on a direct post refuses the broker token's S; one that took any session
// takes T's.
func TestEachAnswerRouteOfADirectPostChecksTheSessionRule(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	named := ciphertoken.Caller{Person: apitest.BrokerTestPerson, ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{apitest.BrokerTestProject}}.Principal()
	rig.Listener.NameSuccessors(apitest.DirectSession, apitest.ReadAsBeforeSuccessors{Successors: []string{apitest.SuccessorSession}, Principal: named})
	routes := []string{"/api/v1/comments/%s/reply", "/api/v2/comments/%s/replies", "/api/v1/comments/%s/direct-replies", "/api/v2/comments/%s/direct-replies"}
	credentials := []struct {
		name string
		send func(t *testing.T, path, session string, body map[string]any) *httptest.ResponseRecorder
	}{
		{"a credential naming no project", func(t *testing.T, path, session string, body map[string]any) *httptest.ResponseRecorder {
			body["actor"] = apitest.SessionActorOf(session)
			return apitest.BearerRequest(t, rig.Handler, http.MethodPost, path, body)
		}},
		{"a broker token naming a project", func(t *testing.T, path, session string, body map[string]any) *httptest.ResponseRecorder {
			return rig.AsSession(t, rig.SessionToken(session, false), http.MethodPost, path, body)
		}},
	}
	for _, route := range routes {
		for _, credential := range credentials {
			t.Run(credential.name+" "+strings.ReplaceAll(strings.ReplaceAll(route, "/", "."), "%s", "{id}"), func(t *testing.T) {
				path := func(post string) string { return strings.Replace(route, "%s", post, 1) }
				post := rig.Post(t, "v1", apitest.DirectSession, apitest.DirectText("A direct post"))
				refused := credential.send(t, path(post), apitest.StrangerSession, map[string]any{"attempt": 1, "body": "Not mine."})
				apitest.RequireDirectRefusal(t, "T's body", refused, http.StatusForbidden, "REPLY_FORBIDDEN", "")
				refused = credential.send(t, path(post), apitest.StrangerSession, map[string]any{"attempt": 1, "body": "Not mine.", "command_outcome": "ran"})
				apitest.RequireDirectRefusal(t, "T's outcome", refused, http.StatusForbidden, "REPLY_FORBIDDEN", "")
				if stored := credential.send(t, path(post), apitest.DirectSession, map[string]any{"attempt": 1, "body": "S's answer."}); stored.Code != http.StatusCreated {
					t.Errorf("S's answer: status=%d body=%s, want 201", stored.Code, stored.Body.String())
				}

				command := rig.Post(t, "v1", apitest.DirectSession, "/compact "+apitest.DirectText(""))
				if took := rig.Take(t, "v1", command, 1, apitest.DirectSession, nil); took.Code != http.StatusOK {
					t.Fatalf("S's take of the command: status=%d body=%s", took.Code, took.Body.String())
				}
				refused = credential.send(t, path(command), apitest.SuccessorSession, map[string]any{"attempt": 1, "body": "Compacted.", "command_outcome": "ran"})
				apitest.RequireDirectRefusal(t, "the successor's outcome", refused, http.StatusForbidden, "REPLY_FORBIDDEN", "")
				if taken := credential.send(t, path(command), apitest.SuccessorSession, map[string]any{"attempt": 1, "body": "The successor's answer."}); taken.Code != http.StatusCreated {
					t.Errorf("the successor's body: status=%d body=%s, want 201", taken.Code, taken.Body.String())
				}

				created := apitest.DecodeBody[apitest.BroadcastResponse](t, apitest.PostBroadcast(t, rig.Handler, map[string]any{
					"body": apitest.DirectText("A broadcast"), "delivery": "steer", "session_ids": []string{apitest.DirectSession},
				}, "alice"))
				copyID := testserver.AwaitBroadcastDeliveries(t, rig.Handler, created.ID).Recipients[0].Message.ID
				testserver.AwaitIntentsSettled(t, rig.Database, copyID)
				if kept := credential.send(t, path(copyID), apitest.DirectSession, map[string]any{"attempt": 1, "body": "S's answer to the copy."}); kept.Code != http.StatusCreated {
					t.Errorf("S's answer to a broadcast copy: status=%d body=%s, want 201", kept.Code, kept.Body.String())
				}

				definition := rig.DefinitionFor(t, apitest.DirectSession, true)
				if kept := credential.send(t, path(definition), apitest.DirectSession, map[string]any{"attempt": 1, "body": "It means a rule."}); kept.Code != http.StatusAccepted {
					t.Errorf("S's answer to a definition's side question: status=%d body=%s, want 202", kept.Code, kept.Body.String())
				}
			})
		}
	}
}
