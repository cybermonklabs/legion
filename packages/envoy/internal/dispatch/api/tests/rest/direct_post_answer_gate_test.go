//go:build testhooks

package rest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func requireGatePassed(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code < 200 || response.Code > 299 {
		t.Fatalf("%s: status=%d body=%s, want it taken", what, response.Code, response.Body.String())
	}
}

func withMember(body map[string]any, name string, value any) map[string]any {
	named := maps.Clone(body)
	named[name] = value
	return named
}

// TestEveryAnswerAndTakeOfADirectPostMeetsOneGate: each route on which a session answers or takes a
// delivery of the post its path names, called with a fresh request, with the same body under the key
// another session of the same person used, and under a key that holds a refusal. Every token here
// acts for alice, so the keys are shared but where the route's keys are its session's own.
//
// (a) With no private project: T, outside the conversation, is refused each time with the route's
// 403. W, which wrote in the conversation, passes the gate and no more: it takes no attempt, by a
// token of its session or of the person, is given S's stored answer, which it may read, and never
// S's stored take; naming S it is 403 ACTOR_SESSION_MISMATCH. S's confirmed successor answers, and
// takes nothing and reports no command's outcome, not even by repeating S's under its key. S's
// repeat is answered from its key, and at the take that no key holds it is 409
// ACCEPT_ALREADY_ACCEPTED. No refusal of what a session may do is kept, so S is judged for itself
// under the key T, W or its successor was refused under. The shared agent token answers and takes
// as the session its body names. While the listener does not answer, the successor's request is 503
// on every route.
//
// (b) With a private project in S's conversation (privateConversations), whose tokens list another:
// S's request is taken. To W, the successor, T and the shared agent token naming S the post, answered
// or not, reads as an id nobody holds: the same status and the same words, whatever they send.
//
// In both, a Define side question is answered by its writer alone, and in (a) a post of an issue sent
// to a role is answered by the role's holder and refused to T. In (b) a side question about an ask or
// a document of the private project, deleted or not, is answered by a token of its writer that lists
// the project. By the writer's other token, and by the shared agent token naming the writer, it reads
// as an id nobody holds, also under the key that holds its answer.
//
// No refusal of the gate holds the post's or the answer's text, changes the post or claims a key, and
// each route declares every 2xx it answers here, and the 409 of an answer past a side question's wait.
//
// Production changes that fail it: the route table not mounting the gate (T's repeats); the gate
// reading no conversation (T under a kept refusal) or no actor (W naming S); a refusal of the attempt
// check kept under its key (S after W, and S after its successor); a take's stored answer read by
// whoever holds the person scope (W by the person's token); the project check leaving no post to the
// gate (S's own requests at the comment routes), or one its caller does not see (the comment routes
// of (b)); the sight gate not leaving a side question to it (the writer in (b)); either gate leaving
// to it a side question whose source the caller does not see, or none once the source is deleted.
func TestEveryAnswerAndTakeOfADirectPostMeetsOneGate(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	routes := rig.GatedRoutes(t)
	principal := ciphertoken.Caller{Person: apitest.BrokerTestPerson, ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{apitest.BrokerTestProject}}.Principal()
	named := apitest.ReadAsBeforeSuccessors{Successors: []string{apitest.SuccessorSession}, Principal: principal}
	rig.Listener.NameSuccessors(apitest.DirectSession, named)
	s, w := rig.SessionToken(apitest.DirectSession, false), rig.SessionToken(apitest.ConversationWriter, false)
	successor, stranger := rig.SessionToken(apitest.SuccessorSession, false), rig.SessionToken(apitest.StrangerSession, false)
	const personsToken = "a-person-scoped-token-that-proves-w"
	personsAnswer := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
	personsAnswer.Session = apitest.ConversationWriter
	rig.Broker.Says(personsToken, personsAnswer)

	for _, route := range routes {
		t.Run("(a) with no private project/"+route.Name(), func(t *testing.T) {
			text, answer, key := apitest.DirectText("A direct post to S"), apitest.DirectText("S's answer"), uuid.NewString()
			post := rig.Post(t, "v1", apitest.DirectSession, text)
			rig.WrittenIn(t, post)
			body := route.BodyMethod("body", answer, 1)
			send := func(token, key string, body map[string]any) func() *httptest.ResponseRecorder {
				return func() *httptest.ResponseRecorder { return rig.SendGated(t, route, token, post, 1, key, body) }
			}
			for _, other := range []struct{ name, token string }{{"T", stranger}, {"W", w}} {
				rig.RequireStopped(t, other.name+"'s request under the key S uses next", post, send(other.token, key, body), http.StatusForbidden, route.Forbidden, text, answer)
			}

			first := send(s, key, body)()
			requireGatePassed(t, "S's request", first)
			if again := send(s, key, body)(); core.KeyedMethodForTest(route.ApiRouteForTest) {
				requireGatePassed(t, "S's repeat", again)
			} else {
				apitest.RequireDirectRefusal(t, "S's repeat of a take that no key holds", again, http.StatusConflict, "ACCEPT_ALREADY_ACCEPTED", text)
			}
			rig.RequireStopped(t, "T's repeat of S's request", post, send(stranger, key, body), http.StatusForbidden, route.Forbidden, text, answer)

			repeat := send(w, key, body)()
			if route.Answers && !route.SessionOwnsKey {
				if repeat.Code != first.Code || !apitest.Replayed(repeat) {
					t.Errorf("W's repeat of S's answer: status=%d replayed=%t body=%s, want S's stored %d", repeat.Code, apitest.Replayed(repeat), repeat.Body.String(), first.Code)
				}
			} else {
				apitest.RequireDirectRefusal(t, "W's repeat of S's request", repeat, http.StatusForbidden, route.Forbidden, text)
				apitest.RequireNoneOf(t, "W's repeat of S's request", repeat, answer)
			}
			after := send(successor, key, body)()
			if route.Answers {
				requireGatePassed(t, "the successor's repeat of S's answer", after)
			} else {
				apitest.RequireDirectRefusal(t, "the successor's repeat of S's take", after, http.StatusForbidden, route.Forbidden, text)
				apitest.RequireDirectRefusal(t, "W's repeat of S's take by the person's token", send(personsToken, key, body)(), http.StatusForbidden, route.Forbidden, text)
			}

			ownKey, own := uuid.NewString(), withMember(body, "actor", apitest.SessionActorOf(apitest.DirectSession))
			send(s, ownKey, own)()
			for _, other := range []struct{ name, token string }{{"T", stranger}, {"W", w}} {
				rig.RequireStopped(t, other.name+"'s repeat of a request that names S", post, send(other.token, ownKey, own), http.StatusForbidden, "ACTOR_SESSION_MISMATCH", text, answer)
			}

			refusedKey, unknown := uuid.NewString(), route.BodyMethod("body", answer, 7)
			missing := func(token string) *httptest.ResponseRecorder {
				return rig.SendGated(t, route, token, post, 7, refusedKey, unknown)
			}
			if kept := missing(s); kept.Code != http.StatusNotFound {
				t.Fatalf("S's request of an attempt the post has not: status=%d body=%s, want 404", kept.Code, kept.Body.String())
			}
			rig.RequireStopped(t, "T's repeat of S's refused request", post, func() *httptest.ResponseRecorder { return missing(stranger) }, http.StatusForbidden, route.Forbidden, text, answer)
			if kept := missing(s); kept.Code != http.StatusNotFound {
				t.Errorf("S's repeat of its refused request: status=%d body=%s, want its 404 again", kept.Code, kept.Body.String())
			}

			if route.Answers {
				command := rig.Post(t, "v1", apitest.DirectSession, "/compact "+apitest.DirectText(""))
				requireGatePassed(t, "S's take of the command", rig.Take(t, "v1", command, 1, apitest.DirectSession, nil))
				outcomeKey, ran := uuid.NewString(), withMember(body, "command_outcome", "ran")
				rig.RequireStopped(t, "the successor's outcome under the key S uses next", command, func() *httptest.ResponseRecorder {
					return rig.SendGated(t, route, successor, command, 1, outcomeKey, ran)
				}, http.StatusForbidden, "REPLY_FORBIDDEN", text, answer)
				requireGatePassed(t, "S's outcome", rig.SendGated(t, route, s, command, 1, outcomeKey, ran))
				for _, other := range []struct{ name, token string }{{"the successor", successor}, {"W", w}} {
					rig.RequireStopped(t, other.name+"'s repeat of S's outcome", command, func() *httptest.ResponseRecorder {
						return rig.SendGated(t, route, other.token, command, 1, outcomeKey, ran)
					}, http.StatusForbidden, "REPLY_FORBIDDEN", text, answer)
				}
				requireGatePassed(t, "S's repeat of its outcome", rig.SendGated(t, route, s, command, 1, outcomeKey, ran))
			} else {
				taken := rig.Post(t, "v1", apitest.DirectSession, text)
				takenKey := uuid.NewString()
				rig.RequireStopped(t, "the successor's take under the key S uses next", taken, func() *httptest.ResponseRecorder {
					return rig.SendGated(t, route, successor, taken, 1, takenKey, body)
				}, http.StatusForbidden, "ACCEPT_FORBIDDEN", text)
				requireGatePassed(t, "S's take", rig.SendGated(t, route, s, taken, 1, takenKey, body))
			}

			next := rig.Post(t, "v1", apitest.DirectSession, text)
			rig.Listener.NameSuccessors(apitest.DirectSession, apitest.ReadAsBeforeSuccessors{Unavailable: true})
			rig.RequireStopped(t, "the successor's request while the listener does not answer", next, func() *httptest.ResponseRecorder {
				return rig.SendGated(t, route, successor, next, 1, uuid.NewString(), body)
			}, http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE", text, answer)
			rig.Listener.NameSuccessors(apitest.DirectSession, named)
			shared := func(session string) func() *httptest.ResponseRecorder {
				return func() *httptest.ResponseRecorder {
					return apitest.BearerRequest(t, rig.Handler, route.Method, route.Path(next, 1), withMember(body, "actor", apitest.SessionActorOf(session)))
				}
			}
			rig.RequireStopped(t, "the shared agent token naming T", next, shared(apitest.StrangerSession), http.StatusForbidden, route.Forbidden, text, answer)
			rig.RequireStopped(t, "the shared agent token naming nobody", next, func() *httptest.ResponseRecorder {
				return apitest.BearerRequest(t, rig.Handler, route.Method, route.Path(next, 1), body)
			}, http.StatusBadRequest, "ACTOR_KIND", text, answer)
			if route.Answers {
				own := rig.Post(t, "v1", apitest.DirectSession, text)
				requireGatePassed(t, "the successor's own answer", rig.SendGated(t, route, successor, own, 1, uuid.NewString(), body))
			}
			requireGatePassed(t, "the shared agent token naming S", shared(apitest.DirectSession)())
		})
	}

	sideQuestion := func(t *testing.T, route testserver.GatedRoute) {
		answer, key := apitest.DirectText("It means a rule"), uuid.NewString()
		question := rig.DefinitionFor(t, apitest.DirectSession, true)
		send := func(token, key string, body map[string]any) *httptest.ResponseRecorder {
			return rig.SendGated(t, route, token, question, 1, key, body)
		}
		stop := func(what, key string, body map[string]any) {
			t.Helper()
			for _, other := range []struct{ name, token string }{{"T", stranger}, {"the successor", successor}} {
				keys := rig.KeyRows(t)
				refused := send(other.token, key, body)
				apitest.RequireDirectRefusal(t, other.name+"'s "+what, refused, http.StatusForbidden, "REPLY_FORBIDDEN", answer)
				if after := rig.KeyRows(t); after != keys {
					t.Errorf("%s's %s left %d request keys, want the %d before it", other.name, what, after, keys)
				}
			}
		}
		want := http.StatusAccepted
		if route.Pattern == "/api/v2/messages/{id}/replies" {
			want = http.StatusNotFound
		}
		body, failed := route.BodyMethod("body", answer, 1), route.BodyMethod("error", "failed", 1)
		stop("answer", key, body)
		if taken := send(s, key, body); taken.Code != want {
			t.Fatalf("the writer's answer: status=%d body=%s, want %d", taken.Code, taken.Body.String(), want)
		}
		stop("repeat of the writer's answer", key, body)
		errorKey := uuid.NewString()
		reported := send(s, errorKey, failed)
		if reported.Code != want || want == http.StatusAccepted && !strings.Contains(reported.Body.String(), answer) {
			t.Errorf("the writer's error report after its answer: status=%d body=%s, want %d with the answer", reported.Code, reported.Body.String(), want)
		}
		stop("repeat of the writer's error report", errorKey, failed)
		late := rig.SendGated(t, route, s, rig.DefinitionFor(t, apitest.DirectSession, false), 1, uuid.NewString(), body)
		switch declared := slices.ContainsFunc(route.Refusals, func(refusal apicode.Refusal) bool { return refusal.Code == apicode.DefinitionAnswerLate }); {
		case want == http.StatusNotFound:
			apitest.RequireDirectRefusal(t, "the writer's answer past the wait", late, http.StatusNotFound, route.NotFound, answer)
		default:
			apitest.RequireDirectRefusal(t, "the writer's answer past the wait", late, http.StatusConflict, "DEFINITION_ANSWER_LATE", answer)
			if route.Refusals != nil && !declared {
				t.Errorf("%s does not declare DEFINITION_ANSWER_LATE", route.Name())
			}
		}
		if shared := apitest.BearerRequest(t, rig.Handler, route.Method, route.Path(question, 1), withMember(body, "actor", apitest.SessionActorOf(apitest.DirectSession))); shared.Code != want {
			t.Errorf("the shared agent token naming the writer: status=%d body=%s, want %d", shared.Code, shared.Body.String(), want)
		}
	}
	for _, route := range routes {
		if route.Answers {
			t.Run("(a) a side question/"+route.Name(), func(t *testing.T) { sideQuestion(t, route) })
		}
	}
	for _, route := range routes {
		if !route.Answers || strings.HasSuffix(route.Pattern, "/direct-replies") {
			continue
		}
		t.Run("(a) a post of an issue to a role/"+route.Name(), func(t *testing.T) {
			post := apitest.CreateIssueMessage(t, rig.Handler, rig.Issue, map[string]any{
				"body": apitest.DirectText("A message to a role"), "target": "role:" + apitest.DirectRole, "delivery": "steer",
			}, "alice").ID
			testserver.AwaitIntentsSettled(t, rig.Database, post)
			body := route.BodyMethod("body", apitest.DirectText("The holder's answer"), 1)
			apitest.RequireDirectRefusal(t, "T's answer", rig.SendGated(t, route, stranger, post, 1, uuid.NewString(), body), http.StatusForbidden, "REPLY_FORBIDDEN", "")
			requireGatePassed(t, "the role's holder's answer", rig.SendGated(t, route, s, post, 1, uuid.NewString(), body))
		})
	}

	private := rig.PrivateConversations(t)
	for _, route := range routes {
		t.Run("(b) with a private project/"+route.Name(), func(t *testing.T) {
			text, answer, key, refusedKey := apitest.DirectText("A direct post to S"), apitest.DirectText("S's answer"), uuid.NewString(), uuid.NewString()
			post := rig.Post(t, "v1", apitest.DirectSession, text)
			rig.WrittenIn(t, post)
			body, missing := route.BodyMethod("body", answer, 1), route.BodyMethod("body", answer, 7)
			hidden := func(what string, want apitest.DirectAnswer, send func(id string) *httptest.ResponseRecorder) {
				t.Helper()
				var held *httptest.ResponseRecorder
				rig.RequireStopped(t, what, post, func() *httptest.ResponseRecorder {
					held = send(post)
					return held
				}, want.Status, want.Code, text, answer)
				nobodys := uuid.NewString()
				unheld := send(nobodys)
				if held.Code != unheld.Code || strings.ReplaceAll(held.Body.String(), post, nobodys) != unheld.Body.String() {
					t.Errorf("%s reads status=%d body=%s, and of an id nobody holds status=%d body=%s", what, held.Code, held.Body.String(), unheld.Code, unheld.Body.String())
				}
			}
			type request struct {
				name    string
				attempt int
				key     string
				body    map[string]any
			}
			outsiders := func(requests ...request) {
				t.Helper()
				for _, other := range []struct{ name, token string }{{"W", w}, {"the successor", successor}, {"T", stranger}} {
					for _, request := range requests {
						hidden(other.name+"'s "+request.name, route.Unknown(), func(id string) *httptest.ResponseRecorder {
							return rig.SendGated(t, route, other.token, id, request.attempt, request.key, request.body)
						})
					}
					hidden(other.name+"'s request that is no JSON", route.Unknown(), func(id string) *httptest.ResponseRecorder {
						broken := rig.Caller.Presenting(t, route.Method, route.Path(id, 1), other.token, nil)
						broken.Body, broken.ContentLength = io.NopCloser(strings.NewReader("{")), 1
						broken.Header.Set("Content-Type", "application/json")
						response := httptest.NewRecorder()
						rig.Handler.ServeHTTP(response, broken)
						return response
					})
				}
				hidden("the shared agent token naming S", apitest.DirectAnswer{Status: http.StatusNotFound, Code: route.NotFound}, func(id string) *httptest.ResponseRecorder {
					return apitest.BearerRequest(t, rig.Handler, route.Method, route.Path(id, 1), withMember(body, "actor", apitest.SessionActorOf(apitest.DirectSession)))
				})
			}
			failed := route.BodyMethod("error", "failed", 1)
			outsiders(request{"request under the key S uses next", 1, key, body}, request{"error report", 1, uuid.NewString(), failed})
			var answered int
			if err := rig.Database.Pool.QueryRow(t.Context(), `
				select count(*) from comment_deliveries where comment_id = $1 and (reply_id is not null or accepted_at is not null)`, post).Scan(&answered); err != nil {
				t.Fatalf("read the attempt of %s: %v", post, err)
			}
			if answered != 0 {
				t.Errorf("the outsiders' requests answered or took the attempt of %s", post)
			}

			requireGatePassed(t, "S's request", rig.SendGated(t, route, s, post, 1, key, body))
			if kept := rig.SendGated(t, route, s, post, 7, refusedKey, missing); kept.Code != http.StatusNotFound {
				t.Fatalf("S's request of an attempt the post has not: status=%d body=%s, want 404", kept.Code, kept.Body.String())
			}
			outsiders(
				request{"request", 1, uuid.NewString(), body}, request{"error report", 1, uuid.NewString(), failed},
				request{"repeat of S's request", 1, key, body}, request{"repeat of S's refused request", 7, refusedKey, missing},
			)
		})
	}
	for _, route := range routes {
		if route.Answers {
			t.Run("(b) a side question/"+route.Name(), func(t *testing.T) { sideQuestion(t, route) })
		}
	}

	ask := testserver.PostID(t, rig.AnsweredComment(t, "/api/v1/issues/"+rig.IssueOf(t, private)+"/asks", map[string]any{
		"question": apitest.DirectText("Which rule?"), "options": []map[string]string{{"label": "One"}, {"label": "Two"}},
	}))
	deleted := testserver.CreateProjectDocument(t, rig.Handler, "PRSG", "Deleted notes", "# Deleted notes\n").ID
	apitest.MarkDeleted(t, rig.Database, deleted, 1)
	const seesSource = "a-token-of-s-that-lists-the-private-project"
	seesSourceAnswer := apitest.LiveNamedToken(rig.Caller.Jkt)
	seesSourceAnswer.Session, seesSourceAnswer.Projects = apitest.DirectSession, []string{"PRSG"}
	rig.Broker.Says(seesSource, seesSourceAnswer)
	for _, source := range []struct{ name, column, id string }{
		{"an ask", "ask_id", ask},
		{"a document", "artifact_id", testserver.CreateProjectDocument(t, rig.Handler, "PRSG", "Private notes", "# Private notes\n").ID},
		{"a deleted document", "artifact_id", deleted},
	} {
		for _, route := range routes {
			if !route.Answers {
				continue
			}
			t.Run("(b) a side question about "+source.name+" of the private project/"+route.Name(), func(t *testing.T) {
				answer, body := apitest.DirectText("It means a rule"), func(text string) map[string]any {
					return withMember(route.BodyMethod("body", text, 1), "actor", apitest.SessionActorOf(apitest.DirectSession))
				}
				question, key := rig.DefinitionAbout(t, source.column, source.id, apitest.DirectSession, true), uuid.NewString()
				unseen := func(when string) {
					t.Helper()
					for _, caller := range []struct {
						name string
						want apitest.DirectAnswer
						send func(id string) *httptest.ResponseRecorder
					}{
						{"the shared agent token naming the writer", apitest.DirectAnswer{Status: http.StatusNotFound, Code: route.NotFound}, func(id string) *httptest.ResponseRecorder {
							return apitest.BearerRequest(t, rig.Handler, route.Method, route.Path(id, 1), body(apitest.DirectText("Not the writer's")))
						}},
						{"the writer's token that lists another project", route.Unknown(), func(id string) *httptest.ResponseRecorder {
							return rig.SendGated(t, route, s, id, 1, key, body(answer))
						}},
					} {
						what, nobodys, keys := caller.name+", "+when, uuid.NewString(), rig.KeyRows(t)
						held := caller.send(question)
						apitest.RequireDirectRefusal(t, what, held, caller.want.Status, caller.want.Code, answer)
						if after := rig.KeyRows(t); after != keys {
							t.Errorf("%s left %d request keys, want the %d before it", what, after, keys)
						}
						if unheld := caller.send(nobodys); held.Code != unheld.Code || strings.ReplaceAll(held.Body.String(), question, nobodys) != unheld.Body.String() {
							t.Errorf("%s reads status=%d body=%s, and of an id nobody holds status=%d body=%s", what, held.Code, held.Body.String(), unheld.Code, unheld.Body.String())
						}
					}
				}
				unseen("before the answer")
				want := http.StatusAccepted
				if route.Pattern == "/api/v2/messages/{id}/replies" {
					want = http.StatusNotFound
				}
				for _, request := range []string{"answer", "repeat"} {
					taken := rig.SendGated(t, route, seesSource, question, 1, key, body(answer))
					if taken.Code != want || want == http.StatusAccepted && !strings.Contains(taken.Body.String(), answer) {
						t.Fatalf("the %s of the writer, who sees the source: status=%d body=%s, want %d with its answer", request, taken.Code, taken.Body.String(), want)
					}
				}
				unseen("after the answer, under its key")
			})
		}
	}
}

// TestAReplyToOutsideTheOwnerIsJudgedForEachCallerUnderOneKey: S, T and alice at a browser, who share
// their request keys, send one body whose reply_to names S's direct post to a comment create of an
// issue and of a document, under one key and in each order. S is told each time the command that
// answers the post, and the others each time what an id no comment holds is: neither refusal is
// kept, and nothing is stored. Another 400 of the same routes stays kept.
//
// Production change that fails it: either refusal kept under its key.
func TestAReplyToOutsideTheOwnerIsJudgedForEachCallerUnderOneKey(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	post := rig.Post(t, "v1", apitest.DirectSession, apitest.DirectText("A direct post answered on an issue"))
	document := testserver.CreateProjectDocument(t, rig.Handler, "REL", "Reply notes", "# Reply notes\n").ID
	type caller struct {
		name string
		told bool
		send func(t *testing.T, path, key string, body map[string]any) *httptest.ResponseRecorder
	}
	byToken := func(session string) func(t *testing.T, path, key string, body map[string]any) *httptest.ResponseRecorder {
		return func(t *testing.T, path, key string, body map[string]any) *httptest.ResponseRecorder {
			return rig.SendUnderKey(t, rig.SessionToken(session, false), http.MethodPost, path, key, body)
		}
	}
	s, stranger := caller{"S", true, byToken(apitest.DirectSession)}, caller{"T", false, byToken(apitest.StrangerSession)}
	alice := caller{"alice", false, func(t *testing.T, path, key string, body map[string]any) *httptest.ResponseRecorder {
		request := apitest.NewDispatchRequest(t, http.MethodPost, path, body, "alice")
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		response := httptest.NewRecorder()
		rig.Handler.ServeHTTP(response, request)
		return response
	}}
	for _, place := range []struct{ noun, path string }{
		{"issue", "/api/v1/issues/" + rig.Issue + "/comments"},
		{"issue", "/api/v2/issues/" + rig.Issue + "/comments"},
		{"document", "/api/v1/artifacts/" + document + "/comments"},
		{"document", "/api/v2/artifacts/" + document + "/comments"},
	} {
		for _, order := range [][]caller{{s, stranger}, {stranger, s}, {s, alice}, {alice, s}} {
			t.Run(place.path[5:7]+" "+place.noun+" "+order[0].name+" then "+order[1].name, func(t *testing.T) {
				before, keys, key := directPostCount(t, rig), rig.KeyRows(t), uuid.NewString()
				for _, caller := range []caller{order[0], order[1], order[0]} {
					want := "reply_to must identify a comment on this owner"
					if caller.told {
						want = post + " is a direct post to your session, not a comment on this " + place.noun +
							": answer it with dispatch message --in-reply-to " + post + " --body ..."
					}
					response := caller.send(t, place.path, key, map[string]any{"body": "An answer.", "reply_to": post})
					apitest.RequireDirectRefusal(t, caller.name+"'s comment", response, http.StatusBadRequest, "INVALID_COMMENT", "")
					if got := refusalMessage(response); got != want || apitest.Replayed(response) {
						t.Errorf("%s is told %q, replayed %t; want %q, judged anew", caller.name, got, apitest.Replayed(response), want)
					}
				}
				if after := directPostCount(t, rig); after != before {
					t.Errorf("the refused comments stored rows: %s, then %s", before, after)
				}
				if after := rig.KeyRows(t); after != keys {
					t.Errorf("the refusals left %d request keys, want the %d before them", after, keys)
				}
			})
		}
		t.Run(place.path[5:7]+" "+place.noun+" another refusal", func(t *testing.T) {
			key, blank := uuid.NewString(), map[string]any{"body": "  "}
			for index, caller := range []caller{s, stranger} {
				response := caller.send(t, place.path, key, blank)
				apitest.RequireDirectRefusal(t, caller.name+"'s blank comment", response, http.StatusBadRequest, "INVALID_COMMENT", "")
				if apitest.Replayed(response) != (index > 0) {
					t.Errorf("%s's blank comment: replayed %t, want %t", caller.name, apitest.Replayed(response), index > 0)
				}
			}
		})
	}
}

// TestAnAnswerToADirectPostThatNamesMentionsStoresNothing: at each route that answers a direct post,
// S's answer and its error report are refused 400 where they name mentions, a list or a value that
// is none, with the code the route gives a refused mention, leaving the post, its attempt and its
// request key as they were, so the answer without them is taken under the same key. T is told only
// that the post is not its own. The routes that also answer a post of an issue or a document take the
// session's answer to one as before, which mentions nobody.
//
// Production change that fails it: the gate passing an answer that names mentions, or refusing them
// for a post that is not direct.
func TestAnAnswerToADirectPostThatNamesMentionsStoresNothing(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	s, stranger := rig.SessionToken(apitest.DirectSession, false), rig.SessionToken(apitest.StrangerSession, false)
	document := testserver.CreateProjectDocument(t, rig.Handler, "REL", "Mention notes", "# Mention notes\n").ID
	mentions := []map[string]any{{"target": "session:" + apitest.StrangerSession}}
	for _, route := range rig.GatedRoutes(t) {
		if !route.Answers {
			continue
		}
		code := "MENTION_INPUT"
		if route.ProjectOf == core.ProjectPathMessageForTest {
			code = "MESSAGE_INPUT"
		}
		t.Run("a direct post/"+route.Name(), func(t *testing.T) {
			text, answer, key := apitest.DirectText("A direct post to S"), apitest.DirectText("S's answer"), uuid.NewString()
			post := rig.Post(t, "v1", apitest.DirectSession, text)
			for _, row := range []struct {
				name     string
				kind     string
				mentions any
			}{
				{"an answer that names T", "body", mentions},
				{"an answer that names a person", "body", []map[string]any{{"target": "person:bob"}}},
				{"an answer whose mentions are no list", "body", "session:" + apitest.StrangerSession},
				{"an error report that names T", "error", mentions},
			} {
				body := withMember(route.BodyMethod(row.kind, answer, 1), "mentions", row.mentions)
				rig.RequireStopped(t, row.name, post, func() *httptest.ResponseRecorder {
					return rig.SendGated(t, route, s, post, 1, key, body)
				}, http.StatusBadRequest, code, text, answer)
				rig.RequireStopped(t, "T's: "+row.name, post, func() *httptest.ResponseRecorder {
					return rig.SendGated(t, route, stranger, post, 1, key, body)
				}, http.StatusForbidden, "REPLY_FORBIDDEN", text, answer)
			}
			taken := rig.SendGated(t, route, s, post, 1, key, withMember(route.BodyMethod("body", answer, 1), "mentions", []any{}))
			if taken.Code != http.StatusCreated {
				t.Errorf("S's answer with an empty list under the same key: status=%d body=%s, want 201", taken.Code, taken.Body.String())
			}
		})
		if strings.HasSuffix(route.Pattern, "/direct-replies") {
			continue
		}
		posts := map[string]func(t *testing.T) string{
			"a post of an issue": func(t *testing.T) string {
				return apitest.CreateIssueMessage(t, rig.Handler, rig.Issue, map[string]any{
					"body": apitest.DirectText("A message on the issue"), "target": "session:" + apitest.DirectSession, "delivery": "steer",
				}, "alice").ID
			},
		}
		if route.ProjectOf == core.ProjectPathCommentForTest {
			posts["a comment of a document"] = func(t *testing.T) string {
				return testserver.PostID(t, rig.AnsweredComment(t, "/api/v1/artifacts/"+document+"/comments", map[string]any{
					"body": apitest.DirectText("A comment on the document"), "mentions": []map[string]any{{"target": "session:" + apitest.DirectSession}},
				}))
			}
		}
		for _, name := range slices.Sorted(maps.Keys(posts)) {
			t.Run(name+"/"+route.Name(), func(t *testing.T) {
				post := posts[name](t)
				testserver.AwaitIntentsSettled(t, rig.Database, post)
				body := withMember(route.BodyMethod("body", apitest.DirectText("S's answer"), 1), "mentions", mentions)
				response := apitest.BearerRequest(t, rig.Handler, route.Method, route.Path(post, 1), withMember(body, "actor", apitest.SessionActorOf(apitest.DirectSession)))
				if response.Code != http.StatusCreated {
					t.Fatalf("S's answer: status=%d body=%s, want 201", response.Code, response.Body.String())
				}
				reply := testserver.PostID(t, response)
				var named int
				if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from comment_mentions where comment_id = $1`, reply).Scan(&named); err != nil {
					t.Fatalf("count the answer's mentions: %v", err)
				}
				if named != 0 {
					t.Errorf("S's answer %s mentions %d parties, want none", reply, named)
				}
			})
		}
	}
}

type judgedGate struct {
	gate  func(*api.ServerForTest, core.ApiRouteForTest, http.HandlerFunc) http.HandlerFunc
	judge func(*api.ServerForTest, context.Context, core.Queryer, core.RuleCaller, *core.RuleStep, []byte) (api.LayerJudgementForTest, error)
}

func (layer judgedGate) requireRefusal(
	t *testing.T, rig *testserver.DirectPostRig, route core.ApiRouteForTest, post, session string, body map[string]any, refused string,
) {
	t.Helper()
	actor := model.Actor{Kind: "session"}
	caller := *core.NewRuleCallerForTest(core.RuleCallerFieldsForTest{Actor: actor, Viewer: *model.ServerViewer})
	sent, err := json.Marshal(withMember(body, "actor", apitest.SessionActorOf(session)))
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(route.Method, directPath(route.Pattern, post, rig.Issue), bytes.NewReader(sent))
	request.Header.Set("Content-Type", "application/json")
	request.SetPathValue("id", post)
	request = core.AdmitCallerForTest(request, *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: actor}))
	request = testserver.VersionedRequest(route, request.WithContext(core.WithHeldViewerForTest(request.Context(), core.RuleCallerViewerForTest(&caller))))
	gate := testserver.GateVerdict(t, func(next http.HandlerFunc) http.HandlerFunc { return layer.gate(rig.Served, route, next) }, request)
	if code := api.HandlerRefusalCodeForTest(&gate.Refusal); gate.Passed != (refused == "") || code != refused {
		t.Errorf("the gate passes %t and refuses with %q, want the refusal %q", gate.Passed, code, refused)
	}
	judged, err := layer.judge(rig.Served, request.Context(), rig.Database.Pool, caller,
		core.NewRuleStepForTest(core.RuleStepFieldsForTest{Route: &route, Path: core.StepPathForTest{"id": post}}), sent)
	judge := testserver.JudgeVerdict(t, rig.Served, request, judged, err)
	if atCall := api.LayerJudgementAtCallForTest(&judged); atCall != nil {
		if gate.Passed || atCall.Code.Name() != api.HandlerRefusalCodeForTest(&gate.Refusal) {
			t.Errorf("the judge leaves %s to the call, and the gate answers %+v", atCall.Code.Name(), gate)
		}
	} else if judge != gate {
		t.Errorf("the gate answers %+v and its judge %+v, want one answer", gate, judge)
	}
}

func TestTheGateOfADirectPostsAnswerIsJudgedAtItsLayer(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	layer := judgedGate{gate: api.ServerGateDeliveryAnswerForTest, judge: api.ServerJudgeDeliveryAnswerForTest}
	post := rig.Post(t, "v1", apitest.DirectSession, "A direct post to S")
	rig.WrittenIn(t, post)
	comment := testserver.PostID(t, rig.AnsweredComment(t, "/api/v1/issues/"+rig.Issue+"/comments", map[string]any{"body": "A comment on the issue"}))
	mentions := []map[string]any{{"target": "session:" + apitest.StrangerSession}}
	question := rig.DefinitionFor(t, apitest.DirectSession, true)

	for _, route := range rig.GatedRoutes(t) {
		body, mentionsRefused, questionRefused := route.BodyMethod("body", "The answer", 1), "", ""
		if route.Answers {
			mentionsRefused, questionRefused = "MENTION_INPUT", route.Forbidden
			if route.ProjectOf == core.ProjectPathMessageForTest {
				mentionsRefused = "MESSAGE_INPUT"
			}
		}
		for _, row := range []struct {
			name, post, session, refused string
			body                         map[string]any
		}{
			{name: "the session of the conversation", post: post, session: apitest.DirectSession, body: body},
			{name: "a session that wrote in it", post: post, session: apitest.ConversationWriter, body: body},
			{name: "a session outside it", post: post, session: apitest.StrangerSession, body: body, refused: route.Forbidden},
			{name: "a session outside it on a post of an issue", post: comment, session: apitest.StrangerSession, body: body},
			{name: "the session of the conversation with mentions", post: post, session: apitest.DirectSession, body: withMember(body, "mentions", mentions),
				refused: mentionsRefused},
			{name: "the writer of a side question", post: question, session: apitest.DirectSession, body: body},
			{name: "a session a side question did not go to", post: question, session: apitest.StrangerSession, body: body, refused: questionRefused},
		} {
			t.Run(route.Name()+"/"+row.name, func(t *testing.T) {
				layer.requireRefusal(t, rig, route.ApiRouteForTest, row.post, row.session, row.body, row.refused)
			})
		}
	}
}

// TestARetryOfADirectPostIsJudgedBeforeItsRequestKeyIsRead: S and T, two sessions of one person,
// send one Retry of a post to S under one key. T is refused before S made it and after, with no
// attempt and nothing kept, and S gets its own attempt and then that attempt again. A session that
// wrote in the conversation retries no more than T.
func TestARetryOfADirectPostIsJudgedBeforeItsRequestKeyIsRead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	layer := judgedGate{gate: api.ServerGateDeliveryRetryForTest, judge: api.ServerJudgeDeliveryRetryForTest}
	token := func(session string) string {
		name, answer := "a-person-scoped-token-of-"+session, apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
		answer.Session = session
		rig.Broker.Says(name, answer)
		return name
	}
	s, stranger := token(apitest.DirectSession), token(apitest.StrangerSession)
	comment := testserver.PostID(t, rig.AnsweredComment(t, "/api/v1/issues/"+rig.Issue+"/comments", map[string]any{"body": "A comment on the issue"}))
	retried := 0
	for _, route := range api.ServerRoutesForTest(rig.Served) {
		row := apitest.DirectPostRoutes[route.Method+" "+route.Pattern]
		if row.Rule != apitest.RuleRetry {
			continue
		}
		retried++
		t.Run(route.Method+" "+strings.ReplaceAll(route.Pattern, "/", "."), func(t *testing.T) {
			text, key := apitest.DirectText("A direct post to S"), uuid.NewString()
			post := rig.Post(t, "v1", apitest.DirectSession, text)
			rig.WrittenIn(t, post)
			send := func(token string) *httptest.ResponseRecorder {
				return rig.SendUnderKey(t, token, route.Method, directPath(route.Pattern, post, rig.Issue), key, row.Body(""))
			}
			stop := func(what string) {
				t.Helper()
				rig.RequireStopped(t, what, post, func() *httptest.ResponseRecorder { return send(stranger) }, http.StatusForbidden, "THREAD_FORBIDDEN", text)
			}
			stop("T's Retry under the key S uses next")
			own := send(s)
			if attempt := rig.RequireRetried(t, "S's Retry", post, own).Attempt; attempt != 2 || apitest.Replayed(own) {
				t.Errorf("S's Retry under the key T was refused under: attempt %d, replayed=%t, want a new attempt 2", attempt, apitest.Replayed(own))
			}
			stop("T's repeat of S's Retry")
			again := send(s)
			if attempt := rig.RequireRetried(t, "S's repeat", post, again).Attempt; attempt != 2 || !apitest.Replayed(again) {
				t.Errorf("S's repeat: attempt %d, replayed=%t, want its attempt 2 again", attempt, apitest.Replayed(again))
			}

			layer.requireRefusal(t, rig, route, post, apitest.DirectSession, row.Body(""), "")
			layer.requireRefusal(t, rig, route, post, apitest.StrangerSession, row.Body(""), "THREAD_FORBIDDEN")
			layer.requireRefusal(t, rig, route, post, apitest.ConversationWriter, row.Body(""), "THREAD_FORBIDDEN")
			layer.requireRefusal(t, rig, route, comment, apitest.StrangerSession, row.Body(""), "")
		})
	}
	if retried == 0 {
		t.Fatal("the route table holds no Retry of a post")
	}
}
