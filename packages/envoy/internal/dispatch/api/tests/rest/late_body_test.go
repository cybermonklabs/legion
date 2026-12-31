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
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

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

func requireAnsweredAsANewRequest(t *testing.T, late, next *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if late.Code != status || apitest.ResponseCode(t, late) != code {
		t.Errorf("the write whose body ended late was answered %d %s, want %d %s", late.Code, late.Body, status, code)
	}
	oneVary := func(header http.Header) http.Header {
		header = header.Clone()
		if status >= http.StatusInternalServerError {
			for _, named := range []string{"Dispatch-Caller", core.TokenExpiresHeaderForTest, "Cache-Control"} {
				header.Del(named)
			}
		}
		if vary := header.Values("Vary"); len(vary) > 1 {
			header.Set("Vary", strings.Join(vary, ", "))
		}
		return header
	}
	if next.Code != late.Code || next.Body.String() != late.Body.String() || !maps.EqualFunc(oneVary(next.Result().Header), oneVary(late.Result().Header), slices.Equal) {
		t.Errorf("the write whose body ended late was answered\n%d %v %s\nwant what the credential's next request is\n%d %v %s",
			late.Code, late.Result().Header, late.Body, next.Code, next.Result().Header, next.Body)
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
// error or the body's end writes the upload whose last bytes come with another error; a drain that
// leaves the answer as the body's reader made it answers 400 INVALID_JSON; and a refusal that still
// holds the caller names the earlier step of its invocation.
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
		step    bool
	}{
		{name: "a token's create after a sign-out", as: signIn, path: "/me/agent-tokens", body: mint, tail: 1, written: tokens, code: "NO_IDENTITY"},
		{name: "a comment whose one byte after the JSON is late", as: signIn, path: "/issues/TEST-1/comments", body: ownComment, trailer: "\n", tail: 1, written: comments, code: "NO_IDENTITY"},
		{name: "a comment after its token's revoke", as: revokedToken, path: "/issues/TEST-1/comments", body: comment, tail: 1, written: comments, code: "TOKEN_REVOKED"},
		{name: "a comment after its token's expiry", as: expiredToken, path: "/issues/TEST-1/comments", body: comment, tail: 1, written: comments, code: "TOKEN_EXPIRED"},
		{name: "an upload after its token's revoke", as: revokedToken, path: "/issues/TEST-1/artifacts", body: upload, tail: 600, written: files, code: "TOKEN_REVOKED"},
		{name: "an upload whose last chunk is malformed", as: revokedToken, path: "/issues/TEST-1/artifacts", body: upload, tail: 600, fails: errors.New("malformed chunked encoding"), written: files, code: "TOKEN_REVOKED"},
		{name: "a later step of an invocation", as: revokedToken, path: "/issues/TEST-1/comments", body: comment, tail: 1, written: comments, code: "TOKEN_REVOKED", step: true},
	} {
		for _, version := range []string{"/api/v1", "/api/v2"} {
			t.Run(row.name+" on "+version, func(t *testing.T) {
				contentType, sent := row.body(t)
				caller := row.as(t)
				key := "first"
				write := func() *http.Request {
					request := httptest.NewRequest(http.MethodPost, version+row.path, io.MultiReader(bytes.NewReader(sent), strings.NewReader(row.trailer)))
					request.Header = caller.header.Clone()
					request.Header.Set("Content-Type", contentType)
					if row.step {
						request.Header.Set(contracts.DispatchInvocationIDHeader, "late-steps")
						request.Header.Set(contracts.DispatchInvocationDigestHeader, strings.Repeat("a", 64))
						request.Header.Set(contracts.IdempotencyKeyHeader, key)
					}
					return request
				}
				lateWrite := func(meanwhile func()) *http.Request {
					request := endLate(t, write(), row.tail, meanwhile)
					request.Body.(*lateBody).fails = row.fails
					return request
				}
				before := apitest.CountRows(t, pair.Database, row.written)
				live := apitest.ServedBy(pair.B.Handler, lateWrite(func() { pair.B.Clock.Advance(apitest.RevokedWithin) }))
				if live.Code != http.StatusCreated || apitest.CountRows(t, pair.Database, row.written) != before+1 {
					t.Fatalf("the write as late, its credential live: %d %s, want 201 and one more row", live.Code, live.Body)
				}
				if row.step && version == "/api/v2" {
					whole := sent
					key, sent = "cut", whole[:len(whole)-1]
					cut := httptest.NewRecorder()
					pair.B.Handler.ServeHTTP(cut, lateWrite(func() { pair.B.Clock.Advance(10 * time.Second) }))
					if named := stepsNamed(t, cut); cut.Code != http.StatusBadRequest || !maps.Equal(named, map[string]string{"first": "answered 201"}) {
						t.Errorf("a cut body as late, its credential live: %d naming the steps %v, want 400 naming the first", cut.Code, named)
					}
					sent = whole
				}
				key = "second"

				late := apitest.ServedBy(pair.B.Handler, lateWrite(func() {
					caller.end(t)
					pair.B.Clock.Advance(apitest.RevokedWithin)
				}))
				if rows := apitest.CountRows(t, pair.Database, row.written); rows != before+1 {
					t.Errorf("the write whose credential ended before its body did wrote %d rows, want none", rows-before-1)
				}
				requireAnsweredAsANewRequest(t, late, apitest.ServedBy(pair.B.Handler, write()), http.StatusUnauthorized, row.code)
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
			if first := apitest.ServedBy(pair.B.Handler, write(finished)); first.Code != http.StatusCreated {
				t.Fatalf("the keyed write: %d %s, want 201", first.Code, first.Body)
			}
			before := apitest.CountRows(t, pair.Database, keys)
			for _, key := range []string{finished, refused} {
				pair.Cookie = apitest.SeedCheckCookie(t, pair.Database)
				late := apitest.ServedBy(pair.B.Handler, endLate(t, write(key), 1, func() {
					pair.A.SignOut(t)
					pair.B.Clock.Advance(apitest.RevokedWithin)
				}))
				if late.Code != http.StatusUnauthorized || apitest.ResponseCode(t, late) != "NO_IDENTITY" {
					t.Errorf("the write under %q whose body ended after its sign-in: %d %s, want 401 NO_IDENTITY", key, late.Code, late.Body)
				}
			}
			if claimed := apitest.CountRows(t, pair.Database, keys); claimed != before {
				t.Errorf("the refused writes left %d keys claimed, want none", claimed-before)
			}
			pair.Cookie = apitest.SeedCheckCookie(t, pair.Database)
			if again := apitest.ServedBy(pair.B.Handler, write(refused)); again.Code != http.StatusCreated {
				t.Errorf("the refused write sent again under its key and a new sign-in: %d %s, want 201", again.Code, again.Body)
			}
		})
	}
}

// A write whose body ends after its credential did logs no body that could not be read: its answer is
// the credential's refusal, and the client sent the whole body. That holds with a request key and
// without one, and for a sign-in's end and a token's revoke. A body whose read fails under a live
// credential is logged.
//
// Control: a drain that returns the bare refusal as the read's error logs a line for each ended row.
//
//nolint:paralleltest // it swaps the default logger (CaptureDebugLog).
func TestAWriteWhoseBodyEndsAfterItsCredentialLogsNoUnreadableBody(t *testing.T) {
	pair := testserver.NewCheckPair(t, 0)
	pair.CreateSpec(t)
	logged := apitest.CaptureDebugLog(t)
	const comments = "/api/v2/issues/TEST-1/comments"
	for _, row := range []struct {
		name, body, key string
		token           bool
		fails           error
		status          int
		code            string
		logs            int
	}{
		{name: "a keyed write after a sign-out", body: `{"body":"Sent late."}`, key: "ended", status: http.StatusUnauthorized, code: "NO_IDENTITY"},
		{name: "an unkeyed write after a sign-out", body: `{"body":"Sent late."}`, status: http.StatusUnauthorized, code: "NO_IDENTITY"},
		{name: "an unkeyed write after its token's revoke", token: true,
			body: `{"body":"Sent late.","actor":{"kind":"session","id":"session-writing-late"}}`, status: http.StatusUnauthorized, code: "TOKEN_REVOKED"},
		{name: "an unkeyed write whose read fails under a live sign-in", body: `{"body":"Sent late."}`,
			fails: errors.New("connection reset by peer"), status: http.StatusBadRequest, code: "REQUEST_BODY_UNREADABLE", logs: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			pair.Cookie = apitest.SeedCheckCookie(t, pair.Database)
			end := func() { pair.A.SignOut(t) }
			request := httptest.NewRequest(http.MethodPost, comments, strings.NewReader(row.body))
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
			late := endLate(t, request, 1, func() {
				if row.fails == nil {
					end()
					pair.B.Clock.Advance(apitest.RevokedWithin)
				}
			})
			late.Body.(*lateBody).fails = row.fails
			before := strings.Count(logged.String(), unreadableBodyLine)
			answer := apitest.ServedBy(pair.B.Handler, late)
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
			late := apitest.ServedBy(pair.B.Handler, endLate(t, request, len("legacy"), func() {
				pair.A.SignOut(t)
				pair.B.Clock.Advance(apitest.RevokedWithin)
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
				fake.Advance(apitest.RevokedWithin)
			}, status: http.StatusUnauthorized, code: "BROKER_TOKEN_NOT_ACTIVE"},
			{name: "a comment while the broker is down", late: func(_ *testing.T, _ *testserver.BrokerTokenRig, transport *lateBroker) { transport.down = true }, status: http.StatusServiceUnavailable, code: "BROKER_UNAVAILABLE"},
			{name: "an upload while the broker is slow", upload: true, late: func(_ *testing.T, _ *testserver.BrokerTokenRig, transport *lateBroker) {
				transport.takes = 2 * access.DefaultCredentialCheckForTest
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
					fake.Advance(apitest.RevokedWithin)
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

// A write that names its session as its body's actor is charged to that session when GitHub answers
// it late too, though the server resolves the request's token again before it stores: the access line,
// the charge of the request's database time and the write's key all name the session.
//
// Control: a second resolution that notes the token anew charges the token and leaves the key with
// no session.
func TestAWriteThatGitHubAnswersLateIsChargedToTheSessionItNames(t *testing.T) {
	t.Parallel()
	const named, key, repo, path = "session-the-request-names", "a-write-that-github-answers-late", "acme/widgets", "/repos/acme/widgets/pulls/73"
	for _, row := range []struct {
		name string
		late time.Duration
	}{
		{"at once", 0},
		{"two seconds late", 2 * time.Second},
	} {
		t.Run("an issue import that GitHub answers "+row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			rig.ServeRepositoryRead(repo)
			logged, logger := apitest.ServerLog()
			fake, registry := clocktest.New(time.Now()), metrics.New()
			shares, charged := apitest.NewObservedShares(registry, fake)
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				Store: apitest.FlooredStore(t), Clock: fake, Metrics: registry, Shares: shares, Logger: logger,
			})
			api.ServerDepsForTest(served).GitHub = api.ServerDepsForTest(rig.Served).GitHub
			apitest.WantStatus(t, "create the project", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects",
				map[string]string{"key": "LATE", "name": "Late answers"}, "alice"), http.StatusCreated)
			testserver.SetDefaultRepository(t, handler, "LATE", repo)
			token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil)
			testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)
			rig.Github.Mu.Lock()
			pull := rig.Github.Answers[http.MethodGet+" "+path]
			rig.Github.Mu.Unlock()
			rig.Github.Answer(http.MethodGet, path, func(w http.ResponseWriter, r *http.Request) {
				fake.Advance(row.late)
				pull(w, r)
			})
			request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v2/issues", map[string]any{
				"project": "LATE", "title": "Import after the remote answer", "external": "https://github.com/acme/widgets/pull/73",
				"force": true, "actor": map[string]any{"kind": "session", "id": named},
			}, "")
			request.Header.Set("Authorization", "Bearer "+token.Token)
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
			before := len(apitest.AccessLines(t, logged))
			apitest.MeasureCharges(handler, logged, charged, "session", http.StatusCreated).Send(t, request, named)
			apitest.Carries(t, apitest.OneAccessLogLine(t, logged, before), `caller_kind=session`, `caller=`+named)
			var stored string
			if err := database.Pool.QueryRow(t.Context(),
				`select coalesce(charged_session, '') from request_keys where idempotency_key = $1`, key).Scan(&stored); err != nil {
				t.Fatalf("read the session stored with the write's key: %v", err)
			}
			if stored != named {
				t.Errorf("the write's key stores the session %q, want %q", stored, named)
			}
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

	live := rig.Serve(endLate(t, assign(first, "2026-12-21T14:25:00Z"), 1, func() { fake.Advance(apitest.RevokedWithin) }))
	if live.Code != http.StatusOK || apitest.CountRows(t, rig.Database, assigned, first) != 1 {
		t.Fatalf("the assignment as late, its token valid: %d %s, want 200 and its row", live.Code, live.Body)
	}
	late := rig.Serve(endLate(t, assign(second, "2026-12-21T14:26:00Z"), 1, func() {
		verifier.lapsed.Store(&expired)
		fake.Advance(apitest.RevokedWithin)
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
		fake.Advance(apitest.RevokedWithin)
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
			fake.Advance(2 * access.DefaultCredentialCheckForTest)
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

// TestGitHubWritesWhoseSignInEndsWhileGitHubIsHeldStoreNothing removes the shared
// pre-transaction credential check as its control: each refused write then stores its row. A personal
// token's answers name its expiry, so its rows also show that the refusal takes that name off again.
func TestGitHubWritesWhoseSignInEndsWhileGitHubIsHeldStoreNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		result  bool
		token   bool
		signOut bool
	}{
		{name: "a check result after sign-out", result: true, signOut: true},
		{name: "an issue imported from a pull request after sign-out", signOut: true},
		{name: "an issue imported after slow GitHub with a live sign-in"},
		{name: "an issue imported after its token's revoke", token: true, signOut: true},
		{name: "an issue imported after slow GitHub with a live token", token: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, pair := newGitHubWritePair(t)
			const repo = "acme/widgets"
			path := "/repos/" + repo + "/pulls/73"
			testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)
			method, target := http.MethodPost, "/api/v2/issues"
			body := map[string]any{
				"project": core.LegionProjectOfForTest(rig.Issue.Key), "title": "Import after the remote answer",
				"external": "https://github.com/acme/widgets/pull/73", "force": true,
			}
			written := `select count(*) from issues`
			if row.result {
				apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue.Key, "verification.md", apitest.TwoChecks)
				path = "/repos/" + repo + "/commits/" + apitest.HeadCommit
				rig.Github.Answer(http.MethodGet, path, func(w http.ResponseWriter, _ *http.Request) {
					core.WriteJSON(w, http.StatusOK, map[string]string{"sha": apitest.HeadCommit})
				})
				target = "/api/v2/issues/" + rig.Issue.Key + "/results"
				body = apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{"role": ""})
				written = `select count(*) from check_results`
			}
			caller, end, code := pair.Cookie, pair.A.SignOut, "NO_IDENTITY"
			renew := func() { caller = apitest.SeedCheckCookie(t, rig.Database) }
			if row.token {
				body["actor"] = map[string]string{"kind": "session", "id": "session-importing-late"}
				var id string
				mint := func(name string) {
					var secret string
					id, secret = pair.Mint(t, map[string]any{"name": name})
					caller = apitest.WithBearer(secret)
				}
				mint("importing late")
				end = func(t *testing.T) {
					t.Helper()
					if revoked := pair.A.Serve(t, http.MethodDelete, "/api/v1/me/agent-tokens/"+id, nil, pair.Cookie); revoked.Code != http.StatusNoContent {
						t.Fatalf("revoke the token on A: %d %s", revoked.Code, revoked.Body)
					}
				}
				renew, code = func() { mint("importing again") }, "TOKEN_REVOKED"
			}
			asked, release := testserver.HoldPlanGitHubRead(t, rig, path)
			write := func() *http.Request {
				request := apitest.NewDispatchRequest(t, method, target, body, "")
				request.Header = caller.Clone()
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set(contracts.IdempotencyKeyHeader, "held-github-write")
				return request
			}
			before, keys := apitest.CountRows(t, rig.Database, written), apitest.CountRows(t, rig.Database, `select count(*) from request_keys`)
			answer := apitest.StartResultRequest(pair.B.Handler, write())
			testwait.Receive(t, "GitHub's held answer after the whole body", asked)
			if row.signOut {
				end(t)
			}
			pair.B.Clock.Advance(apitest.RevokedWithin)
			release()
			response := testwait.Receive(t, "the write after GitHub answers", answer)
			if !row.signOut {
				if response.Code != http.StatusCreated || apitest.CountRows(t, rig.Database, written) != before+1 {
					t.Fatalf("the live credential's write: %d %s, want 201 and one stored row", response.Code, response.Body)
				}
				named := response.Result().Header
				if named.Get("Dispatch-Caller") == "" || (named.Get(core.TokenExpiresHeaderForTest) != "") != row.token {
					t.Errorf("the live credential's answer has the headers %v, want its caller named, and an expiry for a token alone", named)
				}
				return
			}
			requireAnsweredAsANewRequest(t, response, apitest.ServedBy(pair.B.Handler, write()), http.StatusUnauthorized, code)
			if after := apitest.CountRows(t, rig.Database, written); after != before {
				t.Errorf("the ended credential's request stored %d rows, want none", after-before)
			}
			if row.result && apitest.CountRows(t, rig.Database, `select count(*) from events where type = 'result.recorded'`) != 0 {
				t.Error("the refused result appended an event")
			}
			if after := apitest.CountRows(t, rig.Database, `select count(*) from request_keys`); after != keys {
				t.Errorf("the refused write left %d keys, want none", after-keys)
			}
			renew()
			if retry := apitest.ServedBy(pair.B.Handler, write()); retry.Code != http.StatusCreated || apitest.CountRows(t, rig.Database, written) != before+1 {
				t.Errorf("the same key with a new credential: %d %s, want 201 and one stored row", retry.Code, retry.Body)
			}
		})
	}
}

