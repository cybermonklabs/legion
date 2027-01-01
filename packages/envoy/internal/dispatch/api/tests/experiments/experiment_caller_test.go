//go:build testhooks

package experiments_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

var (
	callerBrokerNotLive = experimentRefusal("BROKER_TOKEN_NOT_ACTIVE", http.StatusUnauthorized,
		"the secrets broker does not hold this access token as live")
	callerServiceExpired = experimentRefusal("OIDC_TOKEN_INVALID", http.StatusUnauthorized,
		"service-account token rejected (expired)")
)

// callerCredential is one credential of a caller the experiment routes admit with no person's
// sign-in. end ends it, so that Dispatch's next check of the caller refuses it with ended, byte for
// byte.
type callerCredential struct {
	request func(t *testing.T, target string) *http.Request
	end     func()
	ended   string
}

type callerRig struct {
	broker     *testserver.BrokerTokenRig
	store      *latchStore
	issuer     *apitest.ServiceTokenIssuer
	caller     *testserver.BrokerCaller
	issue      string
	item, list string
	minted     int
}

// mountCallerReads serves the experiment routes with no result cache over a Store of fixed rows,
// to the secrets broker's tokens, delegated ones too, and to Kubernetes service-account tokens.
func mountCallerReads(t *testing.T) *callerRig {
	t.Helper()
	store := &latchStore{hosts: []string{"h1"}}
	endpoint := httptest.NewServer(store)
	t.Cleanup(endpoint.Close)
	// A test that stops early lets every held read go, so the Store can close.
	t.Cleanup(func() {
		store.mu.Lock()
		defer store.mu.Unlock()
		for _, release := range store.releases {
			release()
		}
	})
	rig := &callerRig{store: store, issuer: apitest.NewServiceTokenIssuer(t), caller: testserver.NewBrokerCaller(t)}
	options := testserver.TestServerOptions{
		Telemetry: telemetry.NewReader(telemetry.Config{URL: endpoint.URL, Read: telemetry.Login{User: "fixture-reader"}}),
	}
	options.Oidc = rig.issuer.Verifier(t)
	rig.broker = testserver.NewBrokerTokenRigOn(t, options, apitest.ServeDelegationForTest)
	through := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	api.ServerDepsForTest(rig.broker.Served).ExperimentMembership = core.ExperimentMembershipCoverage{Memberships: through, Experiment: through}
	project := apitest.BrokerTestProject
	apitest.SeedLegionProjects(t, rig.broker.Handler, project)
	created := apitest.DispatchRequest(t, rig.broker.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": "Experiment read by a token", "labels": []string{cacheExperimentLabel}, "force": true,
	}, apitest.BrokerTestPerson)
	apitest.WantStatus(t, "create the experiment issue", created, http.StatusCreated)
	rig.issue = apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key
	window := url.Values{"from": {cacheStart}, "to": {"2026-12-27T00:00:00.000000009Z"}}
	rig.list = "/api/v2/projects/" + project + "/activity/experiments?" + window.Encode()
	window.Set("include", "sessions")
	rig.item = "/api/v2/projects/" + project + "/activity/experiments/" + url.PathEscape(cacheExperimentLabel) + "?" + window.Encode()
	return rig
}

// brokerToken has the stub broker answer a new token as answer until the token is ended.
func (rig *callerRig) brokerToken(answer ciphertoken.Introspection) callerCredential {
	rig.minted++
	token := fmt.Sprintf("broker-token-%d", rig.minted)
	rig.broker.Broker.Says(token, answer)
	return callerCredential{
		request: func(t *testing.T, target string) *http.Request {
			return rig.caller.Presenting(t, http.MethodGet, target, token, nil)
		},
		end:   func() { rig.broker.Broker.Says(token, ciphertoken.Introspection{}) },
		ended: callerBrokerNotLive,
	}
}

// delegatedToken is a Legion daemon's token acting for the person on the broker's project.
func (rig *callerRig) delegatedToken() callerCredential {
	answer := apitest.PersonScopedTokenAnswer(rig.caller.Jkt)
	answer.Subject, answer.Scope = apitest.BrokerTestSession, ""
	answer.ProjectScope, answer.Projects = ciphertoken.ProjectScopeDelegated, []string{apitest.BrokerTestProject}
	answer.Act = &oauthwire.Actor{Subject: ciphertoken.LegionDaemonSessionPrefix + apitest.BrokerTestProject}
	return rig.brokerToken(answer)
}

