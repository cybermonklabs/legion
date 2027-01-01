//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	legionwire "github.com/sjawhar/envoy/dispatchwire/legion"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const (
	unscopedDaemonToken = "a-daemon-token-without-legion-status"
	readOnlyDaemonToken = "a-read-only-token"
	absentProject       = "ABSENT"
)

func newProjectAddressRig(t *testing.T, serving testserver.TestServerOptions) *fenceRig {
	t.Helper()
	rig := newFenceRigOn(t, serving)
	unscoped := testserver.LiveDaemonTokenOf(rig.caller.Jkt, fenceTestProject)
	unscoped.Scope = "dispatch.write"
	rig.Broker.Says(unscopedDaemonToken, unscoped)
	rig.Broker.Says(readOnlyDaemonToken, apitest.ReadOnlyToken(rig.caller.Jkt))
	rig.createProject(t, fencePrivateProject)
	rig.makePrivate(t, fencePrivateProject)
	return rig
}

func (rig *fenceRig) asToken(t *testing.T, method, token string, body any) func(string) *http.Request {
	return func(path string) *http.Request { return rig.caller.Presenting(t, method, path, token, body) }
}

func asLogin(t *testing.T, method, login string, body any) func(string) *http.Request {
	return func(path string) *http.Request {
		request := apitest.BrokerRequest(t, method, path, body, "", "")
		if login == "" {
			return request
		}
		return apitest.WithPerson(request, login)
	}
}

func underKey(key string, at func(string) *http.Request) func(string) *http.Request {
	return func(path string) *http.Request {
		request := at(path)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return request
	}
}

func requireRepeated(t *testing.T, serve func(*http.Request) *httptest.ResponseRecorder, first, other string, status int, at func(string) *http.Request) {
	t.Helper()
	settled := serve(at(first))
	repeat := serve(at(other))
	if settled.Code != status || apitest.Replayed(settled) {
		t.Errorf("the write at %s answered %d %s (replayed: %t), want %d", first, settled.Code, settled.Body.String(), apitest.Replayed(settled), status)
	}
	if repeat.Code != status || !apitest.Replayed(repeat) || repeat.Body.String() != settled.Body.String() {
		t.Errorf("the repeat at %s answered %d %s (replayed: %t), want the first answer again: %s",
			other, repeat.Code, repeat.Body.String(), apitest.Replayed(repeat), settled.Body.String())
	}
}

