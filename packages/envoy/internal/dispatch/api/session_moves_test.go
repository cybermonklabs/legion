package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// sessionMoveWatch is the subject of the session watch's service-account token, which the tests'
// servers list in DISPATCH_SESSION_MOVE_CONSUMERS.
const sessionMoveWatch = "system:serviceaccount:agent-sessions:agent-session-watch"

// A box session reserves the move of its own id onto one staged Sandbox with its own box sign-in
// token, and the session watch consumes it once, by that Sandbox's uid, learning the id to record:
// the moving session's own. A pod's token, a person token minted from no box, a session that is
// not live, a second Sandbox, a second consume, an expired reservation and every caller but the
// listed watch are refused. The pod then runs under the same id, so the asks the box session wrote
// stay its own with nothing transferred.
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
	)
	var sourceLive atomic.Bool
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
		WriteJSON(w, http.StatusOK, map[string]string{"session_id": id, "state": state})
	}))
	t.Cleanup(listener.Close)
	issuer := newServiceTokenIssuer(t)
	rig := newBrokerTokenRigOn(t, testServerOptions{
		envoyURL: listener.URL, oidc: issuer.verifier(t), sessionMoveConsumers: []ServiceSubject{{Subject: sessionMoveWatch}},
	})
	type writer func(string, string, any) *httptest.ResponseRecorder
	actor := func(key, session, person, machine string, pod bool) writer {
		caller := newBrokerCaller(t)
		token := personScopedTokenAnswer(caller.jkt)
		token.Session, token.Person, token.Machine, token.PersonPod = session, person, machine, pod
		// The trade's own words on the wire, which the broker never mints: Dispatch reads none.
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
	box := actor("box-session", sourceID, "alice", boxMachine, false)
	samePod := actor("pod-under-the-same-id", sourceID, "alice", "", true)
	machineless := actor("person-token-of-no-box", sourceID, "alice", "", false)
	otherBox := actor("another-box-session", otherID, "alice", boxMachine, false)
	watch := func(uid string) *httptest.ResponseRecorder {
		return agentRequest(t, rig.handler, http.MethodPost, consumePth, map[string]string{"sandbox_uid": uid}, issuer.mintAs(t, sessionMoveWatch))
	}
	reserve := map[string]string{"sandbox_uid": sandbox}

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
	sourceLive.Store(true)
	for name, caller := range map[string]writer{"a pod's token under the same id": samePod, "a person token of no box": machineless} {
		if response := caller(http.MethodPost, reservePth, reserve); response.Code != http.StatusForbidden {
			t.Fatalf("%s reserved a move: %d %s, want 403", name, response.Code, response.Body.String())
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
	requireRefused(t, box(http.MethodPost, reservePth, map[string]string{"sandbox_uid": secondBox}), http.StatusForbidden, "NOT_AUTHOR")
	requireRefused(t, otherBox(http.MethodPost, reservePth, reserve), http.StatusForbidden, "NOT_AUTHOR")

	requireRefused(t, box(http.MethodPost, consumePth, reserve), http.StatusForbidden, "SESSION_MOVE_CONSUMER_REQUIRED")
	if response := agentRequest(t, rig.handler, http.MethodPost, consumePth, reserve, issuer.mintAs(t, "system:serviceaccount:engineering:agent-session")); response.Code != http.StatusUnauthorized {
		t.Fatalf("an unlisted service account consumed a move: %d %s, want 401", response.Code, response.Body.String())
	}
	requireRefused(t, watch(secondBox), http.StatusNotFound, "SESSION_MOVE_NOT_FOUND")
	consumed := watch(sandbox)
	requireTaken(t, "the watch consumes the reservation", consumed, http.StatusOK)
	if got := decodeBody[sessionMoveConsumed](t, consumed); got.SessionID != sourceID || got.Person != "alice" {
		t.Fatalf("consumed = %+v, want the box session's own id %s for alice", got, sourceID)
	}
	requireRefused(t, watch(sandbox), http.StatusNotFound, "SESSION_MOVE_NOT_FOUND")

	// A consumed reservation may be replaced by the next move; an expired one is not consumable.
	requireTaken(t, "a new move after the consumed one", box(http.MethodPost, reservePth, map[string]string{"sandbox_uid": thirdBox}), http.StatusCreated)
	if _, err := rig.database.Pool.Exec(context.Background(), `update session_moves set expires_at = clock_timestamp() - interval '1 second' where session_id = $1`, sourceID); err != nil {
		t.Fatal(err)
	}
	requireRefused(t, watch(thirdBox), http.StatusNotFound, "SESSION_MOVE_NOT_FOUND")

	// The pod runs under the same id: the box session's asks are its own, with nothing transferred.
	edit := map[string]string{"question": "Which Sandbox transport?"}
	requireTaken(t, "the pod edits its own question", samePod(http.MethodPatch, "/api/v2/asks/"+question, edit), http.StatusOK)
	closeBody := map[string]string{"state": "retracted", "reason": "The session no longer needs this review."}
	otherPod := actor("pod-of-another-session", otherID, "alice", "", true)
	requireRefused(t, otherPod(http.MethodPut, "/api/v2/asks/"+approvalID+"/state", closeBody), http.StatusForbidden, "PERSON_POD_TOKEN")
	requireTaken(t, "the pod retracts its own approval request", samePod(http.MethodPut, "/api/v2/asks/"+approvalID+"/state", closeBody), http.StatusOK)
	if ask := readBlockAsk(t, rig.handler, question); ask.Author.ID != sourceID || ask.Question != edit["question"] {
		t.Fatalf("question after the pod's edit = %+v, want its own author %s", ask, sourceID)
	}
	if ask := readBlockAsk(t, rig.handler, approvalID); ask.Author.ID != sourceID || ask.Resolution == nil || ask.Resolution.Actor.ID != sourceID {
		t.Fatalf("approval request after the pod's retraction = %+v, want it retracted by its own session %s", ask, sourceID)
	}
}
