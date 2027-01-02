//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const actorWriter = "session-actor-writer"

// An actor's id is stored unchanged. Author checks still compare exact session identities: a
// spelling with a CR is not the plain author's id, but it can write and correct its own post.
func TestABodyActorIDWithALoneCRWarnsAndKeepsExactIdentity(t *testing.T) {
	t.Parallel()
	live := &apitest.LiveRegistry{}
	handler, database, _ := testserver.ClaimHandler(t, live)
	as := func(session string, body map[string]any) map[string]any {
		body["actor"] = apitest.AnswersActor(session)
		return body
	}
	projects := 0
	issue := func(t *testing.T) string {
		t.Helper()
		projects++
		return apitest.CreateInteractionIssue(t, handler, fmt.Sprintf("CA%c%c", 'A'+projects/26, 'A'+projects%26), "A session's writes", "A spec\n").Key
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		for _, kind := range []string{"comments", "messages", "asks"} {
			for _, method := range []string{http.MethodPatch, http.MethodDelete} {
				if kind == "asks" && method == http.MethodDelete {
					continue
				}
				t.Run(method+" "+prefix+"/"+kind+"/{id}", func(t *testing.T) {
					key := issue(t)
					create := func(writer string) string {
						t.Helper()
						if kind == "asks" {
							return testserver.OpenAskAs(t, handler, key, writer, "Ship it today?")
						}
						return testserver.CreatedID(t, apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/"+kind, as(writer, map[string]any{"body": "The first words."})))
					}
					edit := func(id, writer string) *httptest.ResponseRecorder {
						body := map[string]any{}
						if method == http.MethodPatch {
							if kind == "asks" {
								body["question"] = "Ship it tonight?"
							} else {
								body["body"] = "The second words."
							}
						}
						return apitest.SessionRequest(t, handler, method, prefix+"/"+kind+"/"+id, as(writer, body))
					}
					table := kind
					if kind == "messages" {
						table = "comments"
					}
					snapshot := func(id string) string {
						return apitest.StoredText(t, database, "the post", `select to_jsonb(p)::text from `+table+` p where id = $1::uuid`, id)
					}
					event := strings.TrimSuffix(table, "s") + ".edited"
					if method == http.MethodDelete {
						event = strings.TrimSuffix(table, "s") + ".deleted"
					}
					id := create(actorWriter)
					before := snapshot(id)
					events := apitest.IssueEventCount(t, database, key, event)
					for _, writer := range loneCRForms(actorWriter) {
						response := edit(id, writer)
						apitest.RequireRefused(t, response, http.StatusForbidden, "NOT_AUTHOR")
						if snapshot(id) != before || apitest.IssueEventCount(t, database, key, event) != events {
							t.Fatal("another identity changed the post or appended an event")
						}
					}
					for _, writer := range identifierForms(actorWriter) {
						own := create(writer)
						if got := apitest.StoredText(t, database, "the post's author", `select author->>'id' from `+table+` where id = $1::uuid`, own); got != writer {
							t.Errorf("author = %q, want %q", got, writer)
						}
						response := edit(own, writer)
						apitest.WantStatus(t, "the exact author's correction", response, http.StatusOK)
						if method == http.MethodDelete {
							if apitest.CountRows(t, database, `select count(*) from `+table+` where id = $1::uuid and deleted_at is not null`, own) != 1 {
								t.Fatal("the post is not deleted")
							}
						} else {
							column, want := "body", "The second words."
							if kind == "asks" {
								column, want = "question", "Ship it tonight?"
							}
							if got := apitest.StoredText(t, database, "the correction", `select `+column+` from `+table+` where id = $1::uuid`, own); got != want {
								t.Errorf("corrected text = %q, want %q", got, want)
							}
						}
						if got := apitest.LatestEventActor(t, database, key, event).ID; got != writer {
							t.Errorf("event actor = %q, want %q", got, writer)
						}
					}
				})
			}
		}
		t.Run(prefix+" claim and release", func(t *testing.T) {
			key := issue(t)
			apitest.WantStatus(t, "move the claimable issue", apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{"status": "todo"}, "alice"), http.StatusOK)
			method := map[string]string{"/api/v1": http.MethodPost, "/api/v2": http.MethodPut}[prefix]
			for _, writer := range identifierForms(actorWriter) {
				live.Set(writer)
				for _, verb := range []string{method, http.MethodDelete} {
					response := apitest.BearerRequest(t, handler, verb, prefix+"/issues/"+key+"/claim", as(writer, map[string]any{}))
					apitest.WantStatus(t, "the exact holder's claim write", response, http.StatusOK)
					want, event := writer, "issue.claimed"
					if verb == http.MethodDelete {
						want, event = "", "issue.released"
					}
					if got := apitest.StoredText(t, database, "the claim holder", `select coalesce(claimed_by->>'id', '') from issues where key = $1`, key); got != want {
						t.Errorf("holder = %q, want %q", got, want)
					}
					if got := apitest.LatestEventActor(t, database, key, event).ID; got != writer {
						t.Errorf("event actor = %q, want %q", got, writer)
					}
				}
			}
		})
		t.Run(prefix+" retract", func(t *testing.T) {
			key := issue(t)
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+key, "verification.md", apitest.TwoChecks)
			result := apitest.RecordResultAsSession(t, handler, key, actorWriter, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil))
			method := http.MethodPost
			if prefix == "/api/v2" {
				method = http.MethodPut
			}
			send := func(id, writer string) *httptest.ResponseRecorder {
				if prefix == "/api/v1" {
					return apitest.RetractAsSession(t, handler, id, writer, "The run used the wrong commit.")
				}
				return apitest.BearerRequest(t, handler, method, prefix+"/results/"+id+"/state", as(writer, map[string]any{"state": "retracted", "reason": "The run used the wrong commit."}))
			}
			for _, writer := range loneCRForms(actorWriter) {
				response := send(result.ID, writer)
				apitest.RequireRefused(t, response, http.StatusForbidden, "RETRACTION_FORBIDDEN")
				if _, stands := apitest.StoredRetraction(t, database, result.ID); stands || apitest.RetractionEventsOn(t, database, key) != 0 {
					t.Fatal("another identity retracted the result")
				}
			}
			for _, writer := range identifierForms(actorWriter) {
				own := apitest.RecordResultAsSession(t, handler, key, writer, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil))
				response := send(own.ID, writer)
				apitest.WantStatus(t, "the recording session's retraction", response, map[string]int{"/api/v1": http.StatusCreated, "/api/v2": http.StatusOK}[prefix])
				if retraction, stands := apitest.StoredRetraction(t, database, own.ID); !stands || retraction.Session != writer {
					t.Errorf("retraction = %+v, stands %t, want session %q", retraction, stands, writer)
				}
				if got := apitest.LatestEventActor(t, database, key, "result.retracted").ID; got != writer {
					t.Errorf("event actor = %q, want %q", got, writer)
				}
			}
		})
	}
	for _, kind := range []string{"asks", "comments"} {
		t.Run("PUT /api/v2/"+kind+"/{id}/state resolved", func(t *testing.T) {
			key := issue(t)
			for _, writer := range identifierForms(actorWriter) {
				id := ""
				body := map[string]any{"state": "resolved"}
				resolver, event := "select resolved_by->>'id' from comments where id = $1::uuid", "comment.resolved"
				if kind == "asks" {
					id = testserver.OpenAskAs(t, handler, key, "session-asker", "Ship it?")
					body["reason"] = "Settled in the thread."
					resolver, event = "select resolution->'actor'->>'id' from ask_answers where ask_id = $1::uuid", "ask.resolved"
				} else {
					id = testserver.CreatedID(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Which day do we cut the release?"}, "alice"))
				}
				response := apitest.BearerRequest(t, handler, http.MethodPut, "/api/v2/"+kind+"/"+id+"/state", as(writer, body))
				apitest.WantStatus(t, "resolve", response, http.StatusOK)
				if got := apitest.StoredText(t, database, "the resolver", resolver, id); got != writer {
					t.Errorf("resolver = %q, want %q", got, writer)
				}
				if got := apitest.LatestEventActor(t, database, key, event).ID; got != writer {
					t.Errorf("event actor = %q, want %q", got, writer)
				}
			}
		})
	}
}

