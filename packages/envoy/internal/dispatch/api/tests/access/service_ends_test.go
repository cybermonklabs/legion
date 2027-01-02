//go:build testhooks

package access_test

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/serviceend"
	"github.com/sjawhar/envoy/internal/testwait"
)

const soundPod, leakedPod = "0f0e0d0c-0000-4000-8000-000000000001", "0f0e0d0c-0000-4000-8000-000000000002"

type serviceEndsRig struct {
	broker *ciphertokentest.StubBroker
	clock  *clocktest.Fake
	issuer *apitest.ServiceTokenIssuer
	ends   *serviceend.Checker
}

func newServiceEndsRig(t *testing.T) *serviceEndsRig {
	t.Helper()
	broker, fake := ciphertokentest.NewStubBroker(t), clocktest.New(time.Now())
	account := ciphertoken.NewAccountToken("", apitest.TestEnvoyAccountTokenFile(t, broker.Server.URL))
	return &serviceEndsRig{
		broker: broker, clock: fake, issuer: apitest.NewServiceTokenIssuer(t),
		ends: serviceend.New(serviceend.NewCipher(broker.Server.URL, account, nil), fake, slog.New(slog.DiscardHandler)),
	}
}

func (r *serviceEndsRig) token(t *testing.T, pod string) string {
	t.Helper()
	claims := r.issuer.Claims(apitest.ServiceTokenSubject, apitest.ServiceTokenAudience)
	if pod != "" {
		claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": pod}}
	}
	return r.issuer.Mint(t, r.issuer.Signing, claims)
}

