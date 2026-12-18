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

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
// listener, and the rows its drives leave for the drives after them. The document service settles
// nothing on a timer of its own (Settle is an hour): the one settlement a drive runs, it asks for
// (docs.Service.SettleNow).
type writersRig struct {
	database  *store.Store
	documents *docs.Service
	handler   http.Handler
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
	people := store.NewPgPeopleStore(rig.database.Pool, auth.SingleSigningKey("signing-key"), nil)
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
	deps, err := api.NewDeps(api.DepsInput{
		Store:                 rig.database,
		Identity:              caller,
		AgentTokens:           tokens,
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
	})
	if err != nil {
		t.Fatalf("build the API's dependencies: %v", err)
	}
	mux := http.NewServeMux()
	// t.Context, the server's lifetime, ends before the cleanups run, so Wait returns once the
	// deliveries and handlers it started have ended, before the database closes under them; the
	// held send is let go first, so none of them waits on the test.
	t.Cleanup(api.Register(mux, t.Context(), deps).Wait)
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

// askRun asks a question of the command bar as alice under the issue's project and answers the
// run's id once the run's one frame has landed: the rig holds no model, so the answer the POST
// starts stores the no-model error as the run's terminal frame, after the POST has answered. The
// run is live for contracts.GoingRunWindow from its POST, the window a write made for it has.
func (r *writersRig) askRun(t *testing.T, words string) string {
	t.Helper()
	run := decoded[struct {
		ID string `json:"id"`
	}](t, r.request(t, http.MethodPost, "/api/v1/going/requests", map[string]any{"words": words, "project": "SIZE"},
		"alice", http.StatusCreated)).ID
	r.awaitTrue(t, "run "+run+"'s answer storing its frame", `
		select exists (select 1 from going_events where request_id = $1::uuid)
	`, run)
	return run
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

// sweepUntil runs api.RunMaintenanceSweep, with a pass every 50 ms rather than a deployment's one
// a minute, until query answers true (awaitTrue), and then stops it and waits until it has stopped.
func (r *writersRig) sweepUntil(t *testing.T, what, query string, args ...any) {
	t.Helper()
	leases := storetest.Leases(t, r.database.Pool)
	sweeping, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		api.RunMaintenanceSweep(sweeping, r.database.Pool, 50*time.Millisecond, leases, nil)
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

// createIssue creates an issue of the project SIZE titled title as alice, with spec as its spec
// where it is not empty, waiting on blockedBy where it is not nil, and answers its key.
func (r *writersRig) createIssue(t *testing.T, title, spec string, blockedBy []string) string {
	t.Helper()
	body := map[string]any{"project": "SIZE", "title": title}
	if spec != "" {
		body["spec"] = spec
	}
	if blockedBy != nil {
		body["blocked_by"] = blockedBy
	}
	return decoded[struct {
		Key string `json:"key"`
	}](t, r.request(t, http.MethodPost, "/api/v1/issues", body, "alice", http.StatusCreated)).Key
}

// highestTuple is the seq of the newest tuple the store holds, 0 where it holds none.
func (r *writersRig) highestTuple(t *testing.T) int64 {
	t.Helper()
	var seq int64
	if err := r.database.Pool.QueryRow(context.Background(), `select coalesce(max(seq), 0) from graph_tuples`).Scan(&seq); err != nil {
		t.Fatalf("read the newest tuple: %v", err)
	}
	return seq
}

// writeNeeds replaces issue's dependency list with targets through the PATCH, as alice, and holds
// what it appended to asserted needs assertions and retracted needs retractions out of issue
// (requireNeedsAppended).
func (r *writersRig) writeNeeds(t *testing.T, issue string, targets []string, asserted, retracted int) {
	t.Helper()
	before := r.highestTuple(t)
	r.request(t, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"blocked_by": targets}, "alice", http.StatusOK)
	r.requireNeedsAppended(t, before, issue, asserted, retracted)
}

// requireNeedsAppended reads back the issue/needs/issue tuples out of issue the store appended past
// seq after, and fails unless asserted of them assert and retracted of them retract: a write of a
// dependency list asserts each target it adds, retracts each target it drops, and states nothing of
// a target it keeps.
func (r *writersRig) requireNeedsAppended(t *testing.T, after int64, issue string, asserted, retracted int) {
	t.Helper()
	var gotAsserted, gotRetracted int
	if err := r.database.Pool.QueryRow(context.Background(), `
		select count(*) filter (where asserted), count(*) filter (where not asserted) from graph_tuples
		where seq > $1 and from_kind = $2 and from_id = $3 and kind = $4 and to_kind = $2
	`, after, graphstore.KindIssue, issue, graphstore.TupleNeeds).Scan(&gotAsserted, &gotRetracted); err != nil {
		t.Fatalf("read the needs tuples the write of %s's dependencies appended: %v", issue, err)
	}
	if gotAsserted != asserted || gotRetracted != retracted {
		t.Errorf("the write of %s's dependencies appended %d needs assertion(s) and %d retraction(s), want %d and %d",
			issue, gotAsserted, gotRetracted, asserted, retracted)
	}
}