func TestTheControllerAnswersTheSameAtBothItsAddresses(t *testing.T) {
	t.Parallel()
	rig := newProjectAddressRig(t, testserver.TestServerOptions{})
	at := func(root, project string) string { return root + "/projects/" + project + "/controller" }
	const public, internal = "/api/v2", "/api/internal"
	binding := func(session string, revision any) map[string]any {
		return map[string]any{"session": session, "status_session": session, "revision": revision}
	}
	daemon, clears := fenceDaemonTokenOf(fenceTestProject), map[string]any{"session": nil}
	publish := rig.asToken(t, http.MethodPut, daemon, binding("ses-controller", 1))
	apitest.WantStatus(t, "the first publication", rig.Serve(publish(at(public, fenceTestProject))), http.StatusOK)
	requireSameAnswers(t, rig.Serve, at(public, fenceTestProject), at(internal, fenceTestProject), []addressedRequest{
		{"the project's daemon, of what stands", http.StatusOK, "", publish},
		{"another project's daemon", http.StatusForbidden, apicode.RoleHolderForbidden.Name(), rig.asToken(t, http.MethodPut, fenceDaemonTokenOf(fenceOtherProject), binding("ses-other", 2))},
		{"the daemon without legion-status", http.StatusForbidden, apicode.RoleHolderForbidden.Name(), rig.asToken(t, http.MethodPut, unscopedDaemonToken, binding("ses-other", 2))},
		{"a read-only token", http.StatusForbidden, apicode.ReadOnlyToken.Name(), rig.asToken(t, http.MethodPut, readOnlyDaemonToken, binding("ses-other", 2))},
		{"a daemon with no revision", http.StatusBadRequest, apicode.InvalidProject.Name(), rig.asToken(t, http.MethodPut, daemon, map[string]any{"session": "ses-other"})},
		{"a person who names a controller", http.StatusForbidden, apicode.RoleHolderForbidden.Name(), asLogin(t, http.MethodPut, apitest.BrokerTestPerson, binding("ses-other", 2))},
		{"a caller with no credential", http.StatusUnauthorized, apicode.NoIdentity.Name(), asLogin(t, http.MethodPut, "", clears)},
	})
	clear := asLogin(t, http.MethodPut, apitest.BrokerTestPerson, clears)
	apitest.WantStatus(t, "a person who clears it", rig.Serve(clear(at(public, fenceTestProject))), http.StatusOK)
	requireSameAnswers(t, rig.Serve, at(public, fenceTestProject), at(internal, fenceTestProject), []addressedRequest{
		{"a person who clears what is clear", http.StatusOK, "", clear},
	})
	for _, unseen := range []string{fencePrivateProject, absentProject} {
		requireSameAnswers(t, rig.Serve, at(public, unseen), at(internal, unseen), []addressedRequest{
			{"a person who does not see " + unseen, http.StatusNotFound, apicode.ProjectNotFound.Name(), asLogin(t, http.MethodPut, "mallory", clears)},
			{"the daemon of another project at " + unseen, http.StatusForbidden, apicode.ProjectScope.Name(), rig.asToken(t, http.MethodPut, daemon, binding("ses-other", 2))},
		})
	}

	requireRepeated(t, rig.Serve, at(public, fenceTestProject), at(internal, fenceTestProject), http.StatusOK,
		underKey("a-controller-published-first-at-v2", rig.asToken(t, http.MethodPut, daemon, binding("ses-second-controller", 2))))
	requireRepeated(t, rig.Serve, at(internal, fenceTestProject), at(public, fenceTestProject), http.StatusOK,
		underKey("a-controller-published-first-at-internal", rig.asToken(t, http.MethodPut, daemon, binding("ses-third-controller", 3))))
	lower := rig.Serve(rig.asToken(t, http.MethodPut, daemon, binding("ses-late-controller", 1))(at(internal, fenceTestProject)))
	record := apitest.DecodeBody[legionwire.ProjectControllerRecord](t, apitest.WantStatus(t, "a lower revision at /api/internal", lower, http.StatusOK))
	if record.Session == nil || *record.Session != "ses-third-controller" || record.Revision == nil || *record.Revision != 3 {
		t.Errorf("after a lower revision the controller is %s, want ses-third-controller at revision 3", lower.Body.String())
	}
}

