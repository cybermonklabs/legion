//go:build testhooks

package access_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchops/grants"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

const (
	secretID = "11111111-1111-4111-8111-111111111111"
	loginID  = "22222222-2222-4222-8222-222222222222"
	signInID = "33333333-3333-4333-8333-333333333333"
)

var grantEnds = []struct{ id, relay, body string }{
	{"credential." + secretID, "POST /v1/grants/" + secretID + "/revoke-by-approver", `{"approver":"alice"}`},
	{"machine_login." + loginID, "POST /v1/launcher-credentials/" + loginID + "/revoke-by-approver", `{"approver":"alice"}`},
	{"sign_in." + signInID, "POST /v1/person-signins/" + signInID + "/revoke", `{"person":"alice"}`},
}

func newGrantsBroker(t *testing.T, note string) *apitest.FakeBrokerRig {
	t.Helper()
	rig := apitest.NewFakeBrokerRig(t)
	noted := func(body string) string { return strings.ReplaceAll(body, "<note>", `"note":"`+note+`"`) }
	rig.BodyByRoute["GET /v1/grants"] = noted(`{<note>,"grants":[{<note>,"grant_id":"` + secretID + `","granted":"approval","record_id":"rec1",` +
		`"enrollment":{<note>,"kind":"pod","runtime_id":"pod-1","operator":"alice","slot":null},"names":["A_SECRET"],"approver":"alice","decided_by":"alice",` +
		`"expires_at":null,"created_at":"2026-11-02T00:00:00Z"}]}`)
	rig.BodyByRoute["GET /v1/launcher-credentials"] = noted(`{<note>,"credentials":[{<note>,"credential_id":"` + loginID + `","host":"a-host","service":"a-service",` +
		`"subject":null,"person":null,"approved_by":"bob","issued_at":"2026-11-03T00:00:00Z","expires_at":"2026-12-03T00:00:00Z","expired":false,"dispatch_scopes":null,"reason":""}]}`)
	rig.BodyByRoute["GET /v1/person-signins"] = noted(`{<note>,"signins":[{<note>,"signin_id":"` + signInID + `","machine":"a-machine","thumbprint":"a-thumbprint",` +
		`"created_at":"2026-11-01T00:00:00Z","last_used_at":"2026-11-04T00:00:00Z","approve":true}]}`)
	return rig
}

func TestTheGrantsOfAPersonAreOneListOfThreeKinds(t *testing.T) {
	t.Parallel()
	canary := apitest.PlantedCanary()
	handler := testserver.NewCredentialTestHandler(t, newGrantsBroker(t, canary).Server.URL)
	read := func(address string) dispatchwire.List[grants.Grant] {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, address, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %s, want 200", address, response.Code, response.Body)
		}
		if strings.Contains(response.Body.String(), canary) {
			t.Errorf("GET %s passes on a member that the broker added: %s", address, response.Body)
		}
		page := apitest.DecodeBody[dispatchwire.List[grants.Grant]](t, response)
		if page.Total != 3 {
			t.Errorf("GET %s counts %d grants, want all 3", address, page.Total)
		}
		return page
	}
	want := []string{"machine_login." + loginID, "credential." + secretID, "sign_in." + signInID}
	whole := read("/api/v2/me/grants")
	for _, grant := range whole.Items {
		held := map[string]bool{"credential": grant.Credential != nil, "machine_login": grant.MachineLogin != nil, "sign_in": grant.SignIn != nil}
		for kind, holds := range held {
			if holds != (kind == grant.Kind) {
				t.Errorf("the grant %s of the kind %s holds %v", grant.ID, grant.Kind, held)
			}
		}
	}
	if got := grantIDs(whole.Items); !slices.Equal(got, want) || whole.Next != nil {
		t.Errorf("the list = %v, next %v, want %v on one page", got, whole.Next, want)
	}
	var paged []string
	next := new("/api/v2/me/grants?limit=1")
	for pages := 0; next != nil; pages++ {
		if pages == 3 {
			t.Fatal("the list has a page behind its last grant")
		}
		page := read(*next)
		paged, next = append(paged, grantIDs(page.Items)...), page.Next
	}
	if !slices.Equal(paged, want) {
		t.Errorf("the pages hold %v, want %v", paged, want)
	}
	if count := read("/api/v2/me/grants?limit=0"); len(count.Items) != 0 || count.Next != nil {
		t.Errorf("limit=0 answers %v and next %v, want the count alone", count.Items, count.Next)
	}
}

