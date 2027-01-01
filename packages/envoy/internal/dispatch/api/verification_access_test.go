package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	apiaccess2 "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAuthDurationHelpDoesNotAdvertiseTheRemovedCredential(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	requestkit.RegisterAuthSeconds(registry).Observe(0.01, [2]string{"credential", "cookie"})
	response := httptest.NewRecorder()
	registry.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for line := range strings.Lines(response.Body.String()) {
		if strings.HasPrefix(line, "# HELP "+requestkit.AuthSecondsMetric+" ") {
			if !strings.Contains(line, "cookie") || strings.Contains(line, ", iap,") {
				t.Fatalf("authentication metric help = %q; want the supported cookie credential and no IAP label", line)
			}
			return
		}
	}
	t.Fatal("the authentication metric emitted no help line")
}

func TestOnlyACheckThatCannotFinishReopensASocket(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		refusal error
		want    error
	}{
		{"credential expired", identity.ErrCredentialExpired, core.ErrCredentialExpired},
		{"stale answer", identity.ErrStaleAnswer, core.ErrCredentialExpired},
		{"check past bound", apiaccess.ErrCheckPastBound, core.ErrCredentialExpired},
		{"no identity", identity.ErrNoIdentity, context.Canceled},
		{"sign-in unavailable", identity.ErrSignInUnavailable, context.Canceled},
		{"held person", core.PersonHeldRefusal("a.person@d.example", identity.Standing{Held: true}), context.Canceled},
		{"revoked token", core.Errorf(apicode.TokenRevoked, "agent token has been revoked"), context.Canceled},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			s := &server{Server: &core.Server{Deps: core.Deps{Clock: fake, CredentialCheck: apiaccess.DefaultCredentialCheck}}}
			cause := make(chan error, 1)
			handler := usecases.Of(s.Server).WhileCallerResolves(func(*http.Request) error { return row.refusal }, nil, func(_ http.ResponseWriter, r *http.Request) {
				<-r.Context().Done()
				cause <- context.Cause(r.Context())
			})
			go handler(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/ws/live", nil))
			first := fake.Now().Add(s.Deps.CredentialCheck)
			fake.AwaitArmedAt(t, "the socket's first credential check", first)
			fake.Set(first)
			if got := testwait.Receive(t, "the socket's cancellation cause", (<-chan error)(cause)); got != row.want {
				t.Fatalf("credential check returned %v; socket canceled with %v, want %v", row.refusal, got, row.want)
			}
		})
	}
}

type StandingAnswers map[string]identity.Standing

func (answers StandingAnswers) Standing(_ context.Context, email string) (identity.Standing, error) {
	if standing, known := answers[email]; known {
		return standing, nil
	}
	return identity.Standing{}, errors.New("cannot be read now")
}

func TestAServerReadsStandingFromItsReaderAndWithNoneHoldsNobody(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	held := identity.Standing{Held: true, Rule: identity.RuleRecorded, AsOf: time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)}
	_, _, served := newS1TestServer(t, DepsInput{
		IdentityDepsInput: apiaccess2.IdentityDepsInput{Standing: StandingAnswers{"ada@example.com": held}},
	})
	if got, err := served.Standing(ctx, "ada@example.com"); err != nil || got != held {
		t.Errorf("ada's standing = %+v, %v; want %+v, the reader's answer", got, err, held)
	}
	if got, err := served.Standing(ctx, "bob@example.com"); err == nil {
		t.Errorf("bob's standing, which the reader cannot read = %+v with no error; want the reader's failure", got)
	}
	if got, err := (&server{Server: &core.Server{}}).Standing(ctx, "ada@example.com"); err != nil || got.Held {
		t.Errorf("ada's standing on a server with no reader = %+v, %v; want not held", got, err)
	}
}

const verificationMoveWatch = "system:serviceaccount:workspaces:move-watch"

type verificationMoveReply struct {
	SessionID string `json:"session_id"`
	Person    string `json:"person"`
}

type verificationMoveBrokerAccount struct{}

func (verificationMoveBrokerAccount) Read() (string, error) { return "dispatch-test-account", nil }

func verificationMoveSeed(t *testing.T, database *store.Store, what, query string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), query, args...); err != nil {
		t.Fatalf("seed %s: %v", what, err)
	}
}