func newGitHubWritePair(t *testing.T) (testserver.TaskWorkflowRig, *testserver.CheckPair) {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	const repo = "acme/widgets"
	rig.ServeRepositoryRead(repo)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	pair := testserver.NewCheckPairOn(t, rig.Database, rig.Database, 0)
	api.ServerDepsForTest(pair.B.Served).ResultsGitHub = api.ServerDepsForTest(rig.Served).GitHub
	api.ServerDepsForTest(pair.B.Served).GitHub = api.ServerDepsForTest(rig.Served).GitHub
	return rig, pair
}

// TestAResultWhoseSignInEndsInItsSecondGitHubWaitStoresNothing rewords the check while GitHub's
// first answer is held, so the first transaction rolls back and GitHub is asked again. A check
// spent by that first transaction stores the result of the sign-in that ended in the second wait.
func TestAResultWhoseSignInEndsInItsSecondGitHubWaitStoresNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		signOut bool
	}{
		{name: "a live sign-in"},
		{name: "signed out in the second wait", signOut: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, pair := newGitHubWritePair(t)
			issue := "/api/v1/issues/" + rig.Issue.Key
			document := apitest.UploadDocument(t, rig.Handler, issue, "verification.md", apitest.TwoChecks).Artifact.ID
			commit := "/repos/acme/widgets/commits/" + apitest.HeadCommit
			rig.Github.Answer(http.MethodGet, commit, func(w http.ResponseWriter, _ *http.Request) {
				core.WriteJSON(w, http.StatusOK, map[string]string{"sha": apitest.HeadCommit})
			})
			write := func() *http.Request {
				request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v2/issues/"+rig.Issue.Key+"/results", apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{"role": ""}), "")
				request.Header = pair.Cookie.Clone()
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set(contracts.IdempotencyKeyHeader, "second-github-wait")
				return request
			}
			askedFirst, releaseFirst := testserver.HoldPlanGitHubRead(t, rig, commit)
			answer := apitest.StartResultRequest(pair.B.Handler, write())
			testwait.Receive(t, "GitHub's first question", askedFirst)
			apitest.UploadDocument(t, rig.Handler, issue, "verification.md",
				strings.Replace(apitest.TwoChecks, "The server records a result", "The server records one result", 1))
			apitest.RequireIndexedAt(t, rig.Database, document, 2)
			askedAgain, releaseAgain := testserver.HoldPlanGitHubRead(t, rig, commit)
			releaseFirst()
			testwait.Receive(t, "GitHub's second question, after the first transaction found the check reworded", askedAgain)
			if row.signOut {
				pair.A.SignOut(t)
			}
			pair.B.Clock.Advance(apitest.RevokedWithin)
			releaseAgain()
			response := testwait.Receive(t, "the result's answer", answer)
			stored := apitest.CountRows(t, rig.Database, `select count(*) from check_results`)
			if !row.signOut {
				if response.Code != http.StatusCreated || stored != 1 {
					t.Errorf("the live sign-in's result: %d %s and %d stored rows, want 201 and one", response.Code, response.Body, stored)
				}
				return
			}
			requireAnsweredAsANewRequest(t, response, apitest.ServedBy(pair.B.Handler, write()), http.StatusUnauthorized, "NO_IDENTITY")
			if stored != 0 {
				t.Errorf("the signed-out request stored %d results, want none", stored)
			}
		})
	}
}

