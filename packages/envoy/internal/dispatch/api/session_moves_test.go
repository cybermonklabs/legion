package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/listenerwire"
)

const sessionMoveWatch = "system:serviceaccount:workspaces:move-watch"

// Only the watch's own projected token, for Dispatch's audience, from the issuer its entry pins,
// under the exact subject listed, consumes a session move, and on the consume route alone. A token
// for another audience, the same subject from another trusted cluster's issuer, the same account
// name in another namespace, and a token from an issuer Dispatch does not trust are each 401 and
// leave the reservation unconsumed; the listed token is 401 on the reservation route and on whoami.
// The listed token then consumes it, which shows the refusals were the token's and not the
// reservation's.
func TestOnlyTheListedWatchOfItsOwnClusterConsumesASessionMove(t *testing.T) {
	t.Parallel()
	central, other, untrusted := newServiceTokenIssuer(t), newServiceTokenIssuer(t), newServiceTokenIssuer(t)
	const (
		sandbox  = "019a0000-1234-7000-8000-0000000000c1"
		session  = "019a0000-1234-7000-8000-0000000000c2"
		consume  = "/api/v2/session-moves/consume"
		sameName = "system:serviceaccount:engineering:move-watch"
	)
	handler, database, _ := newTestServer(t, testServerOptions{
		oidc: oidc.NewVerifierSet([]oidc.NamedIssuer{{Name: "central", URL: central.URL()}, {Name: "other", URL: other.URL()}},
			serviceTokenAudience),
		sessionMoveConsumers: []ServiceSubject{{Issuer: "central", Subject: sessionMoveWatch}},
	})
	seedExec(t, database, "a box session's reservation", `
		insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at)
		values ($1, 'alice', 'box@project.iam.gserviceaccount.com', $2::uuid, clock_timestamp() + interval '15 minutes')`,
		session, sandbox)
	body := map[string]string{"sandbox_uid": sandbox, "session_id": session, "person": "alice"}
	for _, refused := range []struct {
		name, method, path, token string
	}{
		{"a token for the API server's audience", http.MethodPost, consume,
			central.Mint(t, central.signing, central.Claims(sessionMoveWatch, "https://kubernetes.default.svc"))},
		{"the same subject from another trusted cluster", http.MethodPost, consume, other.mintAs(t, sessionMoveWatch)},
		{"the same account name in another namespace", http.MethodPost, consume, central.mintAs(t, sameName)},
		{"an issuer Dispatch does not trust", http.MethodPost, consume, untrusted.mintAs(t, sessionMoveWatch)},
		{"the listed token on the reservation route", http.MethodPost, "/api/v2/session-moves", central.mintAs(t, sessionMoveWatch)},
		{"the listed token on whoami", http.MethodGet, "/api/v1/whoami", central.mintAs(t, sessionMoveWatch)},
	} {
		var sent any
		if refused.method == http.MethodPost {
			sent = body
		}
		if response := agentRequest(t, handler, refused.method, refused.path, sent, refused.token); response.Code != http.StatusUnauthorized {
			t.Errorf("%s: %s %s answered %d %s, want 401", refused.name, refused.method, refused.path, response.Code, response.Body.String())
		}
	}
	var consumed bool
	if err := database.Pool.QueryRow(context.Background(), `select consumed_at is not null from session_moves where session_id = $1`,
		session).Scan(&consumed); err != nil || consumed {
		t.Fatalf("after the refusals the reservation is consumed: %t (%v), want it held", consumed, err)
	}
	taken := agentRequest(t, handler, http.MethodPost, consume, body, central.mintAs(t, sessionMoveWatch))
	requireTaken(t, "the listed watch consumes the reservation", taken, http.StatusOK)
	if got := decodeBody[sessionMoveConsumed](t, taken); got.SessionID != session {
		t.Fatalf("consumed = %+v, want the session %s", got, session)
	}
}

func TestConsumeSessionMoveChecksExpectedSessionAndOwnerBeforeConsuming(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	handler, db, _ := newTestServer(t, testServerOptions{
		oidc: issuer.verifier(t), sessionMoveConsumers: []ServiceSubject{{Subject: sessionMoveWatch}},
	})
	const session = "ses_reserved_move"
	token := issuer.mintAs(t, sessionMoveWatch)
	for _, tc := range []struct{ name, uid, session, person string }{
		{"wrong session", "019a0000-1234-7000-8000-0000000000c3", "ses_different_move", "alice"},
		{"wrong owner", "019a0000-1234-7000-8000-0000000000c4", session, "alice@other.example"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seedExec(t, db, "a pending reservation", `insert into session_moves
				(session_id, person, source_machine, sandbox_uid, expires_at)
				values ($1, 'alice@example.com', 'box', $2::uuid, clock_timestamp() + interval '15 minutes')`,
				session, tc.uid)
			consume := func(expectedSession, expectedPerson string) *httptest.ResponseRecorder {
				return agentRequest(t, handler, http.MethodPost, "/api/v2/session-moves/consume",
					map[string]string{"sandbox_uid": tc.uid, "session_id": expectedSession, "person": expectedPerson}, token)
			}
			refusal := consume(tc.session, tc.person)
			if refusal.Code != http.StatusForbidden {
				t.Errorf("mismatched consume answered %d %s, want 403 NOT_AUTHOR", refusal.Code, refusal.Body.String())
			} else {
				requireRefused(t, refusal, http.StatusForbidden, "NOT_AUTHOR")
			}
			var consumed bool
			if err := db.Pool.QueryRow(t.Context(), `select consumed_at is not null from session_moves where sandbox_uid = $1`,
				tc.uid).Scan(&consumed); err != nil || consumed {
				t.Errorf("refused request left consumed=%t (read error: %v), want an unconsumed reservation", consumed, err)
			}
			taken := consume(session, "ALICE")
			requireTaken(t, "matching session and bare owner label consume the reservation", taken, http.StatusOK)
			if got := decodeBody[sessionMoveConsumed](t, taken); got.SessionID != session || got.Person != "alice@example.com" {
				t.Errorf("consumed = %+v, want the reservation's session id and full login", got)
			}
			requireTaken(t, "retry with full login", consume(session, "ALICE@EXAMPLE.COM"), http.StatusOK)
		})
	}
}