func TestAnOutageAnswersTheSameAtBothItsAddresses(t *testing.T) {
	t.Parallel()
	rig := newProjectAddressRig(t, testserver.TestServerOptions{})
	public := func(project string) string { return "/api/v2/projects/" + project + "/legion-outages" }
	internal := func(project string) string { return "/api/internal/projects/" + project + "/outages" }
	daemon, join := fenceDaemonTokenOf(fenceTestProject), apitest.OutageJoin(1, 1, fenceTestProject+"-1/task", "launch refused")
	requireSameAnswers(t, rig.Serve, public(fenceTestProject), internal(fenceTestProject), []addressedRequest{
		{"the project's daemon", http.StatusOK, "", rig.asToken(t, http.MethodPost, daemon, join)},
		{"the effect again with another body", http.StatusUnprocessableEntity, apicode.KeyReused.Name(), rig.asToken(t, http.MethodPost, daemon, apitest.OutageJoin(1, 1, fenceTestProject+"-1/task", "another error"))},
		{"another project's daemon", http.StatusForbidden, apicode.ProjectScope.Name(), rig.asToken(t, http.MethodPost, fenceDaemonTokenOf(fenceOtherProject), join)},
		{"the daemon without legion-status", http.StatusForbidden, apicode.RoleHolderForbidden.Name(), rig.asToken(t, http.MethodPost, unscopedDaemonToken, join)},
		{"a read-only token", http.StatusForbidden, apicode.ReadOnlyToken.Name(), rig.asToken(t, http.MethodPost, readOnlyDaemonToken, join)},
		{"a person", http.StatusForbidden, apicode.RoleHolderForbidden.Name(), asLogin(t, http.MethodPost, apitest.BrokerTestPerson, join)},
		{"a caller with no credential", http.StatusUnauthorized, apicode.NoIdentity.Name(), asLogin(t, http.MethodPost, "", join)},
		{"an action that is no action", http.StatusBadRequest, apicode.InvalidBody.Name(), rig.asToken(t, http.MethodPost, daemon, map[string]any{"action": "pause", "item": 1, "effect": 2})},
	})
	for _, unseen := range []string{fencePrivateProject, absentProject} {
		requireSameAnswers(t, rig.Serve, public(unseen), internal(unseen), []addressedRequest{
			{"a person who does not see " + unseen, http.StatusNotFound, apicode.ProjectNotFound.Name(), asLogin(t, http.MethodPost, "mallory", join)},
			{"the daemon of another project at " + unseen, http.StatusForbidden, apicode.ProjectScope.Name(), rig.asToken(t, http.MethodPost, daemon, join)},
		})
	}

	requireRepeated(t, rig.Serve, public(fenceTestProject), internal(fenceTestProject), http.StatusOK,
		underKey("a-join-first-at-v2", rig.asToken(t, http.MethodPost, daemon, apitest.OutageJoin(1, 2, fenceTestProject+"-1/second", "launch refused"))))
	requireRepeated(t, rig.Serve, internal(fenceTestProject), public(fenceTestProject), http.StatusOK,
		underKey("an-end-first-at-internal", rig.asToken(t, http.MethodPost, daemon, map[string]any{"action": "end", "item": 1, "effect": 3})))
	if items, effects := apitest.CountRows(t, rig.Database, "select count(*) from core_outage_items"), apitest.CountRows(t, rig.Database, "select count(*) from core_outage_effects"); items != 1 || effects != 3 {
		t.Errorf("the writes left %d outage items and %d effects, want 1 and 3: each effect counts once", items, effects)
	}
}

func TestAStaleDaemonIsRefusedAtTheInternalAddressesOfItsProject(t *testing.T) {
	t.Parallel()
	rig := newProjectAddressRig(t, testserver.TestServerOptions{})
	requireFenceAnswer(t, "the raise to 3", rig.Serve(rig.raiseBy(t, fenceTestProject, 3)), fenceTestProject, 3)
	root := "/api/internal/projects/" + fenceTestProject
	for _, write := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPut, root + "/controller", map[string]any{"session": "ses-of-a-deposed-daemon", "revision": 1}},
		{http.MethodPost, root + "/outages", apitest.OutageJoin(1, 1, fenceTestProject+"-1/task", "launch refused")},
	} {
		refused := rig.Serve(rig.daemonWrite(t, write.method, write.path, 2, write.body))
		if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusConflict || code != apicode.StaleEpoch.Name() {
			t.Errorf("%s %s below the fence answered %d %s, want %s", write.method, write.path, refused.Code, refused.Body.String(), apicode.StaleEpoch.Name())
		}
		if admitted := rig.Serve(rig.daemonWrite(t, write.method, write.path, 3, write.body)); admitted.Code != http.StatusOK {
			t.Errorf("%s %s at the fence answered %d %s, want 200", write.method, write.path, admitted.Code, admitted.Body.String())
		}
	}
}