// TestTheLaterOfTwoImportsWhoseSignInEndsWhileGitHubIsAskedAgainStoresNothing imports one pull
// request two times at once. GitHub does not know the pull request when the other import asks, so
// that import's issue holds no ids of it. The held import then finds that issue, rolls back and
// asks GitHub again for the ids, which it stores on the issue.
//
// Controls: without the shared check before a storing transaction, and with a check that a
// transaction spends when it opens, the signed-out import stores the ids.
func TestTheLaterOfTwoImportsWhoseSignInEndsWhileGitHubIsAskedAgainStoresNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		signOut bool
	}{
		{name: "a live sign-in"},
		{name: "signed out in the second wait", signOut: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, pair := newGitHubWritePair(t)
			const repo, path, target = "acme/widgets", "/repos/acme/widgets/pulls/73", "/api/v2/issues"
			body := map[string]any{
				"project": core.LegionProjectOfForTest(rig.Issue.Key), "title": "One pull request, two imports",
				"external": "https://github.com/acme/widgets/pull/73", "force": true,
			}
			write := func() *http.Request {
				request := apitest.NewDispatchRequest(t, http.MethodPost, target, body, "")
				request.Header = pair.Cookie.Clone()
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set(contracts.IdempotencyKeyHeader, "the-later-import")
				return request
			}
			testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)
			keys := apitest.CountRows(t, rig.Database, `select count(*) from request_keys`)
			askedFirst, releaseFirst := testserver.HoldPlanGitHubRead(t, rig, path)
			answer := apitest.StartResultRequest(pair.B.Handler, write())
			testwait.Receive(t, "GitHub's first question", askedFirst)
			testserver.ServeOriginalPull(t, rig, http.StatusNotFound, repo)
			imported := apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "the other import",
				apitest.DispatchRequest(t, rig.Handler, http.MethodPost, target, body, "alice"), http.StatusCreated))
			testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)
			askedAgain, releaseAgain := testserver.HoldPlanGitHubRead(t, rig, path)
			releaseFirst()
			testwait.Receive(t, "GitHub's second question, after the first transaction found the other import's issue", askedAgain)
			if row.signOut {
				pair.A.SignOut(t)
			}
			pair.B.Clock.Advance(apitest.RevokedWithin)
			releaseAgain()
			response := testwait.Receive(t, "the later import's answer", answer)
			stored := apitest.CountRows(t, rig.Database, `select count(*) from events where type = 'issue.updated' and payload->'opening_github_reference' ? 'pull_id'`)
			if !row.signOut {
				if response.Code != http.StatusOK || apitest.DecodeBody[model.Issue](t, response).Key != imported.Key || stored != 1 {
					t.Errorf("the live sign-in's import: %d %s and %d stored ids, want 200 with %s and one", response.Code, response.Body, stored, imported.Key)
				}
				return
			}
			requireAnsweredAsANewRequest(t, response, apitest.ServedBy(pair.B.Handler, write()), http.StatusUnauthorized, "NO_IDENTITY")
			if stored != 0 {
				t.Errorf("the signed-out import stored the pull request's ids %d times, want none", stored)
			}
			if after := apitest.CountRows(t, rig.Database, `select count(*) from request_keys`); after != keys {
				t.Errorf("the refused import left %d keys, want none", after-keys)
			}
		})
	}
}