func (r *serviceEndsRig) silence() {
	r.broker.AnswersServiceEnds(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"code":"DATABASE_UNAVAILABLE","error":"the database does not answer"}`, http.StatusServiceUnavailable)
	})
}

func requireServiceCaller(t *testing.T, handler http.Handler, when, token string, status int, code string) {
	t.Helper()
	response := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v2/me", nil, token)
	if response.Code != status || (code != "" && apitest.ResponseCode(t, response) != code) {
		t.Errorf("%s: %d %s, want %d %s", when, response.Code, response.Body, status, code)
	}
}

func TestAnEndedPodIsRefusedAndTheOtherPodsOfItsServiceAreNot(t *testing.T) {
	t.Parallel()
	rig := newServiceEndsRig(t)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Oidc: rig.issuer.Verifier(t), ServiceEnds: rig.ends})
	sound, leaked, podless := rig.token(t, soundPod), rig.token(t, leakedPod), rig.token(t, "")
	const ended, unchecked = "SERVICE_CALLER_ENDED", "SERVICE_CALLER_UNCHECKED"
	requireServiceCaller(t, handler, "the pod before its end", leaked, http.StatusOK, "")

	rig.broker.EndPod(leakedPod)
	rig.clock.Advance(serviceend.KeptFor)
	requireServiceCaller(t, handler, "the ended pod", leaked, http.StatusUnauthorized, ended)
	requireServiceCaller(t, handler, "the ended pod with a new token", rig.token(t, leakedPod), http.StatusUnauthorized, ended)
	requireServiceCaller(t, handler, "the other pod", sound, http.StatusOK, "")

	rig.silence()
	rig.clock.Advance(serviceend.SilenceLimit - time.Second)
	requireServiceCaller(t, handler, "the ended pod while the broker is silent", leaked, http.StatusUnauthorized, ended)
	requireServiceCaller(t, handler, "the other pod while the broker is silent", sound, http.StatusOK, "")
	requireServiceCaller(t, handler, "a token without a pod while the broker is silent", podless, http.StatusOK, "")
	rig.clock.Advance(serviceend.KeptFor)
	requireServiceCaller(t, handler, "the ended pod after ten minutes of silence", leaked, http.StatusUnauthorized, ended)
	requireServiceCaller(t, handler, "the other pod after ten minutes of silence", sound, http.StatusServiceUnavailable, unchecked)
	requireServiceCaller(t, handler, "a token without a pod after ten minutes of silence", podless, http.StatusServiceUnavailable, unchecked)
	requireServiceCaller(t, handler, "the shared agent token after ten minutes of silence", "agent-token", http.StatusOK, "")

	rig.broker.AnswersServiceEnds(nil)
	rig.clock.Advance(serviceend.KeptFor)
	requireServiceCaller(t, handler, "the other pod once the broker answers", sound, http.StatusOK, "")

	const aboutItself = "account=a+token+that+names+no+service"
	for _, question := range rig.broker.ServiceEndQuestions() {
		if question != aboutItself && question != "pod_uid="+soundPod && question != "pod_uid="+leakedPod {
			t.Errorf("Dispatch asked the broker %q, want a pod's uid or a question about itself alone", question)
		}
	}
}

type googleIssued struct{ *oidc.VerifierSet }

func (g googleIssued) VerifyClaims(ctx context.Context, raw string, into ...any) (string, oidc.Claims, error) {
	name, claims, err := g.VerifierSet.VerifyClaims(ctx, raw, into...)
	claims.Issuer = oidc.GoogleIssuer
	return name, claims, err
}

func TestAnEndedGoogleAccountGetsInWithANewerTokenAlone(t *testing.T) {
	t.Parallel()
	rig := newServiceEndsRig(t)
	google := googleIssued{rig.issuer.Verifier(t)}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Oidc: google, ServiceEnds: rig.ends})
	const account = "runner@example-project.iam.gserviceaccount.com"
	end := time.Now().Add(-30 * time.Minute).Truncate(time.Second)
	token := func(email string, issued time.Time) string {
		claims := rig.issuer.Claims("118000000000000000001", apitest.ServiceTokenAudience)
		claims["iat"] = issued.Unix()
		if email != "" {
			claims["email"] = email
		}
		return rig.issuer.Mint(t, rig.issuer.Signing, claims)
	}
	requireServiceCaller(t, handler, "the account before its end", token(account, end), http.StatusOK, "")

	rig.broker.EndAccount(account, end)
	rig.clock.Advance(serviceend.KeptFor)
	requireServiceCaller(t, handler, "a token from before the end", token(account, end.Add(-time.Second)), http.StatusUnauthorized, "SERVICE_CALLER_ENDED")
	requireServiceCaller(t, handler, "a token from the second of the end", token(account, end), http.StatusUnauthorized, "SERVICE_CALLER_ENDED")
	requireServiceCaller(t, handler, "the address in capitals", token(strings.ToUpper(account), end), http.StatusUnauthorized, "SERVICE_CALLER_ENDED")
	requireServiceCaller(t, handler, "a newer token", token(account, end.Add(time.Second)), http.StatusOK, "")
	requireServiceCaller(t, handler, "a Google token that names no account", token("", end.Add(time.Second)), http.StatusUnauthorized, "OIDC_TOKEN_INVALID")

	brokerless, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Oidc: google})
	requireServiceCaller(t, brokerless, "a Google token that names no account, with no broker", token("", end), http.StatusOK, "")
}

func TestATokenThatDispatchTakesFromNobodyCausesNoQuestion(t *testing.T) {
	t.Parallel()
	rig := newServiceEndsRig(t)
	named := oidc.NewVerifierSet([]oidc.NamedIssuer{{Name: "cluster", URL: rig.issuer.URL()}}, apitest.ServiceTokenAudience, oidc.WithWaitArm(testwait.BoundArm(t)))
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Oidc: named, ServiceEnds: rig.ends})
	requireServiceCaller(t, handler, "an account on no list", rig.token(t, soundPod), http.StatusUnauthorized, "UNAUTHORIZED")
	stranger := newServiceEndsRig(t)
	claims := stranger.issuer.Claims(apitest.ServiceTokenSubject, apitest.ServiceTokenAudience)
	claims["iss"] = rig.issuer.URL()
	claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": soundPod}}
	requireServiceCaller(t, handler, "a token that its issuer did not sign", stranger.issuer.Mint(t, stranger.issuer.Signing, claims), http.StatusUnauthorized, "OIDC_TOKEN_INVALID")
	if asked := rig.broker.ServiceEndQuestions(); len(asked) != 0 {
		t.Errorf("Dispatch asked the broker %q, want nothing", asked)
	}
}

func TestAnEndedPodLosesTheSocketItHolds(t *testing.T) {
	t.Parallel()
	rig := newServiceEndsRig(t)
	live := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{
		Oidc: rig.issuer.Verifier(t), ServiceEnds: rig.ends, Clock: clock.Real(), CredentialCheck: 20 * time.Millisecond,
	}, nil)
	sound := live.DialBuild(t, "dev", apitest.WithBearer(rig.token(t, soundPod)))
	leaked := live.DialBuild(t, "dev", apitest.WithBearer(rig.token(t, leakedPod)))
	live.Sockets(t, 2)
	rig.broker.EndPod(leakedPod)
	if !leaked.Open() {
		t.Fatalf("the pod's socket ended (%v) within the time that an answer is kept", leaked.Err)
	}
	rig.clock.Advance(serviceend.KeptFor)
	if closed := leaked.CloseError(t); closed.Code != gws.ClosePolicyViolation {
		t.Errorf("the ended pod's socket closed with %d %q, want 1008", closed.Code, closed.Text)
	}
	if !sound.Open() {
		t.Errorf("the other pod's socket ended: %v", sound.Err)
	}
}

func TestAWriteThatItsPodsEndOvertakesIsNotStored(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"", "0f0e0d0c-0000-4000-8000-0000000000aa"} {
		rig := newServiceEndsRig(t)
		handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
			Oidc: rig.issuer.Verifier(t), ServiceEnds: rig.ends, Clock: rig.clock, Tracer: apitest.RequestTracer{},
		})
		issue := seedServiceTokenIssue(t, handler)
		const body = "a write that waits while its pod ends"
		request := apitest.NewAgentRequest(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
			"body": body, "actor": map[string]any{"kind": "session", "id": "ses_x"},
		}, rig.token(t, leakedPod))
		if key != "" {
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		lock := apitest.HoldIssueElsewhere(t, database, issue)
		answered := apitest.StartBehind(t, handler, request, lock)
		rig.broker.EndPod(leakedPod)
		rig.clock.Advance(serviceend.KeptFor + time.Second)
		if key == "" {
			testwait.Receive(t, "the ended pod's write to end while another transaction holds its issue", answered)
			lock.Release()
		} else {
			lock.Release()
			response := testwait.Receive(t, "the ended pod's write with a key to be answered", answered)
			if response.Code != http.StatusUnauthorized || apitest.ResponseCode(t, response) != "SERVICE_CALLER_ENDED" {
				t.Errorf("the ended pod's write with a key: %d %s, want 401 SERVICE_CALLER_ENDED", response.Code, response.Body)
			}
		}
		if stored := apitest.CommentsNamed(t, database, issue, body); stored != 0 {
			t.Errorf("the ended pod's write with the key %q stored %d comments, want none", key, stored)
		}
	}
}