func grantIDs(items []grants.Grant) []string {
	ids := make([]string, len(items))
	for at, grant := range items {
		ids[at] = grant.ID
	}
	return ids
}

func TestAListOfGrantsThatTheBrokerRefusesInPartIsRefusedWhole(t *testing.T) {
	t.Parallel()
	for _, refusing := range []string{"GET /v1/grants", "GET /v1/launcher-credentials", "GET /v1/person-signins"} {
		t.Run(refusing, func(t *testing.T) {
			rig := newGrantsBroker(t, "")
			rig.StatusByRoute[refusing], rig.BodyByRoute[refusing] = http.StatusInternalServerError, `{"code":"INTERNAL","error":"the database is away"}`
			handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)
			response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/grants", nil, "alice")
			if response.Code < http.StatusInternalServerError || strings.Contains(response.Body.String(), `"items"`) {
				t.Errorf("the list = %d %s, want it refused whole", response.Code, response.Body)
			}
		})
	}
}

// Each kind of its own answers what the old list of that kind did, and asks the broker for no other.
func TestOneKindOfGrantIsListedAlone(t *testing.T) {
	t.Parallel()
	rig := newGrantsBroker(t, "")
	handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)
	relays := map[string]string{"credential": "GET /v1/grants", "machine_login": "GET /v1/launcher-credentials", "sign_in": "GET /v1/person-signins"}
	for _, kind := range []struct{ name, before, id string }{
		{"credential", "/api/v2/credential-grants", "grant_id"},
		{"machine_login", "/api/v2/machine-logins", "credential_id"},
		{"sign_in", "/api/v2/me/signins", "signin_id"},
	} {
		t.Run(kind.name, func(t *testing.T) {
			delete(rig.StatusByRoute, relays[kind.name])
			old := apitest.DecodeBody[dispatchwire.List[map[string]any]](t, apitest.DispatchRequest(t, handler, http.MethodGet, kind.before, nil, "alice"))
			var want []string
			for _, row := range old.Items {
				want = append(want, fmt.Sprintf("%s.%v", kind.name, row[kind.id]))
			}
			for other, relay := range relays {
				if other != kind.name {
					rig.StatusByRoute[relay] = http.StatusInternalServerError
				}
			}
			for _, query := range []string{"?kind=" + kind.name, "?kind=" + kind.name + "&limit=0"} {
				before := len(rig.RelaysSince(0))
				response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/grants"+query, nil, "alice")
				page := apitest.DecodeBody[dispatchwire.List[grants.Grant]](t, response)
				listed := want
				if strings.Contains(query, "limit=0") {
					listed = nil
				}
				if response.Code != http.StatusOK || len(want) != 1 || !slices.Equal(grantIDs(page.Items), append([]string{}, listed...)) || page.Total != len(want) || page.Next != nil {
					t.Errorf("GET %s = %d %s, want %v of %d", query, response.Code, response.Body, listed, len(want))
				}
				if asked := rig.RelaysSince(before); len(asked) != 1 || asked[0].Route != relays[kind.name] {
					t.Errorf("GET %s asked the broker %+v, want %s alone", query, asked, relays[kind.name])
				}
			}
		})
	}
}

func TestAPageOfGrantsIsReadWithItsOwnKind(t *testing.T) {
	t.Parallel()
	handler := testserver.NewCredentialTestHandler(t, newGrantsBroker(t, "").Server.URL)
	first := apitest.DecodeBody[dispatchwire.List[grants.Grant]](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/grants?limit=1", nil, "alice"))
	if first.Next == nil {
		t.Fatal("a page of one grant names no next page, and three grants are there")
	}
	apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, *first.Next+"&kind=sign_in", nil, "alice"),
		http.StatusBadRequest, apicode.PageTokenFilters.Name())
	for _, unknown := range []string{"secret", "credential,sign_in", "Credential", "machine-login"} {
		apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/grants?kind="+url.QueryEscape(unknown), nil, "alice"),
			http.StatusBadRequest, apicode.InvalidInput.Name())
	}
}