// TestACloseWhoseSignInEndsWhileItsChecksAreReadClosesNothing ends the sign-in after the close has
// read its checks and before it stores. The state route reads them only once its first transaction
// has rolled back. Where a result changes them meanwhile, the close's next transaction rolls back
// too and the close reads them again: the sign-in then ends in that second read.
//
// Controls: without the shared check before a storing transaction, each signed-out close is
// stored; a check that a transaction spends when it opens stores each of them but the issue patch
// that reads its checks one time.
func TestACloseWhoseSignInEndsWhileItsChecksAreReadClosesNothing(t *testing.T) {
	t.Parallel()
	patched := func(issue string) string { return "/api/v1/issues/" + issue }
	for _, row := range []struct {
		name, method, field string
		path                func(issue string) string
		changed, signOut    bool
	}{
		{name: "a state write with a live sign-in", method: http.MethodPut, field: "state", path: apitest.IssueStatePath},
		{name: "a state write after sign-out", method: http.MethodPut, field: "state", path: apitest.IssueStatePath, signOut: true},
		{name: "an issue patch after sign-out", method: http.MethodPatch, field: "status", path: patched, signOut: true},
		{name: "a state write whose checks change with a live sign-in", method: http.MethodPut, field: "state", path: apitest.IssueStatePath, changed: true},
		{name: "a state write whose checks change after sign-out", method: http.MethodPut, field: "state", path: apitest.IssueStatePath, changed: true, signOut: true},
		{name: "an issue patch whose checks change with a live sign-in", method: http.MethodPatch, field: "status", path: patched, changed: true},
		{name: "an issue patch whose checks change after sign-out", method: http.MethodPatch, field: "status", path: patched, changed: true, signOut: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCloseRig(t, "LATE")
			rig.ApproveVerification(t, apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The command exits successfully."))
			rig.ProtectedMerge(t, 70)
			rig.Record(t, "k1", "pass", apitest.HeadCommit)
			pair := testserver.NewCheckPairOn(t, rig.Database, rig.Database, 0)
			api.ServerDepsForTest(pair.B.Served).GitHub = api.ServerDepsForTest(rig.Served).GitHub
			reads, release := make(chan struct{}, 8), make(chan struct{}, 8)
			defer close(release)
			(*api.ServerResultsPrefetchedForTest(pair.B.Served)) = func() {
				reads <- struct{}{}
				<-release
			}
			write := func() *http.Request {
				request := apitest.NewDispatchRequest(t, row.method, row.path(rig.Issue), map[string]any{row.field: "done"}, "")
				request.Header = pair.Cookie.Clone()
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set(contracts.IdempotencyKeyHeader, "a-late-close")
				return request
			}
			keys := apitest.CountRows(t, rig.Database, `select count(*) from request_keys`)
			answer := apitest.StartResultRequest(pair.B.Handler, write())
			testwait.Receive(t, "the close's checks to be read", reads)
			if row.changed {
				rig.Record(t, "k1", "pass", apitest.HeadCommit)
				release <- struct{}{}
				testwait.Receive(t, "the changed checks to be read again", reads)
			}
			if row.signOut {
				pair.A.SignOut(t)
			}
			pair.B.Clock.Advance(apitest.RevokedWithin)
			release <- struct{}{}
			response := testwait.Receive(t, "the close after its checks were read", answer)
			if len(reads) != 0 {
				t.Errorf("the close read its checks %d more times, want none", len(reads))
			}
			status, closed := rig.Status(t), rig.Events(t, "issue.closed")
			if !row.signOut {
				if response.Code != http.StatusOK || status != "done" || closed != 1 {
					t.Errorf("the live sign-in's close: %d %s, status %s and %d issue.closed events, want 200, done and one", response.Code, response.Body, status, closed)
				}
				return
			}
			requireAnsweredAsANewRequest(t, response, apitest.ServedBy(pair.B.Handler, write()), http.StatusUnauthorized, "NO_IDENTITY")
			if status == "done" || closed != 0 {
				t.Errorf("the signed-out close left status %s and %d issue.closed events, want the issue open and none", status, closed)
			}
			if after := apitest.CountRows(t, rig.Database, `select count(*) from request_keys`); after != keys {
				t.Errorf("the refused close left %d keys, want none", after-keys)
			}
		})
	}
}

