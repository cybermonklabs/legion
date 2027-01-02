//go:build testhooks

package conversations_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheUnsubscribeRequestsAreReadWholeWhileTheyChange reads the list one request to a page. Before the second page a
// request joins at the front, one joins at the end and the one already read is reported, so a page that counted rows
// would pass one over.
func TestTheUnsubscribeRequestsAreReadWholeWhileTheyChange(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{})
	fixture := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Pages")
	const session = "ses_that_reads_pages"
	begin := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	seed := func(minute int) string {
		t.Helper()
		user := model.Actor{Kind: "user", ID: "alice"}
		request := testserver.SeedUnsubscribeEvent(t, rig.Database, core.IssueOwnerForTest(fixture.Issue), "subscription.removed", user,
			model.SubscriptionRemovedEventPayload{
				SessionID: session, By: user, Topics: []string{contracts.LegacyDispatchIssueSubject(fixture.Issue, ">")},
			}, begin.Add(time.Duration(minute)*time.Minute))
		return events.EnvelopeEventID(request.ID)
	}
	first, second, third := seed(1), seed(2), seed(2)
	send := func(address string) *httptest.ResponseRecorder {
		return apitest.AgentRequest(t, rig.Handler, http.MethodGet, address, nil, "agent-token")
	}

	page := internalUnsubscribePage(t, send(internalUnsubscribePath(session)+"?limit=1"))
	if got := eventIDsOf(page.Items); !slices.Equal(got, []string{first}) || page.Total != 3 || page.Next == nil {
		t.Fatalf("the first page is %+v, want %s alone, of 3, and a next page", page, first)
	}
	seed(0)
	last := seed(3)
	apitest.WantStatus(t, "the report of the first request", reportUnsubscribed(t, rig, session, first, "agent-token"), http.StatusNoContent)
	var rest []string
	for next := page.Next; next != nil; next = page.Next {
		if !strings.HasPrefix(*next, internalUnsubscribePath(session)+"?limit=1&page_token=") {
			t.Fatalf("next is %s, want the address of the list with the limit that was sent", *next)
		}
		page = internalUnsubscribePage(t, send(*next))
		if page.Total != 4 {
			t.Errorf("a page counts %d requests, want the 4 that are open now", page.Total)
		}
		rest = append(rest, eventIDsOf(page.Items)...)
	}
	if want := []string{second, third, last}; !slices.Equal(rest, want) {
		t.Errorf("the later pages hold %v, want %v", rest, want)
	}
	if count := internalUnsubscribePage(t, send(internalUnsubscribePath(session)+"?limit=0")); len(count.Items) != 0 || count.Total != 4 || count.Next != nil {
		t.Errorf("limit=0 answers %+v, want the count of 4 alone", count)
	}
}

