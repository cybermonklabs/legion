package graphcensus_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
)

const writersServerURL = "https://dispatch.sizing.invalid"

const (
	heldSession    = "ses_mentioned"
	refusedSession = "ses_refused"
	messageSession = "ses_messaged"
)

type writersRig struct {
	database                                                          *store.Store
	documents                                                         *docs.Service
	handler                                                           http.Handler
	daemon                                                            *ciphertokentest.Caller
	arrived                                                           chan struct{}
	release                                                           func()
	issue, spec, notes, notesSlug, mentioned, ask, message, removable string
}

func newWritersRig(t *testing.T) *writersRig {
	t.Helper()
	ctx := context.Background()
	rig := &writersRig{arrived: make(chan struct{}, 1)}
	clock := clocktest.Held()
	released := make(chan struct{})
	var once sync.Once
	rig.release = func() { once.Do(func() { close(released) }) }
	record := func(session string) map[string]any {
		return map[string]any{
			"session_id": session, "title": session, "capabilities": []string{"btw", "steer"},
			"state": envoy.StateLive, "last_seen": clock.Now().UnixMilli(),
		}
	}
	known := []string{heldSession, refusedSession, messageSession}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			var records []map[string]any
			for _, session := range known {
				records = append(records, record(session))
			}
			_ = json.NewEncoder(w).Encode(records)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			session := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
			for _, live := range known {
				if live == session {
					_ = json.NewEncoder(w).Encode(record(session))
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no live session"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var send struct {
				TargetSession string `json:"target_session"`
			}
			if err := json.NewDecoder(r.Body).Decode(&send); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			switch send.TargetSession {
			case refusedSession:
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":"the session's pane is gone"}`))
				return
			case heldSession:
				select {
				case rig.arrived <- struct{}{}:
				default:
				}
				select {
				case <-released:
				case <-r.Context().Done():
					return
				}
			}
			_, _ = fmt.Fprintf(w, `{"event_id":"envelope-%s","recipient":%q,"duplicate":false}`, send.TargetSession, send.TargetSession)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no live session"}`))
		}
	}))
	t.Cleanup(listener.Close)

	rig.database = storetest.Open(t)
	people := peoplestore.NewPgPeopleStore(rig.database.Pool, auth.SingleSigningKey("signing-key"), nil)
	if err := people.Record(ctx, "alice"); err != nil {
		t.Fatalf("record alice: %v", err)
	}
	caller := identity.HeaderIdentity{People: people}
	broker := events.NewBroker()
	rig.documents = docs.New(docs.Deps{Store: rig.database, Events: broker, Identity: caller, Origins: text.NewOrigins(writersServerURL), Settle: time.Hour})
	t.Cleanup(func() {
		if err := rig.documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut down the document service: %v", err)
		}
	})
	tokens, err := auth.ParseSharedAgentTokens("agent-token")
	if err != nil {
		t.Fatalf("parse the agent token: %v", err)
	}
	accountToken := filepath.Join(t.TempDir(), "envoy-account-token")
	if err := os.WriteFile(accountToken, []byte("dispatch-test-account-token\n"), 0o600); err != nil {
		t.Fatalf("write Dispatch's test account token: %v", err)
	}
	rig.daemon = ciphertokentest.NewCaller(t)
	tokenBroker := ciphertokentest.NewStubBroker(t)
	tokenBroker.Says(sizingDaemonToken, ciphertoken.Introspection{
		Active: true, Session: cipheroauth.LegionDaemonSessionPrefix + "SIZE", Person: "alice",
		ProjectScope: cipheroauth.ProjectScopeNamed, Projects: []string{"SIZE"},
		Scope: cipheroauth.ScopeLegionStatus, ClientID: cipheroauth.ExchangeClientID,
		ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8)), Thumbprint: rig.daemon.JKT(),
	})
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL: tokenBroker.Server.URL,
		Account:   ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", accountToken),
		Origins:   []string{writersServerURL},
		Replay:    dpopreplay.NewDPoPProofs(rig.database.Pool),
		Address:   auth.ForwardedAddress,
	})
	if err != nil {
		t.Fatalf("build the test broker token verifier: %v", err)
	}
	deps, err := api.NewDeps(api.DepsInput{
		Store:                 rig.database,
		Identity:              caller,
		AgentTokens:           tokens,
		BrokerTokens:          verifier,
		ServerURL:             writersServerURL,
		EnvoyURL:              listener.URL,
		EnvoyAccountTokenFile: accountToken,
		Clock:                 clock,
		Docs:                  rig.documents,
		Events:                broker,
	})
	if err != nil {
		t.Fatalf("build the API's dependencies: %v", err)
	}
	mux := http.NewServeMux()
	background := api.Register(mux, t.Context(), deps)
	t.Cleanup(background.Wait)
	relayCtx, stopRelay := context.WithCancel(context.Background())
	relayed := make(chan struct{})
	go func() {
		defer close(relayed)
		outbox.New(outbox.Deps{
			Store: rig.database, Broker: broker, Listen: rig.database.Pool.Listener,
			Intents: background.RelayIntent,
		}).Run(relayCtx)
	}()
	t.Cleanup(func() {
		stopRelay()
		testwait.Receive(t, "the relay to stop once its context ended", relayed)
	})
	t.Cleanup(rig.release)
	rig.handler = mux
	rig.request(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "SIZE", "name": "Sizing"}, "alice", http.StatusCreated)
	return rig
}

