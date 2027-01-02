//go:build testhooks

package access_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestFollowsAnswerTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	const signedInToIt, toNone = "limited@example.com", "another-limited@example.com"
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := newFollowsRig(t, testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, apptest.RegisterModules))
	read := func(login, query string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/follows?"+query, nil, login)
	}
	queries := []string{"agent=" + followsSeenAgent, "agent=" + followsHiddenAgent, "agent=" + followsNoAgent}
	for _, nodes := range []map[string]string{rig.public, rig.private, rig.missing} {
		for _, kind := range []string{"issue", "artifact", "ask", "comment"} {
			queries = append(queries, "node="+nodes[kind])
		}
	}
	open := map[string]string{}
	testserver.InEachRowSecurityState(t, rig.Database, &roles, func() {
		for _, member := range []string{signedInToIt, toNone} {
			testserver.SeedMember(t, rig.Database, rig.Deps, member, "restricted", rig.Public.Project)
		}
		if _, err := access.TieSession(t.Context(), rig.Database.Pool, followsSeenAgent, signedInToIt, access.ProofHeld); err != nil {
			t.Fatal(err)
		}
	}, func(state testserver.RowSecurityState) {
		state.RequireRole(t, "the follows", func() {
			for _, login := range []string{apitest.ListedPerson, apitest.UnlistedPerson} {
				for _, query := range queries {
					answer := read(login, query)
					is := http.StatusText(answer.Code) + " " + answer.Body.String()
					if was, held := open[login+query]; held && is != was {
						t.Errorf("while %s, GET /follows?%s as %s: %s, want what it is while nothing is held, %s", state.Name, query, login, is, was)
					}
					if !state.Policies {
						open[login+query] = is
					}
				}
			}
			if !state.Policies {
				return
			}
			for _, query := range queries {
				want := read(apitest.UnlistedPerson, query)
				if is := read(signedInToIt, query); is.Code != want.Code || is.Body.String() != want.Body.String() {
					t.Errorf("while %s, GET /follows?%s as the limited member who signed in to the agent: %d %s, want what a person off the private one's list reads, %d %s",
						state.Name, query, is.Code, is.Body, want.Code, want.Body)
				}
				if is := read(toNone, query); is.Code != want.Code || is.Code == http.StatusOK && !strings.Contains(is.Body.String(), `"items":[],"total":0`) {
					t.Errorf("while %s, GET /follows?%s as a limited member who signed in to no agent: %d %s, want %d and no agent", state.Name, query, is.Code, is.Body, want.Code)
				}
			}
		})
	})

	storetest.HideFromRequests(t, rig.Database, "ask_followers", "true")
	storetest.HideFromRequests(t, rig.Database, "graph_tuples", "kind = 'followed_by' and from_kind = 'ask'")
	for _, query := range []string{"node=" + rig.public["ask"], "agent=" + followsSeenAgent} {
		answer := read(apitest.ListedPerson, query)
		apitest.RequireTaken(t, "the follows with each follow of a question hidden from the role of requests", answer, http.StatusOK)
		follows := apitest.DecodeBody[struct{ Items []followsSeenRow }](t, answer).Items
		if slices.ContainsFunc(follows, func(row followsSeenRow) bool { return strings.Contains(row.Node.Kind, "ask") }) {
			t.Errorf("GET /follows?%s reads the follows of a question as the tables' owner: %+v", query, follows)
		}
	}
}