func TestAGrantIsEndedByTheIDThatItsListGives(t *testing.T) {
	t.Parallel()
	rig := newGrantsBroker(t, "")
	handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)
	for _, end := range grantEnds {
		before := len(rig.RelaysSince(0))
		response := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/me/grants/"+end.id, map[string]any{"approver": "bob", "person": "bob"}, "Alice")
		if response.Code != http.StatusNoContent || response.Body.Len() != 0 {
			t.Errorf("DELETE %s = %d %s, want an empty 204", end.id, response.Code, response.Body)
		}
		relays := rig.RelaysSince(before)
		if len(relays) != 1 || relays[0].Route != end.relay || relays[0].Body != end.body {
			t.Errorf("DELETE %s asked the broker %+v, want %s with %s alone", end.id, relays, end.relay, end.body)
		}
		rig.StatusByRoute[end.relay], rig.BodyByRoute[end.relay] = http.StatusNotFound, `{"code":"NOT_FOUND","error":"no such id"}`
		apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/me/grants/"+end.id, nil, "alice"),
			http.StatusNotFound, apicode.CredentialGrantNotFound.Name())
	}
}

func TestAnIDThatNoListOfGrantsGivesReachesNoBroker(t *testing.T) {
	t.Parallel()
	rig := newGrantsBroker(t, "")
	handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)
	remove := func(id string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/me/grants/"+url.PathEscape(id), nil, "alice")
	}
	for _, id := range []string{secretID, loginID, signInID, "secret." + secretID, "Credential." + secretID, "credential", "sign_in", "." + secretID, secretID + ".credential"} {
		refused := apitest.RequireRefused(t, remove(id), http.StatusBadRequest, apicode.InvalidInput.Name())
		for _, kind := range []string{"credential", "machine_login", "sign_in"} {
			if !strings.Contains(refused.Error, kind) {
				t.Errorf("the refusal of the id %q does not name the kind %s: %s", id, kind, refused.Error)
			}
		}
	}
	for _, id := range []string{
		"credential.", "credential.rec1", "machine_login.rec1", "sign_in.rec1",
		"credential." + secretID + ".", "credential." + secretID + "." + loginID, "credential.credential." + secretID,
		"credential." + secretID + "/revoke", "credential.../" + secretID, "credential...", "credential.%2F" + secretID, "credential.%2e%2e%2f" + secretID,
		"credential.{" + secretID + "}", "credential.urn:uuid:" + secretID, "credential." + strings.ReplaceAll(secretID, "-", ""),
		"credential." + secretID + "?x=1", "credential." + secretID + "\n",
	} {
		apitest.RequireRefused(t, remove(id), http.StatusNotFound, apicode.CredentialGrantNotFound.Name())
	}
	if relays := rig.RelaysSince(0); len(relays) != 0 {
		t.Errorf("the ids reached the broker: %+v", relays)
	}
}

func TestAGrantRelaysNoRefusalOfWhatDispatchItselfSends(t *testing.T) {
	t.Parallel()
	rig := newGrantsBroker(t, "")
	handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)
	refused := func(method, path, relay, code string) {
		t.Helper()
		canary := apitest.PlantedCanary()
		rig.StatusByRoute[relay], rig.BodyByRoute[relay] = http.StatusBadRequest, `{"code":"`+code+`","error":"`+canary+`"}`
		response := apitest.DispatchRequest(t, handler, method, path, nil, "alice")
		apitest.RequireRefused(t, response, http.StatusBadGateway, apicode.AgentSecretsRefusalUndeclared.Name())
		if strings.Contains(response.Body.String(), canary) {
			t.Errorf("%s %s passes on the broker's words: %s", method, path, response.Body)
		}
	}
	for at, codes := range [][]string{
		{"APPROVER_IS_GROUP", "APPROVER_REQUIRED", "INVALID_REVOKE", "GRANT_ID_INPUT"},
		{"APPROVER_IS_GROUP", "APPROVER_REQUIRED", "INVALID_REVOKE", "CREDENTIAL_ID_INPUT"},
		{"PERSON_REQUIRED", "INVALID_REVOKE", "SIGNIN_ID_INPUT"},
	} {
		for _, code := range codes {
			refused(http.MethodDelete, "/api/v2/me/grants/"+grantEnds[at].id, grantEnds[at].relay, code)
		}
	}
	refused(http.MethodGet, "/api/v2/me/grants", "GET /v1/grants", "APPROVER_REQUIRED")
}