func requireVerificationMoveResponse(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if response.Code != status || code != "" && s1ServiceRefusalCode(response) != code {
		t.Fatalf("response = %d %s, want status %d and code %q", response.Code, response.Body, status, code)
	}
}

// TestOnlyTheListedWatchOfItsOwnClusterConsumesASessionMove checks that only the watch's own
// projected token, for Dispatch's audience, from the issuer its entry pins,
// under the exact subject listed, consumes a session move, and on the consume route alone. A token
// for another audience, the same subject from another trusted cluster's issuer, the same account
// name in another namespace, and a token from an issuer Dispatch does not trust are each 401 and
// leave the reservation unconsumed; the listed token is 401 on the reservation route and on whoami.
// The listed token then consumes it, which shows the refusals were the token's and not the
// reservation's.
func TestOnlyTheListedWatchOfItsOwnClusterConsumesASessionMove(t *testing.T) {
	t.Parallel()
	central, other, untrusted := newS1ServiceIssuer(t), newS1ServiceIssuer(t), newS1ServiceIssuer(t)
	const (
		sandbox  = "019a0000-1234-7000-8000-0000000000c1"
		session  = "019a0000-1234-7000-8000-0000000000c2"
		consume  = "/api/v2/session-moves/consume"
		sameName = "system:serviceaccount:engineering:move-watch"
	)
	handler, database, _ := newS1TestServer(t, DepsInput{
		IdentityDepsInput: apiaccess2.IdentityDepsInput{OIDC: oidc.NewVerifierSet([]oidc.NamedIssuer{
			{Name: "central", URL: central.URL()}, {Name: "other", URL: other.URL()},
		}, s1ServiceTokenAudience)},
		ProjectsDepsInput: apiaccess2.ProjectsDepsInput{SessionMoveConsumers: []core.ServiceSubject{{Issuer: "central", Subject: verificationMoveWatch}}},
	})
	verificationMoveSeed(t, database, "a box session's reservation", `
		insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at)
		values ($1, 'alice', 'box@project.iam.gserviceaccount.com', $2::uuid, clock_timestamp() + interval '15 minutes')`,
		session, sandbox)
	body := map[string]string{"sandbox_uid": sandbox, "session_id": session, "person": "alice"}
	for _, refused := range []struct {
		name, method, path, token string
	}{
		{"a token for the API server's audience", http.MethodPost, consume,
			central.Mint(t, central.signing, central.Claims(verificationMoveWatch, "https://kubernetes.default.svc"))},
		{"the same subject from another trusted cluster", http.MethodPost, consume, other.mint(t, verificationMoveWatch)},
		{"the same account name in another namespace", http.MethodPost, consume, central.mint(t, sameName)},
		{"an issuer Dispatch does not trust", http.MethodPost, consume, untrusted.mint(t, verificationMoveWatch)},
		{"the listed token on the reservation route", http.MethodPost, "/api/v2/session-moves", central.mint(t, verificationMoveWatch)},
		{"the listed token on whoami", http.MethodGet, "/api/v1/whoami", central.mint(t, verificationMoveWatch)},
	} {
		var sent any
		if refused.method == http.MethodPost {
			sent = body
		}
		if response := s1ServiceRequest(t, handler, refused.method, refused.path, sent, refused.token); response.Code != http.StatusUnauthorized {
			t.Errorf("%s: %s %s answered %d %s, want 401", refused.name, refused.method, refused.path, response.Code, response.Body.String())
		}
	}
	var consumed bool
	if err := database.Pool.QueryRow(context.Background(), `select consumed_at is not null from session_moves where session_id = $1`,
		session).Scan(&consumed); err != nil || consumed {
		t.Fatalf("after the refusals the reservation is consumed: %t (%v), want it held", consumed, err)
	}
	taken := s1ServiceRequest(t, handler, http.MethodPost, consume, body, central.mint(t, verificationMoveWatch))
	requireVerificationMoveResponse(t, taken, http.StatusOK, "")
	if got := decodeS1ServiceReply[verificationMoveReply](t, taken); got.SessionID != session {
		t.Fatalf("consumed = %+v, want the session %s", got, session)
	}
}

