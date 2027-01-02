//go:build testhooks

package access_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The table's policy judges each request again that the function gives the key of. So one that the reader may not see is neither
// shown nor counted, and changes no mark of a further page and no ETag, also where the function gives the key of every request.
func TestAHiddenRequestChangesNothingInTheListOfAnAgent(t *testing.T) {
	t.Parallel()
	const function = "public.dispatch_subscription_event_keys"
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := newFollowsRig(t, testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, apptest.RegisterModules))
	other := testserver.SeedProject(t, rig.BrokerTokenRig, "SEALED", "A second private project").Issue
	read := func() string {
		answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/follows?limit=4&agent="+followsSeenAgent, nil, apitest.UnlistedPerson)
		return fmt.Sprintf("%d, ETag %q: %s", answer.Code, answer.Header().Get("ETag"), answer.Body)
	}
	without := read()
	user := model.Actor{Kind: "user", ID: "alice"}
	testserver.SeedUnsubscribeEvent(t, rig.Database, core.IssueOwnerForTest(other), "subscription.remove_requested", user, model.SubscriptionRemovedEventPayload{
		SessionID: followsSeenAgent, By: user, Topics: []string{contracts.LegacyDispatchIssueSubject(other, ">")},
	}, time.Time{})
	if with := read(); with == without || !strings.Contains(with, `"total":5`) {
		t.Fatalf("a request on an issue that the reader sees is not the fifth row of the list: %s", with)
	}
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, "SEALED")
	var ofPolicy string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select pg_get_functiondef('`+function+`(text[])'::regprocedure)`).Scan(&ofPolicy); err != nil {
		t.Fatal(err)
	}
	const ofEvery = `create or replace function ` + function + `(session_ids text[]) returns table (id bigint)
		language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp
		as $$ select t.id from public.events t where t.type in ('subscription.remove_requested', 'subscription.removed') and t.payload->>'session_id' = any(session_ids) $$`
	testserver.InEachRowSecurityState(t, rig.Database, &roles, func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, "limited@example.com", "restricted", rig.Public.Project)
	}, func(state testserver.RowSecurityState) {
		for gives, definition := range map[string]string{"what the policy admits": ofPolicy, "every request": ofEvery} {
			if _, err := rig.Database.Pool.Exec(t.Context(), definition); err != nil {
				t.Fatal(err)
			}
			state.RequireRole(t, "the agent's list", func() {
				if is := read(); is != without {
					t.Errorf("while %s and the function gives %s, a hidden request changes the list: %s\nwant %s", state.Name, gives, is, without)
				}
			})
		}
	})
}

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
