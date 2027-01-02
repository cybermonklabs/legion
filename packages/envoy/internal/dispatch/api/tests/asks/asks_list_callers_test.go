//go:build testhooks

package asks_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func idsOfAsks(page askroutes.AskListV2) []string {
	ids := make([]string, 0, len(page.Items))
	for _, ask := range page.Items {
		ids = append(ids, ask.ID)
	}
	slices.Sort(ids)
	return ids
}

// TestTheListOfAsksCountsWhatALimitedMemberReads opens asks in a project of a limited member and in another
// one. A full member, who reads both, is the control of each list.
func TestTheListOfAsksCountsWhatALimitedMemberReads(t *testing.T) {
	t.Parallel()
	const seen, unseen, missing, member, session, unknown = "LMSEEN", "LMOTHER", "LMNONE", apitest.AccessRestricted, "ses_c3c3c3c3c3c3", "nobody@example.com"
	world, takeCut := testserver.NewAsOfThreadWorld(t, seen)
	deps := *api.ServerDepsForTest(world.Served)
	apitest.AsOfWrite(t, world.Handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": unseen, "name": "Asks of another project"}, "alice")
	apitest.AsOfWrite(t, world.Handler, http.MethodPatch, "/api/v2/projects/"+unseen, map[string]any{"default_assignee": "alice"}, "alice")
	other := apitest.AsOfIssue(t, world.Handler, map[string]any{"project": unseen, "title": "Work of another project"}).Key
	var mine, every []string
	for _, question := range []string{"Which day?", "Which hour?", "Which room?"} {
		mine = append(mine, testserver.OpenAskAs(t, world.Handler, world.Issue, session, question))
	}
	every = append(every, mine...)
	for _, question := range []string{"Which colour?", "Which size?"} {
		every = append(every, testserver.OpenAskAs(t, world.Handler, other, session, question))
	}
	slices.Sort(mine)
	slices.Sort(every)
	testserver.SeedMember(t, deps.Store, deps, member, "restricted", seen)
	cut := takeCut()

	read := func(t *testing.T, query string, past bool, login string) *httptest.ResponseRecorder {
		t.Helper()
		target := "/api/v2/asks?" + query
		if past {
			target = testserver.WithAsOf(t, target, cut)
		}
		answer := apitest.DispatchRequest(t, world.Handler, http.MethodGet, target, nil, login)
		apitest.RequireTaken(t, "GET "+target+" as "+login, answer, http.StatusOK)
		if at := answer.Header().Get(contracts.DispatchAsOfHeader); past && at != cut.String() {
			t.Fatalf("GET %s answers as of %q, want %s", target, at, cut)
		}
		return answer
	}
	requireLists := func(t *testing.T) {
		t.Helper()
		for _, list := range []struct {
			query string
			past  bool
			full  []string
		}{
			{"sort=created_at", false, every},
			{"sort=priority", false, every},
			{"project=" + seen, false, mine},
			{"project=" + seen + "&project=" + unseen, false, every},
			{"waiting_on=alice", false, every},
			{"author_session=" + session, false, every},
			{"state=all&waiting_on=alice&author_session=" + session, false, every},
			{"sort=created_at&project=" + seen, true, mine},
			{"sort=created_at&author_session=" + session, true, every},
		} {
			if full := apitest.DecodeBody[askroutes.AskListV2](t, read(t, list.query, list.past, "alice")); full.Total != len(list.full) || !slices.Equal(idsOfAsks(full), list.full) {
				t.Errorf("?%s, at the cut %t, lists %v of %d to a full member, want %v", list.query, list.past, idsOfAsks(full), full.Total, list.full)
			}
			var paged []string
			for _, offset := range []string{"0", "2"} {
				answer := read(t, list.query+"&limit=2&offset="+offset, list.past, member)
				if strings.Contains(answer.Body.String(), unseen) {
					t.Errorf("?%s, at the cut %t, names %s to a limited member: %s", list.query, list.past, unseen, answer.Body)
				}
				page := apitest.DecodeBody[askroutes.AskListV2](t, answer)
				if page.Total != len(mine) || page.Count != len(mine) || page.WaitingOnHuman+page.WaitingOnAgent != len(mine) {
					t.Errorf("?%s at offset %s, at the cut %t, counts total %d, count %d, %d on a person and %d on an agent to a limited member, want %d asks",
						list.query, offset, list.past, page.Total, page.Count, page.WaitingOnHuman, page.WaitingOnAgent, len(mine))
				}
				paged = append(paged, idsOfAsks(page)...)
			}
			if slices.Sort(paged); !slices.Equal(paged, mine) {
				t.Errorf("?%s, at the cut %t, lists %v to a limited member, want %v", list.query, list.past, paged, mine)
			}
		}
		for _, past := range []bool{false, true} {
			of := func(project string) askroutes.AskListV2 {
				t.Helper()
				page := apitest.DecodeBody[askroutes.AskListV2](t, read(t, "sort=created_at&project="+project, past, member))
				page.AsOf = ""
				return page
			}
			if hidden, none := of(unseen), of(missing); hidden.Total != 0 || len(hidden.Items) != 0 || hidden.Count != none.Count || none.Total != 0 || len(none.Items) != 0 {
				t.Errorf("the list of %s, at the cut %t, is %+v, want it as that of a project that does not exist: %+v", unseen, past, hidden, none)
			}
		}
	}
	t.Run("while no project is private", requireLists)
	t.Run("an address that nobody signed in with", func(t *testing.T) {
		if page := apitest.DecodeBody[askroutes.AskListV2](t, read(t, "waiting_on="+unknown, false, member)); page.Total != 0 || len(page.Items) != 0 {
			t.Errorf("a limited member reads %d asks that wait on %s, want none", page.Total, unknown)
		}
		refused := apitest.DispatchRequest(t, world.Handler, http.MethodGet, "/api/v2/asks?waiting_on="+unknown, nil, "alice")
		apitest.RequireRefused(t, refused, http.StatusBadRequest, "ASSIGNEE_NOT_ALLOWED")
	})
	testserver.MakeProjectPrivate(t, deps.Store, deps, unseen)
	t.Run("while the other project is private", requireLists)
}

// TestTheListOfAsksAgreesWithTheReadsOfSingleAsksForACallerWithNoSignIn reads with a token of a person who
// never signed in: each ask of the list is read by its id, and the list of its issue, which has no past
// time, holds the same asks. With a private project no read gives any.
func TestTheListOfAsksAgreesWithTheReadsOfSingleAsksForACallerWithNoSignIn(t *testing.T) {
	t.Parallel()
	const person, session, private = "token-only@example.com", "ses_d4d4d4d4d4d4", "LMPRIVATE"
	world, takeCut := testserver.NewAsOfThreadWorld(t, "LMTOKEN")
	deps := *api.ServerDepsForTest(world.Served)
	apitest.AsOfWrite(t, world.Handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": private, "name": "Asks of a private project"}, "alice")
	opened := []string{
		testserver.OpenAskAs(t, world.Handler, world.Issue, session, "Which day?"),
		testserver.OpenAskAs(t, world.Handler, world.Issue, session, "Which hour?"),
	}
	slices.Sort(opened)
	token := testserver.PersonalTokenOwnedBy(t, deps.Store, person, model.ScopePerson)
	cut := takeCut()
	if known := apitest.CountRows(t, deps.Store, `select count(*) from people where email = '`+person+`'`); known != 0 {
		t.Fatalf("people holds %s", person)
	}
	read := func(t *testing.T, target string, past bool) *httptest.ResponseRecorder {
		t.Helper()
		if past {
			target = testserver.WithAsOf(t, target, cut)
		}
		request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		request.Header.Set("Authorization", "Bearer "+token)
		answer := httptest.NewRecorder()
		world.Handler.ServeHTTP(answer, request)
		return answer
	}
	lists := []string{"/api/v2/asks?sort=created_at&project=LMTOKEN", "/api/v2/asks?sort=created_at&author_session=" + session}
	ofIssue := "/api/v2/issues/" + world.Issue + "/asks"
	requireLists := func(t *testing.T, target string, past bool, want []string) {
		t.Helper()
		answer := read(t, target, past)
		apitest.RequireTaken(t, "GET "+target, answer, http.StatusOK)
		if listed := idsOfAsks(apitest.DecodeBody[askroutes.AskListV2](t, answer)); !slices.Equal(listed, want) {
			t.Errorf("GET %s, at the cut %t, lists %v, want %v", target, past, listed, want)
		}
	}
	t.Run("while no project is private", func(t *testing.T) {
		requireLists(t, ofIssue, false, opened)
		for _, past := range []bool{false, true} {
			for _, target := range lists {
				requireLists(t, target, past, opened)
			}
			for _, id := range opened {
				apitest.RequireTaken(t, "GET /api/v2/asks/"+id, read(t, "/api/v2/asks/"+id, past), http.StatusOK)
			}
		}
	})
	testserver.MakeProjectPrivate(t, deps.Store, deps, private)
	t.Run("while a project is private", func(t *testing.T) {
		apitest.RequireRefused(t, read(t, ofIssue, false), http.StatusNotFound, "ISSUE_NOT_FOUND")
		for _, past := range []bool{false, true} {
			for _, target := range lists {
				requireLists(t, target, past, []string{})
			}
			for _, id := range opened {
				apitest.RequireRefused(t, read(t, "/api/v2/asks/"+id, past), http.StatusNotFound, "ASK_NOT_FOUND")
			}
		}
	})
}