// TestTheUnsubscribeRequestsAreTheSameInEachStateOfRowSecurity reads the lists of four agents beside a request pool. At
// the end a request is hidden from the role of requests: it is gone for a caller who reads by their own sight, and stays
// for the agent's own person, for whom the server reads.
func TestTheUnsubscribeRequestsAreTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, app.MountForTest),
	})
	open := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Open")
	hidden := testserver.SeedProject(t, rig, "HIDDEN", "Hidden")
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	const nobodys, bobs, hiddens, carols = "ses_of_the_open_project", "ses_of_bob", "ses_of_the_hidden_project", "ses_of_carol"
	placeAgentIn(t, rig, nobodys, open.Key)
	placeAgentIn(t, rig, bobs, open.Key)
	placeAgentIn(t, rig, hiddens, hidden.Key)
	placeAgentIn(t, rig, carols, hidden.Key)
	for session, login := range map[string]string{bobs: "bob", carols: "carol@example.com"} {
		apitest.SeedExec(t, rig.Database, "a session of "+login, `insert into session_owners (session_id, login) values ($1, $2)`, session, login)
	}
	ofOpen, ofHidden := map[string]string{}, map[string]string{}
	for _, session := range []string{nobodys, bobs, hiddens, carols} {
		for issue, into := range map[string]map[string]string{open.Issue: ofOpen, hidden.Issue: ofHidden} {
			into[session] = seedAgentUnsubscribeRequest(t, rig, session, core.IssueOwnerForTest(issue), contracts.LegacyDispatchIssueSubject(issue, ">"))
		}
	}
	seedAgentUnsubscribeRequest(t, rig, nobodys, core.DocumentOwnerForTest(hidden.Document), "notifications.dispatch.document."+hidden.Key+".notes.>")
	token := apitest.MintPersonalToken(t, rig.Handler, "bob", "bob's agent", []string{model.ScopeIssueCreate}).Token
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, hidden.Key)

	type reader struct{ name, token string }
	requireLists := func(who reader, when string, wants map[string][]string) {
		t.Helper()
		for session, want := range wants {
			got := eventIDsOf(internalUnsubscribeRequests(t, session, "?limit=1", func(address string) *httptest.ResponseRecorder {
				return apitest.AgentRequest(t, rig.Handler, http.MethodGet, address, nil, who.token)
			}))
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("%s, %s lists %v of %s, want %v", when, who.name, got, session, want)
			}
		}
	}
	bob := reader{"a personal token", token}
	ofBob := map[string][]string{nobodys: {ofOpen[nobodys]}, bobs: {ofOpen[bobs], ofHidden[bobs]}, hiddens: {}}
	var carol reader
	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, "carol@example.com", "restricted", hidden.Key)
		carol = reader{"a limited member's token", apitest.MintListingToken(t, rig.Handler, "carol@example.com", "carol's agent", []string{hidden.Key})}
	}
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		state.RequireRole(t, "the unsubscribe requests", func() {
			requireLists(bob, "while "+state.Name, ofBob)
			requireLists(reader{"the shared token", "agent-token"}, "while "+state.Name, map[string][]string{nobodys: {ofOpen[nobodys]}, hiddens: {}})
			if state.Policies {
				requireLists(carol, "while "+state.Name, map[string][]string{nobodys: {}, hiddens: {}, carols: {ofOpen[carols], ofHidden[carols]}})
			}
		})
	})

	rows := make([]string, 0, 2)
	for _, request := range []string{ofOpen[nobodys], ofOpen[bobs]} {
		id, ok := events.ParseEnvelopeEventID(request)
		if !ok {
			t.Fatalf("%s names no event", request)
		}
		rows = append(rows, strconv.FormatInt(id, 10))
	}
	storetest.HideFromRequests(t, rig.Database, "events", "id in ("+strings.Join(rows, ", ")+")")
	ofBob[nobodys] = []string{}
	requireLists(bob, "with two requests hidden from the role of requests", ofBob)
}

// TestTheUnsubscribeRequestsDoNotMixOldSightWithNewRequests makes the project of a new request private between the two
// reads of one answer. An answer that took the sight of before and the requests of after would show it.
func TestTheUnsubscribeRequestsDoNotMixOldSightWithNewRequests(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	commits := storetest.NewCommitBetweenReads(access.Marker + "VisibleProjectsSQL")
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, commits)})
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Store: database})
	fixture := testserver.SeedProject(t, rig, "SOON", "Private soon")
	const session = "ses_with_no_project"
	var request string
	commits.Arm(func() {
		request = seedAgentUnsubscribeRequest(t, rig, session, core.IssueOwnerForTest(fixture.Issue), contracts.LegacyDispatchIssueSubject(fixture.Issue, ">"))
		testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, fixture.Key)
	})
	page := internalUnsubscribePage(t, apitest.AgentRequest(t, handler, http.MethodGet, internalUnsubscribePath(session), nil, "agent-token"))
	if !commits.Fired() || request == "" {
		t.Fatal("no request landed while the list read its caller's sight")
	}
	if page.Total != 0 || len(page.Items) != 0 {
		t.Errorf("the list holds %+v, want nothing of a project that its caller never saw with this request", page)
	}
}
