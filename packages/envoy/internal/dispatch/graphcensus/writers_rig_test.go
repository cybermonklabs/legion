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

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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

// The rig the package's external drives run on (importedDrives, askDrives) and the requests and
// waits they share.

// writersServerURL is the public origin the writers' server serves under.
const writersServerURL = "https://dispatch.sizing.invalid"

// The sessions the stand-in listener knows, each live: the mention whose send it holds until the
// test lets it go, the mention whose send it refuses, and the message's target, whose send it
// takes at once.
const (
	heldSession    = "ses_mentioned"
	refusedSession = "ses_refused"
	messageSession = "ses_messaged"
)

// writersRig is the Dispatch API as cmd/dispatch builds it (api.NewDeps, api.Register) over a
// database of its own and the document service beside it (docs.New), with a stand-in Envoy
// listener, the outbox's relay of the delivery intents the API's writes commit, and the rows its
// drives leave for the drives after them. The document service settles nothing on a timer of its
// own (Settle is an hour): the one settlement a drive runs, it asks for (docs.Service.SettleNow).
type writersRig struct {
	database  *store.Store
	documents *docs.Service
	handler   http.Handler
	daemon    *ciphertokentest.Caller
	answerer  *rigAnswerer
	// arrived is signalled once the held mention's send reaches the listener, and release lets it
	// answer.
	arrived chan struct{}
	release func()
	// The issue and its spec, the issue's notes document and the slug an anchor names it by, the
	// comment whose held send the settle settles, the ask the follower follows, the targeted message
	// the session's reply answers, and the untouched document the removal removes.
	issue, spec, notes, notesSlug, mentioned, ask, message, removable string
}

