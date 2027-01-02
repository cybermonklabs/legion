//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAgentSocketKeepsRefusalEnvelopeBytes(t *testing.T) {
	t.Parallel()
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(served, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	request := func(version, call string, secret []byte, body string) []byte {
		return apitest.AgentSocketRequest(t, agentwire.Request{Version: version, Secret: secret, Call: call, Body: json.RawMessage(body)})
	}
	for _, row := range []struct {
		name, want string
		payload    []byte
	}{
		{"malformed_outer_json", `{"error":{"code":"BAD_REQUEST","message":"invalid agent frame"}}`, []byte(`{"version":`)},
		{"missing_secret", `{"error":{"code":"UNAUTHORIZED","message":"the request carries no secret of this server's agent"}}`, request("agent/v1", "hello", nil, `{}`)},
		{"wrong_secret", `{"error":{"code":"UNAUTHORIZED","message":"the request carries no secret of this server's agent"}}`, request("agent/v1", "hello", make([]byte, 32), `{}`)},
		{"unsupported_version", `{"error":{"code":"VERSION_UNSUPPORTED","message":"this server speaks agent/v1"}}`, request("agent/v0", "hello", client.Secret, `{}`)},
		{"unknown_call", `{"error":{"code":"BAD_REQUEST","message":"unknown agent call \"not-a-call\""}}`, request("agent/v1", "not-a-call", client.Secret, `{}`)},
		{"null_call_body", `{"error":{"code":"BAD_REQUEST","message":"invalid call body"}}`, request("agent/v1", "hello", client.Secret, `null`)},
		{"unknown_call_field", `{"error":{"code":"BAD_REQUEST","message":"invalid call body"}}`, request("agent/v1", "hello", client.Secret, `{"instance":"proof","extra":true}`)},
		{"invalid_hello", `{"error":{"code":"BAD_REQUEST","message":"a hello names its instance"}}`, request("agent/v1", "hello", client.Secret, `{}`)},
		{"oversized_call_request", `{"error":{"code":"TOO_LARGE","message":"request exceeds 4096 bytes"}}`, request("agent/v1", "hello", client.Secret, `{"instance":"`+strings.Repeat("x", 4096)+`"}`)},
		{"successful_hello", `{"body":{"freed":0}}`, request("agent/v1", "hello", client.Secret, `{"instance":"socket-byte-proof"}`)},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := apitest.AgentSocketExchange(t, client, func(conn net.Conn) error {
				return agentwire.WriteFrame(conn, row.payload, agentwire.MaxRequestLimit)
			})
			if string(got) != row.want {
				t.Fatalf("sent agent payload = %q, want %q", got, row.want)
			}
		})
	}
	t.Run("oversized_frame_header", func(t *testing.T) {
		got := apitest.AgentSocketExchange(t, client, func(conn net.Conn) error {
			_, err := conn.Write([]byte{0, 32, 0, 1})
			return err
		})
		const want = `{"error":{"code":"TOO_LARGE","message":"a frame of 2097153 bytes is past its limit of 2097152"}}`
		if string(got) != want {
			t.Fatalf("sent oversized-frame refusal = %q, want %q", got, want)
		}
	})
}

func TestAgentSocketPreservesGrantReasonBytes(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	id := apitest.StartCommandBarRun(t, w.Alice, "")
	client, request := testserver.E4Lease(t, w.Server, id)
	person := api.ServerDepsForTest(w.Server).Identity.(identity.CookieIdentity)
	if err := person.Sessions.RevokeSessions(t.Context(), apitest.CommandWitnessAlice); err != nil {
		t.Fatal(err)
	}
	request.Kind, request.Tool = agentwire.KindRoute, "dispatch_whoami"
	got := apitest.AgentSocketCall(t, client, agentwire.CallCall, request)
	const want = `{"error":{"code":"GRANT_ENDED","message":"SESSION_ENDED: the person this run acts for signed out","reason":"SESSION_ENDED"}}`
	if string(got) != want {
		t.Fatalf("sent ended-grant payload = %q, want %q", got, want)
	}
}

func TestAgentSocketReplacesOversizedAnswer(t *testing.T) {
	t.Parallel()
	mux, db, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	id := apitest.StartCommandBarRun(t, mux, "alice")
	client, call := testserver.E4Lease(t, served, id)
	request := agentwire.EndRequest{Run: id, LeaseToken: call.LeaseToken, State: agentwire.StateDone,
		Offers: []string{strings.Repeat("oversized-offer-", 300)}}
	got := apitest.AgentSocketCall(t, client, agentwire.CallEnd, request)
	const want = `{"error":{"code":"TOO_LARGE","message":"answer exceeds 4096 bytes"}}`
	if string(got) != want {
		t.Fatalf("sent oversized-answer fallback = %q, want %q", got, want)
	}
	var state, token string
	var unfinished bool
	if err := db.Pool.QueryRow(t.Context(), `select state, lease_token::text, finished_at is null from going_runs where id=$1`, id).
		Scan(&state, &token, &unfinished); err != nil || state != "working" || token != call.LeaseToken || !unfinished {
		t.Fatalf("refused end changed the run: state=%q same lease=%t unfinished=%t err=%v", state, token == call.LeaseToken, unfinished, err)
	}
	request.Offers = nil
	if err := client.End(t.Context(), request); err != nil {
		t.Fatalf("valid end after the oversized refusal: %v", err)
	}
}

