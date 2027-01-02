//go:build testhooks

package access_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/listenerwire"
)

// Only the watch's own projected token, for Dispatch's audience, from the issuer its entry pins,
// under the exact subject listed, consumes a session move, and on the consume route alone. A token
// for another audience, the same subject from another trusted cluster's issuer, the same account
// name in another namespace, and a token from an issuer Dispatch does not trust are each 401 and
// leave the reservation unconsumed; the listed token is 401 on the reservation route and on
// GET /api/v2/me.
// The listed token then consumes it, which shows the refusals were the token's and not the
// reservation's.
func TestOnlyTheListedWatchOfItsOwnClusterConsumesASessionMove(t *testing.T) {
	t.Parallel()
	atEachMoveAddress(t, onlyTheListedWatchOfItsOwnClusterConsumesASessionMove)
}

func onlyTheListedWatchOfItsOwnClusterConsumesASessionMove(t *testing.T, calls moveCalls) {
	central, other, untrusted := apitest.NewServiceTokenIssuer(t), apitest.NewServiceTokenIssuer(t), apitest.NewServiceTokenIssuer(t)
	const (
		sandbox  = "019a0000-1234-7000-8000-0000000000c1"
		session  = "019a0000-1234-7000-8000-0000000000c2"
		sameName = "system:serviceaccount:engineering:move-watch"
	)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Oidc: oidc.NewVerifierSet([]oidc.NamedIssuer{{Name: "central", URL: central.URL()}, {Name: "other", URL: other.URL()}},
			apitest.ServiceTokenAudience),
		SessionMoveConsumers: []core.ServiceSubject{{Issuer: "central", Subject: apitest.SessionMoveWatch}},
	})
	apitest.SeedExec(t, database, "a box session's reservation", `
		insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at)
		values ($1, 'alice', 'box@project.iam.gserviceaccount.com', $2::uuid, clock_timestamp() + interval '15 minutes')`,
		session, sandbox)
	body := map[string]string{"sandbox_uid": sandbox, "session_id": session, "person": "alice"}
	whoami := func(map[string]string) (string, string, map[string]string) { return http.MethodGet, "/api/v2/me", nil }
	for _, refused := range []struct {
		name  string
		call  moveCall
		token string
	}{
		{"a token for the API server's audience", calls.consume,
			central.Mint(t, central.Signing, central.Claims(apitest.SessionMoveWatch, "https://kubernetes.default.svc"))},
		{"the same subject from another trusted cluster", calls.consume, other.MintAs(t, apitest.SessionMoveWatch)},
		{"the same account name in another namespace", calls.consume, central.MintAs(t, sameName)},
		{"an issuer Dispatch does not trust", calls.consume, untrusted.MintAs(t, apitest.SessionMoveWatch)},
		{"the listed token on the reservation route", calls.reserve, central.MintAs(t, apitest.SessionMoveWatch)},
		{"the listed token on whoami", whoami, central.MintAs(t, apitest.SessionMoveWatch)},
	} {
		if response := refused.call.by(t, handler, refused.token, body); response.Code != http.StatusUnauthorized {
			t.Errorf("%s answered %d %s, want 401", refused.name, response.Code, response.Body.String())
		}
	}
	var consumed bool
	if err := database.Pool.QueryRow(context.Background(), `select consumed_at is not null from session_moves where session_id = $1`,
		session).Scan(&consumed); err != nil || consumed {
		t.Fatalf("after the refusals the reservation is consumed: %t (%v), want it held", consumed, err)
	}
	taken := calls.consume.by(t, handler, central.MintAs(t, apitest.SessionMoveWatch), body)
	apitest.RequireTaken(t, "the listed watch consumes the reservation", taken, http.StatusOK)
	if got := apitest.DecodeBody[access.SessionMoveConsumedForTest](t, taken); got.SessionID != session {
		t.Fatalf("consumed = %+v, want the session %s", got, session)
	}
}

func TestConsumeSessionMoveChecksExpectedSessionAndOwnerBeforeConsuming(t *testing.T) {
	t.Parallel()
	atEachMoveAddress(t, consumeSessionMoveChecksExpectedSessionAndOwnerBeforeConsuming)
}

func consumeSessionMoveChecksExpectedSessionAndOwnerBeforeConsuming(t *testing.T, calls moveCalls) {
	issuer := apitest.NewServiceTokenIssuer(t)
	handler, db, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Oidc: issuer.Verifier(t), SessionMoveConsumers: []core.ServiceSubject{{Subject: apitest.SessionMoveWatch}},
	})
	const session = "ses_reserved_move"
	token := issuer.MintAs(t, apitest.SessionMoveWatch)
	for _, tc := range []struct{ name, uid, session, person string }{
		{"wrong session", "019a0000-1234-7000-8000-0000000000c3", "ses_different_move", "alice"},
		{"wrong owner", "019a0000-1234-7000-8000-0000000000c4", session, "alice@other.example"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			apitest.SeedExec(t, db, "a pending reservation", `insert into session_moves
				(session_id, person, source_machine, sandbox_uid, expires_at)
				values ($1, 'alice@example.com', 'box', $2::uuid, clock_timestamp() + interval '15 minutes')`,
				session, tc.uid)
			consume := func(expectedSession, expectedPerson string) *httptest.ResponseRecorder {
				return calls.consume.by(t, handler, token, map[string]string{"sandbox_uid": tc.uid, "session_id": expectedSession, "person": expectedPerson})
			}
			refusal := consume(tc.session, tc.person)
			if refusal.Code != http.StatusForbidden {
				t.Errorf("mismatched consume answered %d %s, want 403 NOT_AUTHOR", refusal.Code, refusal.Body.String())
			} else {
				apitest.RequireRefused(t, refusal, http.StatusForbidden, "NOT_AUTHOR")
			}
			var consumed bool
			if err := db.Pool.QueryRow(t.Context(), `select consumed_at is not null from session_moves where sandbox_uid = $1`,
				tc.uid).Scan(&consumed); err != nil || consumed {
				t.Errorf("refused request left consumed=%t (read error: %v), want an unconsumed reservation", consumed, err)
			}
			taken := consume(session, "ALICE")
			apitest.RequireTaken(t, "matching session and bare owner label consume the reservation", taken, http.StatusOK)
			if got := apitest.DecodeBody[access.SessionMoveConsumedForTest](t, taken); got.SessionID != session || got.Person != "alice@example.com" {
				t.Errorf("consumed = %+v, want the reservation's session id and full login", got)
			}
			apitest.RequireTaken(t, "retry with full login", consume(session, "ALICE@EXAMPLE.COM"), http.StatusOK)
		})
	}
}

func TestSessionMoveReservationRequiresCurrentRegistrationProof(t *testing.T) {
	t.Parallel()
	atEachMoveAddress(t, sessionMoveReservationRequiresCurrentRegistrationProof)
}