func moveProofHash(proof string) string {
	sum := sha256.Sum256([]byte(proof))
	return hex.EncodeToString(sum[:])
}

func TestSessionMoveReservationRequiresCurrentRegistrationProof(t *testing.T) {
	t.Parallel()
	const current = "first-sessions-current-proof"
	for _, row := range []struct {
		name, proof, hash, principal, code string
		status, registryStatus             int
		keyless                            bool
	}{
		{name: "another session on the same key", proof: "second-sessions-proof", hash: moveProofHash(current), code: "NOT_AUTHOR", status: 403},
		{name: "current registration", proof: current, hash: moveProofHash(current), status: 201},
		{name: "old proof after re-registration", proof: current, hash: moveProofHash("new-proof"), code: "NOT_AUTHOR", status: 403},
		{name: "missing proof", hash: moveProofHash(current), code: "NOT_AUTHOR", status: 403},
		{name: "missing hash", proof: current, code: "NOT_AUTHOR", status: 403},
		{name: "keyless person", proof: current, keyless: true, code: "NOT_AUTHOR", status: 403},
		{name: "keyless service", proof: current, principal: "service:build-runner", keyless: true, code: "SESSION_MOVE_NON_PERSON", status: 403},
		{name: "unsupported principal", proof: current, principal: "oidc:build-runner", keyless: true, code: "NOT_AUTHOR", status: 403},
		{name: "unanswered leader read", proof: current, registryStatus: 503, code: "ENVOY_UNAVAILABLE", status: 503},
		{name: "no live registration", proof: current, registryStatus: 404, code: "NOT_AUTHOR", status: 403},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			box := newBrokerCaller(t)
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/v1/registry/"+brokerTestSession ||
					r.URL.Query().Get("view") != "live-move-registration" {
					http.NotFound(w, r)
					return
				}
				if r.Header.Get("Authorization") != "Bearer "+testEnvoyAccountToken {
					http.Error(w, "only Dispatch's account reads a move's evidence", http.StatusUnauthorized)
					return
				}
				if row.registryStatus != 0 {
					http.Error(w, "no live registration evidence", row.registryStatus)
					return
				}
				principal := row.principal
				if principal == "" {
					principal = "person:" + brokerTestPerson
				}
				info := map[string]string{"session_id": brokerTestSession, "registration_principal": principal, "proof_hash": row.hash}
				if !row.keyless {
					info["key_thumbprint"] = box.jkt
				}
				WriteJSON(w, http.StatusOK, info)
			}))
			testcleanup.Add(t, listener.Close)
			issuer := newServiceTokenIssuer(t)
			rig := newBrokerTokenRigOn(t, testServerOptions{
				envoyURL: listener.URL, oidc: issuer.verifier(t), sessionMoveConsumers: []ServiceSubject{{Subject: sessionMoveWatch}},
			})
			const token = "box-token-of-the-source"
			answer := personScopedTokenAnswer(box.jkt)
			answer.Machine = "box@project.iam.gserviceaccount.com"
			rig.broker.Says(token, answer)
			body := map[string]string{"sandbox_uid": "019a0000-1234-7000-8000-000000000003"}
			if row.proof != "" {
				body["registration_proof"] = row.proof
			}
			reserved := rig.serve(box.presenting(t, http.MethodPost, "/api/v2/session-moves", token, body))
			if row.proof != "" && strings.Contains(reserved.Body.String(), row.proof) {
				t.Fatal("response contains the registration proof")
			}
			if row.code != "" {
				requireRefused(t, reserved, row.status, row.code)
			} else {
				requireTaken(t, "the current registration reserves its move", reserved, row.status)
			}
		})
	}
}