func TestSessionMoveAssignmentRequiresListedWatchAndDoesNotReassignSandbox(t *testing.T) {
	t.Parallel()
	issuer := newS1ServiceIssuer(t)
	database := storetest.Open(t)
	broker := ciphertokentest.NewStubBroker(t)
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL: broker.Server.URL, Account: verificationMoveBrokerAccount{}, Origins: []string{testServerURL},
		Replay: dpopreplay.NewDPoPProofs(database.Pool), Address: auth.ForwardedAddress,
		WaitArm: testwait.BoundArm(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	handler, _, _ := newS1TestServer(t, DepsInput{
		Store: database, ServerURL: testServerURL,
		IdentityDepsInput: apiaccess2.IdentityDepsInput{
			OIDC:         issuer.verifier(t),
			BrokerTokens: verifier,
		},
		ProjectsDepsInput: apiaccess2.ProjectsDepsInput{SessionMoveConsumers: []core.ServiceSubject{{Subject: verificationMoveWatch}}},
	})
	const path = "/api/v2/session-moves/assign"
	const sessionID = "019a0000-1234-7000-8000-000000000001"
	const sandbox = "019a0000-1234-7000-8000-000000000003"
	assign := func(subject, session, person, generation string) *httptest.ResponseRecorder {
		return s1ServiceRequest(t, handler, http.MethodPost, path,
			map[string]string{"sandbox_uid": sandbox, "session_id": session, "person": person, "generation": generation}, issuer.mint(t, subject))
	}
	const generation = "2026-12-21T14:25:00.123456789Z"
	verificationMoveSeed(t, database, "the session's current assignment", `
		insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at, consumed_at, generation)
		values ($1, 'marin@example.com', 'box', '019a0000-1234-7000-8000-000000000004', $2, $2, $2)`,
		sessionID, time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC))
	taken := assign(verificationMoveWatch, sessionID, "marin", generation)
	requireVerificationMoveResponse(t, taken, http.StatusOK, "")
	if got := decodeS1ServiceReply[verificationMoveReply](t, taken); got.Person != "marin@example.com" {
		t.Errorf("assigned owner=%q, want the login from the reservation", got.Person)
	}
	attested := ciphertokentest.NewCaller(t)
	for person, want := range map[string]int{"marin@example.com": http.StatusOK, "marin@example.net": http.StatusUnauthorized} {
		broker.Says(person, ciphertoken.Introspection{
			Active: true, Session: sessionID, Person: person, PersonPod: true, SandboxUID: sandbox,
			ProjectScope: ciphertoken.ProjectScopePerson, Scope: "dispatch.write",
			ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8)),
			ClientID: ciphertoken.ExchangeClientID, Thumbprint: attested.JKT(),
		})
		request := attested.Signed(t, http.MethodGet, testServerURL+"/api/v1/whoami", person)
		request.RemoteAddr = "203.0.113.9:40001"
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != want {
			t.Errorf("pod of %s on the current Sandbox: status=%d, want %d", person, response.Code, want)
		}
	}
	var firstAt, expires time.Time
	err = database.Pool.QueryRow(context.Background(), `select consumed_at, expires_at from session_moves where sandbox_uid = $1`, sandbox).Scan(&firstAt, &expires)
	if err != nil || !firstAt.Equal(expires) {
		t.Fatalf("assigned row must be consumed with the same expiry and consumption timestamps: %v", err)
	}
	requireVerificationMoveResponse(t, assign(verificationMoveWatch, sessionID, "MARIN", generation), http.StatusOK, "")
	var againAt time.Time
	err = database.Pool.QueryRow(context.Background(), `select consumed_at from session_moves where sandbox_uid = $1`, sandbox).Scan(&againAt)
	if err != nil || !againAt.Equal(firstAt) {
		t.Fatalf("repeated assignment changed the consumption time: %v", err)
	}
	if got := assign("system:serviceaccount:engineering:task-runner", sessionID, "marin", generation); got.Code != http.StatusUnauthorized {
		t.Errorf("unlisted caller status=%d, want 401", got.Code)
	}
	requireVerificationMoveResponse(t, assign(verificationMoveWatch, "019a0000-1234-7000-8000-000000000002", "marin", generation),
		http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE")
	requireVerificationMoveResponse(t, assign(verificationMoveWatch, sessionID, "robin", generation), http.StatusForbidden, "NOT_AUTHOR")
	if got := assign(verificationMoveWatch, sessionID, "marin", "2026-12-21T14:25:00.123456790Z"); got.Code != http.StatusConflict {
		t.Errorf("same Sandbox with a different generation: status=%d, want 409", got.Code)
	}
}
