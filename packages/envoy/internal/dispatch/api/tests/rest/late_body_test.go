//go:build testhooks

package rest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testwait"
)

const revokedWithin = 10 * time.Second

type lateBody struct {
	head, tail *bytes.Reader
	meanwhile  func()
	fails      error
}

func (b *lateBody) Close() error { return nil }

func (b *lateBody) Read(p []byte) (int, error) {
	if b.head.Len() > 0 {
		return b.head.Read(p)
	}
	if meanwhile := b.meanwhile; meanwhile != nil {
		b.meanwhile = nil
		meanwhile()
	}
	n, err := b.tail.Read(p)
	if b.fails != nil && b.tail.Len() == 0 {
		err = b.fails
	}
	return n, err
}

func endLate(t *testing.T, request *http.Request, tail int, meanwhile func()) *http.Request {
	t.Helper()
	sent, err := io.ReadAll(request.Body)
	if err != nil || len(sent) < tail {
		t.Fatalf("read the %d bytes to send, %d of them late: %v", len(sent), tail, err)
	}
	at := len(sent) - tail
	request.Body = &lateBody{head: bytes.NewReader(sent[:at]), tail: bytes.NewReader(sent[at:]), meanwhile: meanwhile}
	return request
}

func servedBy(handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func requireAnsweredAsANewRequest(t *testing.T, late, next *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if late.Code != status || apitest.ResponseCode(t, late) != code {
		t.Errorf("the write whose body ended late was answered %d %s, want %d %s", late.Code, late.Body, status, code)
	}
	if next.Code != late.Code || next.Body.String() != late.Body.String() || !maps.EqualFunc(next.Header(), late.Header(), func(a, b []string) bool { return strings.Join(a, "\n") == strings.Join(b, "\n") }) {
		t.Errorf("the write whose body ended late was answered\n%d %v %s\nwant what the credential's next request is\n%d %v %s",
			late.Code, late.Header(), late.Body, next.Code, next.Header(), next.Body)
	}
}

// A write whose body ends after its credential did is refused as that credential's next request is,
// and writes nothing, whichever credential it is, whatever ended it, and wherever in the body the
// late bytes fall. Each credential ends on another server process, whose end reaches this one's
// identity cache by its entries' age alone, and the body ends revokedWithin later. The same write
// under the same credential, as late but not ended, is written.
//
// Controls: a body that asks nothing writes every row's write; one that asks at its end alone
// writes the uploads, whose last boundary precedes it; one that asks only where a read brought no
// error or the body's end writes the upload whose last bytes come with another error; and a drain
// that leaves the answer as the body's reader made it answers 400 INVALID_JSON.
func TestAWriteWhoseBodyEndsAfterItsCredentialIsRefusedAsANewRequest(t *testing.T) {
	t.Parallel()
	pair := testserver.NewCheckPair(t, 0)
	pair.CreateSpec(t)
	type credential struct {
		header http.Header
		end    func(t *testing.T)
	}
	signIn := func(t *testing.T) credential {
		t.Helper()
		pair.Cookie = apitest.SeedCheckCookie(t, pair.Database)
		return credential{header: pair.Cookie, end: pair.A.SignOut}
	}
	revokedToken := func(t *testing.T) credential {
		t.Helper()
		pair.Cookie = apitest.SeedCheckCookie(t, pair.Database)
		id, secret := pair.Mint(t, map[string]any{"name": "revoked"})
		return credential{header: apitest.WithBearer(secret), end: func(t *testing.T) {
			t.Helper()
			if revoked := pair.A.Serve(t, http.MethodDelete, "/api/v1/me/agent-tokens/"+id, nil, pair.Cookie); revoked.Code != http.StatusNoContent {
				t.Fatalf("revoke the token on A: %d %s", revoked.Code, revoked.Body)
			}
		}}
	}
	expiredToken := func(t *testing.T) credential {
		t.Helper()
		pair.Cookie = apitest.SeedCheckCookie(t, pair.Database)
		id, secret := pair.Mint(t, map[string]any{"name": "expired"})
		return credential{header: apitest.WithBearer(secret), end: func(t *testing.T) {
			t.Helper()
			if _, err := pair.Database.Pool.Exec(t.Context(), `update agent_tokens set expires_at = created_at + interval '1 microsecond' where id = $1`, id); err != nil {
				t.Fatalf("let the token expire: %v", err)
			}
		}}
	}

	const comments, tokens, files = `select count(*) from comments`, `select count(*) from agent_tokens`, `select count(*) from artifact_versions`
	actor := map[string]string{"kind": "session", "id": "session-writing-late"}
	encoded := func(body any) func(*testing.T) (string, []byte) {
		return func(t *testing.T) (string, []byte) {
			t.Helper()
			sent, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			return "application/json", sent
		}
	}
	comment := encoded(map[string]any{"body": "Sent late.", "actor": actor})
	ownComment := encoded(map[string]any{"body": "Sent late."})
	mint := encoded(map[string]any{"name": "made late"})
	upload := func(t *testing.T) (string, []byte) {
		t.Helper()
		named, err := json.Marshal(actor)
		if err != nil {
			t.Fatal(err)
		}
		body, contentType, err := apitest.MultipartUpload(map[string]string{"name": "Sent late", "actor": string(named)}, "late.txt", "text/plain", bytes.Repeat([]byte("late "), 200))
		if err != nil {
			t.Fatal(err)
		}
		return contentType, body.Bytes()
	}

	for _, row := range []struct {
		name    string
		as      func(*testing.T) credential
		path    string
		body    func(*testing.T) (string, []byte)
		trailer string
		tail    int
		fails   error
		written string
		code    string
	}{
		{name: "a token's create after a sign-out", as: signIn, path: "/me/agent-tokens", body: mint, tail: 1, written: tokens, code: "NO_IDENTITY"},
		{name: "a comment whose one byte after the JSON is late", as: signIn, path: "/issues/TEST-1/comments", body: ownComment, trailer: "\n", tail: 1, written: comments, code: "NO_IDENTITY"},
		{name: "a comment after its token's revoke", as: revokedToken, path: "/issues/TEST-1/comments", body: comment, tail: 1, written: comments, code: "TOKEN_REVOKED"},
		{name: "a comment after its token's expiry", as: expiredToken, path: "/issues/TEST-1/comments", body: comment, tail: 1, written: comments, code: "TOKEN_EXPIRED"},
		{name: "an upload after its token's revoke", as: revokedToken, path: "/issues/TEST-1/artifacts", body: upload, tail: 600, written: files, code: "TOKEN_REVOKED"},
		{name: "an upload whose last chunk is malformed", as: revokedToken, path: "/issues/TEST-1/artifacts", body: upload, tail: 600, fails: errors.New("malformed chunked encoding"), written: files, code: "TOKEN_REVOKED"},
	} {
		for _, version := range []string{"/api/v1", "/api/v2"} {
			t.Run(row.name+" on "+version, func(t *testing.T) {
				contentType, sent := row.body(t)
				caller := row.as(t)
				write := func() *http.Request {
					request := httptest.NewRequest(http.MethodPost, version+row.path, io.MultiReader(bytes.NewReader(sent), strings.NewReader(row.trailer)))
					request.Header = caller.header.Clone()
					request.Header.Set("Content-Type", contentType)
					return request
				}
				lateWrite := func(meanwhile func()) *http.Request {
					request := endLate(t, write(), row.tail, meanwhile)
					request.Body.(*lateBody).fails = row.fails
					return request
				}
				before := apitest.CountRows(t, pair.Database, row.written)
				live := servedBy(pair.B.Handler, lateWrite(func() { pair.B.Clock.Advance(revokedWithin) }))
				if live.Code != http.StatusCreated || apitest.CountRows(t, pair.Database, row.written) != before+1 {
					t.Fatalf("the write as late, its credential live: %d %s, want 201 and one more row", live.Code, live.Body)
				}

				late := servedBy(pair.B.Handler, lateWrite(func() {
					caller.end(t)
					pair.B.Clock.Advance(revokedWithin)
				}))
				if rows := apitest.CountRows(t, pair.Database, row.written); rows != before+1 {
					t.Errorf("the write whose credential ended before its body did wrote %d rows, want none", rows-before-1)
				}
				requireAnsweredAsANewRequest(t, late, servedBy(pair.B.Handler, write()), http.StatusUnauthorized, row.code)
			})
		}
	}
}

// A keyed write whose body ends after its sign-in did claims no key, and a repeat of a finished one
// is not given the answer that its key holds. The key of the refused write is free for the person's
// next sign-in.
//
// Control: the keyed layer's own answer, 400 REQUEST_BODY_UNREADABLE, is what a drain that keeps no
// refusal sends.
func TestAKeyedWriteWhoseBodyEndsAfterItsSignInClaimsNoKey(t *testing.T) {
	t.Parallel()
	pair := testserver.NewCheckPair(t, 0)
	pair.CreateSpec(t)
	const keys = `select count(*) from request_keys`
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			write := func(key string) *http.Request {
				request := httptest.NewRequest(http.MethodPost, "/api/"+version+"/issues/TEST-1/comments", strings.NewReader(`{"body":"Sent under `+key+`."}`))
				request.Header = pair.Cookie.Clone()
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				return request
			}
			finished, refused := "finished-"+version, "refused-"+version
			pair.Cookie = apitest.SeedCheckCookie(t, pair.Database)
			if first := servedBy(pair.B.Handler, write(finished)); first.Code != http.StatusCreated {
				t.Fatalf("the keyed write: %d %s, want 201", first.Code, first.Body)
			}
			before := apitest.CountRows(t, pair.Database, keys)
			for _, key := range []string{finished, refused} {
				pair.Cookie = apitest.SeedCheckCookie(t, pair.Database)
				late := servedBy(pair.B.Handler, endLate(t, write(key), 1, func() {
					pair.A.SignOut(t)
					pair.B.Clock.Advance(revokedWithin)
				}))
				if late.Code != http.StatusUnauthorized || apitest.ResponseCode(t, late) != "NO_IDENTITY" {
					t.Errorf("the write under %q whose body ended after its sign-in: %d %s, want 401 NO_IDENTITY", key, late.Code, late.Body)
				}
			}
			if claimed := apitest.CountRows(t, pair.Database, keys); claimed != before {
				t.Errorf("the refused writes left %d keys claimed, want none", claimed-before)
			}
			pair.Cookie = apitest.SeedCheckCookie(t, pair.Database)
			if again := servedBy(pair.B.Handler, write(refused)); again.Code != http.StatusCreated {
				t.Errorf("the refused write sent again under its key and a new sign-in: %d %s, want 201", again.Code, again.Body)
			}
		})
	}
}

