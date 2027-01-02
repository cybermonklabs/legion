//go:build testhooks

package routes_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type accountsQuery struct {
	Kind  *string `query:"kind" enum:"access,repositories"`
	Issue *string `query:"issue"`
}

// A service account that the list of one case names is at the other case what it is at the address
// of that one: a token that Dispatch does not know.
func TestAServiceAccountReachesTheCaseWhoseListNamesItAlone(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	rig := newSwitchRigServing(t, testserver.TestServerOptions{
		Register: apptest.RegisterModules, Oidc: issuer.Verifier(t),
		ProjectRepositoryReaders: []core.ServiceSubject{{Subject: apitest.ProjectRepositoryReader}},
		AccessAccounts:           []core.ServiceSubject{{Subject: apitest.ServiceTokenSubject}},
	})
	access, repositories := faultEntry(http.MethodGet, "/issues/{key}/made-up-access", nil), faultEntry(http.MethodGet, "/issues/{key}/made-up-repositories", nil)
	access.Caller.Kind, repositories.Caller.Kind = core.CallerAccessAccountForAPI, core.CallerProjectRepositoryReaderForAPI
	access.Handler, repositories.Handler = echoed, echoed
	ofIssue := map[string]string{"key": "issue"}
	rig.Handler = testserver.BesideRows(rig.Served, rig.Handler, access, repositories, core.RouteRowForTest{
		Method: http.MethodGet, Pattern: "/made-up-accounts", Versions: core.OnlyV2ForAPI, Query: accountsQuery{}, Shape: access.Shape, By: core.CaseChoice{Value: "kind"},
		Cases: core.Cases{"access": {Entry: access, Path: ofIssue}, "repositories": {Entry: repositories, Path: ofIssue}},
	})
	for subject, own := range map[string]string{apitest.ServiceTokenSubject: "access", apitest.ProjectRepositoryReader: "repositories"} {
		token := issuer.MintAs(t, subject)
		for _, kind := range []string{"access", "repositories"} {
			old := apitest.AgentRequest(t, rig.Handler, http.MethodGet, "/api/v2/issues/"+rig.issue+"/made-up-"+kind, nil, token)
			switched := apitest.AgentRequest(t, rig.Handler, http.MethodGet, "/api/v2/made-up-accounts?kind="+kind+"&issue="+rig.issue, nil, token)
			if switched.Code != old.Code || apitest.RefusalCode(switched.Body.Bytes()) != apitest.RefusalCode(old.Body.Bytes()) || (switched.Code == http.StatusUnauthorized) != (kind != own) {
				t.Errorf("%s at the case %s: answered %d %s\nthe address of the case %d %s", subject, kind, switched.Code, switched.Body.String(), old.Code, old.Body.String())
			}
		}
	}
}

type busyQuery struct {
	Kind  *string `query:"kind" enum:"notice,settings"`
	Issue *string `query:"issue"`
}

// A case that gets no connection to read the caller's projects says nothing of what the caller may do, and
// neither does the look-up of the case. The caller is told to try again, and not what another case refuses
// them. The shared token names its caller with no read, so the first wait of its request is that of the one
// case, or of the look-up.
func TestARefusedWaitOfOneCaseWinsOverTheRefusalOfAnother(t *testing.T) {
	t.Parallel()
	for name, by := range map[string]core.CaseChoice{
		"the case for settings": {Value: "kind"},
		"the look-up of the case": {Fields: []string{"kind"}, Names: []string{"notice", "settings"}, Pick: func(_ *http.Request, sent *core.CaseFields, viewer func() (model.Viewer, error)) (string, error) {
			_, err := viewer()
			return sent.Text("kind"), err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newSwitchRigOn(t, apptest.RegisterModules)
			notice, settings := faultEntry(http.MethodGet, "/issues/{key}/made-up-notices", nil), faultEntry(http.MethodGet, "/issues/{key}/made-up-settings", nil)
			notice.Caller.Kind, settings.Sight = routing.CallerNoticeDaemon, routing.SightProjectSettings
			notice.Refusals = []apicode.Refusal{{Condition: apicode.NoticeCallerNotDaemon, Code: apicode.NoticeDaemonRequired}}
			notice.Handler, settings.Handler = echoed, echoed
			ofIssue := map[string]string{"key": "issue"}
			rig.Handler = testserver.BesideRows(rig.Served, rig.Handler, core.RouteRowForTest{
				Method: http.MethodGet, Pattern: "/made-up-states", Versions: core.OnlyV2ForAPI, Query: busyQuery{}, Shape: notice.Shape, By: by,
				Cases: core.Cases{"notice": {Entry: notice, Path: ofIssue, Takes: []string{"kind"}}, "settings": {Entry: settings, Path: ofIssue, Takes: []string{"kind"}}},
			})
			request := httptest.NewRequest(http.MethodGet, "/api/v2/made-up-states?kind=settings&issue="+rig.issue, nil)
			request.Header.Set("Authorization", "Bearer agent-token")
			ctx, refused := connwait.RefuseWait(request.Context(), 1)
			answer := rig.Serve(request.WithContext(ctx))
			if !refused.Reached() {
				t.Fatalf("the request waited for no connection and answered %d %s", answer.Code, answer.Body.String())
			}
			apitest.RequireTryAgain(t, name+" got no connection", answer.Result(), apicode.Overloaded)
		})
	}
}

