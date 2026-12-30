//go:build testhooks

package access_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc"
)

func seedServiceTokenIssue(t *testing.T, handler http.Handler) string {
	t.Helper()
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Service tokens",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	return apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key
}

type commentAuthor struct {
	Author model.Actor `json:"author"`
}

func TestServiceTokenActorCarriesVerifiedSubject(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Oidc: issuer.Verifier(t)})
	key := seedServiceTokenIssue(t, handler)
	token := issuer.MintMethod(t, apitest.ServiceTokenAudience)

	created := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{
		"body":  "the worker reports in",
		"actor": map[string]any{"kind": "session", "id": "ses_x"},
	}, token)
	if created.Code != http.StatusCreated {
		t.Fatalf("service-token comment: status=%d body=%s", created.Code, created.Body.String())
	}
	comment := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, created)

	read := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/comments/"+comment.ID, nil, token)
	if read.Code != http.StatusOK {
		t.Fatalf("read comment: status=%d body=%s", read.Code, read.Body.String())
	}
	author := apitest.DecodeBody[struct {
		Comment commentAuthor `json:"comment"`
	}](t, read).Comment.Author
	if author.Kind != "session" || author.ID != "ses_x" {
		t.Fatalf("persisted author = %#v, want the session the body named", author)
	}
	if author.Owner != nil {
		t.Fatalf("persisted author owner = %q, want none for a service token", *author.Owner)
	}
	if author.Service == nil || *author.Service != apitest.ServiceTokenSubject {
		t.Fatalf("persisted author service = %v, want %q", author.Service, apitest.ServiceTokenSubject)
	}

	events := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/events", nil, token)
	if events.Code != http.StatusOK {
		t.Fatalf("read events: status=%d body=%s", events.Code, events.Body.String())
	}
	log := apitest.DecodeBody[[]model.Event](t, events)
	var found *model.Actor
	for index, event := range log {
		if event.Type == "comment.created" {
			found = &log[index].Actor
		}
	}
	if found == nil {
		t.Fatalf("no comment.created event in %d events", len(log))
	}
	if found.Service == nil || *found.Service != apitest.ServiceTokenSubject {
		t.Fatalf("comment.created actor service = %v, want %q", found.Service, apitest.ServiceTokenSubject)
	}
}

func TestServiceTokenWhoamiNamesTheSubject(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Oidc: issuer.Verifier(t)})

	response := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, issuer.MintMethod(t, apitest.ServiceTokenAudience))
	if response.Code != http.StatusOK {
		t.Fatalf("service-token whoami: status=%d body=%s", response.Code, response.Body.String())
	}
	got := apitest.DecodeBody[struct {
		Kind    string  `json:"kind"`
		Owner   *string `json:"owner"`
		Service *string `json:"service"`
	}](t, response)
	if got.Kind != "agent" || got.Owner != nil {
		t.Fatalf("service-token whoami = %#v, want an agent with a null owner", got)
	}
	if got.Service == nil || *got.Service != apitest.ServiceTokenSubject {
		t.Fatalf("service-token whoami service = %v, want %q", got.Service, apitest.ServiceTokenSubject)
	}
}

// If this test fails because it is brittle, delete it.
func TestServiceTokenForAnotherAudienceIsRejectedAsInvalidToken(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Oidc: issuer.Verifier(t)})

	response := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, issuer.MintMethod(t, "envoy"))
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("wrong-audience token: status=%d body=%s", response.Code, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), `"code":"OIDC_TOKEN_INVALID"`) {
		t.Fatalf("wrong-audience token body = %s, want code OIDC_TOKEN_INVALID", response.Body.String())
	}
}

type issuerDownVerifier struct{}

func (issuerDownVerifier) VerifyClaims(context.Context, string, ...any) (string, oidc.Claims, error) {
	return "", oidc.Claims{}, fmt.Errorf("%w: the test's issuer is down", oidc.ErrIssuerUnavailable)
}

type signInDownIdentity struct{}

func (signInDownIdentity) Login(*http.Request) (string, error) {
	return "", fmt.Errorf("%w: %w", identity.ErrSignInUnavailable, fmt.Errorf("oidc: refresh: %w: 503", oidc.ErrIssuerUnavailable))
}

// If this test fails because it is brittle, delete it.
func TestAServiceTokenIssuerOutageAndASignInOutageEachAnswerTheirOwnCode(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Oidc: issuerDownVerifier{}, Identity: signInDownIdentity{}})

	service := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, "header.payload.signature")
	if service.Code != http.StatusServiceUnavailable || !strings.Contains(service.Body.String(), `"code":"OIDC_ISSUER_UNAVAILABLE"`) {
		t.Errorf("a service-account token while its issuer is down: status=%d body=%s, want 503 OIDC_ISSUER_UNAVAILABLE", service.Code, service.Body.String())
	}
	person := httptest.NewRecorder()
	handler.ServeHTTP(person, httptest.NewRequest(http.MethodGet, "/api/v1/whoami", nil))
	if person.Code != http.StatusServiceUnavailable || !strings.Contains(person.Body.String(), `"code":"SIGNIN_UNAVAILABLE"`) {
		t.Errorf("a person while the sign-in issuer is down: status=%d body=%s, want 503 SIGNIN_UNAVAILABLE", person.Code, person.Body.String())
	}
}