func (r *writersRig) request(t *testing.T, method, target string, body any, login string, want int) []byte {
	t.Helper()
	return r.requestForRun(t, "", method, target, body, login, want)
}

func (r *writersRig) requestForRun(t *testing.T, run, method, target string, body any, login string, want int) []byte {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode %s %s: %v", method, target, err)
	}
	request := httptest.NewRequest(method, target, bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	if login != "" {
		request.Header.Set("X-Dispatch-User", login)
	} else {
		request.Header.Set("Authorization", "Bearer agent-token")
	}
	if run != "" {
		request.Header.Set(contracts.GoingRunHeader, run)
	}
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, request)
	if response.Code != want {
		t.Fatalf("%s %s: status=%d body=%s, want %d", method, target, response.Code, response.Body.String(), want)
	}
	return response.Body.Bytes()
}

const sizingDaemonToken = "sizing-daemon-token"

func (r *writersRig) putTaskPlan(t *testing.T, id string, body map[string]any) {
	t.Helper()
	path := "/api/v2/issues/" + r.issue + "/plans/" + id
	signed := r.daemon.Signed(t, http.MethodPut, writersServerURL+path, sizingDaemonToken)
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the task plan: %v", err)
	}
	request := httptest.NewRequest(http.MethodPut, path, bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", signed.Header.Get("Authorization"))
	request.Header.Set("DPoP", signed.Header.Get("DPoP"))
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("select the task plan: status=%d body=%s", response.Code, response.Body.String())
	}
}

func (r *writersRig) askRun(t *testing.T, words string) string {
	t.Helper()
	run := decoded[struct {
		ID string `json:"id"`
	}](t, r.request(t, http.MethodPost, "/api/v2/going-requests", map[string]any{"words": words, "project": "SIZE"},
		"alice", http.StatusCreated)).ID
	r.awaitTrue(t, "run "+run+"'s answer storing its frame", `
		select exists (select 1 from going_events where request_id = $1::uuid)
	`, run)
	return run
}

func (r *writersRig) uploadBase(t *testing.T, artifact string) map[string]string {
	t.Helper()
	document := decoded[struct {
		Token string `json:"token"`
	}](t, r.request(t, http.MethodGet, "/api/v1/artifacts/"+artifact+"/text", nil, "alice", http.StatusOK))
	if document.Token == "" {
		t.Fatalf("the document %s answers no token", artifact)
	}
	return map[string]string{"document": document.Token}
}

func decoded[T any](t *testing.T, body []byte) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return value
}

func sessionActor(id string) map[string]any { return map[string]any{"kind": "session", "id": id} }

func (r *writersRig) awaitTrue(t *testing.T, what, query string, args ...any) {
	t.Helper()
	testwait.Until(t, what, func() (bool, bool) {
		var done bool
		if err := r.database.Pool.QueryRow(context.Background(), query, args...).Scan(&done); err != nil {
			t.Fatalf("read whether %s: %v", what, err)
		}
		return done, done
	})
}

func (r *writersRig) sweepUntil(t *testing.T, what, query string, args ...any) {
	t.Helper()
	leases := storetest.Leases(t, r.database.Pool)
	sweeping, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		usecases.RunMaintenanceSweep(sweeping, r.database.Pool, 500*time.Millisecond, leases)
	}()
	defer func() {
		stop()
		<-stopped
	}()
	r.awaitTrue(t, what, query, args...)
}

func (r *writersRig) settledAttempts(t *testing.T, of, id, state string) {
	t.Helper()
	query := fmt.Sprintf(`select coalesce(array_agg(state order by attempt), '{}'::text[]) from %s_deliveries where %s_id = $1::uuid`, of, of)
	testwait.Until(t, of+" "+id+"'s attempt settling "+state, func() ([]string, bool) {
		var states []string
		if err := r.database.Pool.QueryRow(context.Background(), query, id).Scan(&states); err != nil {
			t.Fatalf("read %s %s's attempt states: %v", of, id, err)
		}
		return states, !slices.Contains(states, model.DeliveryStatePending) && slices.Contains(states, state)
	})
}