// A refusal that the switch itself writes leaves the connection open behind a long body and names
// when the caller's token ends, as the refusals of every route do.
func TestARefusalOfASwitchReadsTheBodyAndNamesTheEndOfTheToken(t *testing.T) {
	t.Parallel()
	rig := newSwitchRig(t)
	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	token := apitest.MintPersonalToken(t, rig.Handler, apitest.BrokerTestPerson, "one", []string{model.ScopePerson}).Token
	long := bytes.Repeat([]byte("a"), 1<<20)
	for _, sent := range []struct {
		name, bearer string
		body         []byte
		status       int
	}{
		{"no credential", "no-token-of-anyone", long, http.StatusUnauthorized},
		{"no kind", token, []byte(`{"kind":"poll"}`), http.StatusBadRequest},
	} {
		header := http.Header{}
		header.Set("Content-Type", "application/json")
		header.Set("Authorization", "Bearer "+sent.bearer)
		half := len(sent.body) / 2
		answer, body := apitest.SendPartOfBody(t, server.Listener.Addr().String(), http.MethodPost, "/api/v2/results", header, len(sent.body), sent.body[:half]).Finish(sent.body[half:])
		if answer.StatusCode != sent.status || answer.Close {
			t.Errorf("%s: answered %d %s, and the connection closes: %t, want %d on a connection that stays", sent.name, answer.StatusCode, body, answer.Close, sent.status)
		}
		if ends := answer.Header.Get(core.TokenExpiresHeaderForTest); (ends != "") != (sent.bearer == token) {
			t.Errorf("%s: the answer says that the token ends at %q", sent.name, ends)
		}
	}
}

// A refusal names the address that the caller used, whichever case the request chooses.
func TestARefusalBehindASwitchNamesTheAddressThatWasCalled(t *testing.T) {
	t.Parallel()
	rig := newSwitchRig(t)
	list, posts := faultList(), faultPosts()
	for _, name := range []string{"all", "issue"} {
		changeCase(&list, name, func(held *core.Case) { held.Entry.Read = core.ReadNoHistory })
	}
	changeCase(&posts, "vote", func(held *core.Case) {
		held.Entry.Scope, held.Entry.ProjectOf = core.ScopeDeploymentForAPI, core.ProjectPathNone
	})
	files := testserver.ServedRow(t, rig.Served, http.MethodPost, "/agents/{session_id}/artifacts")
	rig.Handler = testserver.BesideRows(rig.Served, rig.Handler, list, posts, core.RouteRowForTest{
		Method: http.MethodPost, Pattern: "/made-up-files/{holder}", Versions: core.OnlyV2ForAPI,
		Query: files.Query, Body: files.Body, Shape: files.Shape, NoSession: files.NoSession,
		Cases: core.Cases{"agent": {Entry: files, Path: map[string]string{"session_id": "holder"}}},
	})
	const called = "GET /api/v2/made-up-things"
	cut := asof.CutAt(time.Now())
	caller, past := testserver.NewBrokerCaller(t), "token-"+uuid.NewString()
	testserver.SayCutToken(t, rig.BrokerTokenRig, caller, past, cut)
	for _, query := range []string{"", "?issue=" + rig.issue} {
		answer := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/made-up-things"+query, past, nil))
		if difference := testserver.CutTokenRefusalDifference(answer, cut, called); difference != "" {
			t.Errorf("a token with a cut at %s%s: %s", called, query, difference)
		}
	}
	says, tied := apitest.PersonScopedTokenAnswer(caller.Jkt), "token-"+uuid.NewString()
	says.ProjectScope, says.Projects = cipheroauth.ProjectScopeNamed, []string{repeatsOpen}
	rig.Broker.Says(tied, says)
	requireRefused(t, "a token for one project at the case of the deployment", rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v2/made-up-posts", tied, map[string]any{"kind": "vote", "issue": rig.issue})),
		http.StatusForbidden, "PROJECT_SCOPE_DEPLOYMENT", "POST /api/v2/made-up-posts belongs to the deployment")
	session := "token-" + uuid.NewString()
	rig.Broker.Says(session, apitest.PersonScopedTokenAnswer(caller.Jkt))
	requireRefused(t, "a token of one session at the address of another", rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v2/made-up-files/ses-another", session, map[string]any{"name": "one.md", "content": "# One\n"})),
		http.StatusForbidden, "SESSION_SCOPE", "POST /api/v2/made-up-files/{holder}")
}

