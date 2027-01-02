//go:build testhooks

package inbox_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type projectToken struct {
	name  string
	acts  bool
	actor map[string]any
	send  func(method, path string, body any) *httptest.ResponseRecorder
}

func (rig seenRig) projectTokens(t *testing.T, project string) []projectToken {
	t.Helper()
	var tokens []projectToken
	add := func(name string, acts bool, answer func(jkt string) ciphertoken.Introspection) {
		caller := testserver.NewBrokerCaller(t)
		said := answer(caller.Jkt)
		said.Person, said.Projects = seenReader, []string{project}
		rig.broker.Broker.Says(name, said)
		tokens = append(tokens, projectToken{name, acts, nil, func(method, path string, body any) *httptest.ResponseRecorder {
			t.Helper()
			return rig.broker.Serve(caller.Presenting(t, method, path, name, body))
		}})
	}
	add("a token bound to the project", false, apitest.LiveNamedToken)
	add("a token bound to the project that asks for the person scope", false, func(jkt string) ciphertoken.Introspection {
		answer := apitest.LiveNamedToken(jkt)
		answer.Scope = model.ScopePerson
		return answer
	})
	add("the token of the project's daemon", false, func(jkt string) ciphertoken.Introspection {
		return testserver.LiveDaemonTokenOf(jkt, project)
	})
	add("a token that files the project's issues", false, func(jkt string) ciphertoken.Introspection {
		return apitest.LiveIssueCreateToken(jkt, project, "ses-files")
	})
	add("a results token of the project", false, func(jkt string) ciphertoken.Introspection { return apitest.ResultsOnlyToken(jkt, project) })
	delegated := testserver.NewBrokerCaller(t)
	rig.broker.Broker.SaysRaw("a delegated token", strings.NewReplacer("ACME", project, `"alice"`, `"`+seenReader+`"`).Replace(
		apitest.DelegationWireAnswer(t, delegated.Jkt, "ses-delegated")))
	tokens = append(tokens, projectToken{"a delegated token of the project", false, nil, func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		return rig.broker.Serve(delegated.Presenting(t, method, path, "a delegated token", body))
	}})
	add("a person's agent that lists the project", true, apitest.PersonScopedTokenAnswer)
	add("a confirmed sign-in that lists the project", true, apitest.SignInApproveAnswer)
	add("a consented token that lists the project", true, func(jkt string) ciphertoken.Introspection {
		return apitest.ConsentedToken(jkt, model.ScopePerson)
	})
	personal := testserver.PersonalTokenOwnedBy(t, rig.database, seenReader, model.ScopePerson)
	apitest.SeedExec(t, rig.database, "list one project on the reader's token", `update agent_tokens set projects = $1 where owner = $2`, []string{project}, seenReader)
	return append(tokens, projectToken{"a personal token that lists the project", true, apitest.NamedSession("ses-personal"), func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.BearerTokenRequest(t, rig.handler, method, path, personal, body)
	}})
}

func (rig seenRig) forgetMarks(t *testing.T) {
	t.Helper()
	for _, table := range []string{"user_agent_comment_thread_dismissed", "user_ask_snooze", "user_document_reads", "user_issue_state", "user_agent_reply_read", "agreements"} {
		apitest.SeedExec(t, rig.database, "forget the reader's marks", `delete from `+table+` where login = $1`, seenReader)
	}
	apitest.SeedExec(t, rig.database, "forget the reader's threads", `update user_threads set read_through = '2000-01-01', dismissed_at = null where login = $1`, seenReader)
}

// TestATokenOfOneProjectMarksAPublicOneThatItDoesNotList, like the two tests after it, names things of another project with
// each token that names one. A token that is bound to its project acts for no person, so it writes no mark at all. One that
// lists its project acts for its person, and its list closes no public project to it, as on every other write: a write of the
// issue itself stands beside the marks to hold the two to one rule.
func TestATokenOfOneProjectMarksAPublicOneThatItDoesNotList(t *testing.T) {
	t.Parallel()
	requireMarksInAnotherProject(t, true, func(seenRig) {})
}