func sessionMoveReservationRequiresCurrentRegistrationProof(t *testing.T, calls moveCalls) {
	const current = "first-sessions-current-proof"
	for _, row := range []struct {
		name, proof, hash, principal, code string
		status, registryStatus             int
		keyless                            bool
	}{
		{name: "another session on the same key", proof: "second-sessions-proof", hash: apitest.MoveProofHash(current), code: "NOT_AUTHOR", status: 403},
		{name: "current registration", proof: current, hash: apitest.MoveProofHash(current), status: 201},
		{name: "old proof after re-registration", proof: current, hash: apitest.MoveProofHash("new-proof"), code: "NOT_AUTHOR", status: 403},
		{name: "missing proof", hash: apitest.MoveProofHash(current), code: "NOT_AUTHOR", status: 403},
		{name: "missing hash", proof: current, code: "NOT_AUTHOR", status: 403},
		{name: "keyless person", proof: current, keyless: true, code: "NOT_AUTHOR", status: 403},
		{name: "keyless service", proof: current, principal: "service:build-runner", keyless: true, code: "SESSION_MOVE_NON_PERSON", status: 403},
		{name: "unsupported principal", proof: current, principal: "oidc:build-runner", keyless: true, code: "NOT_AUTHOR", status: 403},
		{name: "unanswered leader read", proof: current, registryStatus: 503, code: "ENVOY_UNAVAILABLE", status: 503},
		{name: "no live registration", proof: current, registryStatus: 404, code: "NOT_AUTHOR", status: 403},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			box := testserver.NewBrokerCaller(t)
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/v1/registry/"+apitest.BrokerTestSession ||
					r.URL.Query().Get("view") != "live-move-registration" {
					http.NotFound(w, r)
					return
				}
				if r.Header.Get("Authorization") != "Bearer "+apitest.TestEnvoyAccountToken {
					http.Error(w, "only Dispatch's account reads a move's evidence", http.StatusUnauthorized)
					return
				}
				if row.registryStatus != 0 {
					http.Error(w, "no live registration evidence", row.registryStatus)
					return
				}
				principal := row.principal
				if principal == "" {
					principal = "person:" + apitest.BrokerTestPerson
				}
				info := map[string]string{"session_id": apitest.BrokerTestSession, "registration_principal": principal, "proof_hash": row.hash}
				if !row.keyless {
					info["key_thumbprint"] = box.Jkt
				}
				core.WriteJSON(w, http.StatusOK, info)
			}))
			testcleanup.Add(t, listener.Close)
			issuer := apitest.NewServiceTokenIssuer(t)
			rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
				EnvoyURL: listener.URL, Oidc: issuer.Verifier(t), SessionMoveConsumers: []core.ServiceSubject{{Subject: apitest.SessionMoveWatch}},
			})
			const token = "box-token-of-the-source"
			answer := apitest.PersonScopedTokenAnswer(box.Jkt)
			answer.Machine = "box@project.iam.gserviceaccount.com"
			rig.Broker.Says(token, answer)
			fields := map[string]string{"session_id": apitest.BrokerTestSession, "sandbox_uid": "019a0000-1234-7000-8000-000000000003"}
			if row.proof != "" {
				fields["registration_proof"] = row.proof
			}
			method, path, body := calls.reserve(fields)
			reserved := rig.Serve(box.Presenting(t, method, path, token, body))
			if row.proof != "" && strings.Contains(reserved.Body.String(), row.proof) {
				t.Fatal("response contains the registration proof")
			}
			if row.proof == "" && calls.noProof != row.code {
				apitest.RequireRefused(t, reserved, http.StatusBadRequest, calls.noProof)
			} else if row.code != "" {
				apitest.RequireRefused(t, reserved, row.status, row.code)
			} else {
				apitest.RequireTaken(t, "the current registration reserves its move", reserved, row.status)
			}
		})
	}
}

func TestASessionMovesBodyThatCannotBeReadAnswersItsOwnCode(t *testing.T) {
	t.Parallel()
	atEachMoveAddress(t, aSessionMovesBodyThatCannotBeReadAnswersItsOwnCode)
}

func aSessionMovesBodyThatCannotBeReadAnswersItsOwnCode(t *testing.T, calls moveCalls) {
	box := testserver.NewBrokerCaller(t)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		Oidc: apitest.NewServiceTokenIssuer(t).Verifier(t), SessionMoveConsumers: []core.ServiceSubject{{Subject: apitest.SessionMoveWatch}},
	})
	const token = "box-token-of-the-source"
	answer := apitest.PersonScopedTokenAnswer(box.Jkt)
	answer.Machine = "box@project.iam.gserviceaccount.com"
	rig.Broker.Says(token, answer)
	canary := apitest.PlantedCanary()
	for _, row := range []struct {
		name string
		body io.Reader
		code string
		says string
	}{
		{"a read that fails inside the JSON", io.MultiReader(strings.NewReader(`{"sandbox_uid":`), iotest.ErrReader(errors.New(canary))),
			"REQUEST_BODY_UNREADABLE", "could not read the request body"},
		{"a read that fails after the JSON", io.MultiReader(strings.NewReader(`{} `), iotest.ErrReader(errors.New(canary))),
			"REQUEST_BODY_UNREADABLE", "could not read the request body"},
		{"a body that ends inside its JSON", strings.NewReader(`{"registration_proof":"` + canary), calls.unfit, calls.unfitWords},
		{"a value of the wrong kind", strings.NewReader(`{"sandbox_uid":5,"registration_proof":"` + canary + `"}`), calls.unfit, calls.unfitWords},
	} {
		method, path, body := calls.reserve(map[string]string{"session_id": apitest.BrokerTestSession})
		request := box.Presenting(t, method, path, token, body)
		request.Body, request.ContentLength = io.NopCloser(row.body), -1
		refused := rig.Serve(request)
		problem := apitest.DecodeBody[dispatchwire.Problem](t, refused)
		if refused.Code != http.StatusBadRequest || problem.Code != row.code || problem.Detail != row.says || refused.Header().Get("Content-Type") != apirefusal.ProblemContentType {
			t.Errorf("%s: %d %s as %s, want the problem 400 %s saying %q", row.name, refused.Code, refused.Body, refused.Header().Get("Content-Type"), row.code, row.says)
		}
		if strings.Contains(refused.Body.String(), canary) {
			t.Errorf("%s: the answer holds the body's own text or the failure's words: %s", row.name, refused.Body)
		}
	}
}

func TestFirstSessionMoveAssignmentUsesRegistrationOwner(t *testing.T) {
	t.Parallel()
	atEachMoveAddress(t, firstSessionMoveAssignmentUsesRegistrationOwner)
}