// A write whose body ends after its credential did logs no body that could not be read: its answer is
// the credential's refusal, and the client sent the whole body. That holds with a request key and
// without one, on a route that reads its body itself, and for a sign-in's end and a token's revoke. A
// body whose read fails under a live credential is logged.
//
// Control: a drain that returns the bare refusal as the read's error logs a line for each ended row.
//
//nolint:paralleltest // it swaps the default logger (CaptureDebugLog).
func TestAWriteWhoseBodyEndsAfterItsCredentialLogsNoUnreadableBody(t *testing.T) {
	pair := testserver.NewCheckPair(t, 0)
	pair.CreateSpec(t)
	logged := apitest.CaptureDebugLog(t)
	const comments, daemon = "/api/v2/issues/TEST-1/comments", "/api/v2/projects/TEST/legion/daemon"
	for _, row := range []struct {
		name, method, path, body string
		key                      string
		token                    bool
		fails                    error
		status                   int
		code                     string
		logs                     int
	}{
		{name: "a keyed write after a sign-out", method: http.MethodPost, path: comments, body: `{"body":"Sent late."}`, key: "ended", status: http.StatusUnauthorized, code: "NO_IDENTITY"},
		{name: "an unkeyed write after a sign-out", method: http.MethodPost, path: comments, body: `{"body":"Sent late."}`, status: http.StatusUnauthorized, code: "NO_IDENTITY"},
		{name: "an unkeyed write after its token's revoke", method: http.MethodPost, path: comments, token: true,
			body: `{"body":"Sent late.","actor":{"kind":"session","id":"session-writing-late"}}`, status: http.StatusUnauthorized, code: "TOKEN_REVOKED"},
		{name: "a setting's delete after a sign-out", method: http.MethodDelete, path: daemon, body: "legacy", status: http.StatusUnauthorized, code: "NO_IDENTITY"},
		{name: "an unkeyed write whose read fails under a live sign-in", method: http.MethodPost, path: comments, body: `{"body":"Sent late."}`,
			fails: errors.New("connection reset by peer"), status: http.StatusBadRequest, code: "REQUEST_BODY_UNREADABLE", logs: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			pair.Cookie = apitest.SeedCheckCookie(t, pair.Database)
			end := func() { pair.A.SignOut(t) }
			request := httptest.NewRequest(row.method, row.path, strings.NewReader(row.body))
			request.Header = pair.Cookie.Clone()
			if row.token {
				id, secret := pair.Mint(t, map[string]any{"name": "revoked"})
				request.Header = apitest.WithBearer(secret)
				end = func() {
					if revoked := pair.A.Serve(t, http.MethodDelete, "/api/v1/me/agent-tokens/"+id, nil, pair.Cookie); revoked.Code != http.StatusNoContent {
						t.Fatalf("revoke the token on A: %d %s", revoked.Code, revoked.Body)
					}
				}
			}
			request.Header.Set("Content-Type", "application/json")
			if row.key != "" {
				request.Header.Set(contracts.IdempotencyKeyHeader, row.key)
			}
			if row.method == http.MethodDelete {
				request.ContentLength = -1
			}
			late := endLate(t, request, 1, func() {
				if row.fails == nil {
					end()
					pair.B.Clock.Advance(revokedWithin)
				}
			})
			late.Body.(*lateBody).fails = row.fails
			before := strings.Count(logged.String(), unreadableBodyLine)
			answer := servedBy(pair.B.Handler, late)
			if answer.Code != row.status || apitest.ResponseCode(t, answer) != row.code {
				t.Fatalf("answered %d %s, want %d %s", answer.Code, answer.Body, row.status, row.code)
			}
			if lines := strings.Count(logged.String(), unreadableBodyLine) - before; lines != row.logs {
				t.Errorf("the log gained %d lines of a body that could not be read, want %d:\n%s", lines, row.logs, logged)
			}
		})
	}
}