type countedWriteIdentity struct {
	identity.Identity
	reads atomic.Int64
}

func (i *countedWriteIdentity) Login(r *http.Request) (string, error) {
	i.reads.Add(1)
	return i.Identity.Login(r)
}

func newCountedWriteServer(pair *testserver.CheckPair) (*api.ServerForTest, *clocktest.Fake, *countedWriteIdentity) {
	served := testserver.DirectServer((*api.ServerDepsForTest(pair.B.Served)))
	fake := clocktest.New(time.Now())
	api.ServerDepsForTest(served).Clock = fake
	counted := &countedWriteIdentity{Identity: api.ServerDepsForTest(served).Identity}
	api.ServerDepsForTest(served).Identity = counted
	return served, fake, counted
}

// TestTheFirstStoringTransactionUsesTheLastCredentialResolution catches an unconditional
// pre-write resolve, a request-start timestamp, a resolve while a transaction is open, and a
// resolve after one has committed.
func TestTheFirstStoringTransactionUsesTheLastCredentialResolution(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		bodyAge    time.Duration
		beforeOpen time.Duration
		wantReads  int64
	}{
		{name: "fast", wantReads: 1},
		{name: "exactly one second", beforeOpen: time.Second, wantReads: 1},
		{name: "stale", beforeOpen: time.Second + time.Nanosecond, wantReads: 2},
		{name: "fresh late-body answer", bodyAge: 3 * time.Second, beforeOpen: time.Second / 2, wantReads: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			pair := testserver.NewCheckPair(t, 0)
			pair.CreateSpec(t)
			served, fake, counted := newCountedWriteServer(pair)
			request := httptest.NewRequest(http.MethodPost, "/api/v2/issues/TEST-1/comments", strings.NewReader(`{"body":"Store after admission."}`))
			request.Header = pair.Cookie.Clone()
			handler := api.ServerTrackWriteCredentialForTest(served, func(w http.ResponseWriter, r *http.Request) {
				r = api.ServerWithResolvedCallerForTest(served, r)
				write := api.ServerWithWriteCredentialCheckForTest(served, func(w http.ResponseWriter, r *http.Request) {
					fake.Advance(row.beforeOpen)
					var statements atomic.Int64
					ctx := context.WithValue(poolguard.WithTransactionTracking(r.Context()), apitest.StatementCounterHookKey{}, func(pgx.TraceQueryStartData) {
						statements.Add(1)
					})
					arms := fake.Arms()
					tx, err := api.ServerBeginForTest(served, ctx)
					if err != nil {
						t.Fatalf("begin the first storing transaction: %v", err)
					}
					defer tx.Rollback(ctx)
					fake.Advance(api.SignInCommitAgeForTest - row.beforeOpen)
					if err := tx.QueryRow(ctx, `select 1`).Scan(new(int)); err != nil {
						t.Fatalf("use the admitted transaction: %v", err)
					}
					if nested, err := api.ServerBeginForTest(served, ctx); !errors.Is(err, poolguard.ErrNestedAcquire) {
						if nested != nil {
							_ = nested.Rollback(ctx)
						}
						t.Errorf("a second transaction inside the open one answered %v, want the pool's refusal", err)
					}
					if err := tx.Commit(ctx); err != nil {
						t.Fatalf("commit the first storing transaction: %v", err)
					}
					if row.wantReads == 1 && (statements.Load() != 3 || fake.Arms() != arms) {
						t.Errorf("the fast write sent %d statements and armed %d timers, want BEGIN, its own read and COMMIT, and no timer", statements.Load(), fake.Arms()-arms)
					}
					later, err := api.ServerBeginForTest(served, ctx)
					if err != nil {
						t.Fatalf("begin later work admitted by the first write: %v", err)
					}
					defer later.Rollback(ctx)
					core.WriteJSON(w, http.StatusOK, true)
				})
				ask := api.ServerLateBodyAskForTest(served, r)
				fake.Advance(row.bodyAge)
				if err := ask(); err != nil {
					t.Fatalf("resolve the late body: %v", err)
				}
				write(w, r)
			})
			if response := apitest.ServedBy(handler, request); response.Code != http.StatusOK {
				t.Fatalf("the storing transaction: %d %s", response.Code, response.Body)
			}
			if got := counted.reads.Load(); got != row.wantReads {
				t.Errorf("resolved the credential %d times, want %d", got, row.wantReads)
			}
		})
	}
}