func TestAuthenticationErrorWireRefusals(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		err    error
		status int
		code   string
	}{
		{identity.ErrNoIdentity, http.StatusUnauthorized, "NO_IDENTITY"},
		{identity.ErrSignInUnavailable, http.StatusServiceUnavailable, "SIGNIN_UNAVAILABLE"},
		{identity.ErrInvitationsUnreadable, http.StatusServiceUnavailable, "MEMBERSHIP_UNREADABLE"},
		{errors.New("identity store read failed"), http.StatusInternalServerError, "INTERNAL"},
	} {
		for _, version := range []string{"v1", "v2"} {
			t.Run(version+"/"+row.code, func(t *testing.T) {
				request := httptest.NewRequest(http.MethodGet, "/api/"+version+"/me", nil)
				answer := httptest.NewRecorder()
				(&core.Server{}).WriteAuthenticationError(answer, request, fmt.Errorf("fixture: %w", row.err))
				if answer.Code != row.status || !strings.Contains(answer.Body.String(), `"code":"`+row.code+`"`) {
					t.Fatalf("HTTP %d %s, want %d %s", answer.Code, answer.Body.String(), row.status, row.code)
				}
			})
		}
	}
}

func TestSuppliedServiceIsIgnored(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Oidc: issuer.Verifier(t)})
	key := seedServiceTokenIssue(t, handler)

	created := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{
		"body": "trust me",
		"actor": map[string]any{
			"kind":    "session",
			"id":      "ses_x",
			"service": "system:serviceaccount:kube-system:admin",
		},
	}, "agent-token")
	if created.Code != http.StatusCreated {
		t.Fatalf("shared-token comment: status=%d body=%s", created.Code, created.Body.String())
	}
	comment := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, created)

	read := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/comments/"+comment.ID, nil, "agent-token")
	if read.Code != http.StatusOK {
		t.Fatalf("read comment: status=%d body=%s", read.Code, read.Body.String())
	}
	author := apitest.DecodeBody[struct {
		Comment commentAuthor `json:"comment"`
	}](t, read).Comment.Author
	if author.Service != nil {
		t.Fatalf("supplied service was persisted as %q; the body must not decide it", *author.Service)
	}
}

// If this test fails because it is brittle, delete it.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestRejectionLogOmitsTheTokensUnverifiedClaims(t *testing.T) {
	issuer := apitest.NewServiceTokenIssuer(t)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Oidc: issuer.Verifier(t)})

	const chosen = "https://attacker-chosen-issuer.invalid/CANARY"
	claims := issuer.Claims(apitest.ServiceTokenSubject, apitest.ServiceTokenAudience)
	claims["iss"] = chosen

	logs := &storetest.LockedLog{}
	logtest.SetDefault(t, slog.NewTextHandler(logs, nil))

	response := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil,
		issuer.Mint(t, issuer.Signing, claims))
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("foreign-issuer token: status=%d body=%s", response.Code, response.Body.String())
	}
	logged := logs.String()
	if !strings.Contains(logged, "reason=issuer") {
		t.Fatalf("rejection log does not name the class: %s", logged)
	}
	if strings.Contains(logged, chosen) {
		t.Fatalf("rejection log repeats the caller's own unverified claim: %s", logged)
	}
}

// If this test fails because it is brittle, delete it.
func TestJWTBearerWithoutConfiguredIssuerTakesThePersonalTokenPath(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})

	response := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, issuer.MintMethod(t, apitest.ServiceTokenAudience))
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unconfigured JWT bearer: status=%d body=%s", response.Code, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), `"code":"UNAUTHORIZED"`) {
		t.Fatalf("unconfigured JWT bearer body = %s, want code UNAUTHORIZED", response.Body.String())
	}
}