const unreadableBodyLine = `msg="dispatch: a request body could not be read"`

// The delete of a Legion setting ignores the body an old daemon sends, but not a body that it could
// not read: one whose end came after the caller's sign-in had ended leaves the setting.
//
// Control: the delete that takes a failed read for an old daemon's body answers 401 and deletes.
func TestALegionSettingsDeleteWhoseBodyEndsAfterItsSignInDeletesNothing(t *testing.T) {
	t.Parallel()
	pair := testserver.NewCheckPair(t, 0)
	pair.CreateSpec(t)
	const settings = `select count(*) from legion_settings`
	for _, version := range []string{"/api/v1", "/api/v2"} {
		t.Run(version, func(t *testing.T) {
			pair.Cookie = apitest.SeedCheckCookie(t, pair.Database)
			path := version + "/projects/TEST/legion/daemon"
			if set := pair.B.Serve(t, http.MethodPut, path, map[string]string{"state_url": "https://daemon.internal.example"}, pair.Cookie); set.Code != http.StatusOK {
				t.Fatalf("set the daemon: %d %s", set.Code, set.Body)
			}
			request := httptest.NewRequest(http.MethodDelete, path, strings.NewReader("legacy"))
			request.Header = pair.Cookie.Clone()
			request.ContentLength = -1
			late := servedBy(pair.B.Handler, endLate(t, request, len("legacy"), func() {
				pair.A.SignOut(t)
				pair.B.Clock.Advance(revokedWithin)
			}))
			if late.Code != http.StatusUnauthorized || apitest.ResponseCode(t, late) != "NO_IDENTITY" {
				t.Errorf("the delete whose body ended after its sign-in: %d %s, want 401 NO_IDENTITY", late.Code, late.Body)
			}
			if kept := apitest.CountRows(t, pair.Database, settings); kept != 1 {
				t.Errorf("%d settings after the refused delete, want the one", kept)
			}
		})
	}
}