func TestARepositoryAnswersTheSameAtBothItsAddresses(t *testing.T) {
	t.Parallel()
	handler := testserver.AppInstallationServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/widgets/installation":
			fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{}}`)
		case "/repos/acme/broken/installation":
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"message":"Server Error"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		}
	})
	serve := func(request *http.Request) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	as := func(login, token string) func(string) *http.Request {
		return func(path string) *http.Request {
			request := apitest.NewDispatchRequest(t, http.MethodGet, path, nil, login)
			if token != "" {
				request.Header.Set("Authorization", "Bearer "+token)
			}
			return request
		}
	}
	for repository, requests := range map[string][]addressedRequest{
		"acme/widgets": {
			{"an agent, where the App is installed", http.StatusOK, "", as("", "agent-token")},
			{"a person", http.StatusOK, "", as("alice", "")},
			{"a caller with no credential", http.StatusUnauthorized, apicode.NoIdentity.Name(), as("", "")},
			{"a query key that the row does not declare", http.StatusBadRequest, apicode.QueryKeyUnknown.Name(), func(path string) *http.Request { return as("alice", "")(path + "?ref=main") }},
		},
		"acme/gadgets": {{"an agent, where the App is not installed", http.StatusOK, "", as("", "agent-token")}},
		"acme/broken":  {{"an agent, where GitHub fails", http.StatusBadGateway, apicode.GitHubUnreadable.Name(), as("", "agent-token")}},
		"acme/a%20b":   {{"an agent, of a name that GitHub does not allow", http.StatusBadRequest, apicode.InvalidRepository.Name(), as("", "agent-token")}},
	} {
		requireSameAnswers(t, serve, "/api/v2/repositories/"+repository+"/app-installation", "/api/internal/repositories/"+repository, requests)
	}
	if installed := serve(as("", "agent-token")("/api/internal/repositories/acme/widgets")); strings.TrimSpace(installed.Body.String()) != `{"installed":true}` {
		t.Errorf("the App that is installed answered %s at /api/internal, want installed", installed.Body.String())
	}
}

func TestAnAcknowledgementAnswersTheSameAtBothItsAddresses(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{
		Oidc: issuer.Verifier(t), AccessAccounts: []core.ServiceSubject{{Subject: apitest.ServiceTokenSubject}}, PrivacyStores: testserver.PrivacyTestStores(),
	})
	for _, project := range []string{"OPEN", "HIDDEN"} {
		f.Project(t, project)
		testserver.SeedPrivacyPreparation(t, f, project, "preparing", 8)
	}
	serve := func(request *http.Request) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		f.Handler.ServeHTTP(response, request)
		return response
	}
	apitest.SeedExec(t, f.Database, "HIDDEN made private", `update projects set owner = $1, visibility = 'private' where key = 'HIDDEN'`, apitest.AccessOwner)
	acknowledges := func(subject, login, held string, revision int64) func(string) *http.Request {
		return func(path string) *http.Request {
			request := apitest.NewDispatchRequest(t, http.MethodPut, path, map[string]any{"revision": revision, "held": held}, login)
			if subject != "" {
				request.Header.Set("Authorization", "Bearer "+issuer.Mint(t, issuer.Signing, issuer.Claims(subject, apitest.ServiceTokenAudience)))
			}
			return request
		}
	}
	store := apitest.PrivacyTestStoreSubject
	for _, answer := range []struct {
		place    string
		requests []addressedRequest
	}{
		{"OPEN/%s/archive", []addressedRequest{
			{"the store", http.StatusOK, "", acknowledges(store, "", "held", 8)},
			{"the store at another revision", http.StatusConflict, apicode.PrivacyRevisionStale.Name(), acknowledges(store, "", "held", 7)},
			{"the store with a hold that is no hold", http.StatusBadRequest, apicode.InvalidBody.Name(), acknowledges(store, "", "some", 8)},
			{"a service that is no store", http.StatusUnauthorized, apicode.Unauthorized.Name(), acknowledges(apitest.ServiceTokenSubject, "", "held", 8)},
			{"a person", http.StatusForbidden, apicode.PrivacyStoreRequired.Name(), acknowledges("", apitest.AccessFull, "held", 8)},
			{"a caller with no credential", http.StatusUnauthorized, apicode.NoIdentity.Name(), acknowledges("", "", "held", 8)},
		}},
		{"OPEN/%s/transcripts", []addressedRequest{
			{"the store for another store", http.StatusForbidden, apicode.PrivacyStoreRequired.Name(), acknowledges(store, "", "held", 8)},
		}},
		{"HIDDEN/%s/archive", []addressedRequest{
			{"the store, of a hidden project", http.StatusOK, "", acknowledges(store, "", "none", 8)},
			{"a person who does not see the project", http.StatusNotFound, apicode.ProjectNotFound.Name(), acknowledges("", apitest.AccessFull, "held", 8)},
		}},
		{absentProject + "/%s/archive", []addressedRequest{
			{"the store, of a project that does not exist", http.StatusConflict, apicode.PrivacyRevisionStale.Name(), acknowledges(store, "", "held", 8)},
			{"a person, of a project that does not exist", http.StatusNotFound, apicode.ProjectNotFound.Name(), acknowledges("", apitest.AccessFull, "held", 8)},
		}},
	} {
		requireSameAnswers(t, serve, "/api/v2/projects/"+fmt.Sprintf(answer.place, "privacy-state/acks"), "/api/internal/projects/"+fmt.Sprintf(answer.place, "privacy/acks"), answer.requests)
	}
	if acks := apitest.CountRows(t, f.Database, "select count(*) from project_privacy_acks"); acks != 2 {
		t.Errorf("the acknowledgements left %d rows, want 2: one for each project at its revision", acks)
	}
	apitest.SeedExec(t, f.Database, "no acknowledgement of OPEN", `delete from project_privacy_acks where project_key = 'OPEN'`)
	if first := serve(acknowledges(store, "", "held", 8)("/api/internal/projects/OPEN/privacy/acks/archive")); first.Code != http.StatusOK ||
		apitest.CountRows(t, f.Database, "select count(*) from project_privacy_acks where project_key = 'OPEN' and held = 'held'") != 1 {
		t.Errorf("the first acknowledgement at /api/internal answered %d %s, want it stored", first.Code, first.Body.String())
	}
}

func TestAnOpenedHitAnswersTheSameAtBothItsAddresses(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	rig.Broker.Says(readOnlyDaemonToken, apitest.ReadOnlyToken(caller.Jkt))
	rig.Broker.Says("another-session", apitest.LiveNamedToken(caller.Jkt))
	for _, project := range []string{"SEEN", "HIDDEN"} {
		apitest.CreateInteractionIssue(t, rig.Handler, project, "Lanternwick harbour wall of "+project, "Notes on the harbour wall.")
	}
	const target, searcher = "/api/v2/search-results?q=Lanternwick", "bob@example.com"
	searched := func(request *http.Request) (string, map[string]map[string]any) {
		answered := rig.Serve(request)
		search := apitest.SearchIDOf(t, target, answered)
		api.ServerDetachedForTest(rig.Served).Wait()
		hits := map[string]map[string]any{}
		for place, hit := range apitest.DecodeBody[core.PageForTest[struct{ Kind, ID string }]](t, answered).Items {
			project, _, _ := strings.Cut(hit.ID, "-")
			hits[project] = map[string]any{"kind": hit.Kind, "id": hit.ID, "rank": place + 1}
		}
		if hits["SEEN"] == nil || hits["HIDDEN"] == nil {
			t.Fatalf("the search answered %s, want a hit of SEEN and one of HIDDEN", answered.Body.String())
		}
		return search, hits
	}
	search, hits := searched(asLogin(t, http.MethodGet, searcher, nil)(target))
	public := func(id string) string { return "/api/v2/search-records/" + id + "/opened-hits" }
	internal := func(id string) string { return "/api/internal/search-records/" + id }
	methodAt := func(path string) string {
		if strings.HasPrefix(path, "/api/internal/") {
			return http.MethodPatch
		}
		return http.MethodPost
	}
	person := func(login, key string, body map[string]any) func(string) *http.Request {
		return func(path string) *http.Request {
			request := asLogin(t, methodAt(path), login, body)(path)
			if key != "" {
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
			}
			return request
		}
	}
	session := func(token string, body map[string]any) func(string) *http.Request {
		return func(path string) *http.Request { return caller.Presenting(t, methodAt(path), path, token, body) }
	}
	wrong := map[string]any{"kind": "issue", "id": hits["SEEN"]["id"], "rank": 40}
	requireSameAnswers(t, rig.Serve, public(search), internal(search), []addressedRequest{
		{"another person", http.StatusForbidden, apicode.SearchRecordNotYours.Name(), person(apitest.BrokerTestPerson, "", hits["SEEN"])},
		{"a session that did not search", http.StatusForbidden, apicode.SearchRecordNotYours.Name(), session("another-session", hits["SEEN"])},
		{"a read-only token", http.StatusForbidden, apicode.ReadOnlyToken.Name(), session(readOnlyDaemonToken, hits["SEEN"])},
		{"a caller with no credential", http.StatusUnauthorized, apicode.NoIdentity.Name(), person("", "", hits["SEEN"])},
		{"a hit at a rank that holds none", http.StatusConflict, apicode.OpenedHitNotAtRank.Name(), person(searcher, "", wrong)},
		{"a rank that is a word", http.StatusBadRequest, apicode.InvalidJSON.Name(), person(searcher, "", map[string]any{"kind": "issue", "id": "x", "rank": "first"})},
	})
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, "HIDDEN")
	requireSameAnswers(t, rig.Serve, public(search), internal(search), []addressedRequest{
		{"a hit that the person sees no more", http.StatusConflict, apicode.OpenedHitNotAtRank.Name(), person(searcher, "", hits["HIDDEN"])},
		{"another caller, of a search that the list leaves out", http.StatusNotFound, apicode.SearchRecordNotFound.Name(), session("another-session", hits["SEEN"])},
	})
	missing := uuid.NewString()
	requireSameAnswers(t, rig.Serve, public(missing), internal(missing), []addressedRequest{
		{"the person, of a search that no record has", http.StatusNotFound, apicode.SearchRecordNotFound.Name(), person(searcher, "", hits["SEEN"])},
	})
	stored := func(search string) int64 {
		return apitest.CountRows(t, rig.Database, "select count(*) from search_opened_hits where search_id = $1::uuid", search)
	}
	if got := stored(search); got != 0 {
		t.Fatalf("the refused hits stored %d rows, want none", got)
	}
	requireRepeated(t, rig.Serve, public(search), internal(search), http.StatusCreated, person(searcher, "a-hit-first-at-v2", hits["SEEN"]))
	requireRepeated(t, rig.Serve, internal(search), public(search), http.StatusCreated, person(searcher, "a-hit-first-at-internal", hits["SEEN"]))
	if got := stored(search); got != 2 {
		t.Errorf("one hit under two keys stored %d rows, want 2: the key alone makes a repeat count once", got)
	}

	ofProject := func(project string) string {
		answer, token := apitest.LiveNamedToken(caller.Jkt), "the session's token of "+project
		answer.Session, answer.Projects = "ses_a1a1a1a1a1a1", []string{project}
		rig.Broker.Says(token, answer)
		return token
	}
	ofHidden, ofSeen := ofProject("HIDDEN"), ofProject("SEEN")
	own, ownHits := searched(caller.Presenting(t, http.MethodGet, target, ofHidden, nil))
	requireSameAnswers(t, rig.Serve, public(own), internal(own), []addressedRequest{
		{"the token of SEEN, of the hit of HIDDEN", http.StatusConflict, apicode.OpenedHitNotAtRank.Name(), session(ofSeen, ownHits["HIDDEN"])},
	})
	requireRepeated(t, rig.Serve, public(own), internal(own), http.StatusCreated, underKey("the-hit-of-seen", session(ofSeen, ownHits["SEEN"])))
	requireRepeated(t, rig.Serve, internal(own), public(own), http.StatusCreated, underKey("the-hit-of-hidden", session(ofHidden, ownHits["HIDDEN"])))
	if got := stored(own); got != 2 {
		t.Errorf("the session's tokens stored %d hits, want the two that each may read", got)
	}
}