func newWritersRig(t *testing.T) *writersRig {
	t.Helper()
	ctx := context.Background()
	rig := &writersRig{arrived: make(chan struct{}, 1), answerer: &rigAnswerer{}}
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
	// One identity for the API and the document service, so a person's browser that connects to a
	// document's room is admitted by the same header the API reads (emptyAskQuestion).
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
	// Dispatch presents an identity of its own to the listener, as a deployment does: without one
	// it refuses every send (envoy.ErrNoListenerIdentity), and the drives' mentions and message
	// are sends. The stand-in listener checks no bearer.
	accountToken := filepath.Join(t.TempDir(), "envoy-account-token")
	if err := os.WriteFile(accountToken, []byte("dispatch-test-account-token\n"), 0o600); err != nil {
		t.Fatalf("write Dispatch's test account token: %v", err)
	}
	rig.daemon = ciphertokentest.NewCaller(t)
	tokenBroker := ciphertokentest.NewStubBroker(t)
	tokenBroker.Says(sizingDaemonToken, ciphertoken.Introspection{
		Active: true, Session: ciphertoken.LegionDaemonSessionPrefix + "SIZE", Person: "alice",
		ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{"SIZE"},
		Scope: ciphertoken.ScopeLegionStatus, ClientID: ciphertoken.ExchangeClientID,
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
		// The API's timers and the listener client's window run on a held fake clock whose
		// timers never fire on their own, so the held send waits on the test for as long as the
		// test holds it. The refused session's stand-in answers 500, which a sender does not
		// retry, so no take-over window runs and production's twelve-second window stays.
		Clock:  clock,
		Docs:   rig.documents,
		Events: broker,
		// The rig's model answers nothing but the runs liveRun holds open (rigAnswerer); the
		// Decider is there only so the server answers runs at all, since no planning is configured.
		GoingDepsInput: api.GoingDepsInput{Answerer: rig.answerer, Decider: &core.Decider{}},
	})
	if err != nil {
		t.Fatalf("build the API's dependencies: %v", err)
	}
	mux := http.NewServeMux()
	// t.Context, the server's lifetime, ends before the cleanups run, so Wait returns once the
	// deliveries and handlers it started have ended, before the database closes under them; the
	// held send is let go first, so none of them waits on the test, and the relay stops before
	// Wait.
	background := api.Register(mux, t.Context(), deps)
	t.Cleanup(background.Wait)
	// The relay of the delivery intents the drives' writes commit (dispatch://INFRA-7343): the
	// outbox's relay-only loop, the one cmd/dispatch runs where NATS is off, which sends each
	// intent through the stand-in listener and settles it (api.Background.RelayIntent) and
	// publishes no event. So the tuples a drive appends are its writes' and their relay's settle,
	// and no batch of an event's is recorded in another drive's window.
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

// request sends one request to the server: as the person login names, or, with no login, under
// the shared agent bearer, whose body names the session it acts as. It fails the test unless the
// answer is want, and answers the body.
func (r *writersRig) request(t *testing.T, method, target string, body any, login string, want int) []byte {
	t.Helper()
	return r.requestForRun(t, "", method, target, body, login, want)
}

// requestForRun is request made for run, which it names in contracts.GoingRunHeader as a write
// made for that run sends it (api's GoingCaller.Do); with no run it names none.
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

// rigAnswerer is the rig's model of the command bar. A run whose words liveRun named it holds
// open until the server stops or its person asks again, and tells liveRun that it started; every
// other run it ends at once with the error of an answer that failed, its one frame.
type rigAnswerer struct{ held sync.Map }

func (a *rigAnswerer) Run(ctx context.Context, request going.Request, emit func(going.Event) error) error {
	started, held := a.held.LoadAndDelete(request.Words)
	if !held {
		return emit(going.Fault(contracts.GoingErrorAnswerFailed))
	}
	close(started.(chan struct{}))
	<-ctx.Done()
	return ctx.Err()
}

// askRun asks a question of the command bar as alice under the issue's project and answers the
// run's id once the run's one frame has landed: the rig's model ends the run with an error frame
// after the POST has answered (rigAnswerer).
func (r *writersRig) askRun(t *testing.T, words string) string {
	t.Helper()
	run := r.postRun(t, words)
	r.awaitTrue(t, "run "+run+"'s answer storing its frame", `
		select exists (select 1 from going_events where request_id = $1::uuid)
	`, run)
	return run
}

// liveRun asks a question of the command bar as alice, as askRun does, and answers the run's id
// once its answer has started: the rig's model holds it open, so the run stays live, which a
// write made for it needs. A run alice asked before is superseded and ended first, since a
// person's later card waits for the earlier one to let go (api's holdShortCard).
func (r *writersRig) liveRun(t *testing.T, words string) string {
	t.Helper()
	started := make(chan struct{})
	r.answerer.held.Store(words, started)
	run := r.postRun(t, words)
	testwait.Receive(t, "run "+run+"'s answer starting", started)
	return run
}

func (r *writersRig) postRun(t *testing.T, words string) string {
	t.Helper()
	return decoded[struct {
		ID string `json:"id"`
	}](t, r.request(t, http.MethodPost, "/api/v2/going-requests", map[string]any{"words": words, "project": "SIZE"},
		"alice", http.StatusCreated)).ID
}

// uploadBase is the token an upload replacing the document artifact names, the one it carries
// now, which Dispatch checks under the write's own lock (a replacement that names none is taken
// unchecked and counted: api/unguarded_replacements.go).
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

// decoded decodes body into a T, failing the test where it cannot.
func decoded[T any](t *testing.T, body []byte) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return value
}

// sessionActor is a body's actor for the session id.
func sessionActor(id string) map[string]any { return map[string]any{"kind": "session", "id": id} }

// awaitTrue waits through the shared wait until query, a select of one boolean over args, answers
// true.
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

// sweepUntil runs api.RunMaintenanceSweep, with a pass every 500 ms rather than a deployment's one
// a minute, until query answers true (awaitTrue), and then stops it and waits until it has stopped.
// A pass starts no statement past one interval (api's sweepStopped), so the interval is long
// enough for a pass to reach the runs on a loaded machine.
func (r *writersRig) sweepUntil(t *testing.T, what, query string, args ...any) {
	t.Helper()
	leases := storetest.Leases(t, r.database.Pool)
	sweeping, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		api.RunMaintenanceSweep(sweeping, r.database.Pool, 500*time.Millisecond, leases)
	}()
	defer func() {
		stop()
		<-stopped
	}()
	r.awaitTrue(t, what, query, args...)
}

// settledAttempts waits through the shared wait until no attempt of the comment or message id is
// pending and one of them is in state. of is "comment" or "message", which names the table its
// attempts are in (<of>_deliveries) and the column that names id there (<of>_id). The wait's
// reading is the attempt states, so a give-up prints the ones it read last.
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