// A broker token's write whose body ends late asks the broker again, without the proof it has spent
// and for as long as a new request would wait: a token no longer live is refused, and so is that of
// a pod its session has left; a broker that does not answer is an outage and no revocation; and a
// live token's write is written although the broker takes twice a socket check's bound to answer.
//
// The question is asked once more after the read of the session's move, which can outlast the
// broker's answer. That row's last byte comes with the body's end, as a body of a stated length
// gives it: a read of the end alone would ask again.
//
// Controls: the sockets' check in the question's place answers the slow broker's write 500,
// VerifyHeld there answers it 401, its proof used already, and a question that drops whom the
// broker names writes the moved session's comment. One that asks no more after the read of the move
// writes the comment whose token was revoked during it.
func TestABrokerTokensWriteWhoseBodyEndsLateAsksTheBrokerAgain(t *testing.T) {
	t.Parallel()
	const token = "a-token-writing-late"
	const sandbox, movedTo = "019a0000-1234-7000-8000-000000000003", "019a0000-1234-7000-8000-000000000004"
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, row := range []struct {
			name   string
			upload bool
			late   func(t *testing.T, rig *testserver.BrokerTokenRig, transport *lateBroker)
			moving func(rig *testserver.BrokerTokenRig, fake *clocktest.Fake)
			status int
			code   string
		}{
			{name: "a comment after the revoke", late: func(_ *testing.T, rig *testserver.BrokerTokenRig, _ *lateBroker) {
				rig.Broker.Says(token, ciphertoken.Introspection{Active: false})
			}, status: http.StatusUnauthorized, code: "BROKER_TOKEN_NOT_ACTIVE"},
			{name: "an upload after the revoke", upload: true, late: func(_ *testing.T, rig *testserver.BrokerTokenRig, _ *lateBroker) {
				rig.Broker.Says(token, ciphertoken.Introspection{Active: false})
			}, status: http.StatusUnauthorized, code: "BROKER_TOKEN_NOT_ACTIVE"},
			{name: "a comment after its session moved to another Sandbox", late: func(t *testing.T, rig *testserver.BrokerTokenRig, _ *lateBroker) {
				apitest.SeedExec(t, rig.Database, "the session's move", `
					insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at, consumed_at, generation)
					values ($1, $2, 'box', $3, now(), now(), now())`, apitest.BrokerTestSession, apitest.BrokerTestPerson, movedTo)
			}, status: http.StatusUnauthorized, code: "BROKER_TOKEN_NOT_A_SESSION"},
			{name: "a comment whose token is revoked during the read of its session's move", moving: func(rig *testserver.BrokerTokenRig, fake *clocktest.Fake) {
				rig.Broker.Says(token, ciphertoken.Introspection{Active: false})
				fake.Advance(revokedWithin)
			}, status: http.StatusUnauthorized, code: "BROKER_TOKEN_NOT_ACTIVE"},
			{name: "a comment while the broker is down", late: func(_ *testing.T, _ *testserver.BrokerTokenRig, transport *lateBroker) { transport.down = true }, status: http.StatusServiceUnavailable, code: "BROKER_UNAVAILABLE"},
			{name: "an upload while the broker is slow", upload: true, late: func(_ *testing.T, _ *testserver.BrokerTokenRig, transport *lateBroker) {
				transport.takes = 2 * api.DefaultCredentialCheckForTest
			}, status: http.StatusCreated},
		} {
			t.Run(row.name+" on "+version, func(t *testing.T) {
				t.Parallel()
				fake := clocktest.New(time.Now())
				transport := &lateBroker{clock: fake}
				moves := apitest.NewHeldStatement(t, sessionMoveRead)
				moves.When = func(context.Context, *pgx.Conn) bool { return false }
				rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Clock: fake, Tracer: moves}, func(options *ciphertoken.Options) {
					options.Now, options.HTTP = fake.Now, &http.Client{Transport: transport}
				})
				caller := testserver.NewBrokerCaller(t)
				pod := apitest.PersonScopedTokenAnswer(caller.Jkt)
				pod.PersonPod, pod.SandboxUID = true, sandbox
				rig.Broker.Says(token, pod)
				issue := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Late").Issue
				write := func() *http.Request {
					return caller.Presenting(t, http.MethodPost, version+"/issues/"+issue+"/comments", token, map[string]any{"body": "Sent late."})
				}
				tail, written := 1, `select count(*) from comments`
				if row.upload {
					write = func() *http.Request {
						return caller.PresentingUpload(t, version+"/issues/"+issue+"/artifacts", token, "late.txt", "text/plain", bytes.Repeat([]byte("late "), 200))
					}
					tail, written = 600, `select count(*) from artifacts`
				}
				before := apitest.CountRows(t, rig.Database, written)

				request := endLate(t, write(), tail, func() {
					if row.late != nil {
						row.late(t, rig, transport)
					}
					if row.moving != nil {
						moves.When = func(context.Context, *pgx.Conn) bool { row.moving(rig, fake); return false }
					}
					fake.Advance(revokedWithin)
				})
				if row.moving != nil {
					request.Body.(*lateBody).fails = io.EOF
				}
				late := rig.Serve(request)
				rows := apitest.CountRows(t, rig.Database, written) - before
				if row.status == http.StatusCreated {
					if late.Code != http.StatusCreated || rows != 1 {
						t.Fatalf("the live token's write: %d %s and %d rows, want 201 and one", late.Code, late.Body, rows)
					}
					return
				}
				if rows != 0 {
					t.Errorf("the refused write wrote %d rows, want none", rows)
				}
				requireAnsweredAsANewRequest(t, late, rig.Serve(write()), row.status, row.code)
			})
		}
	}
}