// Follower paths keep their existing trims. The trimmed id is the stored key and event's id.
func TestAFollowerPathSessionWithALoneCRWarnsAndKeepsItsTrim(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	projects := 0
	issue := func(t *testing.T) string {
		t.Helper()
		projects++
		return apitest.CreateInteractionIssue(t, handler, fmt.Sprintf("CF%c%c", 'A'+projects/26, 'A'+projects%26), "Followers of an ask or thread", "A spec\n").Key
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		t.Run(prefix+" asks", func(t *testing.T) {
			key := issue(t)
			ask := testserver.OpenAskAs(t, handler, key, "session-asker", "Ship it?")
			for _, sent := range identifierForms("session-follower") {
				trimmed := strings.TrimSpace(sent)
				legacy := strings.ContainsAny(trimmed, "\r\n")
				for _, method := range []string{http.MethodPut, http.MethodDelete} {
					if legacy && method == http.MethodDelete {
						apitest.SeedExec(t, database, "a legacy ask follower",
							`insert into ask_followers (ask_id, session_id) values ($1, $2)`, ask, trimmed)
					}
					before := apitest.CountRows(t, database, `select count(*) from events where type like 'ask.follower_%' and payload->>'ask_id' = $1 and payload->>'session_id' = $2`, ask, trimmed)
					response := apitest.DispatchRequest(t, handler, method, prefix+"/asks/"+ask+"/followers/"+url.PathEscape(sent), nil, "alice")
					if legacy && method == http.MethodPut {
						apitest.WantStatus(t, "the follower write", response, http.StatusBadRequest)
						if n := apitest.CountRows(t, database, `select count(*) from ask_follows where ask_id = $1::uuid and session_id = $2`, ask, trimmed); n != 0 {
							t.Errorf("followers under invalid ID %q = %d, want none", trimmed, n)
						}
						if n := apitest.CountRows(t, database, `select count(*) from events where type like 'ask.follower_%' and payload->>'ask_id' = $1 and payload->>'session_id' = $2`, ask, trimmed); n != before {
							t.Errorf("invalid follower write appended %d events, want none", n-before)
						}
						continue
					}
					status, rows := http.StatusNoContent, int64(0)
					if method == http.MethodPut {
						rows = 1
						if prefix == "/api/v2" {
							status = http.StatusOK
						}
					}
					apitest.WantStatus(t, "the follower write", response, status)
					if n := apitest.CountRows(t, database, `select count(*) from ask_follows where ask_id = $1::uuid and session_id = $2`, ask, trimmed); n != rows {
						t.Errorf("followers under %q = %d, want %d", trimmed, n, rows)
					}
					if n := apitest.CountRows(t, database, `select count(*) from events where type like 'ask.follower_%' and payload->>'ask_id' = $1 and payload->>'session_id' = $2`, ask, trimmed); n != before+1 {
						t.Errorf("follower events = %d, want %d", n, before+1)
					}
				}
			}
		})
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		t.Run(prefix+" comment thread", func(t *testing.T) {
			key := issue(t)
			root := testserver.CreatedID(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Which day do we cut the release?"}, "alice"))
			for _, sent := range identifierForms("session-follower") {
				trimmed := strings.TrimSpace(sent)
				legacy := strings.ContainsAny(trimmed, "\r\n")
				for _, method := range []string{http.MethodPut, http.MethodDelete} {
					if legacy && method == http.MethodDelete {
						storetest.FollowThreads(t, database, storetest.ThreadFollow{Root: root, Session: trimmed, Follows: true})
					}
					before := apitest.CountRows(t, database, `select count(*) from events where type like 'thread.follower_%' and payload->>'comment_id' = $1 and payload->>'session_id' = $2`, root, trimmed)
					response := apitest.DispatchRequest(t, handler, method, prefix+"/comments/"+root+"/followers/"+url.PathEscape(sent), nil, "alice")
					if legacy && method == http.MethodPut {
						apitest.WantStatus(t, "the thread choice", response, http.StatusBadRequest)
						if n := apitest.CountRows(t, database, `select count(*) from graph_tuples where from_kind = 'comment' and from_id = $1 and kind = 'followed_by' and to_id = $2`, root, trimmed); n != 0 {
							t.Errorf("choices under invalid ID %q = %d, want none", trimmed, n)
						}
						if n := apitest.CountRows(t, database, `select count(*) from events where type like 'thread.follower_%' and payload->>'comment_id' = $1 and payload->>'session_id' = $2`, root, trimmed); n != before {
							t.Errorf("invalid thread choice appended %d events, want none", n-before)
						}
						continue
					}
					status := http.StatusNoContent
					if method == http.MethodPut && prefix == "/api/v2" {
						status = http.StatusOK
					}
					apitest.WantStatus(t, "the thread choice", response, status)
					if n := apitest.CountRows(t, database, `select count(*) from (select asserted from graph_tuples where from_kind = 'comment' and from_id = $1 and kind = 'followed_by' and to_id = $2 order by seq desc limit 1) newest where asserted = $3`, root, trimmed, method == http.MethodPut); n != 1 {
						t.Errorf("newest links under %q that say what the command said = %d, want 1", trimmed, n)
					}
					if n := apitest.CountRows(t, database, `select count(*) from events where type like 'thread.follower_%' and payload->>'comment_id' = $1 and payload->>'session_id' = $2`, root, trimmed); n != before+1 {
						t.Errorf("choice events = %d, want %d", n, before+1)
					}
				}
			}
		})
	}
}

// Personal tokens keep the existing session trims in both the query and the body. Equal v2
// answered and declined PUTs keep their old act and append no event, even if the new id holds a CR.
func TestAnActSessionWithALoneCRWarnsAndKeepsItsTrimAndNoOp(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
	projects := 0
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		for _, state := range []string{"answered", "declined"} {
			for _, field := range []string{"session", "actor.id"} {
				t.Run(prefix+" "+state+" "+field, func(t *testing.T) {
					projects++
					key := apitest.CreateInteractionIssue(t, handler, fmt.Sprintf("CS%c%c", 'A'+projects/26, 'A'+projects%26), "An agent acting for its person", "A spec\n").Key
					method, pattern := http.MethodPut, prefix+"/asks/{id}/state"
					if prefix == "/api/v1" {
						method = http.MethodPost
						if state == "answered" {
							pattern = prefix + "/asks/{id}/answer"
						} else {
							pattern = prefix + "/asks/{id}/decline"
						}
					}
					send := func(ask, session string) *httptest.ResponseRecorder {
						body := map[string]any{}
						if state == "answered" {
							body["selected"], body["expected_edited_at"] = []string{"Yes"}, nil
						} else if prefix == "/api/v1" {
							body["note"] = "No view."
						} else {
							body["reason"] = "No view."
						}
						if prefix == "/api/v2" {
							body["state"] = state
						}
						path := strings.ReplaceAll(pattern, "{id}", ask)
						if field == "session" {
							path += "?session=" + url.QueryEscape(session)
						} else {
							body["actor"] = apitest.AnswersActor(session)
						}
						return apitest.AgentRequest(t, handler, method, path, body, token.Token)
					}
					actOf := func(ask string) *model.ActorAct {
						if state == "answered" {
							return apitest.StoredAskAnswer(t, database, ask).Act
						}
						return apitest.StoredAskResolution(t, database, ask).Actor.Act
					}
					for index, sent := range append(identifierForms(apitest.ActingSession), "\r") {
						ask := testserver.OpenAskAs(t, handler, key, "session-asking", fmt.Sprintf("Which option, %d?", index))
						response := send(ask, sent)
						apitest.WantStatus(t, "the person's act", response, http.StatusOK)
						if act := actOf(ask); act == nil || act.Session != strings.TrimSpace(sent) {
							t.Fatalf("act = %+v, want session %q", act, strings.TrimSpace(sent))
						}
						if prefix == "/api/v2" {
							column := "answer"
							if state == "declined" {
								column = "resolution"
							}
							before := apitest.StoredText(t, database, "the stored act", `select `+column+`::text from ask_answers where ask_id = $1::uuid`, ask)
							events := apitest.CountRows(t, database, `select count(*) from events where issue_key = $1 and type in ('ask.answered', 'ask.resolved')`, key)
							for _, again := range identifierForms(apitest.ActingSession) {
								response := send(ask, again)
								apitest.WantStatus(t, "an equal PUT", response, http.StatusOK)
								if apitest.StoredText(t, database, "the old act", `select `+column+`::text from ask_answers where ask_id = $1::uuid`, ask) != before || apitest.CountRows(t, database, `select count(*) from events where issue_key = $1 and type in ('ask.answered', 'ask.resolved')`, key) != events {
									t.Fatal("an equal PUT changed the act or appended an event")
								}
							}
						}
					}
				})
			}
		}
	}
}