func TestFirstSessionMoveAssignmentUsesRegistrationOwner(t *testing.T) {
	t.Parallel()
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
				if r.Method != http.MethodGet || r.URL.Path != "/v1/registry/"+brokerTestSession {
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
					WriteJSON(w, http.StatusOK, map[string]any{
						"session_id": brokerTestSession, "person": tc.stoppedPerson, "non_person": tc.stoppedNonPerson,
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
				WriteJSON(w, http.StatusOK, map[string]string{
					"session_id": brokerTestSession, "registration_principal": tc.principal,
				})
			}))
			testcleanup.Add(t, listener.Close)
			issuer := newServiceTokenIssuer(t)
			rig := newBrokerTokenRigOn(t, testServerOptions{
				envoyURL: listener.URL, oidc: issuer.verifier(t), sessionMoveConsumers: []ServiceSubject{{Subject: sessionMoveWatch}},
			})
			assign := agentRequest(t, rig.handler, http.MethodPost, "/api/v2/session-moves/assign",
				map[string]string{"session_id": brokerTestSession, "sandbox_uid": destination,
					"person": tc.label, "generation": "2026-12-21T14:25:00.123456789Z"}, issuer.mintAs(t, sessionMoveWatch))
			if tc.code != "" {
				requireRefused(t, assign, tc.status, tc.code)
				var count int
				if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from session_moves where session_id = $1`, brokerTestSession).Scan(&count); err != nil || count != 0 {
					t.Fatalf("refused assignment left %d rows: %v", count, err)
				}
				return
			}
			requireTaken(t, "install the first assignment", assign, http.StatusOK)
			if got := decodeBody[sessionMoveConsumed](t, assign).Person; got != "marin@example.com" {
				t.Fatalf("assigned person = %q, want the registration's canonical login", got)
			}
			caller := newBrokerCaller(t)
			for _, sandbox := range []string{destination, former} {
				answer := personScopedTokenAnswer(caller.jkt)
				answer.Person, answer.PersonPod, answer.SandboxUID = "marin@example.com", true, sandbox
				rig.broker.Says(sandbox, answer)
				who := rig.serve(caller.presenting(t, http.MethodGet, "/api/v1/whoami", sandbox, nil))
				if sandbox == destination {
					requireTaken(t, "destination pod keeps the session", who, http.StatusOK)
				} else {
					requireRefused(t, who, http.StatusUnauthorized, "BROKER_TOKEN_NOT_A_SESSION")
				}
			}
		})
	}
}

func TestSessionMoveAssignmentRechecksOwnerAfterListenerLookup(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	listener := httptest.NewUnstartedServer(nil)
	testcleanup.Add(t, listener.Close)
	rig := newBrokerTokenRigOn(t, testServerOptions{
		envoyURL: "http://" + listener.Listener.Addr().String(), oidc: issuer.verifier(t),
		sessionMoveConsumers: []ServiceSubject{{Subject: sessionMoveWatch}},
	})
	const destination = "019a0000-1234-7000-8000-000000000003"
	const reserved = "019a0000-1234-7000-8000-000000000004"
	var lookups atomic.Int32
	listener.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/registry/"+brokerTestSession || r.URL.Query().Get("view") != "live-move-registration" {
			http.NotFound(w, r)
			return
		}
		if lookups.Add(1) != 1 {
			t.Error("a recorded move should not need a listener lookup")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		tx, err := rig.database.Pool.Begin(r.Context())
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		defer func() { _ = tx.Rollback(r.Context()) }()
		var locked bool
		err = tx.QueryRow(r.Context(), `select pg_try_advisory_xact_lock(hashtextextended('session-moves:' || $1, 0))`,
			brokerTestSession).Scan(&locked)
		if err != nil || !locked {
			t.Errorf("cannot take the move lock during the listener lookup: locked=%t, err=%v", locked, err)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if _, err := tx.Exec(r.Context(), `
			insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at)
			values ($1, 'robin@example.com', 'box', $2, clock_timestamp() + interval '15 minutes')`,
			brokerTestSession, reserved); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if err := tx.Commit(r.Context()); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]string{
			"session_id": brokerTestSession, "registration_principal": "person:marin@example.com",
		})
	})
	listener.Start()

	assign := agentRequest(t, rig.handler, http.MethodPost, "/api/v2/session-moves/assign",
		map[string]string{"session_id": brokerTestSession, "sandbox_uid": destination,
			"person": "marin", "generation": "2026-12-21T14:25:00.123456789Z"}, issuer.mintAs(t, sessionMoveWatch))
	requireRefused(t, assign, http.StatusForbidden, "NOT_AUTHOR")
	current, err := currentSessionMove(t.Context(), rig.database.Pool, brokerTestSession)
	if err != nil || current.sandbox != "" {
		t.Errorf("assignment after the competing reservation = %+v, err=%v; want no assignment", current, err)
	}
	assign = agentRequest(t, rig.handler, http.MethodPost, "/api/v2/session-moves/assign",
		map[string]string{"session_id": brokerTestSession, "sandbox_uid": destination,
			"person": "robin", "generation": "2026-12-21T14:25:00.123456789Z"}, issuer.mintAs(t, sessionMoveWatch))
	requireTaken(t, "assign with the owner the competing reservation recorded", assign, http.StatusOK)
	if got := decodeBody[sessionMoveConsumed](t, assign).Person; got != "robin@example.com" {
		t.Errorf("assigned person = %q, want the reservation's owner", got)
	}
}

func TestAnOlderPendingReservationCannotReplaceAnAssignment(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	rig := newBrokerTokenRigOn(t, testServerOptions{
		oidc: issuer.verifier(t), sessionMoveConsumers: []ServiceSubject{{Subject: sessionMoveWatch}},
	})
	const reserved = "019a0000-1234-7000-8000-000000000003"
	const assigned = "019a0000-1234-7000-8000-000000000004"
	const person = "marin@example.com"
	seedExec(t, rig.database, "a pending reservation from before the new assignment", `
		insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at, created_at)
		values ($1, $2, 'box', $3, clock_timestamp() + interval '15 minutes', clock_timestamp() - interval '1 minute')`,
		brokerTestSession, person, reserved)
	watch := issuer.mintAs(t, sessionMoveWatch)
	assign := agentRequest(t, rig.handler, http.MethodPost, "/api/v2/session-moves/assign",
		map[string]string{"sandbox_uid": assigned, "session_id": brokerTestSession,
			"person": person, "generation": time.Now().UTC().Format(time.RFC3339Nano)}, watch)
	requireTaken(t, "install the newer assignment", assign, http.StatusOK)

	consume := agentRequest(t, rig.handler, http.MethodPost, "/api/v2/session-moves/consume",
		map[string]string{"sandbox_uid": reserved, "session_id": brokerTestSession, "person": person}, watch)
	if consume.Code != http.StatusConflict {
		t.Errorf("delayed consume: status %d, want 409", consume.Code)
	} else {
		requireRefused(t, consume, http.StatusConflict, "ALREADY_ACTIONED")
	}
	current, err := currentSessionMove(t.Context(), rig.database.Pool, brokerTestSession)
	if err != nil || current.sandbox != assigned {
		t.Errorf("current Sandbox = %q, want %q: %v", current.sandbox, assigned, err)
	}
	var consumed bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select consumed_at is not null from session_moves where sandbox_uid = $1`,
		reserved).Scan(&consumed); err != nil || consumed {
		t.Errorf("refused reservation consumed = %t: %v", consumed, err)
	}
}