const sessionMoveRead = "select sandbox_uid::text, person, generation, generation_submicro from session_moves"

type partedBody struct {
	rest   []byte
	parts  int
	before func()
}

func (b *partedBody) Read(p []byte) (int, error) {
	if len(b.rest) == 0 {
		return 0, io.EOF
	}
	b.before()
	n := copy(p, b.rest[:(len(b.rest)+b.parts-1)/b.parts])
	b.rest, b.parts = b.rest[n:], b.parts-1
	return n, nil
}

func (b *partedBody) Close() error { return nil }

// A write's caller is judged again once a second while its body comes, however many reads bring it,
// and never again in a body that comes at once. Each time is one read of a pod's session's move, the
// statement that a new request of the pod's token sends too.
//
// Controls: a body that asks at every read sends one for each part, prompt or not; and one that
// measures the second from the request alone sends one for each part after the first second.
func TestAWritesCallerIsJudgedAgainOnceASecond(t *testing.T) {
	t.Parallel()
	const token, parts = "a-pods-token", 35
	fake := clocktest.New(time.Now())
	moves := apitest.NewHeldStatement(t, sessionMoveRead)
	var read atomic.Int64
	moves.When = func(context.Context, *pgx.Conn) bool { read.Add(1); return false }
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Clock: fake, Tracer: moves}, func(options *ciphertoken.Options) { options.Now = fake.Now })
	caller := testserver.NewBrokerCaller(t)
	pod := apitest.PersonScopedTokenAnswer(caller.Jkt)
	pod.PersonPod, pod.SandboxUID = true, "019a0000-1234-7000-8000-000000000003"
	rig.Broker.Says(token, pod)
	issue := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Late").Issue
	for _, row := range []struct {
		name  string
		every time.Duration
		want  int64
	}{
		{"whose parts come at once", 0, 1},
		{"whose parts come over three seconds and a half", 100 * time.Millisecond, 4},
	} {
		t.Run("an upload "+row.name, func(t *testing.T) {
			request := caller.PresentingUpload(t, "/api/v2/issues/"+issue+"/artifacts", token, "late.txt", "text/plain", bytes.Repeat([]byte("late "), 200))
			sent, err := io.ReadAll(request.Body)
			if err != nil {
				t.Fatal(err)
			}
			request.Body = &partedBody{rest: sent, parts: parts, before: func() { fake.Advance(row.every) }}
			before := read.Load()
			if stored := rig.Serve(request); stored.Code != http.StatusCreated {
				t.Fatalf("the upload: %d %s, want 201", stored.Code, stored.Body)
			}
			if got := read.Load() - before; got != row.want {
				t.Errorf("the session's move was read %d times in %d parts of the body, want %d", got, parts, row.want)
			}
		})
	}
}