func firstSessionMoveAssignmentUsesRegistrationOwner(t *testing.T, calls moveCalls) {
	for _, tc := range []struct {
		name, state, principal, stoppedPerson, label, code string
		stoppedNonPerson, stoppedUnsupported               bool
		status, registryStatus, stoppedStatus              int
	}{
		{name: "matching live owner", state: "live", principal: "person:Marin@Example.Com", label: "MARIN", status: 200},
		{name: "different live owner", state: "live", principal: "person:marin@example.com", label: "robin", code: "NOT_AUTHOR", status: 403},
		{name: "live owner not recorded", state: "live", label: "marin", code: "ENVOY_UNAVAILABLE", status: 503},
		{name: "live service without name", state: "live", principal: "service:", label: "marin", code: "ENVOY_UNAVAILABLE", status: 503},
		{name: "live principal without separator", state: "live", principal: "untyped-source", label: "marin", code: "ENVOY_UNAVAILABLE", status: 503},
		{name: "live principal without kind", state: "live", principal: ":untyped-source", label: "marin", code: "ENVOY_UNAVAILABLE", status: 503},
		{name: "live principal with whitespace-only kind", state: "live", principal: " :source", label: "marin", code: "ENVOY_UNAVAILABLE", status: 503},
		{name: "live principal with embedded kind whitespace", state: "live", principal: "o\u00a0idc:source", label: "marin", code: "ENVOY_UNAVAILABLE", status: 503},
		{name: "stopped matching owner", stoppedPerson: "marin@example.com", label: "marin", status: 200},
		{name: "stopped foreign owner", stoppedPerson: "marin@example.com", label: "robin", code: "NOT_AUTHOR", status: 403},
		{name: "released registration", state: "gone", principal: "oidc:registered-source", label: "marin", code: "ENVOY_UNAVAILABLE", status: 503},
		{name: "unresponsive registration", state: "unresponsive", label: "marin", code: "ENVOY_UNAVAILABLE", status: 503},
		{name: "absent registration", label: "marin", code: "ENVOY_UNAVAILABLE", status: 503},
		{name: "live service registration", state: "live", principal: "service:system:serviceaccount:workspaces:task-runner", label: "marin", code: "SESSION_MOVE_NON_PERSON", status: 403},
		{name: "stopped service registration", stoppedNonPerson: true, label: "marin", code: "SESSION_MOVE_NON_PERSON", status: 403},
		{name: "unsupported live principal", state: "live", principal: "oidc:registered-source", label: "marin", code: "NOT_AUTHOR", status: 403},
		{name: "unsupported live named principal", state: "live", principal: "named:DEMO:marin@example.com", label: "marin", code: "NOT_AUTHOR", status: 403},
		{name: "unsupported stopped principal", stoppedUnsupported: true, label: "marin", code: "NOT_AUTHOR", status: 403},
		{name: "ambiguous stopped person and unsupported principal", stoppedPerson: "marin@example.com", stoppedUnsupported: true, label: "marin", code: "ENVOY_UNAVAILABLE", status: 503},
		{name: "ambiguous stopped service and unsupported principal", stoppedNonPerson: true, stoppedUnsupported: true, label: "marin", code: "ENVOY_UNAVAILABLE", status: 503},
		{name: "empty stopped answer", stoppedStatus: 200, label: "marin", code: "ENVOY_UNAVAILABLE", status: 503},
		{name: "transient live read", registryStatus: 503, stoppedUnsupported: true, label: "marin", code: "ENVOY_UNAVAILABLE", status: 503},
		{name: "transient stopped read", stoppedStatus: 503, label: "marin", code: "ENVOY_UNAVAILABLE", status: 503},
		{name: "stopped service flag and person conflict", stoppedNonPerson: true, stoppedPerson: "marin@example.com", label: "marin", code: "ENVOY_UNAVAILABLE", status: 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const destination = "019a0000-1234-7000-8000-000000000003"
			const former = "019a0000-1234-7000-8000-000000000004"
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/v1/registry/"+apitest.BrokerTestSession {
					http.NotFound(w, r)
					return
				}
				if r.URL.Query().Get("view") == "stopped-move-owner" {
					if tc.state == "live" && tc.principal != "" || tc.registryStatus != 0 {
						t.Error("only a not-found live read may use the stopped owner's view")
					}
					if tc.stoppedStatus == http.StatusServiceUnavailable {
						http.Error(w, "known registration read did not answer", tc.stoppedStatus)
						return
					}
					if tc.stoppedStatus == 0 && tc.stoppedPerson == "" && !tc.stoppedNonPerson && !tc.stoppedUnsupported {
						http.NotFound(w, r)
						return
					}
					core.WriteJSON(w, http.StatusOK, map[string]any{
						"session_id": apitest.BrokerTestSession, "person": tc.stoppedPerson, "non_person": tc.stoppedNonPerson,
						"unsupported": tc.stoppedUnsupported,
					})
					return
				}
				if r.URL.Query().Get("view") != "live-move-registration" {
					t.Error("assignment did not ask for the live move registration view")
					http.NotFound(w, r)
					return
				}
				if tc.registryStatus != 0 {
					http.Error(w, "session read did not answer", tc.registryStatus)
					return
				}
				if tc.state != "live" || tc.principal == "" {
					http.NotFound(w, r)
					return
				}
				core.WriteJSON(w, http.StatusOK, map[string]string{
					"session_id": apitest.BrokerTestSession, "registration_principal": tc.principal,
				})
			}))
			testcleanup.Add(t, listener.Close)
			issuer := apitest.NewServiceTokenIssuer(t)
			rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
				EnvoyURL: listener.URL, Oidc: issuer.Verifier(t), SessionMoveConsumers: []core.ServiceSubject{{Subject: apitest.SessionMoveWatch}},
			})
			assign := calls.assign.by(t, rig.Handler, issuer.MintAs(t, apitest.SessionMoveWatch), map[string]string{"session_id": apitest.BrokerTestSession, "sandbox_uid": destination,
				"person": tc.label, "generation": "2026-12-21T14:25:00.123456789Z"})
			if tc.code != "" {
				apitest.RequireRefused(t, assign, tc.status, tc.code)
				var count int
				if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from session_moves where session_id = $1`, apitest.BrokerTestSession).Scan(&count); err != nil || count != 0 {
					t.Fatalf("refused assignment left %d rows: %v", count, err)
				}
				return
			}
			apitest.RequireTaken(t, "install the first assignment", assign, http.StatusOK)
			if got := apitest.DecodeBody[access.SessionMoveConsumedForTest](t, assign).Person; got != "marin@example.com" {
				t.Fatalf("assigned person = %q, want the registration's canonical login", got)
			}
			caller := testserver.NewBrokerCaller(t)
			for _, sandbox := range []string{destination, former} {
				answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
				answer.Person, answer.PersonPod, answer.SandboxUID = "marin@example.com", true, sandbox
				rig.Broker.Says(sandbox, answer)
				who := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/me", sandbox, nil))
				if sandbox == destination {
					apitest.RequireTaken(t, "destination pod keeps the session", who, http.StatusOK)
				} else {
					apitest.RequireRefused(t, who, http.StatusUnauthorized, "BROKER_TOKEN_NOT_A_SESSION")
				}
			}
		})
	}
}

func TestSessionMoveAssignmentRechecksOwnerAfterListenerLookup(t *testing.T) {
	t.Parallel()
	atEachMoveAddress(t, sessionMoveAssignmentRechecksOwnerAfterListenerLookup)
}

func sessionMoveAssignmentRechecksOwnerAfterListenerLookup(t *testing.T, calls moveCalls) {
	issuer := apitest.NewServiceTokenIssuer(t)
	listener := httptest.NewUnstartedServer(nil)
	testcleanup.Add(t, listener.Close)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		EnvoyURL: "http://" + listener.Listener.Addr().String(), Oidc: issuer.Verifier(t),
		SessionMoveConsumers: []core.ServiceSubject{{Subject: apitest.SessionMoveWatch}},
	})
	const destination = "019a0000-1234-7000-8000-000000000003"
	const reserved = "019a0000-1234-7000-8000-000000000004"
	var lookups atomic.Int32
	listener.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/registry/"+apitest.BrokerTestSession || r.URL.Query().Get("view") != "live-move-registration" {
			http.NotFound(w, r)
			return
		}
		if lookups.Add(1) != 1 {
			t.Error("a recorded move should not need a listener lookup")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		tx, err := rig.Database.Pool.Begin(r.Context())
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		defer func() { _ = tx.Rollback(r.Context()) }()
		var locked bool
		err = tx.QueryRow(r.Context(), `select pg_try_advisory_xact_lock(hashtextextended('session-moves:' || $1, 0))`,
			apitest.BrokerTestSession).Scan(&locked)
		if err != nil || !locked {
			t.Errorf("cannot take the move lock during the listener lookup: locked=%t, err=%v", locked, err)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if _, err := tx.Exec(r.Context(), `
			insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at)
			values ($1, 'robin@example.com', 'box', $2, clock_timestamp() + interval '15 minutes')`,
			apitest.BrokerTestSession, reserved); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if err := tx.Commit(r.Context()); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		core.WriteJSON(w, http.StatusOK, map[string]string{
			"session_id": apitest.BrokerTestSession, "registration_principal": "person:marin@example.com",
		})
	})
	listener.Start()

	assign := calls.assign.by(t, rig.Handler, issuer.MintAs(t, apitest.SessionMoveWatch), map[string]string{"session_id": apitest.BrokerTestSession, "sandbox_uid": destination,
		"person": "marin", "generation": "2026-12-21T14:25:00.123456789Z"})
	apitest.RequireRefused(t, assign, http.StatusForbidden, "NOT_AUTHOR")
	current, err := core.CurrentSessionMoveForTest(t.Context(), rig.Database.Pool, apitest.BrokerTestSession)
	if err != nil || core.SessionMoveCurrentSandboxForTest(&current) != "" {
		t.Errorf("assignment after the competing reservation = %+v, err=%v; want no assignment", current, err)
	}
	assign = calls.assign.by(t, rig.Handler, issuer.MintAs(t, apitest.SessionMoveWatch), map[string]string{"session_id": apitest.BrokerTestSession, "sandbox_uid": destination,
		"person": "robin", "generation": "2026-12-21T14:25:00.123456789Z"})
	apitest.RequireTaken(t, "assign with the owner the competing reservation recorded", assign, http.StatusOK)
	if got := apitest.DecodeBody[access.SessionMoveConsumedForTest](t, assign).Person; got != "robin@example.com" {
		t.Errorf("assigned person = %q, want the reservation's owner", got)
	}
}

func TestAnOlderPendingReservationCannotReplaceAnAssignment(t *testing.T) {
	t.Parallel()
	atEachMoveAddress(t, anOlderPendingReservationCannotReplaceAnAssignment)
}

func anOlderPendingReservationCannotReplaceAnAssignment(t *testing.T, calls moveCalls) {
	issuer := apitest.NewServiceTokenIssuer(t)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		Oidc: issuer.Verifier(t), SessionMoveConsumers: []core.ServiceSubject{{Subject: apitest.SessionMoveWatch}},
	})
	const reserved = "019a0000-1234-7000-8000-000000000003"
	const assigned = "019a0000-1234-7000-8000-000000000004"
	const person = "marin@example.com"
	apitest.SeedExec(t, rig.Database, "a pending reservation from before the new assignment", `
		insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at, created_at)
		values ($1, $2, 'box', $3, clock_timestamp() + interval '15 minutes', clock_timestamp() - interval '1 minute')`,
		apitest.BrokerTestSession, person, reserved)
	watch := issuer.MintAs(t, apitest.SessionMoveWatch)
	assign := calls.assign.by(t, rig.Handler, watch, map[string]string{"sandbox_uid": assigned, "session_id": apitest.BrokerTestSession,
		"person": person, "generation": time.Now().UTC().Format(time.RFC3339Nano)})
	apitest.RequireTaken(t, "install the newer assignment", assign, http.StatusOK)

	consume := calls.consume.by(t, rig.Handler, watch, map[string]string{"sandbox_uid": reserved, "session_id": apitest.BrokerTestSession, "person": person})
	if consume.Code != http.StatusConflict {
		t.Errorf("delayed consume: status %d, want 409", consume.Code)
	} else {
		apitest.RequireRefused(t, consume, http.StatusConflict, "ALREADY_ACTIONED")
	}
	current, err := core.CurrentSessionMoveForTest(t.Context(), rig.Database.Pool, apitest.BrokerTestSession)
	if err != nil || core.SessionMoveCurrentSandboxForTest(&current) != assigned {
		t.Errorf("current Sandbox = %q, want %q: %v", core.SessionMoveCurrentSandboxForTest(&current), assigned, err)
	}
	var consumed bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `select consumed_at is not null from session_moves where sandbox_uid = $1`,
		reserved).Scan(&consumed); err != nil || consumed {
		t.Errorf("refused reservation consumed = %t: %v", consumed, err)
	}
}

func TestSessionMoveAssignmentRequiresListedWatchAndDoesNotReassignSandbox(t *testing.T) {
	t.Parallel()
	atEachMoveAddress(t, sessionMoveAssignmentRequiresListedWatchAndDoesNotReassignSandbox)
}

func sessionMoveAssignmentRequiresListedWatchAndDoesNotReassignSandbox(t *testing.T, calls moveCalls) {
	issuer := apitest.NewServiceTokenIssuer(t)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		Oidc: issuer.Verifier(t), SessionMoveConsumers: []core.ServiceSubject{{Subject: apitest.SessionMoveWatch}},
	})
	const sessionID = "019a0000-1234-7000-8000-000000000001"
	const sandbox = "019a0000-1234-7000-8000-000000000003"
	assign := func(subject, session, person, generation string) *httptest.ResponseRecorder {
		return calls.assign.by(t, rig.Handler, issuer.MintAs(t, subject),
			map[string]string{"sandbox_uid": sandbox, "session_id": session, "person": person, "generation": generation})
	}
	const generation = "2026-12-21T14:25:00.123456789Z"
	apitest.SeedExec(t, rig.Database, "the session's current assignment", `
		insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at, consumed_at, generation)
		values ($1, 'marin@example.com', 'box', '019a0000-1234-7000-8000-000000000004', $2, $2, $2)`,
		sessionID, time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC))
	taken := assign(apitest.SessionMoveWatch, sessionID, "marin", generation)
	apitest.RequireTaken(t, "the listed watch records the assignment using the bare owner label", taken, http.StatusOK)
	if got := apitest.DecodeBody[access.SessionMoveConsumedForTest](t, taken); got.Person != "marin@example.com" {
		t.Errorf("assigned owner=%q, want the login from the reservation", got.Person)
	}
	attested := testserver.NewBrokerCaller(t)
	for person, want := range map[string]int{"marin@example.com": http.StatusOK, "marin@example.net": http.StatusUnauthorized} {
		answer := apitest.PersonScopedTokenAnswer(attested.Jkt)
		answer.Session, answer.Person, answer.PersonPod, answer.SandboxUID = sessionID, person, true, sandbox
		rig.Broker.Says(person, answer)
		response := rig.Serve(attested.Presenting(t, http.MethodGet, "/api/v2/me", person, nil))
		if response.Code != want {
			t.Errorf("pod of %s on the current Sandbox: status=%d, want %d", person, response.Code, want)
		}
	}
	var firstAt, expires time.Time
	err := rig.Database.Pool.QueryRow(context.Background(), `select consumed_at, expires_at from session_moves where sandbox_uid = $1`, sandbox).Scan(&firstAt, &expires)
	if err != nil || !firstAt.Equal(expires) {
		t.Fatalf("assigned row must be consumed with the same expiry and consumption timestamps: %v", err)
	}
	apitest.RequireTaken(t, "a listed watch reads the existing assignment", assign(apitest.SessionMoveWatch, sessionID, "MARIN", generation), http.StatusOK)
	var againAt time.Time
	err = rig.Database.Pool.QueryRow(context.Background(), `select consumed_at from session_moves where sandbox_uid = $1`, sandbox).Scan(&againAt)
	if err != nil || !againAt.Equal(firstAt) {
		t.Fatalf("repeated assignment changed the consumption time: %v", err)
	}
	if got := assign("system:serviceaccount:engineering:task-runner", sessionID, "marin", generation); got.Code != http.StatusUnauthorized {
		t.Errorf("unlisted caller status=%d, want 401", got.Code)
	}
	apitest.RequireRefused(t, assign(apitest.SessionMoveWatch, "019a0000-1234-7000-8000-000000000002", "marin", generation),
		http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE")
	apitest.RequireRefused(t, assign(apitest.SessionMoveWatch, sessionID, "robin", generation), http.StatusForbidden, "NOT_AUTHOR")
	if got := assign(apitest.SessionMoveWatch, sessionID, "marin", "2026-12-21T14:25:00.123456790Z"); got.Code != http.StatusConflict {
		t.Errorf("same Sandbox with a different generation: status=%d, want 409", got.Code)
	}
}

func TestPersonPodMustBeAttestedToCurrentSessionMoveAssignment(t *testing.T) {
	t.Parallel()
	atEachMoveAddress(t, personPodMustBeAttestedToCurrentSessionMoveAssignment)
}

func personPodMustBeAttestedToCurrentSessionMoveAssignment(t *testing.T, calls moveCalls) {
	issuer := apitest.NewServiceTokenIssuer(t)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		Oidc: issuer.Verifier(t), SessionMoveConsumers: []core.ServiceSubject{{Subject: apitest.SessionMoveWatch}},
	})
	const a = "019a0000-1234-7000-8000-000000000003"
	const b = "019a0000-1234-7000-8000-000000000004"
	caller := testserver.NewBrokerCaller(t)
	rig.Broker.Says("box", apitest.PersonScopedTokenAnswer(caller.Jkt))
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "TEST", "Move the session again", "A test spec")
	ask := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", "box",
		map[string]string{"question": "Which Sandbox?"}))
	apitest.RequireTaken(t, "the box session opens a question", ask, http.StatusCreated)
	path := "/api/v2/asks/" + apitest.DecodeBody[model.Ask](t, ask).ID
	apitest.SeedExec(t, rig.Database, "the box's move reservation", `
		insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at)
		values ($1, 'alice', 'box', $2::uuid, clock_timestamp() + interval '15 minutes')`, apitest.BrokerTestSession, a)
	watch := issuer.MintAs(t, apitest.SessionMoveWatch)
	consume := func(uid, person string) *httptest.ResponseRecorder {
		return calls.consume.by(t, rig.Handler, watch, map[string]string{"sandbox_uid": uid, "session_id": apitest.BrokerTestSession, "person": person})
	}
	apitest.RequireTaken(t, "the watch consumes the box's move", consume(a, "alice"), http.StatusOK)
	assign := func(uid, session, person, generation string) *httptest.ResponseRecorder {
		return calls.assign.by(t, rig.Handler, watch, map[string]string{"sandbox_uid": uid, "session_id": session, "person": person, "generation": generation})
	}
	const obsolete = "019a0000-1234-7000-8000-000000000005"
	const wrongOwner = "019a0000-1234-7000-8000-000000000006"
	const wrongReservation = "019a0000-1234-7000-8000-000000000007"
	const noOwner = "019a0000-1234-7000-8000-000000000008"
	current := time.Now().UTC().Add(time.Minute).Truncate(time.Microsecond).Add(2 * time.Nanosecond)
	apitest.RequireTaken(t, "the watch assigns the session to the next Sandbox", assign(b, apitest.BrokerTestSession, "alice", current.Format(time.RFC3339Nano)), http.StatusOK)
	if got := assign(obsolete, apitest.BrokerTestSession, "alice", current.Add(-time.Nanosecond).Format(time.RFC3339Nano)); got.Code != http.StatusConflict {
		t.Errorf("obsolete report delivered last: status=%d, want 409", got.Code)
	}
	const sameGeneration = "019a0000-1234-7000-8000-000000000009"
	t.Run("different Sandbox at exactly the current generation", func(t *testing.T) {
		apitest.RequireRefused(t, assign(sameGeneration, apitest.BrokerTestSession, "alice", current.Format(time.RFC3339Nano)), http.StatusConflict, "ALREADY_ACTIONED")
	})
	wrongPerson := apitest.PersonScopedTokenAnswer(caller.Jkt)
	wrongPerson.PersonPod, wrongPerson.SandboxUID, wrongPerson.Person = true, b, "bob"
	rig.Broker.Says("wrong-person-on-current-sandbox", wrongPerson)
	apitest.RequireRefused(t, rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/me",
		"wrong-person-on-current-sandbox", nil)), http.StatusUnauthorized, "BROKER_TOKEN_NOT_A_SESSION")
	newer := current.Add(time.Nanosecond).Format(time.RFC3339Nano)
	t.Run("assign mismatched person", func(t *testing.T) {
		apitest.RequireRefused(t, assign(wrongOwner, apitest.BrokerTestSession, "bob", newer), http.StatusForbidden, "NOT_AUTHOR")
	})
	t.Run("assign no recorded owner", func(t *testing.T) {
		apitest.RequireRefused(t, assign(noOwner, "ses_no_recorded_owner", "alice", newer), http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE")
	})
	var wrongRows int
	if err := rig.Database.Pool.QueryRow(context.Background(), `select count(*) from session_moves where sandbox_uid in ($1::uuid, $2::uuid)`,
		wrongOwner, noOwner).Scan(&wrongRows); err != nil || wrongRows != 0 {
		t.Errorf("refused owner checks wrote %d rows (error: %v), want none", wrongRows, err)
	}
	apitest.SeedExec(t, rig.Database, "a mismatched reservation", `
		insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at)
		values ($1, 'bob', 'box', $2::uuid, clock_timestamp() + interval '15 minutes')`, apitest.BrokerTestSession, wrongReservation)
	t.Run("consume mismatched person", func(t *testing.T) {
		apitest.RequireRefused(t, consume(wrongReservation, "bob"), http.StatusForbidden, "NOT_AUTHOR")
	})
	if got := consume(a, "alice"); got.Code != http.StatusConflict {
		t.Errorf("replayed consume for the old Sandbox: status=%d, want 409", got.Code)
	}
	var oldGeneration time.Time
	if err := rig.Database.Pool.QueryRow(context.Background(), `select generation from session_moves where sandbox_uid = $1::uuid`, a).Scan(&oldGeneration); err != nil {
		t.Fatal(err)
	}
	if got := assign(a, apitest.BrokerTestSession, "alice", oldGeneration.UTC().Format(time.RFC3339Nano)); got.Code != http.StatusConflict {
		t.Errorf("replayed assignment for the old Sandbox: status=%d, want 409", got.Code)
	}
	apitest.RequireTaken(t, "the current assignment can still be retried", assign(b, apitest.BrokerTestSession, "alice", current.Format(time.RFC3339Nano)), http.StatusOK)
	t.Run("service token for a moved session", func(t *testing.T) {
		answer := apitest.ServiceOnlyToken(caller.Jkt)
		answer.Service = "system:serviceaccount:workspaces:task-runner"
		rig.Broker.Says("service-pod", answer)
		response := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/me", "service-pod", nil))
		apitest.RequireTaken(t, "a non-person pod does not need a person or Sandbox attestation", response, http.StatusOK)
	})
	for _, row := range []struct {
		name, uid, person string
		want              int
	}{
		{"old-sandbox", a, "alice", http.StatusUnauthorized},
		{"obsolete-report", obsolete, "alice", http.StatusUnauthorized},
		{"wrong-owner-sandbox", wrongOwner, "bob", http.StatusUnauthorized},
		{"current-sandbox", b, "alice", http.StatusOK},
		{"unattested", "", "alice", http.StatusUnauthorized},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
			answer.PersonPod, answer.SandboxUID, answer.Person = true, row.uid, row.person
			rig.Broker.Says(row.name, answer)
			for _, req := range []struct {
				method, path string
				body         any
			}{
				{http.MethodPatch, path, map[string]string{"question": "Which current Sandbox?"}},
				{http.MethodGet, "/api/v2/me", nil},
			} {
				response := rig.Serve(caller.Presenting(t, req.method, req.path, row.name, req.body))
				if row.want == http.StatusUnauthorized {
					apitest.RequireRefused(t, response, row.want, "BROKER_TOKEN_NOT_A_SESSION")
				} else {
					apitest.RequireTaken(t, req.method+" "+req.path, response, row.want)
				}
			}
		})
	}
}

func TestSessionMoveReservationRequiresConfiguredConsumers(t *testing.T) {
	t.Parallel()
	atEachMoveAddress(t, sessionMoveReservationRequiresConfiguredConsumers)
}

func sessionMoveReservationRequiresConfiguredConsumers(t *testing.T, calls moveCalls) {
	caller := testserver.NewBrokerCaller(t)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/registry/"+apitest.BrokerTestSession {
			http.NotFound(w, r)
			return
		}
		core.WriteJSON(w, http.StatusOK, map[string]string{
			"session_id": apitest.BrokerTestSession, "registration_principal": "person:" + apitest.BrokerTestPerson, "key_thumbprint": caller.Jkt,
		})
	}))
	testcleanup.Add(t, listener.Close)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	const token = "box-session-with-no-consumers"
	answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
	answer.Machine = "box@project.iam.gserviceaccount.com"
	rig.Broker.Says(token, answer)
	method, path, body := calls.reserve(map[string]string{
		"session_id": apitest.BrokerTestSession, "sandbox_uid": "019a0000-1234-7000-8000-000000000003", "registration_proof": "a proof",
	})
	reserved := rig.Serve(caller.Presenting(t, method, path, token, body))
	apitest.RequireRefused(t, reserved, http.StatusForbidden, "NOT_AUTHOR")
}

// Each of the three box tokens IAM named, of the source's own id and person, is refused on its own:
// a second box of the same person, another key on the same box, and the box's own token once a pod
// registered under the id. Each case has a rig of its own and makes the one reservation, so no case
// rests on another's; the live box's own key, the control, reserves.
func TestASessionMoveReservationIsBoundToTheLiveRegistrationsKey(t *testing.T) {
	t.Parallel()
	atEachMoveAddress(t, aSessionMoveReservationIsBoundToTheLiveRegistrationsKey)
}

func aSessionMoveReservationIsBoundToTheLiveRegistrationsKey(t *testing.T, calls moveCalls) {
	const (
		boxMachine = "box@project.iam.gserviceaccount.com"
		sandbox    = "019a0000-1234-7000-8000-000000000003"
		proof      = "the-boxs-registration-proof"
	)
	box, pod := testserver.NewBrokerCaller(t), testserver.NewBrokerCaller(t)
	for _, row := range []struct {
		name       string
		presenting *testserver.BrokerCaller
		machine    string
		registered string
		want       int
	}{
		{"a second box of the same person", testserver.NewBrokerCaller(t), "second-box@project.iam.gserviceaccount.com", box.Jkt, http.StatusForbidden},
		{"another key on the same box", testserver.NewBrokerCaller(t), boxMachine, box.Jkt, http.StatusForbidden},
		{"the box's old token after a pod took over", box, boxMachine, pod.Jkt, http.StatusForbidden},
		{"control: the live box's own key", box, boxMachine, box.Jkt, http.StatusCreated},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/v1/registry/"+apitest.BrokerTestSession ||
					r.URL.Query().Get("view") != "live-move-registration" {
					http.NotFound(w, r)
					return
				}
				core.WriteJSON(w, http.StatusOK, map[string]string{
					"session_id": apitest.BrokerTestSession, "registration_principal": "person:" + apitest.BrokerTestPerson, "key_thumbprint": row.registered,
					"proof_hash": apitest.MoveProofHash(proof),
				})
			}))
			testcleanup.Add(t, listener.Close)
			issuer := apitest.NewServiceTokenIssuer(t)
			rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
				EnvoyURL: listener.URL, Oidc: issuer.Verifier(t), SessionMoveConsumers: []core.ServiceSubject{{Subject: apitest.SessionMoveWatch}},
			})
			const token = "box-token-of-the-source"
			answer := apitest.PersonScopedTokenAnswer(row.presenting.Jkt)
			answer.Machine = row.machine
			rig.Broker.Says(token, answer)
			method, path, body := calls.reserve(map[string]string{"session_id": apitest.BrokerTestSession, "sandbox_uid": sandbox, "registration_proof": proof})
			reserved := rig.Serve(row.presenting.Presenting(t, method, path, token, body))
			if reserved.Code != row.want ||
				row.want == http.StatusForbidden && !strings.Contains(reserved.Body.String(), "current Envoy registration") {
				t.Fatalf("status=%d body=%s, want %d (a refusal naming the registration's key)", reserved.Code,
					reserved.Body.String(), row.want)
			}
		})
	}
}

// A box session reserves the move of its own id onto one staged Sandbox with its own box sign-in
// token, and the session watch consumes it once, by that Sandbox's uid, learning the id to record:
// the moving session's own. A pod's token, a person token minted from no box, a session that is
// not live, a second Sandbox, an expired reservation and every caller but the
// listed watch are refused, and a Sandbox uid once consumed is never reserved again, by its own
// session or another. The pod then runs under the same id, so the asks the box session wrote stay
// its own with nothing transferred; once the id moved, a pod of the same person whose token the
// secrets broker did not attest to that Sandbox is not that session's credential.
func TestASessionMoveKeepsItsOwnIDOnOneSandbox(t *testing.T) {
	t.Parallel()
	atEachMoveAddress(t, aSessionMoveKeepsItsOwnIDOnOneSandbox)
}

func aSessionMoveKeepsItsOwnIDOnOneSandbox(t *testing.T, calls moveCalls) {
	const (
		sourceID   = "019a0000-1234-7000-8000-000000000001"
		otherID    = "019a0000-1234-7000-8000-000000000005"
		sandbox    = "019a0000-1234-7000-8000-000000000003"
		secondBox  = "019a0000-1234-7000-8000-000000000004"
		thirdBox   = "019a0000-1234-7000-8000-000000000006"
		boxMachine = "box@project.iam.gserviceaccount.com"
		proof      = "the-boxs-registration-proof"
	)
	var sourceLive atomic.Bool
	var registered sync.Map
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, isRegistry := strings.CutPrefix(r.URL.Path, "/v1/registry/")
		if !isRegistry || r.Method != http.MethodGet || id != sourceID && id != otherID {
			http.NotFound(w, r)
			return
		}
		state := "unresponsive"
		if id == otherID || sourceLive.Load() {
			state = "live"
		}
		key, _ := registered.Load(id)
		thumbprint, _ := key.(string)
		answer := map[string]string{"session_id": id, "state": state}
		if r.URL.Query().Get("view") == "live-move-registration" {
			if state != "live" {
				http.NotFound(w, r)
				return
			}
			delete(answer, "state")
			answer["registration_principal"] = "person:" + apitest.BrokerTestPerson
			answer["key_thumbprint"], answer["proof_hash"] = thumbprint, apitest.MoveProofHash(proof)
		}
		core.WriteJSON(w, http.StatusOK, answer)
	}))
	testcleanup.Add(t, listener.Close)
	issuer := apitest.NewServiceTokenIssuer(t)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		EnvoyURL: listener.URL, Oidc: issuer.Verifier(t), SessionMoveConsumers: []core.ServiceSubject{{Subject: apitest.SessionMoveWatch}},
	})
	type writer func(string, string, any) *httptest.ResponseRecorder
	actorOn := func(caller *testserver.BrokerCaller, key, session, person, machine string, pod bool, sandboxUID string) writer {
		token := apitest.PersonScopedTokenAnswer(caller.Jkt)
		token.Session, token.Person, token.Machine, token.PersonPod = session, person, machine, pod
		token.SandboxUID = sandboxUID
		wire, err := json.Marshal(struct {
			ciphertoken.Introspection
			Source string `json:"handover_source_session,omitempty"`
		}{token, otherID})
		if err != nil {
			t.Fatal(err)
		}
		rig.Broker.SaysRaw(key, string(wire))
		return func(method, path string, body any) *httptest.ResponseRecorder {
			return rig.Serve(caller.Presenting(t, method, path, key, body))
		}
	}
	actor := func(key, session, person, machine string, pod bool, sandboxUID string) writer {
		return actorOn(testserver.NewBrokerCaller(t), key, session, person, machine, pod, sandboxUID)
	}
	boxKey, otherBoxKey, podKey := testserver.NewBrokerCaller(t), testserver.NewBrokerCaller(t), testserver.NewBrokerCaller(t)
	registered.Store(sourceID, boxKey.Jkt)
	registered.Store(otherID, otherBoxKey.Jkt)
	box := actorOn(boxKey, "box-session", sourceID, "alice", boxMachine, false, "")
	samePod := actorOn(podKey, "pod-under-the-same-id", sourceID, "alice", "", true, sandbox)
	siblingPod := actor("sibling-pod-under-the-same-id", sourceID, "alice", "", true, "")
	machineless := actor("person-token-of-no-box", sourceID, "alice", "", false, "")
	otherBox := actorOn(otherBoxKey, "another-box-session", otherID, "alice", boxMachine, false, "")
	secondBoxOfAlice := actor("a-second-box-of-alice", sourceID, "alice", "second-box@project.iam.gserviceaccount.com", false, "")
	otherKeySameBox := actor("another-key-on-the-same-box", sourceID, "alice", boxMachine, false, "")
	watch := func(uid string) *httptest.ResponseRecorder {
		return calls.consume.by(t, rig.Handler, issuer.MintAs(t, apitest.SessionMoveWatch),
			map[string]string{"sandbox_uid": uid, "session_id": sourceID, "person": "alice"})
	}
	reserve := func(caller writer, session, uid string) *httptest.ResponseRecorder {
		method, path, body := calls.reserve(map[string]string{"session_id": session, "sandbox_uid": uid, "registration_proof": proof})
		return caller(method, path, body)
	}
	consumed := map[string]string{"sandbox_uid": sandbox, "session_id": sourceID, "person": "alice"}

	issue := apitest.CreateInteractionIssue(t, rig.Handler, "TEST", "Move a session", "A test spec")
	asked := box(http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{"question": "Which transport?"})
	apitest.RequireTaken(t, "the box session opens a question", asked, http.StatusCreated)
	question := apitest.DecodeBody[model.Ask](t, asked).ID
	doc := testserver.CreateIssueDocument(t, rig.Handler, issue.Key, "review.md", "# Review\n\nReview this passage.\n")
	approval := box(http.MethodPost, "/api/v1/artifacts/"+doc.ID+"/approval-requests", map[string]any{})
	apitest.RequireTaken(t, "the box session asks for approval", approval, http.StatusCreated)
	approvalID := apitest.DecodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, approval).Ask.ID

	apitest.RequireRefused(t, reserve(box, sourceID, sandbox), http.StatusForbidden, "NOT_AUTHOR")
	method, path, body := calls.reserve(map[string]string{"session_id": sourceID, "sandbox_uid": sandbox, "registration_proof": proof})
	apitest.RequireRefused(t, box(method, path+"?session="+sourceID, body), http.StatusBadRequest, "QUERY_KEY_UNKNOWN")
	method, path, body = calls.consume(consumed)
	apitest.RequireRefused(t, apitest.AgentRequest(t, rig.Handler, method, path+"?session="+sourceID, body,
		issuer.MintAs(t, apitest.SessionMoveWatch)), http.StatusBadRequest, "QUERY_KEY_UNKNOWN")
	for _, uid := range []string{"", "a Sandbox", "00000000-0000-0000-0000-000000000000", strings.ToUpper("019a0000-1234-7000-8000-00000000000a")} {
		apitest.RequireRefused(t, reserve(box, sourceID, uid), http.StatusBadRequest, calls.noSandbox)
		apitest.RequireRefused(t, watch(uid), http.StatusBadRequest, calls.noSandbox)
	}
	sourceLive.Store(true)
	for name, caller := range map[string]writer{"a pod's token under the same id": samePod, "a person token of no box": machineless} {
		if response := reserve(caller, sourceID, sandbox); response.Code != http.StatusForbidden {
			t.Fatalf("%s reserved a move: %d %s, want 403", name, response.Code, response.Body.String())
		}
	}
	for name, caller := range map[string]writer{"a second box of the same person": secondBoxOfAlice, "another key on the same box": otherKeySameBox} {
		if response := reserve(caller, sourceID, sandbox); response.Code != http.StatusForbidden ||
			!strings.Contains(response.Body.String(), "current Envoy registration") {
			t.Errorf("%s reserved the source's move: %d %s, want 403 naming the registration's key", name, response.Code, response.Body.String())
		}
	}
	reserved := reserve(box, sourceID, sandbox)
	apitest.RequireTaken(t, "the live box session reserves its move", reserved, http.StatusCreated)
	answer := apitest.DecodeBody[access.SessionMoveAnswerForTest](t, reserved)
	if answer.SessionID != sourceID || answer.SandboxUID != sandbox || reserved.Header().Get("Cache-Control") != "no-store" ||
		answer.ExpiresAt.Before(time.Now().Add(10*time.Minute)) {
		t.Fatalf("reservation = %+v (Cache-Control %q), want the caller's own id on its Sandbox for about 15 minutes",
			answer, reserved.Header().Get("Cache-Control"))
	}
	apitest.RequireRefused(t, reserve(box, sourceID, secondBox), http.StatusForbidden, "NOT_AUTHOR")
	apitest.RequireRefused(t, reserve(otherBox, otherID, sandbox), http.StatusForbidden, "NOT_AUTHOR")

	apitest.RequireRefused(t, box(method, path, body), http.StatusForbidden, "SESSION_MOVE_CONSUMER_REQUIRED")
	if response := calls.consume.by(t, rig.Handler, issuer.MintAs(t, "system:serviceaccount:engineering:task-runner"), consumed); response.Code != http.StatusUnauthorized {
		t.Fatalf("an unlisted service account consumed a move: %d %s, want 401", response.Code, response.Body.String())
	}
	apitest.RequireRefused(t, watch(secondBox), http.StatusNotFound, "SESSION_MOVE_NOT_FOUND")
	taken := watch(sandbox)
	apitest.RequireTaken(t, "the watch consumes the reservation", taken, http.StatusOK)
	if got := apitest.DecodeBody[access.SessionMoveConsumedForTest](t, taken); got.SessionID != sourceID || got.Person != "alice" {
		t.Fatalf("consumed = %+v, want the box session's own id %s for alice", got, sourceID)
	}
	consumedTime := func() time.Time {
		t.Helper()
		var at time.Time
		if err := rig.Database.Pool.QueryRow(context.Background(), `
			select consumed_at from session_moves where sandbox_uid = $1::uuid`, sandbox).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	firstConsumedAt := consumedTime()
	sameAssignment := func(when string) {
		t.Helper()
		again := watch(sandbox)
		apitest.RequireTaken(t, "the watch reads the consumed assignment again "+when, again, http.StatusOK)
		if got := apitest.DecodeBody[access.SessionMoveConsumedForTest](t, again); got.SessionID != sourceID || got.Person != "alice" {
			t.Fatalf("the repeated consume %s answered %+v, want the same assignment of %s for alice", when, got, sourceID)
		}
		if got := consumedTime(); !got.Equal(firstConsumedAt) {
			t.Fatalf("the repeated consume %s changed consumed_at from %v to %v", when, firstConsumedAt, got)
		}
	}
	sameAssignment("after the first")
	apitest.RequireRefused(t, reserve(box, sourceID, sandbox), http.StatusForbidden, "NOT_AUTHOR")
	apitest.RequireRefused(t, reserve(otherBox, otherID, sandbox), http.StatusForbidden, "NOT_AUTHOR")
	sameAssignment("after the refused reservations")

	apitest.RequireTaken(t, "a new move after the consumed one", reserve(box, sourceID, thirdBox), http.StatusCreated)
	apitest.RequireRefused(t, reserve(otherBox, otherID, sandbox), http.StatusForbidden, "NOT_AUTHOR")
	if _, err := rig.Database.Pool.Exec(context.Background(), `update session_moves set expires_at = clock_timestamp() - interval '1 second' where session_id = $1 and consumed_at is null`, sourceID); err != nil {
		t.Fatal(err)
	}
	apitest.RequireRefused(t, watch(thirdBox), http.StatusNotFound, "SESSION_MOVE_NOT_FOUND")
	sameAssignment("after the next reservation expired unconsumed")

	registered.Store(sourceID, podKey.Jkt)
	if response := reserve(box, sourceID, "019a0000-1234-7000-8000-000000000007"); response.Code != http.StatusForbidden ||
		!strings.Contains(response.Body.String(), "current Envoy registration") {
		t.Errorf("the box's old token after the takeover reserved a move: %d %s, want 403 naming the registration's key", response.Code, response.Body.String())
	}

	edit := map[string]string{"question": "Which Sandbox transport?"}
	apitest.RequireRefused(t, siblingPod(http.MethodPatch, "/api/v2/asks/"+question, edit), http.StatusUnauthorized, "BROKER_TOKEN_NOT_A_SESSION")
	apitest.RequireRefused(t, siblingPod(http.MethodGet, "/api/v2/me", nil), http.StatusUnauthorized, "BROKER_TOKEN_NOT_A_SESSION")
	for _, row := range []struct {
		name, sandboxUID string
		status           int
	}{
		{"attested pod", sandbox, http.StatusOK},
		{"unattested sibling pod", "", http.StatusUnauthorized},
	} {
		t.Run(row.name+" with a read-only token", func(t *testing.T) {
			caller := testserver.NewBrokerCaller(t)
			token := row.name + "-read-token"
			answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
			answer.Session, answer.Person, answer.PersonPod, answer.SandboxUID = sourceID, "alice", true, row.sandboxUID
			answer.ProjectScope, answer.Scope = cipheroauth.ProjectScopeReadPerson, cipheroauth.ScopeRead+" "+cipheroauth.ScopePerson
			rig.Broker.Says(token, answer)
			hit := func(method, path string, body any) *httptest.ResponseRecorder {
				return rig.Serve(caller.Presenting(t, method, path, token, body))
			}
			who := hit(http.MethodGet, "/api/v2/me", nil)
			if row.status == http.StatusUnauthorized {
				apitest.RequireRefused(t, who, row.status, "BROKER_TOKEN_NOT_A_SESSION")
				return
			}
			apitest.RequireTaken(t, "the attested pod reads whoami", who, row.status)
			apitest.RequireRefused(t, hit(http.MethodPatch, "/api/v2/asks/"+question, edit), http.StatusForbidden, "READ_ONLY_TOKEN")
		})
	}

	apitest.RequireTaken(t, "the pod edits its own question", samePod(http.MethodPatch, "/api/v2/asks/"+question, edit), http.StatusOK)
	closeBody := map[string]string{"state": "retracted", "reason": "The session no longer needs this review."}
	otherPod := actor("pod-of-another-session", otherID, "alice", "", true, "")
	apitest.RequireRefused(t, otherPod(http.MethodPut, "/api/v2/asks/"+approvalID+"/state", closeBody), http.StatusForbidden, "PERSON_POD_TOKEN")
	apitest.RequireTaken(t, "the pod retracts its own approval request", samePod(http.MethodPut, "/api/v2/asks/"+approvalID+"/state", closeBody), http.StatusOK)
	if ask := testserver.ReadBlockAsk(t, rig.Handler, question); ask.Author.ID != sourceID || ask.Question != edit["question"] {
		t.Fatalf("question after the pod's edit = %+v, want its own author %s", ask, sourceID)
	}
	if ask := testserver.ReadBlockAsk(t, rig.Handler, approvalID); ask.Author.ID != sourceID || ask.Resolution == nil || ask.Resolution.Actor.ID != sourceID {
		t.Fatalf("approval request after the pod's retraction = %+v, want it retracted by its own session %s", ask, sourceID)
	}
}

// A legacy move's assignment is the current assignment the broker-token fence reads: once the
// central watch records it, only a pod the broker attests to the target Sandbox for the recorded
// person acts as the session. A pod token attested to the stopped source Sandbox, one attested to
// the target for another person, and an unattested pod token are refused.
func TestALegacyMoveFencesPodTokensToItsTargetSandbox(t *testing.T) {
	t.Parallel()
	atEachMoveAddress(t, aLegacyMoveFencesPodTokensToItsTargetSandbox)
}

func aLegacyMoveFencesPodTokensToItsTargetSandbox(t *testing.T, calls moveCalls) {
	const (
		legacyAccount = "system:serviceaccount:agent-sessions:agent-session"
		source        = "019a0000-1234-7000-8000-0000000000d1"
		target        = "019a0000-1234-7000-8000-0000000000d2"
		person        = "alice@example.com"
	)
	issuer := apitest.NewServiceTokenIssuer(t)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/registry/"+apitest.BrokerTestSession || r.URL.Query().Get("view") != listenerwire.StoppedMoveRegistrationView {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(listenerwire.StoppedMoveRegistration{
			SessionID: apitest.BrokerTestSession, Principal: "service:" + legacyAccount, KeyThumbprint: "old-key",
		})
	}))
	testcleanup.Add(t, listener.Close)
	watch := core.ServiceSubject{Issuer: "central", Subject: apitest.SessionMoveWatch}
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		EnvoyURL:             listener.URL,
		Oidc:                 oidc.NewVerifierSet([]oidc.NamedIssuer{{Name: "central", URL: issuer.URL()}}, apitest.ServiceTokenAudience),
		SessionMoveConsumers: []core.ServiceSubject{watch},
		SessionMoveLegacy:    core.SessionMoveLegacy{Watch: watch, Account: legacyAccount},
	})
	caller := testserver.NewBrokerCaller(t)
	whoami := func(token, sandbox, who string) *httptest.ResponseRecorder {
		answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
		answer.Session, answer.Person, answer.PersonPod, answer.SandboxUID = apitest.BrokerTestSession, who, true, sandbox
		rig.Broker.Says(token, answer)
		return rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v1/whoami", token, nil))
	}
	assigned := calls.assign.by(t, rig.Handler, issuer.MintAs(t, apitest.SessionMoveWatch), map[string]string{
		"session_id": apitest.BrokerTestSession, "sandbox_uid": target, "person": person,
		"generation": "2026-12-21T14:25:00.123456789Z", "legacy_source_sandbox_uid": source,
	})
	apitest.RequireTaken(t, "the central watch assigns the legacy move", assigned, http.StatusOK)
	if receipt := apitest.DecodeBody[access.SessionMoveAssignedForTest](t, assigned); receipt.SandboxUID != target || receipt.LegacySourceSandboxUID != source ||
		receipt.PriorRegistration == nil || receipt.PriorRegistration.KeyThumbprint != "old-key" {
		t.Fatalf("legacy receipt = %+v, want the target, the source and the keyed prior registration", receipt)
	}
	for _, row := range []struct {
		name, sandbox, person string
		want                  int
	}{
		{"moved pod on the target", target, person, http.StatusOK},
		{"pod on the stopped source", source, person, http.StatusUnauthorized},
		{"another person's pod on the target", target, "bob@example.com", http.StatusUnauthorized},
		{"unattested pod", "", person, http.StatusUnauthorized},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := whoami(row.name, row.sandbox, row.person)
			if row.want == http.StatusOK {
				apitest.RequireTaken(t, row.name, response, row.want)
				return
			}
			apitest.RequireRefused(t, response, row.want, "BROKER_TOKEN_NOT_A_SESSION")
		})
	}
}
