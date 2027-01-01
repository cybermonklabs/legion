//go:build testhooks

package legion_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func requireRepeated(t *testing.T, serve func(*http.Request) *httptest.ResponseRecorder, first, other, key string, status int, at func(string) *http.Request) {
	t.Helper()
	under := func(path string) *httptest.ResponseRecorder {
		request := at(path)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return serve(request)
	}
	settled, repeat := under(first), under(other)
	if settled.Code != status || apitest.Replayed(settled) {
		t.Errorf("the write at %s answered %d %s (replayed: %t), want %d", first, settled.Code, settled.Body.String(), apitest.Replayed(settled), status)
	}
	if repeat.Code != status || !apitest.Replayed(repeat) || repeat.Body.String() != settled.Body.String() {
		t.Errorf("the repeat at %s answered %d %s (replayed: %t), want the first answer again: %s",
			other, repeat.Code, repeat.Body.String(), apitest.Replayed(repeat), settled.Body.String())
	}
}

func TestARepeatOfAProjectsWriteGetsItsFirstAnswerAtTheOtherAddress(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	by := func(method string, body any) func(string) *http.Request {
		return func(path string) *http.Request {
			return rig.caller.Presenting(t, method, path, fenceDaemonTokenOf(fenceTestProject), body)
		}
	}
	binding := func(session string, revision int) func(string) *http.Request {
		return by(http.MethodPut, map[string]any{"session": session, "status_session": session, "revision": revision})
	}
	const public, internal = "/api/v2/projects/" + fenceTestProject, "/api/internal/projects/" + fenceTestProject
	requireRepeated(t, rig.Serve, public+"/controller", internal+"/controller", "a-controller-at-v2", http.StatusOK, binding("ses-first-controller", 1))
	requireRepeated(t, rig.Serve, internal+"/controller", public+"/controller", "a-controller-at-internal", http.StatusOK, binding("ses-second-controller", 2))

	requireRepeated(t, rig.Serve, public+"/legion-outages", internal+"/outages", "a-join", http.StatusOK,
		by(http.MethodPost, apitest.OutageJoin(1, 1, fenceTestProject+"-1/task", "launch refused")))
	requireRepeated(t, rig.Serve, internal+"/outages", public+"/legion-outages", "an-end", http.StatusOK,
		by(http.MethodPost, map[string]any{"action": "end", "item": 1, "effect": 2}))
	if effects := apitest.CountRows(t, rig.Database, "select count(*) from core_outage_effects"); effects != 2 {
		t.Errorf("a join and an end, each sent at both addresses, left %d effects, want 2", effects)
	}
}

func TestAnAcknowledgementSentAtBothItsAddressesIsOneRecord(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{Oidc: issuer.Verifier(t), PrivacyStores: testserver.PrivacyTestStores()})
	f.Project(t, "OPEN")
	testserver.SeedPrivacyPreparation(t, f, "OPEN", "preparing", 8)
	for _, root := range []string{"/api/v2/projects/OPEN/privacy-state", "/api/internal/projects/OPEN/privacy"} {
		request := apitest.NewDispatchRequest(t, http.MethodPut, root+"/acks/archive", map[string]any{"revision": 8, "held": "held"}, "")
		request.Header.Set("Authorization", "Bearer "+issuer.Mint(t, issuer.Signing, issuer.Claims(apitest.PrivacyTestStoreSubject, apitest.ServiceTokenAudience)))
		response := httptest.NewRecorder()
		f.Handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Errorf("the store's acknowledgement at %s answered %d %s, want 200", root, response.Code, response.Body.String())
		}
		if acks := apitest.CountRows(t, f.Database, "select count(*) from project_privacy_acks where project_key = 'OPEN' and held = 'held'"); acks != 1 {
			t.Errorf("after the acknowledgement at %s the project has %d, want 1", root, acks)
		}
	}
}

func TestAnOpenedHitAnswersTheSameAtBothItsAddresses(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	for _, project := range []string{"SEEN", "HIDDEN"} {
		apitest.CreateInteractionIssue(t, rig.Handler, project, "Lanternwick harbour wall of "+project, "Notes on the harbour wall.")
	}
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, "HIDDEN")
	ofProject := func(project string) string {
		answer, token := apitest.LiveNamedToken(caller.Jkt), "the session's token of "+project
		answer.Session, answer.Projects = "ses_a1a1a1a1a1a1", []string{project}
		rig.Broker.Says(token, answer)
		return token
	}
	ofHidden, ofSeen := ofProject("HIDDEN"), ofProject("SEEN")
	const target = "/api/v2/search-results?q=Lanternwick"
	answered := rig.Serve(caller.Presenting(t, http.MethodGet, target, ofHidden, nil))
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
	public, internal := "/api/v2/search-records/"+search+"/opened-hits", "/api/internal/search-records/"+search
	opens := func(token, project string) func(string) *http.Request {
		return func(path string) *http.Request {
			method := http.MethodPost
			if path == internal {
				method = http.MethodPatch
			}
			return caller.Presenting(t, method, path, token, hits[project])
		}
	}
	requireSameAnswers(t, rig.Serve, public, internal, []addressedRequest{
		{"the token of SEEN, of the hit of HIDDEN", http.StatusConflict, apicode.OpenedHitNotAtRank.Name(), opens(ofSeen, "HIDDEN")},
	})
	requireRepeated(t, rig.Serve, public, internal, "the-hit-of-seen", http.StatusCreated, opens(ofSeen, "SEEN"))
	requireRepeated(t, rig.Serve, internal, public, "the-hit-of-hidden", http.StatusCreated, opens(ofHidden, "HIDDEN"))
	if stored := apitest.CountRows(t, rig.Database, "select count(*) from search_opened_hits where search_id = $1::uuid", search); stored != 2 {
		t.Errorf("two hits, each sent at both addresses, stored %d rows, want 2", stored)
	}
}