// TestATokenOfOneProjectWritesNoMarkInAnotherThatItDoesNotReach holds each token out of a private project that it does not
// list, though its person is on the project's list.
func TestATokenOfOneProjectWritesNoMarkInAnotherThatItDoesNotReach(t *testing.T) {
	t.Parallel()
	requireMarksInAnotherProject(t, false, func(rig seenRig) { rig.makePrivate(t) })
}

// TestATokenOfALimitedMemberWritesNoMarkBesideItsProject holds each token to its list where its person is a limited member,
// though that person reads the other project.
func TestATokenOfALimitedMemberWritesNoMarkBesideItsProject(t *testing.T) {
	t.Parallel()
	requireMarksInAnotherProject(t, false, func(rig seenRig) {
		rig.makePrivate(t)
		for _, project := range []string{countsPublicProject, countsPrivateProject} {
			testserver.SeedMember(t, rig.database, rig.deps, seenReader, "restricted", project)
		}
	})
}

func requireMarksInAnotherProject(t *testing.T, reaches bool, arrange func(rig seenRig)) {
	t.Helper()
	rig := newSeenRig(t)
	targets, other := rig.markTargets(t), rig.issue(t, countsPrivateProject)
	question := apitest.CreateAnswerListAsk(t, rig.handler, other, "When do we light it?")
	apitest.AnswerPartAsk(t, rig.handler, question, seenReader, nil, "At noon.")
	answer := apitest.AnswerEventIDsOf(t, rig.database, question.ID)[0]
	replied := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+targets["issue"].hidden+"/comments",
		map[string]any{"body": "I light it.", "ask_id": targets["question"].hidden}, seenReader)
	apitest.RequireTaken(t, "the reader's reply in the thread of the question", replied, http.StatusCreated)
	type request struct {
		name string
		send func(token projectToken) *httptest.ResponseRecorder
	}
	passedOver := []string{"PATCH one of the direct conversation", "PATCH many of the direct conversation"}
	items, requests := []map[string]any{}, []request{}
	for _, name := range slices.Sorted(maps.Keys(targets)) {
		target := targets[name]
		if name != "thread of a question" {
			items = append(items, seenMark(target.kind, target.hidden, target.mark))
		}
		requests = append(requests, request{"PATCH one of the " + name, func(token projectToken) *httptest.ResponseRecorder {
			return token.send(http.MethodPatch, "/api/v2/me/marks/"+target.kind+"/"+target.hidden, target.mark)
		}}, request{"PATCH many of the " + name, func(token projectToken) *httptest.ResponseRecorder {
			return token.send(http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []map[string]any{seenMark(target.kind, target.hidden, target.mark)}})
		}})
	}
	agreement := seenMark("answer", strconv.FormatInt(answer, 10), map[string]any{"agreed": true})
	items = append(items, agreement)
	requests = append(requests, request{"PATCH many of the answer", func(token projectToken) *httptest.ResponseRecorder {
		return token.send(http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []map[string]any{agreement}})
	}}, request{"PATCH many of all", func(token projectToken) *httptest.ResponseRecorder {
		return token.send(http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": items})
	}}, request{"PATCH by a filter", func(token projectToken) *httptest.ResponseRecorder {
		return token.send(http.MethodPatch, "/api/v2/me/marks", map[string]any{"filter": map[string]any{"project": []string{countsPrivateProject}},
			"set": map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339Nano)}})
	}}, request{"PUT /api/v1/asks/{id}/agreement", func(token projectToken) *httptest.ResponseRecorder {
		return token.send(http.MethodPut, "/api/v1/asks/"+question.ID+"/agreement", map[string]any{"answer_event_id": answer, "agreed": true})
	}})
	tokens := rig.projectTokens(t, countsPublicProject)
	if reaches {
		tokens = append(tokens, projectToken{"the person's own sign-in", true, nil, func(method, path string, body any) *httptest.ResponseRecorder {
			t.Helper()
			return rig.send(t, method, path, body)
		}})
	}
	arrange(rig)
	rig.forgetMarks(t)
	for _, token := range tokens {
		named := map[string]any{"title": "A title by " + token.name}
		if token.actor != nil {
			named["actor"] = token.actor
		}
		title := token.send(http.MethodPatch, "/api/v2/issues/"+other, named)
		if token.acts && (title.Code == http.StatusOK) != reaches {
			t.Errorf("%s: a new title of the issue answers %d %s, want it taken: %t", token.name, title.Code, title.Body.String(), reaches)
		}
		if title.Code == http.StatusOK {
			rig.forgetMarks(t)
		}
		before := rig.storedMarks(t)
		for _, asked := range requests {
			got := asked.send(token)
			wrote := !maps.Equal(rig.storedMarks(t), before)
			if want := token.acts && reaches && !slices.Contains(passedOver, asked.name); wrote != want {
				t.Errorf("%s: %s answers %d %s, written: %t, want %t", token.name, asked.name, got.Code, got.Body.String(), wrote, want)
			}
			if !token.acts && got.Code != http.StatusForbidden {
				t.Errorf("%s: %s answers %d %s, want 403", token.name, asked.name, got.Code, got.Body.String())
			}
			if wrote {
				rig.forgetMarks(t)
				before = rig.storedMarks(t)
			}
		}
	}
}