// TestACapabilityCheckResolvesAnOldCredentialOnce sends a comment beside the check, each through its
// own route, with the credential's one second spent before its handler runs. A shared write check that
// also ran before a read-only transaction resolves the capability check's caller a second time.
func TestACapabilityCheckResolvesAnOldCredentialOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, route, target string
		body                map[string]any
		status              int
		wantReads           int64
	}{
		{name: "a capability check", route: "POST " + apitest.CapabilityChecksPath, target: apitest.CapabilityChecksPath, status: http.StatusOK, wantReads: 1,
			body: map[string]any{"command": "dispatch_issue_update", "targets": map[string]string{"issue": "TEST-1"}, "policy": map[string]any{"title": "Renamed after the wait"}}},
		{name: "a comment", route: "POST /api/v2/issues/{key}/comments", target: "/api/v2/issues/TEST-1/comments", status: http.StatusCreated, wantReads: 2,
			body: map[string]any{"body": "Stored after the wait."}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pair := testserver.NewCheckPair(t, 0)
			pair.CreateSpec(t)
			served, fake, counted := newCountedWriteServer(pair)
			routes := api.ServerRoutesForTest(served)
			at := slices.IndexFunc(routes, func(route core.ApiRouteForTest) bool { return route.Method+" "+route.Pattern == row.route })
			if at < 0 {
				t.Fatalf("the table holds no route %s", row.route)
			}
			route := routes[at]
			own := route.Handler
			route.Handler = func(w http.ResponseWriter, r *http.Request) {
				fake.Advance(time.Second + time.Nanosecond)
				own(w, r)
			}
			mux := http.NewServeMux()
			mux.Handle(row.route, api.ServerRouteHandlerForTest(served, route))
			request := apitest.NewDispatchRequest(t, http.MethodPost, row.target, row.body, "")
			request.Header = pair.Cookie.Clone()
			request.Header.Set("Content-Type", "application/json")
			if response := apitest.ServedBy(mux, request); response.Code != row.status {
				t.Fatalf("answered %d %s, want %d", response.Code, response.Body, row.status)
			}
			if got := counted.reads.Load(); got != row.wantReads {
				t.Errorf("resolved the credential %d times, want %d", got, row.wantReads)
			}
		})
	}
}