func TestARestrictedMemberEndsNoGrantOfASecret(t *testing.T) {
	t.Parallel()
	rig := newGrantsBroker(t, "")
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{AgentSecretsURL: rig.Server.URL})
	testserver.SeedMember(t, database, deps, "restricted@example.com", "restricted", "")
	for _, end := range grantEnds {
		before := len(rig.RelaysSince(0))
		response := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/me/grants/"+end.id, nil, "restricted@example.com")
		asked := len(rig.RelaysSince(before))
		if strings.HasPrefix(end.id, "credential.") {
			apitest.RequireRefused(t, response, http.StatusForbidden, apicode.RestrictedMember.Name())
			keyed := apitest.KeyedRequest(t, handler, http.MethodDelete, "/api/v2/me/grants/"+end.id, nil, "restricted@example.com", "end-a-secret")
			apitest.RequireRefused(t, keyed, http.StatusForbidden, apicode.RestrictedMember.Name())
			if named := keyed.Header().Get(contracts.IdempotencyKeyHeader); named != "" {
				t.Errorf("the refused DELETE of %s names the key %s, which it has not taken", end.id, named)
			}
			asked = len(rig.RelaysSince(before))
			if asked != 0 {
				t.Errorf("the refused DELETE of %s asked the broker %d times", end.id, asked)
			}
			continue
		}
		if response.Code != http.StatusNoContent || asked != 1 {
			t.Errorf("DELETE %s = %d %s after %d calls of the broker, want 204 after one", end.id, response.Code, response.Body, asked)
		}
	}
}

func TestTheEndOfAGrantSentAgainWithItsKeyAsksTheBrokerOnce(t *testing.T) {
	t.Parallel()
	rig := newGrantsBroker(t, "")
	handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)
	for _, end := range grantEnds {
		before := len(rig.RelaysSince(0))
		first := apitest.KeyedRequest(t, handler, http.MethodDelete, "/api/v2/me/grants/"+end.id, nil, "alice", "end-"+end.id)
		rig.StatusByRoute[end.relay], rig.BodyByRoute[end.relay] = http.StatusNotFound, `{"code":"NOT_FOUND","error":"no such id"}`
		again := apitest.KeyedRequest(t, handler, http.MethodDelete, "/api/v2/me/grants/"+end.id, nil, "alice", "end-"+end.id)
		if first.Code != http.StatusNoContent || again.Code != http.StatusNoContent || again.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
			t.Errorf("DELETE %s = %d %s, and again with its key = %d %s (%s %q), want 204 and the same answer replayed", end.id,
				first.Code, first.Body, again.Code, again.Body, contracts.IdempotencyReplayedHeader, again.Header().Get(contracts.IdempotencyReplayedHeader))
		}
		if asked := len(rig.RelaysSince(before)); asked != 1 {
			t.Errorf("DELETE %s sent twice with one key asked the broker %d times, want once", end.id, asked)
		}
	}
}

func TestEachKindOfGrantNeedsPersonAndApproveToEnd(t *testing.T) {
	t.Parallel()
	rig := newGrantsBroker(t, "")
	serving := testserver.NewApproveOnlyRig(t, testserver.TestServerOptions{AgentSecretsURL: rig.Server.URL})
	for _, end := range grantEnds {
		path := fmt.Sprintf("/api/v2/me/grants/%s", end.id)
		before := len(rig.RelaysSince(0))
		apitest.RequireRefused(t, serving.Send(t, serving.Person, http.MethodDelete, path, nil), http.StatusForbidden, apicode.OAuthScopeRequired.Name(), "approve")
		if asked := len(rig.RelaysSince(before)); asked != 0 {
			t.Errorf("the refused DELETE of %s asked the broker %d times", end.id, asked)
		}
		if response := serving.Send(t, serving.ApproveOnly, http.MethodDelete, path, nil); response.Code != http.StatusNoContent {
			t.Errorf("an approve-only token's DELETE of %s = %d %s, want 204", end.id, response.Code, response.Body)
		}
	}
}