func TestSessionMoveAssignmentRequiresListedWatchAndDoesNotReassignSandbox(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	rig := newBrokerTokenRigOn(t, testServerOptions{
		oidc: issuer.verifier(t), sessionMoveConsumers: []ServiceSubject{{Subject: sessionMoveWatch}},
	})
	const path = "/api/v2/session-moves/assign"
	const sessionID = "019a0000-1234-7000-8000-000000000001"
	const sandbox = "019a0000-1234-7000-8000-000000000003"
	assign := func(subject, session, person, generation string) *httptest.ResponseRecorder {
		return agentRequest(t, rig.handler, http.MethodPost, path,
			map[string]string{"sandbox_uid": sandbox, "session_id": session, "person": person, "generation": generation}, issuer.mintAs(t, subject))
	}
	const generation = "2026-12-21T14:25:00.123456789Z"
	seedExec(t, rig.database, "the session's current assignment", `
		insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at, consumed_at, generation)
		values ($1, 'marin@example.com', 'box', '019a0000-1234-7000-8000-000000000004', $2, $2, $2)`,
		sessionID, time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC))
	taken := assign(sessionMoveWatch, sessionID, "marin", generation)
	requireTaken(t, "the listed watch records the assignment using the bare owner label", taken, http.StatusOK)
	if got := decodeBody[sessionMoveConsumed](t, taken); got.Person != "marin@example.com" {
		t.Errorf("assigned owner=%q, want the login from the reservation", got.Person)
	}
	attested := newBrokerCaller(t)
	for person, want := range map[string]int{"marin@example.com": http.StatusOK, "marin@example.net": http.StatusUnauthorized} {
		answer := personScopedTokenAnswer(attested.jkt)
		answer.Session, answer.Person, answer.PersonPod, answer.SandboxUID = sessionID, person, true, sandbox
		rig.broker.Says(person, answer)
		response := rig.serve(attested.presenting(t, http.MethodGet, "/api/v1/whoami", person, nil))
		if response.Code != want {
			t.Errorf("pod of %s on the current Sandbox: status=%d, want %d", person, response.Code, want)
		}
	}
	var firstAt, expires time.Time
	err := rig.database.Pool.QueryRow(context.Background(), `select consumed_at, expires_at from session_moves where sandbox_uid = $1`, sandbox).Scan(&firstAt, &expires)
	if err != nil || !firstAt.Equal(expires) {
		t.Fatalf("assigned row must be consumed with the same expiry and consumption timestamps: %v", err)
	}
	requireTaken(t, "a listed watch reads the existing assignment", assign(sessionMoveWatch, sessionID, "MARIN", generation), http.StatusOK)
	var againAt time.Time
	err = rig.database.Pool.QueryRow(context.Background(), `select consumed_at from session_moves where sandbox_uid = $1`, sandbox).Scan(&againAt)
	if err != nil || !againAt.Equal(firstAt) {
		t.Fatalf("repeated assignment changed the consumption time: %v", err)
	}
	if got := assign("system:serviceaccount:engineering:task-runner", sessionID, "marin", generation); got.Code != http.StatusUnauthorized {
		t.Errorf("unlisted caller status=%d, want 401", got.Code)
	}
	requireRefused(t, assign(sessionMoveWatch, "019a0000-1234-7000-8000-000000000002", "marin", generation),
		http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE")
	requireRefused(t, assign(sessionMoveWatch, sessionID, "robin", generation), http.StatusForbidden, "NOT_AUTHOR")
	if got := assign(sessionMoveWatch, sessionID, "marin", "2026-12-21T14:25:00.123456790Z"); got.Code != http.StatusConflict {
		t.Errorf("same Sandbox with a different generation: status=%d, want 409", got.Code)
	}
}