// TestAWriteThatStoresNothingLeavesItsCredentialCheckDue catches a check spent by a transaction
// that rolled back, never opened, or whose commit failed: the credential can end before the retry.
func TestAWriteThatStoresNothingLeavesItsCredentialCheckDue(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		attempt func(*testing.T, context.Context, *api.ServerForTest)
	}{
		{name: "a rollback", attempt: func(t *testing.T, ctx context.Context, served *api.ServerForTest) {
			tx, err := api.ServerBeginForTest(served, ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatalf("roll back: %v", err)
			}
		}},
		{name: "a begin that fails", attempt: func(t *testing.T, ctx context.Context, served *api.ServerForTest) {
			ended, cancel := context.WithCancel(ctx)
			cancel()
			if tx, err := api.ServerBeginForTest(served, ended); !errors.Is(err, context.Canceled) {
				if tx != nil {
					_ = tx.Rollback(ctx)
				}
				t.Fatalf("begin under an ended context answered %v, want its cancellation", err)
			}
		}},
		{name: "a commit that fails", attempt: func(t *testing.T, ctx context.Context, served *api.ServerForTest) {
			tx, err := api.ServerBeginForTest(served, ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, `select 1 / 0`); err == nil {
				t.Fatal("the statement that fails the transaction succeeded")
			}
			if err := tx.Commit(ctx); !errors.Is(err, pgx.ErrTxCommitRollback) {
				t.Fatalf("commit the failed transaction answered %v, want %v", err, pgx.ErrTxCommitRollback)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pair := testserver.NewCheckPair(t, 0)
			served, fake, counted := newCountedWriteServer(pair)
			request := httptest.NewRequest(http.MethodPost, "/", nil)
			request.Header = pair.Cookie.Clone()
			handler := api.ServerTrackWriteCredentialForTest(served, func(w http.ResponseWriter, r *http.Request) {
				api.ServerWithWriteCredentialCheckForTest(served, func(w http.ResponseWriter, r *http.Request) {
					row.attempt(t, r.Context(), served)
					if got := counted.reads.Load(); got != 1 {
						t.Fatalf("the fresh credential was resolved %d times by the first attempt, want once", got)
					}
					fake.Advance(apitest.RevokedWithin)
					retry, err := api.ServerBeginForTest(served, r.Context())
					if err != nil {
						t.Fatalf("begin the retry: %v", err)
					}
					defer retry.Rollback(r.Context())
					core.WriteJSON(w, http.StatusOK, true)
				})(w, api.ServerWithResolvedCallerForTest(served, r))
			})
			if response := apitest.ServedBy(handler, request); response.Code != http.StatusOK {
				t.Fatalf("the retried write: %d %s", response.Code, response.Body)
			}
			if got := counted.reads.Load(); got != 2 {
				t.Errorf("resolved the credential %d times, want 2: the retry's was %s old", got, apitest.RevokedWithin)
			}
		})
	}
}

// TestAStoringTransactionWhoseBrokerIsUnavailableIsAnOutage catches treating an
// unavailable broker as revocation, or starting the transaction before the check.
//
// An outage ends no credential, so its late refusal still names the caller, with the cache policy
// that goes with the name, where the next request resolves nobody to name.
func TestAStoringTransactionWhoseBrokerIsUnavailableIsAnOutage(t *testing.T) {
	t.Parallel()
	const token = "a-token-before-its-write"
	fake := clocktest.New(time.Now())
	transport := &lateBroker{clock: fake}
	claim := apitest.NewHeldStatement(t, "insert into request_keys")
	claim.When = func(context.Context, *pgx.Conn) bool { return false }
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Clock: fake, Tracer: claim}, func(options *ciphertoken.Options) {
		options.Now, options.HTTP = fake.Now, &http.Client{Transport: transport}
	})
	caller := testserver.NewBrokerCaller(t)
	rig.Broker.Says(token, apitest.PersonScopedTokenAnswer(caller.Jkt))
	issue := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Before the transaction").Issue
	write := func() *http.Request {
		request := caller.Presenting(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments", token, map[string]any{"body": "Not stored."})
		request.Header.Set(contracts.IdempotencyKeyHeader, "broker-unavailable-before-write")
		return request
	}
	before := apitest.CountRows(t, rig.Database, `select count(*) from comments`)
	var reached bool
	claim.When = func(context.Context, *pgx.Conn) bool {
		reached = true
		transport.down = true
		fake.StepWall(apitest.RevokedWithin)
		return false
	}
	response := rig.Serve(write())
	if !reached {
		t.Fatal("the request did not claim its key before its storing transaction")
	}
	if after := apitest.CountRows(t, rig.Database, `select count(*) from comments`); after != before {
		t.Errorf("the unavailable broker's request stored %d comments, want none", after-before)
	}
	requireAnsweredAsANewRequest(t, response, rig.Serve(write()), http.StatusServiceUnavailable, "BROKER_UNAVAILABLE")
	if response.Header().Get("Dispatch-Caller") == "" {
		t.Error("the outage's refusal names no caller, want the caller whose credential still lives")
	}
}