// A write that names its session in ?session= is charged to that session when its body ends late too,
// though the server resolves the request's token again meanwhile: the access line and the charge of the
// request's database time both name the session.
//
// Control: a second question that does not note the session again charges the token.
//
//nolint:paralleltest // it swaps the default logger (CaptureLog).
func TestAWriteWhoseBodyEndsLateIsChargedToTheSessionItNames(t *testing.T) {
	const named = "session-the-request-names"
	for _, row := range []struct {
		name string
		late time.Duration
	}{
		{"comes at once", 0},
		{"ends two seconds late", 2 * time.Second},
	} {
		t.Run("a thread's read mark whose body "+row.name, func(t *testing.T) {
			logged := apitest.CaptureLog(t)
			start := time.Date(2026, time.December, 2, 10, 0, 0, 0, time.UTC)
			fake, registry := clocktest.New(start), metrics.New()
			shares, charged := apitest.NewObservedShares(registry, fake)
			handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				Store: apitest.FlooredStore(t), Clock: fake, Metrics: registry, Shares: shares,
			})
			token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
			request := httptest.NewRequest(http.MethodPut, "/api/v1/me/threads/019a0000-1234-7000-8000-000000000004/read?session="+named,
				strings.NewReader(`{"read_through":"`+start.Format(time.RFC3339)+`"}`))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer "+token.Token)
			before := len(apitest.AccessLines(t, logged))
			apitest.MeasureCharges(handler, logged, charged, "session", http.StatusNoContent).
				Send(t, endLate(t, request, 1, func() { fake.Advance(row.late) }), named)
			apitest.Carries(t, apitest.OneAccessLogLine(t, logged, before), `caller_kind=session`, `caller=`+named)
		})
	}
}