func TestPersonPodMustBeAttestedToCurrentSessionMoveAssignment(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	rig := newBrokerTokenRigOn(t, testServerOptions{
		oidc: issuer.verifier(t), sessionMoveConsumers: []ServiceSubject{{Subject: sessionMoveWatch}},
	})
	const a = "019a0000-1234-7000-8000-000000000003"
	const b = "019a0000-1234-7000-8000-000000000004"
	caller := newBrokerCaller(t)
	rig.broker.Says("box", personScopedTokenAnswer(caller.jkt))
	issue := createInteractionIssue(t, rig.handler, "TEST", "Move the session again", "A test spec")
	ask := rig.serve(caller.presenting(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", "box",
		map[string]string{"question": "Which Sandbox?"}))
	requireTaken(t, "the box session opens a question", ask, http.StatusCreated)
	path := "/api/v2/asks/" + decodeBody[model.Ask](t, ask).ID
	seedExec(t, rig.database, "the box's move reservation", `
		insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at)
		values ($1, 'alice', 'box', $2::uuid, clock_timestamp() + interval '15 minutes')`, brokerTestSession, a)
	watch := issuer.mintAs(t, sessionMoveWatch)
	consume := func(uid, person string) *httptest.ResponseRecorder {
		return agentRequest(t, rig.handler, http.MethodPost, "/api/v2/session-moves/consume",
			map[string]string{"sandbox_uid": uid, "session_id": brokerTestSession, "person": person}, watch)
	}
	requireTaken(t, "the watch consumes the box's move", consume(a, "alice"), http.StatusOK)
	assign := func(uid, session, person, generation string) *httptest.ResponseRecorder {
		return agentRequest(t, rig.handler, http.MethodPost, "/api/v2/session-moves/assign",
			map[string]string{"sandbox_uid": uid, "session_id": session, "person": person, "generation": generation}, watch)
	}
	const obsolete = "019a0000-1234-7000-8000-000000000005"
	const wrongOwner = "019a0000-1234-7000-8000-000000000006"
	const wrongReservation = "019a0000-1234-7000-8000-000000000007"
	const noOwner = "019a0000-1234-7000-8000-000000000008"
	current := time.Now().UTC().Add(time.Minute).Truncate(time.Microsecond).Add(2 * time.Nanosecond)
	requireTaken(t, "the watch assigns the session to the next Sandbox", assign(b, brokerTestSession, "alice", current.Format(time.RFC3339Nano)), http.StatusOK)
	if got := assign(obsolete, brokerTestSession, "alice", current.Add(-time.Nanosecond).Format(time.RFC3339Nano)); got.Code != http.StatusConflict {
		t.Errorf("obsolete report delivered last: status=%d, want 409", got.Code)
	}
	const sameGeneration = "019a0000-1234-7000-8000-000000000009"
	t.Run("different Sandbox at exactly the current generation", func(t *testing.T) {
		requireRefused(t, assign(sameGeneration, brokerTestSession, "alice", current.Format(time.RFC3339Nano)), http.StatusConflict, "ALREADY_ACTIONED")
	})
	wrongPerson := personScopedTokenAnswer(caller.jkt)
	wrongPerson.PersonPod, wrongPerson.SandboxUID, wrongPerson.Person = true, b, "bob"
	rig.broker.Says("wrong-person-on-current-sandbox", wrongPerson)
	requireRefused(t, rig.serve(caller.presenting(t, http.MethodGet, "/api/v1/whoami",
		"wrong-person-on-current-sandbox", nil)), http.StatusUnauthorized, "BROKER_TOKEN_NOT_A_SESSION")
	newer := current.Add(time.Nanosecond).Format(time.RFC3339Nano)
	t.Run("assign mismatched person", func(t *testing.T) {
		requireRefused(t, assign(wrongOwner, brokerTestSession, "bob", newer), http.StatusForbidden, "NOT_AUTHOR")
	})
	t.Run("assign no recorded owner", func(t *testing.T) {
		requireRefused(t, assign(noOwner, "ses_no_recorded_owner", "alice", newer), http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE")
	})
	var wrongRows int
	if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from session_moves where sandbox_uid in ($1::uuid, $2::uuid)`,
		wrongOwner, noOwner).Scan(&wrongRows); err != nil || wrongRows != 0 {
		t.Errorf("refused owner checks wrote %d rows (error: %v), want none", wrongRows, err)
	}
	seedExec(t, rig.database, "a mismatched reservation", `
		insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at)
		values ($1, 'bob', 'box', $2::uuid, clock_timestamp() + interval '15 minutes')`, brokerTestSession, wrongReservation)
	t.Run("consume mismatched person", func(t *testing.T) {
		requireRefused(t, consume(wrongReservation, "bob"), http.StatusForbidden, "NOT_AUTHOR")
	})
	if got := consume(a, "alice"); got.Code != http.StatusConflict {
		t.Errorf("replayed consume for the old Sandbox: status=%d, want 409", got.Code)
	}
	var oldGeneration time.Time
	if err := rig.database.Pool.QueryRow(context.Background(), `select generation from session_moves where sandbox_uid = $1::uuid`, a).Scan(&oldGeneration); err != nil {
		t.Fatal(err)
	}
	if got := assign(a, brokerTestSession, "alice", oldGeneration.UTC().Format(time.RFC3339Nano)); got.Code != http.StatusConflict {
		t.Errorf("replayed assignment for the old Sandbox: status=%d, want 409", got.Code)
	}
	requireTaken(t, "the current assignment can still be retried", assign(b, brokerTestSession, "alice", current.Format(time.RFC3339Nano)), http.StatusOK)
	t.Run("service token for a moved session", func(t *testing.T) {
		answer := serviceOnlyToken(caller.jkt)
		answer.Service = "system:serviceaccount:workspaces:task-runner"
		rig.broker.Says("service-pod", answer)
		response := rig.serve(caller.presenting(t, http.MethodGet, "/api/v1/whoami", "service-pod", nil))
		requireTaken(t, "a non-person pod does not need a person or Sandbox attestation", response, http.StatusOK)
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
			answer := personScopedTokenAnswer(caller.jkt)
			answer.PersonPod, answer.SandboxUID, answer.Person = true, row.uid, row.person
			rig.broker.Says(row.name, answer)
			for _, req := range []struct {
				method, path string
				body         any
			}{
				{http.MethodPatch, path, map[string]string{"question": "Which current Sandbox?"}},
				{http.MethodGet, "/api/v1/whoami", nil},
			} {
				response := rig.serve(caller.presenting(t, req.method, req.path, row.name, req.body))
				if row.want == http.StatusUnauthorized {
					requireRefused(t, response, row.want, "BROKER_TOKEN_NOT_A_SESSION")
				} else {
					requireTaken(t, req.method+" "+req.path, response, row.want)
				}
			}
		})
	}
}

func TestSessionMoveReservationRequiresConfiguredConsumers(t *testing.T) {
	t.Parallel()
	caller := newBrokerCaller(t)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/registry/"+brokerTestSession {
			http.NotFound(w, r)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]string{
			"session_id": brokerTestSession, "registration_principal": "person:" + brokerTestPerson, "key_thumbprint": caller.jkt,
		})
	}))
	testcleanup.Add(t, listener.Close)
	rig := newBrokerTokenRigOn(t, testServerOptions{envoyURL: listener.URL})
	const token = "box-session-with-no-consumers"
	answer := personScopedTokenAnswer(caller.jkt)
	answer.Machine = "box@project.iam.gserviceaccount.com"
	rig.broker.Says(token, answer)
	reserved := rig.serve(caller.presenting(t, http.MethodPost, "/api/v2/session-moves", token,
		map[string]string{"sandbox_uid": "019a0000-1234-7000-8000-000000000003"}))
	requireRefused(t, reserved, http.StatusForbidden, "NOT_AUTHOR")
}

// Each of the three box tokens IAM named, of the source's own id and person, is refused on its own:
// a second box of the same person, another key on the same box, and the box's own token once a pod
// registered under the id. Each case has a rig of its own and makes the one reservation, so no case
// rests on another's; the live box's own key, the control, reserves.
func TestASessionMoveReservationIsBoundToTheLiveRegistrationsKey(t *testing.T) {
	t.Parallel()
	const (
		boxMachine = "box@project.iam.gserviceaccount.com"
		sandbox    = "019a0000-1234-7000-8000-000000000003"
		proof      = "the-boxs-registration-proof"
	)
	box, pod := newBrokerCaller(t), newBrokerCaller(t)
	for _, row := range []struct {
		name       string
		presenting *brokerCaller
		machine    string
		registered string
		want       int
	}{
		{"a second box of the same person", newBrokerCaller(t), "second-box@project.iam.gserviceaccount.com", box.jkt, http.StatusForbidden},
		{"another key on the same box", newBrokerCaller(t), boxMachine, box.jkt, http.StatusForbidden},
		{"the box's old token after a pod took over", box, boxMachine, pod.jkt, http.StatusForbidden},
		{"control: the live box's own key", box, boxMachine, box.jkt, http.StatusCreated},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/v1/registry/"+brokerTestSession ||
					r.URL.Query().Get("view") != "live-move-registration" {
					http.NotFound(w, r)
					return
				}
				WriteJSON(w, http.StatusOK, map[string]string{
					"session_id": brokerTestSession, "registration_principal": "person:" + brokerTestPerson, "key_thumbprint": row.registered,
					"proof_hash": moveProofHash(proof),
				})
			}))
			testcleanup.Add(t, listener.Close)
			issuer := newServiceTokenIssuer(t)
			rig := newBrokerTokenRigOn(t, testServerOptions{
				envoyURL: listener.URL, oidc: issuer.verifier(t), sessionMoveConsumers: []ServiceSubject{{Subject: sessionMoveWatch}},
			})
			const token = "box-token-of-the-source"
			answer := personScopedTokenAnswer(row.presenting.jkt)
			answer.Machine = row.machine
			rig.broker.Says(token, answer)
			reserved := rig.serve(row.presenting.presenting(t, http.MethodPost, "/api/v2/session-moves", token,
				map[string]string{"sandbox_uid": sandbox, "registration_proof": proof}))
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
	const (
		sourceID   = "019a0000-1234-7000-8000-000000000001"
		otherID    = "019a0000-1234-7000-8000-000000000005"
		sandbox    = "019a0000-1234-7000-8000-000000000003"
		secondBox  = "019a0000-1234-7000-8000-000000000004"
		thirdBox   = "019a0000-1234-7000-8000-000000000006"
		boxMachine = "box@project.iam.gserviceaccount.com"
		reservePth = "/api/v2/session-moves"
		consumePth = "/api/v2/session-moves/consume"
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
			answer["registration_principal"] = "person:" + brokerTestPerson
			answer["key_thumbprint"], answer["proof_hash"] = thumbprint, moveProofHash(proof)
		}
		WriteJSON(w, http.StatusOK, answer)
	}))
	testcleanup.Add(t, listener.Close)
	issuer := newServiceTokenIssuer(t)
	rig := newBrokerTokenRigOn(t, testServerOptions{
		envoyURL: listener.URL, oidc: issuer.verifier(t), sessionMoveConsumers: []ServiceSubject{{Subject: sessionMoveWatch}},
	})
	type writer func(string, string, any) *httptest.ResponseRecorder
	actorOn := func(caller *brokerCaller, key, session, person, machine string, pod bool, sandboxUID string) writer {
		token := personScopedTokenAnswer(caller.jkt)
		token.Session, token.Person, token.Machine, token.PersonPod = session, person, machine, pod
		token.SandboxUID = sandboxUID
		wire, err := json.Marshal(struct {
			ciphertoken.Introspection
			Source string `json:"handover_source_session,omitempty"`
		}{token, otherID})
		if err != nil {
			t.Fatal(err)
		}
		rig.broker.SaysRaw(key, string(wire))
		return func(method, path string, body any) *httptest.ResponseRecorder {
			return rig.serve(caller.presenting(t, method, path, key, body))
		}
	}
	actor := func(key, session, person, machine string, pod bool, sandboxUID string) writer {
		return actorOn(newBrokerCaller(t), key, session, person, machine, pod, sandboxUID)
	}
	boxKey, otherBoxKey, podKey := newBrokerCaller(t), newBrokerCaller(t), newBrokerCaller(t)
	registered.Store(sourceID, boxKey.jkt)
	registered.Store(otherID, otherBoxKey.jkt)
	box := actorOn(boxKey, "box-session", sourceID, "alice", boxMachine, false, "")
	samePod := actorOn(podKey, "pod-under-the-same-id", sourceID, "alice", "", true, sandbox)
	siblingPod := actor("sibling-pod-under-the-same-id", sourceID, "alice", "", true, "")
	machineless := actor("person-token-of-no-box", sourceID, "alice", "", false, "")
	otherBox := actorOn(otherBoxKey, "another-box-session", otherID, "alice", boxMachine, false, "")
	secondBoxOfAlice := actor("a-second-box-of-alice", sourceID, "alice", "second-box@project.iam.gserviceaccount.com", false, "")
	otherKeySameBox := actor("another-key-on-the-same-box", sourceID, "alice", boxMachine, false, "")
	watch := func(uid string) *httptest.ResponseRecorder {
		return agentRequest(t, rig.handler, http.MethodPost, consumePth,
			map[string]string{"sandbox_uid": uid, "session_id": sourceID, "person": "alice"}, issuer.mintAs(t, sessionMoveWatch))
	}
	reserveOn := func(uid string) map[string]string {
		return map[string]string{"sandbox_uid": uid, "registration_proof": proof}
	}
	reserve := reserveOn(sandbox)

	issue := createInteractionIssue(t, rig.handler, "TEST", "Move a session", "A test spec")
	asked := box(http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{"question": "Which transport?"})
	requireTaken(t, "the box session opens a question", asked, http.StatusCreated)
	question := decodeBody[model.Ask](t, asked).ID
	doc := createIssueDocument(t, rig.handler, issue.Key, "review.md", "# Review\n\nReview this passage.\n")
	approval := box(http.MethodPost, "/api/v1/artifacts/"+doc.ID+"/approval-requests", map[string]any{})
	requireTaken(t, "the box session asks for approval", approval, http.StatusCreated)
	approvalID := decodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, approval).Ask.ID

	requireRefused(t, box(http.MethodPost, reservePth, reserve), http.StatusForbidden, "NOT_AUTHOR")
	requireRefused(t, box(http.MethodPost, reservePth+"?session="+sourceID, reserve), http.StatusBadRequest, "QUERY_KEY_UNKNOWN")
	requireRefused(t, agentRequest(t, rig.handler, http.MethodPost, consumePth+"?session="+sourceID, reserve,
		issuer.mintAs(t, sessionMoveWatch)), http.StatusBadRequest, "QUERY_KEY_UNKNOWN")
	if response := box(http.MethodPost, reservePth, map[string]string{}); response.Code != http.StatusBadRequest {
		t.Errorf("a reservation naming no Sandbox uid answered %d %s, want 400", response.Code, response.Body.String())
	}
	sourceLive.Store(true)
	for name, caller := range map[string]writer{"a pod's token under the same id": samePod, "a person token of no box": machineless} {
		if response := caller(http.MethodPost, reservePth, reserve); response.Code != http.StatusForbidden {
			t.Fatalf("%s reserved a move: %d %s, want 403", name, response.Code, response.Body.String())
		}
	}
	for name, caller := range map[string]writer{"a second box of the same person": secondBoxOfAlice, "another key on the same box": otherKeySameBox} {
		if response := caller(http.MethodPost, reservePth, reserve); response.Code != http.StatusForbidden ||
			!strings.Contains(response.Body.String(), "current Envoy registration") {
			t.Errorf("%s reserved the source's move: %d %s, want 403 naming the registration's key", name, response.Code, response.Body.String())
		}
	}
	reserved := box(http.MethodPost, reservePth, reserve)
	requireTaken(t, "the live box session reserves its move", reserved, http.StatusCreated)
	answer := decodeBody[sessionMoveAnswer](t, reserved)
	if answer.SessionID != sourceID || answer.SandboxUID != sandbox || reserved.Header().Get("Cache-Control") != "no-store" ||
		answer.ExpiresAt.Before(time.Now().Add(10*time.Minute)) {
		t.Fatalf("reservation = %+v (Cache-Control %q), want the caller's own id on its Sandbox for about 15 minutes",
			answer, reserved.Header().Get("Cache-Control"))
	}
	requireRefused(t, box(http.MethodPost, reservePth, reserveOn(secondBox)), http.StatusForbidden, "NOT_AUTHOR")
	requireRefused(t, otherBox(http.MethodPost, reservePth, reserve), http.StatusForbidden, "NOT_AUTHOR")

	requireRefused(t, box(http.MethodPost, consumePth, reserve), http.StatusForbidden, "SESSION_MOVE_CONSUMER_REQUIRED")
	if response := agentRequest(t, rig.handler, http.MethodPost, consumePth, reserve, issuer.mintAs(t, "system:serviceaccount:engineering:task-runner")); response.Code != http.StatusUnauthorized {
		t.Fatalf("an unlisted service account consumed a move: %d %s, want 401", response.Code, response.Body.String())
	}
	requireRefused(t, watch(secondBox), http.StatusNotFound, "SESSION_MOVE_NOT_FOUND")
	consumed := watch(sandbox)
	requireTaken(t, "the watch consumes the reservation", consumed, http.StatusOK)
	if got := decodeBody[sessionMoveConsumed](t, consumed); got.SessionID != sourceID || got.Person != "alice" {
		t.Fatalf("consumed = %+v, want the box session's own id %s for alice", got, sourceID)
	}
	consumedTime := func() time.Time {
		t.Helper()
		var at time.Time
		if err := rig.database.Pool.QueryRow(context.Background(), `
			select consumed_at from session_moves where sandbox_uid = $1::uuid`, sandbox).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	firstConsumedAt := consumedTime()
	sameAssignment := func(when string) {
		t.Helper()
		again := watch(sandbox)
		requireTaken(t, "the watch reads the consumed assignment again "+when, again, http.StatusOK)
		if got := decodeBody[sessionMoveConsumed](t, again); got.SessionID != sourceID || got.Person != "alice" {
			t.Fatalf("the repeated consume %s answered %+v, want the same assignment of %s for alice", when, got, sourceID)
		}
		if got := consumedTime(); !got.Equal(firstConsumedAt) {
			t.Fatalf("the repeated consume %s changed consumed_at from %v to %v", when, firstConsumedAt, got)
		}
	}
	sameAssignment("after the first")
	requireRefused(t, box(http.MethodPost, reservePth, reserve), http.StatusForbidden, "NOT_AUTHOR")
	requireRefused(t, otherBox(http.MethodPost, reservePth, reserve), http.StatusForbidden, "NOT_AUTHOR")
	sameAssignment("after the refused reservations")

	requireTaken(t, "a new move after the consumed one", box(http.MethodPost, reservePth, reserveOn(thirdBox)), http.StatusCreated)
	requireRefused(t, otherBox(http.MethodPost, reservePth, reserve), http.StatusForbidden, "NOT_AUTHOR")
	if _, err := rig.database.Pool.Exec(context.Background(), `update session_moves set expires_at = clock_timestamp() - interval '1 second' where session_id = $1 and consumed_at is null`, sourceID); err != nil {
		t.Fatal(err)
	}
	requireRefused(t, watch(thirdBox), http.StatusNotFound, "SESSION_MOVE_NOT_FOUND")
	sameAssignment("after the next reservation expired unconsumed")

	registered.Store(sourceID, podKey.jkt)
	if response := box(http.MethodPost, reservePth, reserveOn("019a0000-1234-7000-8000-000000000007")); response.Code != http.StatusForbidden ||
		!strings.Contains(response.Body.String(), "current Envoy registration") {
		t.Errorf("the box's old token after the takeover reserved a move: %d %s, want 403 naming the registration's key", response.Code, response.Body.String())
	}

	edit := map[string]string{"question": "Which Sandbox transport?"}
	requireRefused(t, siblingPod(http.MethodPatch, "/api/v2/asks/"+question, edit), http.StatusUnauthorized, "BROKER_TOKEN_NOT_A_SESSION")
	requireRefused(t, siblingPod(http.MethodGet, "/api/v1/whoami", nil), http.StatusUnauthorized, "BROKER_TOKEN_NOT_A_SESSION")
	for _, row := range []struct {
		name, sandboxUID string
		status           int
	}{
		{"attested pod", sandbox, http.StatusOK},
		{"unattested sibling pod", "", http.StatusUnauthorized},
	} {
		t.Run(row.name+" with a read-only token", func(t *testing.T) {
			caller := newBrokerCaller(t)
			token := row.name + "-read-token"
			answer := personScopedTokenAnswer(caller.jkt)
			answer.Session, answer.Person, answer.PersonPod, answer.SandboxUID = sourceID, "alice", true, row.sandboxUID
			answer.ProjectScope, answer.Scope = oauthwire.ProjectScopeReadPerson, oauthwire.ScopeRead+" "+oauthwire.ScopePerson
			rig.broker.Says(token, answer)
			hit := func(method, path string, body any) *httptest.ResponseRecorder {
				return rig.serve(caller.presenting(t, method, path, token, body))
			}
			who := hit(http.MethodGet, "/api/v1/whoami", nil)
			if row.status == http.StatusUnauthorized {
				requireRefused(t, who, row.status, "BROKER_TOKEN_NOT_A_SESSION")
				return
			}
			requireTaken(t, "the attested pod reads whoami", who, row.status)
			requireRefused(t, hit(http.MethodPatch, "/api/v2/asks/"+question, edit), http.StatusForbidden, "READ_ONLY_TOKEN")
		})
	}

	requireTaken(t, "the pod edits its own question", samePod(http.MethodPatch, "/api/v2/asks/"+question, edit), http.StatusOK)
	closeBody := map[string]string{"state": "retracted", "reason": "The session no longer needs this review."}
	otherPod := actor("pod-of-another-session", otherID, "alice", "", true, "")
	requireRefused(t, otherPod(http.MethodPut, "/api/v2/asks/"+approvalID+"/state", closeBody), http.StatusForbidden, "PERSON_POD_TOKEN")
	requireTaken(t, "the pod retracts its own approval request", samePod(http.MethodPut, "/api/v2/asks/"+approvalID+"/state", closeBody), http.StatusOK)
	if ask := readBlockAsk(t, rig.handler, question); ask.Author.ID != sourceID || ask.Question != edit["question"] {
		t.Fatalf("question after the pod's edit = %+v, want its own author %s", ask, sourceID)
	}
	if ask := readBlockAsk(t, rig.handler, approvalID); ask.Author.ID != sourceID || ask.Resolution == nil || ask.Resolution.Actor.ID != sourceID {
		t.Fatalf("approval request after the pod's retraction = %+v, want it retracted by its own session %s", ask, sourceID)
	}
}

// A legacy move's assignment is the current assignment the broker-token fence reads: once the
// central watch records it, only a pod the broker attests to the target Sandbox for the recorded
// person acts as the session. A pod token attested to the stopped source Sandbox, one attested to
// the target for another person, and an unattested pod token are refused.
func TestALegacyMoveFencesPodTokensToItsTargetSandbox(t *testing.T) {
	t.Parallel()
	const (
		legacyAccount = "system:serviceaccount:agent-sessions:agent-session"
		source        = "019a0000-1234-7000-8000-0000000000d1"
		target        = "019a0000-1234-7000-8000-0000000000d2"
		person        = "alice@example.com"
	)
	issuer := newServiceTokenIssuer(t)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/registry/"+brokerTestSession || r.URL.Query().Get("view") != listenerwire.StoppedMoveRegistrationView {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(listenerwire.StoppedMoveRegistration{
			SessionID: brokerTestSession, Principal: "service:" + legacyAccount, KeyThumbprint: "old-key",
		})
	}))
	testcleanup.Add(t, listener.Close)
	watch := ServiceSubject{Issuer: "central", Subject: sessionMoveWatch}
	rig := newBrokerTokenRigOn(t, testServerOptions{
		envoyURL:             listener.URL,
		oidc:                 oidc.NewVerifierSet([]oidc.NamedIssuer{{Name: "central", URL: issuer.URL()}}, serviceTokenAudience),
		sessionMoveConsumers: []ServiceSubject{watch},
		sessionMoveLegacy:    SessionMoveLegacy{Watch: watch, Account: legacyAccount},
	})
	caller := newBrokerCaller(t)
	whoami := func(token, sandbox, who string) *httptest.ResponseRecorder {
		answer := personScopedTokenAnswer(caller.jkt)
		answer.Session, answer.Person, answer.PersonPod, answer.SandboxUID = brokerTestSession, who, true, sandbox
		rig.broker.Says(token, answer)
		return rig.serve(caller.presenting(t, http.MethodGet, "/api/v1/whoami", token, nil))
	}
	assigned := agentRequest(t, rig.handler, http.MethodPost, "/api/v2/session-moves/assign", map[string]string{
		"session_id": brokerTestSession, "sandbox_uid": target, "person": person,
		"generation": "2026-12-21T14:25:00.123456789Z", "legacy_source_sandbox_uid": source,
	}, issuer.mintAs(t, sessionMoveWatch))
	requireTaken(t, "the central watch assigns the legacy move", assigned, http.StatusOK)
	if receipt := decodeBody[sessionMoveAssigned](t, assigned); receipt.SandboxUID != target || receipt.LegacySourceSandboxUID != source ||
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
				requireTaken(t, row.name, response, row.want)
				return
			}
			requireRefused(t, response, row.want, "BROKER_TOKEN_NOT_A_SESSION")
		})
	}
}