// TestTheSharedWriteCheckAdmitsBothDeliveryWriters catches bypassing either
// delivery entry point: a refusal must precede every storing statement, or undo the settings' own.
func TestTheSharedWriteCheckAdmitsBothDeliveryWriters(t *testing.T) {
	t.Parallel()
	pair := testserver.NewCheckPair(t, 0)
	refused := errors.New("refused before storage")
	ctx := store.WithBeforeWrite(t.Context(), func(context.Context) (func(), error) { return nil, refused })
	if _, err := delivery.PutSettings(ctx, pair.Database.Pool, delivery.DeliverySettings{}, model.Actor{Kind: "system", ID: "test"}); !errors.Is(err, refused) {
		t.Errorf("delivery settings answered %v, want the common check's refusal", err)
	}
	atCommit := store.WithBeforeWriteCommit(t.Context(), func(context.Context, pgx.Tx) error { return refused })
	storable := delivery.DeliverySettings{ProductionJobNames: []string{"release"}}
	if _, err := delivery.PutSettings(atCommit, pair.Database.Pool, storable, model.Actor{Kind: "system", ID: "test"}); !errors.Is(err, refused) {
		t.Errorf("delivery settings answered %v at their commit, want the common check's refusal", err)
	}
	if stored := apitest.CountRows(t, pair.Database, `select count(*) from delivery_settings`); stored != 0 {
		t.Errorf("the refused delivery settings are stored %d times, want none", stored)
	}
	if _, _, err := delivery.RecordDeploy(ctx, pair.Database.Pool, api.ServerDepsForTest(pair.B.Served).Events, model.Deploy{}); !errors.Is(err, refused) {
		t.Errorf("deploy recording answered %v, want the common check's refusal", err)
	}
}

// TestTheSharedWriteCheckLeavesIndependentWorkAlone covers work without a request,
// an approved command change, detached work, and work after a request has ended.
func TestTheSharedWriteCheckLeavesIndependentWorkAlone(t *testing.T) {
	t.Parallel()
	pair := testserver.NewCheckPair(t, 0)
	served, fake, counted := newCountedWriteServer(pair)
	open := func(w http.ResponseWriter, r *http.Request) {
		t.Helper()
		tx, err := api.ServerBeginForTest(served, r.Context())
		if err != nil {
			t.Fatalf("begin independent work: %v", err)
		}
		defer tx.Rollback(r.Context())
		if err := tx.QueryRow(r.Context(), `select 1`).Scan(new(int)); err != nil {
			t.Fatalf("use independent work: %v", err)
		}
		core.WriteJSON(w, http.StatusOK, true)
	}
	request := httptest.NewRequest(http.MethodPost, "/", nil)
	if response := apitest.ServedBy(api.ServerWithWriteCredentialCheckForTest(served, open), request); response.Code != http.StatusOK {
		t.Fatalf("work without a request credential: %d %s", response.Code, response.Body)
	}
	for _, independent := range []struct {
		name   string
		before bool
		ctx    func(context.Context) context.Context
	}{
		{name: "approved command change", before: true, ctx: func(ctx context.Context) context.Context {
			ctx = store.WithBeforeWrite(ctx, func(context.Context) (func(), error) { return nil, errors.New("the outer request's check") })
			return context.WithValue(ctx, core.GoingMutationKeyForTest{}, &core.GoingRouteMutationForTest{})
		}},
		{name: "detached work", ctx: core.DetachedFromForTest},
	} {
		t.Run(independent.name, func(t *testing.T) {
			handler := api.ServerTrackWriteCredentialForTest(served, func(w http.ResponseWriter, r *http.Request) {
				fake.Advance(apitest.RevokedWithin)
				if independent.before {
					api.ServerWithWriteCredentialCheckForTest(served, open)(w, r.WithContext(independent.ctx(r.Context())))
					return
				}
				api.ServerWithWriteCredentialCheckForTest(served, func(w http.ResponseWriter, r *http.Request) {
					open(w, r.WithContext(independent.ctx(r.Context())))
				})(w, r)
			})
			if response := apitest.ServedBy(handler, request); response.Code != http.StatusOK {
				t.Fatalf("independent work: %d %s", response.Code, response.Body)
			}
		})
	}
	var ended context.Context
	handler := api.ServerTrackWriteCredentialForTest(served, api.ServerWithWriteCredentialCheckForTest(served, func(w http.ResponseWriter, r *http.Request) {
		ended = r.Context()
		core.WriteJSON(w, http.StatusOK, true)
	}))
	apitest.ServedBy(handler, request)
	fake.Advance(apitest.RevokedWithin)
	open(httptest.NewRecorder(), request.WithContext(ended))
	if got := counted.reads.Load(); got != 0 {
		t.Errorf("independent work resolved a request credential %d times, want none", got)
	}
}