const agentSocketCredentialMarker = "ghs_SOCKET00canary0123456789abcdef"
const agentSocketUpstreamText = "socket grant-reader upstream-only diagnostic: " + agentSocketCredentialMarker

type agentSocketGrantReadError struct{}

func (agentSocketGrantReadError) Error() string { return agentSocketUpstreamText }

type agentSocketFaultPeople struct {
	auth.PeopleStore
	failing atomic.Bool
	faults  atomic.Int32
}

func (p *agentSocketFaultPeople) Membership(ctx context.Context, login string) (auth.PersonMembership, bool, error) {
	if p.failing.Load() {
		p.faults.Add(1)
		return auth.PersonMembership{}, false, agentSocketGrantReadError{}
	}
	return p.PeopleStore.Membership(ctx, login)
}

func TestAnAgentThatLeavesDuringACallWritesNoErrorLine(t *testing.T) {
	t.Parallel()
	logged := new(logtest.Buffer)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Logger: slog.New(slog.NewTextHandler(logged, nil))})
	id := apitest.StartCommandBarRun(t, handler, "alice")
	t.Run("the call", func(t *testing.T) {
		client, request := testserver.E4Lease(t, served, id)
		request.Kind, request.Tool = agentwire.KindRoute, "dispatch_whoami"
		apitest.HoldLock(t, database, "lock table going_runs in access exclusive mode")
		agent, leave := context.WithCancel(t.Context())
		defer leave()
		ended := make(chan error, 1)
		go func() {
			_, err := client.Call(agent, request)
			ended <- err
		}()
		apitest.AwaitLockWaiters(t, database, 1)
		leave()
		if err := testwait.Receive(t, "the call whose agent left", ended); err == nil {
			t.Error("the call whose agent left answered")
		}
		testwait.Eventually(t, "the server to end the statement of the agent that left", func() bool { return apitest.LockWaiters(t, database) == 0 })
	})
	if lines := logged.Lines("dispatch: agent request failed"); lines != "" {
		t.Errorf("the call whose agent left wrote: %s", lines)
	}
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestAgentSocketGenericFailureKeepsUpstreamTextOutOfFrameAndLog(t *testing.T) {
	logged := new(logtest.Buffer)
	logtest.SetDefault(t, slog.NewTextHandler(logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
	db := storetest.Open(t)
	people := peoplestore.NewPgPeopleStore(db.Pool, apitest.TestSigningKey, nil)
	faulty := &agentSocketFaultPeople{PeopleStore: people}
	sessions := peoplestore.NewPgSessionStore(db.Pool)
	mux, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: db,
		Logger: slog.New(slog.NewTextHandler(logged, nil)),
		Identity: identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: sessions,
			Membership: &identity.Membership{People: faulty}},
	})
	if err := people.SignIn(t.Context(), apitest.CommandWitnessAlice, "fixture-refresh-token", "Alice"); err != nil {
		t.Fatal(err)
	}
	generation, err := sessions.EnsureSession(t.Context(), apitest.CommandWitnessAlice)
	if err != nil {
		t.Fatal(err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(apitest.CommandWitnessAlice, generation, apitest.TestSigningKey, false))
	if err != nil {
		t.Fatal(err)
	}
	asAlice := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.AddCookie(cookie)
		mux.ServeHTTP(w, r.WithContext(t.Context()))
	})
	id := apitest.StartCommandBarRun(t, asAlice, "")
	client, request := testserver.E4Lease(t, served, id)
	request.Kind, request.Tool = agentwire.KindRoute, "dispatch_whoami"
	if answer, err := client.Call(t.Context(), request); err != nil || answer.Status != http.StatusOK {
		t.Fatalf("healthy grant-reader control = %d %s, %v", answer.Status, answer.Body, err)
	}
	faulty.failing.Store(true)
	got := apitest.AgentSocketCall(t, client, agentwire.CallCall, request)
	const want = `{"error":{"code":"CALL_FAILED","message":"the server could not complete the agent request"}}`
	if string(got) != want {
		t.Errorf("sent generic refusal = %q, want %q", got, want)
	}
	if faulty.faults.Load() != 1 {
		t.Errorf("grant reader returned %d planted faults, want one", faulty.faults.Load())
	}
	logs := logged.String()
	if strings.Contains(logs, agentSocketCredentialMarker) || strings.Contains(logs, "socket grant-reader upstream-only diagnostic") ||
		strings.Contains(string(got), agentSocketCredentialMarker) {
		t.Errorf("generic refusal copied upstream text: payload=%q logs=%s", got, logs)
	}
	failureLogs := logged.Lines("dispatch: agent request failed")
	for _, field := range []string{"error_types=", "going_test.agentSocketGrantReadError", "site=", "code=CALL_FAILED", "operation=call"} {
		if !strings.Contains(failureLogs, field) {
			t.Errorf("generic failure log lacks %q: %s", field, failureLogs)
		}
	}
	faulty.failing.Store(false)
	if answer, err := client.Call(t.Context(), request); err != nil || answer.Status != http.StatusOK {
		t.Fatalf("recovered grant reader on the same lease = %d %s, %v", answer.Status, answer.Body, err)
	}
	var state, token string
	var steps int
	if err := db.Pool.QueryRow(t.Context(), `select state, lease_token::text,
		(select count(*) from going_run_steps where run_id=r.id) from going_runs r where id=$1`, id).
		Scan(&state, &token, &steps); err != nil || state != "working" || token != request.LeaseToken || steps != 0 {
		t.Fatalf("generic failure changed run authority or saved work: state=%q same lease=%t steps=%d err=%v", state, token == request.LeaseToken, steps, err)
	}
	t.Run("unread_saved_result", func(t *testing.T) {
		read, err := client.Call(t.Context(), agentwire.CallRequest{Run: id, LeaseToken: request.LeaseToken,
			Kind: agentwire.KindRoute, Tool: "dispatch_priorities"})
		if err != nil || read.Status != http.StatusOK || read.Cut {
			t.Fatalf("read priorities for the saved-result control = %d %s, %v", read.Status, read.Body, err)
		}
		body := apitest.CommandJSON(t, map[string]any{
			"call":   map[string]string{"tool": "dispatch_priorities"},
			"result": "step 1, call 1: status 200\n" + string(read.Body),
		})
		if _, err := client.Step(t.Context(), agentwire.StepRequest{Run: id, LeaseToken: request.LeaseToken,
			Step: 1, Kind: agentwire.StepTool, Body: body}); err != nil {
			t.Fatalf("save the actual priorities read: %v", err)
		}
		block := agentwire.CallRequest{Run: id, LeaseToken: request.LeaseToken, Kind: agentwire.KindBlock,
			Block: json.RawMessage(`{"kind":"metric","title":"Priorities","steps":[{"step":1,"call":1,"rows":"items"}],"chain":[{"op":"count"}],"field":"count"}`)}
		if drawn, err := client.Call(t.Context(), block); err != nil || drawn.Status != http.StatusOK || drawn.Cut {
			t.Fatalf("healthy saved-result block = %d %s, %v", drawn.Status, drawn.Body, err)
		}
		corrupt := apitest.CommandJSON(t, map[string]any{
			"call":   map[string]string{"tool": "dispatch_priorities"},
			"result": map[string]string{"credential": agentSocketCredentialMarker, "diagnostic": agentSocketUpstreamText},
		})
		var planted string
		err = db.Pool.QueryRow(t.Context(), `update going_run_steps set body=$2::jsonb
			where run_id=$1 and step=1 and kind='tool' returning body->'result'->>'credential'`, id, corrupt).Scan(&planted)
		if err != nil || planted != agentSocketCredentialMarker {
			t.Fatalf("corrupt the saved result encoding: marker matches=%t err=%v", planted == agentSocketCredentialMarker, err)
		}
		got := apitest.AgentSocketCall(t, client, agentwire.CallCall, block)
		const want = `{"error":{"code":"BLOCK_REFUSED","message":"going: step 1 holds no answer a chain reads: the saved tool result could not be decoded"}}`
		if string(got) != want {
			t.Errorf("sent unread saved-result refusal = %q, want %q", got, want)
		}
		logs := logged.String()
		if strings.Contains(logs, agentSocketCredentialMarker) || strings.Contains(logs, "socket grant-reader upstream-only diagnostic") ||
			strings.Contains(string(got), agentSocketCredentialMarker) {
			t.Errorf("unread saved-result refusal copied stored upstream text: payload=%q logs=%s", got, logs)
		}
		decodeLogs := logged.Lines("dispatch: decode a saved agent tool result")
		for _, field := range []string{"error_types=", "*json.UnmarshalTypeError", "site=", "run=" + id, "step=1"} {
			if !strings.Contains(decodeLogs, field) {
				t.Errorf("saved-result decoder log lacks %q: %s", field, decodeLogs)
			}
		}
		var unchanged bool
		if err := db.Pool.QueryRow(t.Context(), `select body=$2::jsonb and whole is null
			from going_run_steps where run_id=$1 and step=1`, id, corrupt).Scan(&unchanged); err != nil || !unchanged {
			t.Fatalf("refused block rewrote the saved result: unchanged=%t err=%v", unchanged, err)
		}
	})
}