// serviceToken is a pod's service-account token that expires a few seconds after it is minted;
// ending it waits until it has expired.
func (rig *callerRig) serviceToken(t *testing.T) callerCredential {
	t.Helper()
	claims := rig.issuer.Claims(apitest.ServiceTokenSubject, apitest.ServiceTokenAudience)
	expires := time.Now().Add(3 * time.Second).Truncate(time.Second)
	claims["exp"] = expires.Unix()
	token := rig.issuer.Mint(t, rig.issuer.Signing, claims)
	return callerCredential{
		request: func(t *testing.T, target string) *http.Request {
			return apitest.BrokerRequest(t, http.MethodGet, target, nil, "Bearer "+token, "")
		},
		end:   func() { time.Sleep(time.Until(expires.Add(1100 * time.Millisecond))) },
		ended: callerServiceExpired,
	}
}

// wantCallerServed checks a caller's read of both routes: the item with the issue's one session,
// and the collection listing the label with one session.
func (rig *callerRig) wantCallerServed(t *testing.T, name string, credential callerCredential) {
	t.Helper()
	item := rig.broker.Serve(credential.request(t, rig.item))
	apitest.WantStatus(t, name+" reads the item", item, http.StatusOK)
	if got := item.Header().Get("Dispatch-Experiment-Cache"); got != "live" {
		t.Errorf("%s item cache status = %q, want live", name, got)
	}
	compareCacheSession(t, apitest.DecodeBody[cacheFigures](t, item), rig.issue, rig.issue+"-s0")
	list := rig.broker.Serve(credential.request(t, rig.list))
	apitest.WantStatus(t, name+" reads the collection", list, http.StatusOK)
	read := apitest.DecodeBody[api.ExperimentLabelsReadForTest](t, list)
	if len(read.Items) != 1 || read.Items[0].Label != cacheExperimentLabel || read.Items[0].Sessions == nil ||
		*read.Items[0].Sessions != 1 || read.Items[0].Issues != 1 {
		t.Errorf("%s collection = %s, want %s with one issue and one session", name, list.Body.String(), cacheExperimentLabel)
	}
}

// Service-account, broker and delegated tokens read both experiment routes with no result cache.
// A token that stops being live while its read waits on the Store is refused with that credential's
// refusal, byte for byte, and no experiment figure.
func TestExperimentReadsCheckServiceBrokerAndDelegatedCallers(t *testing.T) {
	t.Parallel()
	rig := mountCallerReads(t)
	served := map[string]callerCredential{
		"person-broker": rig.brokerToken(apitest.PersonScopedTokenAnswer(rig.caller.Jkt)),
		"delegated":     rig.delegatedToken(),
		"service-token": {request: func(t *testing.T, target string) *http.Request {
			return apitest.BrokerRequest(t, http.MethodGet, target, nil, "Bearer "+rig.issuer.MintMethod(t, apitest.ServiceTokenAudience), "")
		}},
	}
	for _, name := range []string{"person-broker", "delegated", "service-token"} {
		rig.wantCallerServed(t, name, served[name])
	}
	for _, kind := range []struct {
		name string
		mint func(t *testing.T) callerCredential
	}{
		{"person-broker", func(*testing.T) callerCredential {
			return rig.brokerToken(apitest.PersonScopedTokenAnswer(rig.caller.Jkt))
		}},
		{"delegated", func(*testing.T) callerCredential { return rig.delegatedToken() }},
		{"service-token", rig.serviceToken},
	} {
		for route, target := range map[string]string{"item": rig.item, "collection": rig.list} {
			t.Run(kind.name+"/"+route, func(t *testing.T) {
				credential := kind.mint(t)
				hold := rig.store.hold(t, "ties", "", 1)
				result := pendingExperimentCacheRequest(rig.broker.Handler, credential.request(t, target))
				held := hold.awaitHeld(t)
				credential.end()
				held[0].release()
				response := apitest.AwaitResponse(t, result)
				if response.Code != http.StatusUnauthorized || response.Body.String() != credential.ended {
					t.Errorf("the %s whose credential ended mid-read answered %d %q, want 401 %q",
						route, response.Code, response.Body.String(), credential.ended)
				}
				fresh := rig.broker.Serve(credential.request(t, target))
				if fresh.Code != response.Code || fresh.Body.String() != response.Body.String() {
					t.Errorf("a new %s request with the ended credential answered %d %q, want the mid-read refusal %d %q",
						route, fresh.Code, fresh.Body.String(), response.Code, response.Body.String())
				}
			})
		}
	}
}