// TestAServiceTokensClaimsAreReadFromItsVerifiedPayload: a token of newServiceTokenIssuer minted
// with the claim shape of testdata/projected-token-claims.json gives its jti and its pod uid
// through VerifyClaims, one minted without jti falls back to its pod uid, and one minted without
// either gives neither.
func TestAServiceTokensClaimsAreReadFromItsVerifiedPayload(t *testing.T) {
	t.Parallel()
	rawFixture, err := os.ReadFile(filepath.Join("../../testdata", "projected-token-claims.json"))
	if err != nil {
		t.Fatalf("read projected-token-claims fixture: %v", err)
	}
	decodeFixture := func(t *testing.T) map[string]any {
		t.Helper()
		var m map[string]any
		if err := json.Unmarshal(rawFixture, &m); err != nil {
			t.Fatalf("decode projected-token-claims fixture: %v", err)
		}
		return m
	}

	issuer := apitest.NewServiceTokenIssuer(t)
	verifier := issuer.DiscoveredVerifier(t)
	now := time.Now()
	prepare := func(claims map[string]any) {
		claims["iss"] = issuer.URL()
		claims["aud"] = []string{apitest.ServiceTokenAudience}
		claims["iat"] = now.Unix()
		claims["nbf"] = now.Unix()
		claims["exp"] = now.Add(time.Hour).Unix()
	}

	t.Run("with jti and pod uid", func(t *testing.T) {
		claims := decodeFixture(t)
		wantJTI, _ := claims["jti"].(string)
		wantSub, _ := claims["sub"].(string)
		k8s, _ := claims["kubernetes.io"].(map[string]any)
		pod, _ := k8s["pod"].(map[string]any)
		wantPodUID, _ := pod["uid"].(string)
		if wantJTI == "" || wantPodUID == "" || wantSub == "" {
			t.Fatalf("fixture must carry non-empty sub, jti and kubernetes.io.pod.uid; got sub=%q jti=%q pod.uid=%q", wantSub, wantJTI, wantPodUID)
		}
		prepare(claims)
		issuerName, got, extra, err := core.VerifyServiceTokenForTest(t.Context(), verifier, issuer.Mint(t, issuer.Signing, claims))
		if err != nil {
			t.Fatalf("verifyServiceToken: %v", err)
		}
		if issuerName != "" || got.Subject != wantSub || extra.JTI != wantJTI || extra.Kubernetes.Pod.UID != wantPodUID || core.ServiceTokenClaimsTokenIDForTest(extra) != wantJTI {
			t.Fatalf("got sub=%q jti=%q pod.uid=%q tokenID=%q; want sub=%q jti=%q pod.uid=%q tokenID=%q",
				got.Subject, extra.JTI, extra.Kubernetes.Pod.UID, core.ServiceTokenClaimsTokenIDForTest(extra), wantSub, wantJTI, wantPodUID, wantJTI)
		}
	})

	t.Run("without jti falls back to pod uid", func(t *testing.T) {
		claims := decodeFixture(t)
		delete(claims, "jti")
		k8s, _ := claims["kubernetes.io"].(map[string]any)
		pod, _ := k8s["pod"].(map[string]any)
		wantPodUID, _ := pod["uid"].(string)
		prepare(claims)
		_, _, extra, err := core.VerifyServiceTokenForTest(t.Context(), verifier, issuer.Mint(t, issuer.Signing, claims))
		if err != nil {
			t.Fatalf("verifyServiceToken without jti: %v", err)
		}
		if extra.JTI != "" || extra.Kubernetes.Pod.UID != wantPodUID || core.ServiceTokenClaimsTokenIDForTest(extra) != wantPodUID {
			t.Fatalf("got jti=%q pod.uid=%q tokenID=%q; want jti=\"\" pod.uid=%q tokenID=%q",
				extra.JTI, extra.Kubernetes.Pod.UID, core.ServiceTokenClaimsTokenIDForTest(extra), wantPodUID, wantPodUID)
		}
	})

	t.Run("without jti or pod uid gives neither", func(t *testing.T) {
		claims := issuer.Claims(apitest.ServiceTokenSubject, apitest.ServiceTokenAudience)
		_, got, extra, err := core.VerifyServiceTokenForTest(t.Context(), verifier, issuer.Mint(t, issuer.Signing, claims))
		if err != nil {
			t.Fatalf("verifyServiceToken without jti or pod uid: %v", err)
		}
		if got.Subject != apitest.ServiceTokenSubject || extra.JTI != "" || extra.Kubernetes.Pod.UID != "" || core.ServiceTokenClaimsTokenIDForTest(extra) != "" {
			t.Fatalf("got sub=%q jti=%q pod.uid=%q tokenID=%q; want subject %q and empty jti, pod.uid and tokenID",
				got.Subject, extra.JTI, extra.Kubernetes.Pod.UID, core.ServiceTokenClaimsTokenIDForTest(extra), apitest.ServiceTokenSubject)
		}
	})

	t.Run("issuerDownVerifier reports ErrIssuerUnavailable", func(t *testing.T) {
		if _, _, _, err := core.VerifyServiceTokenForTest(t.Context(), issuerDownVerifier{}, "header.payload.signature"); !errors.Is(err, oidc.ErrIssuerUnavailable) {
			t.Fatalf("issuerDownVerifier.VerifyClaims err = %v, want ErrIssuerUnavailable", err)
		}
	})
}