// A route with cases answers under /api/internal too, alone there or beside its public address. A
// write sent again at the other address of its route is the same write.
func TestASwitchAnswersAtTheAddressOfAProgram(t *testing.T) {
	t.Parallel()
	results := func(s *core.Server) core.RouteRowForTest {
		return resultsRowOf(func(pattern string) core.RouteRowForTest {
			return testserver.RegisteredRow(s, http.MethodPost, pattern)
		})
	}
	registries := testserver.RegistriesWithRows(func(s *core.Server) core.RouteRow {
		row := results(s)
		row.Pattern, row.Versions, row.Internal = "/made-up-calls", core.OnlyInternal, core.InternalAddress{Programs: []core.Program{core.AnyProgram}}
		return row
	}, func(s *core.Server) core.RouteRow {
		row := results(s)
		row.Internal = core.InternalAddress{Programs: []core.Program{core.AnyProgram}, Pattern: "/made-up-results"}
		return row
	})
	rig := newSwitchRigOn(t, registering(registries))
	held := rig.written(t)
	for _, target := range []string{"/api/internal/made-up-calls", "/api/internal/made-up-results", "/api/v2/results"} {
		if tried := rig.post(t, target+"?dry_run=true", rig.check(""), ""); tried.Code != http.StatusOK || rig.written(t) != held {
			t.Errorf("a try at %s: answered %d %s, and the store holds %s", target, tried.Code, tried.Body.String(), rig.written(t))
		}
		if answer := rig.post(t, target, rig.check(""), uuid.NewString()); answer.Code != http.StatusCreated || rig.written(t) != oneMore(held) {
			t.Errorf("a write at %s: answered %d %s, and the store holds %s", target, answer.Code, answer.Body.String(), rig.written(t))
		}
		held = rig.written(t)
	}
	key := uuid.NewString()
	first, again := rig.post(t, "/api/v2/results", rig.check(""), key), rig.post(t, "/api/internal/made-up-results", rig.check(""), key)
	if first.Code != http.StatusCreated || !isKeptAnswer(again, http.StatusCreated) || again.Body.String() != first.Body.String() || rig.written(t) != oneMore(held) {
		t.Errorf("one key at both addresses: answered %d %s\nand then %d %s, and the store holds %s", first.Code, first.Body.String(), again.Code, again.Body.String(), rig.written(t))
	}
	if answer := rig.post(t, "/api/v2/made-up-calls", rig.check(""), ""); answer.Code != http.StatusNotFound {
		t.Errorf("a call for programs alone at its public address: answered %d %s, want 404", answer.Code, answer.Body.String())
	}
	document := rig.Serve(apitest.WithPerson(httptest.NewRequest(http.MethodGet, requestkit.OpenAPIInternalPath, nil), apitest.BrokerTestPerson))
	for _, name := range []string{"/api/internal/made-up-calls", "/api/internal/made-up-results", `"x-cases"`} {
		if !strings.Contains(document.Body.String(), name) {
			t.Errorf("the document of the calls for programs does not hold %s: %d", name, document.Code)
		}
	}
}