type lapsingVerifier struct {
	core.ServiceTokenVerifier
	lapsed atomic.Pointer[string]
}

func (v *lapsingVerifier) VerifyClaims(ctx context.Context, raw string, into ...any) (string, oidc.Claims, error) {
	if expired := v.lapsed.Load(); expired != nil {
		raw = *expired
	}
	return v.ServiceTokenVerifier.VerifyClaims(ctx, raw, into...)
}

// A service account's write whose body ends after its token expired is refused as a new request of
// that token is, and one as late under a token still valid is written. Its caller is decided outside
// the layer that reads the body (decideServiceToken), so the request that the late question judges
// carries the first answer.
//
// Control: a question answered by the caller the request carries writes the late assignment.
func TestAServiceAccountsWriteWhoseBodyEndsAfterItsTokenIsRefused(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	issuer := apitest.NewServiceTokenIssuer(t)
	verifier := &lapsingVerifier{ServiceTokenVerifier: issuer.Verifier(t)}
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Clock: fake, Oidc: verifier, SessionMoveConsumers: []core.ServiceSubject{{Subject: apitest.SessionMoveWatch}}})
	apitest.SeedExec(t, rig.Database, "the session's reservation", `
		insert into session_moves (session_id, person, source_machine, sandbox_uid, expires_at)
		values ($1, 'alice', 'box', '019a0000-1234-7000-8000-000000000003', now() + interval '1 hour')`, apitest.BrokerTestSession)
	token := issuer.MintAs(t, apitest.SessionMoveWatch)
	claims := issuer.Claims(apitest.SessionMoveWatch, apitest.ServiceTokenAudience)
	claims["exp"] = time.Now().Add(-time.Hour).Unix()
	expired := issuer.Mint(t, issuer.Signing, claims)
	assign := func(sandbox, generation string) *http.Request {
		request := httptest.NewRequest(http.MethodPost, "/api/v2/session-moves/assign",
			strings.NewReader(`{"session_id":"`+apitest.BrokerTestSession+`","sandbox_uid":"`+sandbox+`","person":"alice","generation":"`+generation+`"}`))
		request.Header = apitest.WithBearer(token)
		request.Header.Set("Content-Type", "application/json")
		return request
	}
	const assigned = `select count(*) from session_moves where sandbox_uid = $1::uuid and consumed_at is not null`
	const first, second = "019a0000-1234-7000-8000-000000000004", "019a0000-1234-7000-8000-000000000005"

	live := rig.Serve(endLate(t, assign(first, "2026-12-21T14:25:00Z"), 1, func() { fake.Advance(revokedWithin) }))
	if live.Code != http.StatusOK || apitest.CountRows(t, rig.Database, assigned, first) != 1 {
		t.Fatalf("the assignment as late, its token valid: %d %s, want 200 and its row", live.Code, live.Body)
	}
	late := rig.Serve(endLate(t, assign(second, "2026-12-21T14:26:00Z"), 1, func() {
		verifier.lapsed.Store(&expired)
		fake.Advance(revokedWithin)
	}))
	if apitest.CountRows(t, rig.Database, assigned, second) != 0 {
		t.Error("the assignment whose token expired before its body ended was written")
	}
	requireAnsweredAsANewRequest(t, late, rig.Serve(assign(second, "2026-12-21T14:26:00Z")), http.StatusUnauthorized, "OIDC_TOKEN_INVALID")
}