// TestATokenOfOneProjectListsNoMarkOnAThingOfAnotherThatItDoesNotReach names a thing of another project in the
// query, of each kind, with a mark of the person on it and without one. What a token does not reach is left out as a thing
// that does not exist is.
func TestATokenOfOneProjectListsNoMarkOnAThingOfAnotherThatItDoesNotReach(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	targets, items := rig.markTargets(t), []map[string]any{}
	targets["answer"] = seenMarkTarget{"answer", rig.answerIn(t, countsPrivateProject), "999999999", map[string]any{"agreed": true}}
	targets["agent"] = seenMarkTarget{"agent", seenSessions[countsPrivateProject], "session-nobody-recorded", map[string]any{"pinned": true}}
	for name, target := range targets {
		if name != "thread of a question" {
			items = append(items, seenMark(target.kind, target.hidden, target.mark))
		}
	}
	tokens := rig.projectTokens(t, countsPublicProject)
	require := func(state string, admitted, reaches bool) {
		t.Helper()
		for _, token := range tokens {
			for name, target := range targets {
				list := "/api/v2/me/marks?kind=" + target.kind + "&ids="
				got, absent := token.send(http.MethodGet, list+target.hidden, nil), token.send(http.MethodGet, list+target.missing, nil)
				if !token.acts || !admitted {
					for _, answer := range []*httptest.ResponseRecorder{got, absent} {
						if answer.Code != http.StatusForbidden {
							t.Errorf("%s, %s: the list of the %s answers %d %s, want 403", state, token.name, name, answer.Code, answer.Body.String())
						}
					}
					continue
				}
				apitest.RequireTaken(t, state+", "+token.name+": the list of the "+name, got, http.StatusOK)
				page := apitest.DecodeBody[listedMarks](t, got)
				if reaches && (page.Total != 1 || !slices.Equal(markIDs(t, page.Items), []string{target.hidden})) {
					t.Errorf("%s, %s: the list of the %s is %s, want its one row", state, token.name, name, got.Body.String())
				}
				if !reaches {
					if page.Total != 0 || len(page.Items) != 0 {
						t.Errorf("%s, %s: the list of the %s is %s, want no row", state, token.name, name, got.Body.String())
					}
					for _, difference := range apitest.AnswerDifferences(got, absent, strings.NewReplacer(target.missing, target.hidden)) {
						t.Errorf("%s, %s: the list of the %s against one of a thing that does not exist: %s", state, token.name, name, difference)
					}
				}
			}
		}
	}
	require("the other project is public", true, true)
	apitest.RequireTaken(t, "the person's marks", rig.send(t, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": items}), http.StatusOK)
	require("the other project is public and its things are marked", true, true)
	rig.makePrivate(t)
	require("the other project is private, its things are marked and the person is on its list", true, false)
	rig.forgetMarks(t)
	require("the other project is private and the person is on its list", true, false)
	for _, project := range []string{countsPublicProject, countsPrivateProject} {
		testserver.SeedMember(t, rig.database, rig.deps, seenReader, "restricted", project)
	}
	require("the person is a limited member of both", false, false)
}