type lateBroker struct {
	clock *clocktest.Fake
	takes time.Duration
	down  bool
}

func (l *lateBroker) RoundTrip(r *http.Request) (*http.Response, error) {
	if l.down {
		return nil, errors.New("the broker is down")
	}
	if l.takes > 0 {
		l.clock.Advance(l.takes)
	}
	return http.DefaultTransport.RoundTrip(r)
}

// The second question of a write whose body ends late is in the request's one observation, and the
// wait for the client's body is not.
//
// Control: a broker's second answer awaited with no span is observed under the time it took.
func TestALateBodysQuestionIsObservedAndItsWaitIsNot(t *testing.T) {
	t.Parallel()
	const token = "a-token-timed-late"
	registry := metrics.New()
	fake := clocktest.New(time.Now())
	asked := false
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Clock: fake, Metrics: registry}, func(options *ciphertoken.Options) {
		options.Now, options.HTTP = fake.Now, &http.Client{Transport: apitest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			if asked {
				testwait.Span(t, apitest.AccessHeld, apitest.WhyAccessIsHeld)
			}
			return http.DefaultTransport.RoundTrip(r)
		})}
	})
	caller := testserver.NewBrokerCaller(t)
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	issue := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Late").Issue
	request := caller.Presenting(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments", token, map[string]any{"body": "Sent late."})
	before, spent := testserver.AuthCounts(t, registry), testserver.AuthSum(t, registry, core.AuthBrokerTokenForTest)

	began := time.Now()
	written := rig.Serve(endLate(t, request, 1, func() {
		asked = true
		testwait.Span(t, 2*apitest.AccessHeld, apitest.WhyAccessIsHeld)
		fake.Advance(revokedWithin)
	}))
	took := time.Since(began)
	if written.Code != http.StatusCreated {
		t.Fatalf("the write: %d %s, want 201", written.Code, written.Body)
	}
	testserver.RequireAuthMoved(t, "the write", before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthBrokerTokenForTest: 1})
	if observed := testserver.AuthSum(t, registry, core.AuthBrokerTokenForTest) - spent; observed < apitest.AccessHeld.Seconds() || observed > (took-2*apitest.AccessHeld).Seconds() {
		t.Errorf("the write was observed with %.3f s of the %s it took, want the %s the broker took to answer again in it and the %s its body did not",
			observed, took, apitest.AccessHeld, 2*apitest.AccessHeld)
	}
}

// An approved change of the command bar writes through the write routes with no credential of its
// own: its transaction checks the person's grant. So a change whose gates take longer than a
// credential may go unasked is written all the same.
//
// Control: a body that asks for this request's credential too finds none, and the change is refused.
func TestAnApprovedCommandChangeWhoseGateIsHeldIsWritten(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	held := apitest.NewHeldStatement(t, "")
	moved := false
	held.When = func(ctx context.Context, _ *pgx.Conn) bool {
		if core.GoingMutationForTest(ctx) != nil && !moved {
			moved = true
			fake.Advance(2 * api.DefaultCredentialCheckForTest)
		}
		return false
	}
	w := testserver.NewHeaderCommandWitnessWithOptions(t, testserver.TestServerOptions{Clock: fake, Tracer: held})
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Unpublished chart")
	path, client := w.Propose(t, "Publish the chart title", apitest.E4Rename(t, issue, "Published chart"))
	plan := w.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve the row", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	if !moved {
		t.Fatal("the change sent no statement before it was written, so its gates were not held")
	}
	apitest.E4IssueTitle(t, w.Alice, issue, "", "Published chart")
}
