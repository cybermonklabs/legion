//go:build testhooks

package access_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const probeMarker = "Quillhaven"

const ownerReadOfComment = "from public.comments c where c.id = $1"

type probeRig struct {
	handler  http.Handler
	database *store.Store
}

func newProbeRig(t *testing.T, tracer pgx.QueryTracer) probeRig {
	t.Helper()
	database := storetest.Open(t)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, tracer)})
	if created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{"key": "PROBE", "name": "Probe project"}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create the public project: status=%d body=%s", created.Code, created.Body.String())
	}
	var visibility string
	if err := database.Pool.QueryRow(context.Background(), `select visibility from projects where key = 'PROBE'`).Scan(&visibility); err != nil || visibility != "public" {
		t.Fatalf("the probe's project is %q (%v), want public", visibility, err)
	}
	if _, err := database.Pool.Exec(context.Background(), `alter table comments drop constraint comments_one_owner_or_session`); err != nil {
		t.Fatalf("drop comments_one_owner_or_session: %v", err)
	}
	return probeRig{handler: handler, database: database}
}

func (rig probeRig) DirectMessage(t *testing.T) string {
	t.Helper()
	var id string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}', $1, 'session:s1')
		returning id::text
	`, probeMarker+" opens a direct message.").Scan(&id); err != nil {
		t.Fatalf("write the direct message: %v", err)
	}
	return id
}

func (rig probeRig) copyMessage(t *testing.T, id string) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(context.Background(), `
		insert into comments (id, issue_key, artifact_id, author, body)
		select id, null, null, author, body from messages where id = $1
	`, id); err != nil {
		t.Errorf("write the later build's copy of the message: %v", err)
	}
}

func (rig probeRig) heldKeyedEdit(t *testing.T, row, message, key string) (*heldBody, <-chan *httptest.ResponseRecorder) {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodPatch, "/api/v1/comments/"+message, map[string]any{"body": "An edit."}, "alice")
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	body, served := serveHeld(t, rig.handler, request)
	testwait.UntilBeforeAnswer(t, "it read its body", row, served, body.wasRead)
	return body, served
}

func requireMessageRefused(t *testing.T, what string, answer *httptest.ResponseRecorder) {
	t.Helper()
	if strings.Contains(answer.Body.String(), probeMarker) || answer.Code != http.StatusForbidden ||
		apitest.RefusalCode(answer.Body.Bytes()) != "THREAD_FORBIDDEN" {
		t.Errorf("%s: status=%d body=%s, want 403 THREAD_FORBIDDEN with no text of the message", what, answer.Code, answer.Body.String())
	}
}

func readOfAMessagesIDWhoseCopyCommitsAfterTheFirstRun(t *testing.T) {
	commits := storetest.NewCommitBetweenReads(ownerReadOfComment)
	rig := newProbeRig(t, commits)
	message := rig.DirectMessage(t)
	commits.Arm(func() { rig.copyMessage(t, message) })
	answer := apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/comments/"+message, nil, "alice")
	if !commits.Fired() {
		t.Fatal("the copy did not commit at the end of the first run's read")
	}
	requireMessageRefused(t, "GET /api/v1/comments/{id} of the message whose copy committed after the first run", answer)
}

func keyedWriteHeldAtItsBody(t *testing.T) {
	const row = "the keyed edit held at its body until the copy committed"
	recorder := &storetest.StatementArgsRecorder{}
	rig := newProbeRig(t, recorder)
	message := rig.DirectMessage(t)
	key := "ownerless-probe-held-" + uuid.NewString()
	body, served := rig.heldKeyedEdit(t, row, message, key)
	rig.copyMessage(t, message)
	body.Free()
	answer := testwait.Receive(t, row+" to answer", served)
	requireMessageRefused(t, row, answer)
	for _, statement := range recorder.Matching("insert into request_keys") {
		if slices.Contains(statement.Args, any(key)) {
			t.Errorf("the keyed edit held at its body claimed its key %s before its refusal: %s", key, statement.SQL)
		}
	}
}

func keyedWriteWhoseCopyCommitsAfterTheSecondRun(t *testing.T) {
	const row = "the keyed edit whose copy committed after the second run"
	commits := storetest.NewCommitBetweenReads(ownerReadOfComment)
	recorder := &storetest.StatementArgsRecorder{}
	rig := newProbeRig(t, bothTracers{commits, recorder})
	message := rig.DirectMessage(t)
	key := "ownerless-probe-claimed-" + uuid.NewString()
	body, served := rig.heldKeyedEdit(t, row, message, key)
	commits.Arm(func() { rig.copyMessage(t, message) })
	body.Free()
	answer := testwait.Receive(t, row+" to answer", served)
	if !commits.Fired() {
		t.Fatal("the copy did not commit at the end of the second run's read")
	}
	requireMessageRefused(t, row, answer)
	if !slices.ContainsFunc(recorder.Matching("insert into request_keys"), func(statement storetest.RecordedStatement) bool {
		return slices.Contains(statement.Args, any(key))
	}) {
		t.Errorf("the keyed edit whose copy committed after the second run never claimed its key %s", key)
	}
	if echoed := answer.Header().Get(contracts.IdempotencyKeyHeader); echoed != "" {
		t.Errorf("the refusal names the key %q, want no key named on it", echoed)
	}
	var stored int
	if err := rig.database.Pool.QueryRow(context.Background(),
		`select count(*) from request_keys where idempotency_key = $1`, key).Scan(&stored); err != nil {
		t.Fatalf("count the request keys under %s: %v", key, err)
	}
	if stored != 0 {
		t.Errorf("request_keys holds %d rows under %s after the refusal, want none", stored, key)
	}
}

func repeatOfAKeyInFlightHeldAtItsBody(t *testing.T) {
	const row = "the repeat of a key in flight, held at its body until the first answered and the copy committed"
	rig := newProbeRig(t, &storetest.StatementArgsRecorder{})
	message := rig.DirectMessage(t)
	key := "ownerless-probe-repeat-" + uuid.NewString()
	edit := func() *http.Request {
		request := apitest.NewDispatchRequest(t, http.MethodPatch, "/api/v1/comments/"+message, map[string]any{"body": "An edit."}, "alice")
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		request.SetPathValue("id", message)
		return request
	}
	testserver.HoldRequestKey(t, rig.database, apitest.HeldKey{Login: "alice", Key: key, Request: edit(), Pattern: "/api/v1/comments/{id}"})
	body, served := serveHeldUnannounced(t, rig.handler, edit())
	testwait.UntilBeforeAnswer(t, "it read its body", row, served, body.wasRead)
	apitest.SeedExec(t, rig.database, "the first request's answer", `
		update request_keys set leased_at = null, status = 404, response = '{"error":"comment not found","code":"NOT_FOUND"}' where idempotency_key = $1
	`, key)
	rig.copyMessage(t, message)
	body.Free()
	answer := testwait.Receive(t, row+" to answer", served)
	requireMessageRefused(t, row, answer)
	if replayed := answer.Header().Get(contracts.IdempotencyReplayedHeader); replayed != "" {
		t.Errorf("%s is marked %s %q, want a refusal that replays nothing", row, contracts.IdempotencyReplayedHeader, replayed)
	}
}

type bothTracers struct{ first, second pgx.QueryTracer }

func (tracers bothTracers) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return tracers.second.TraceQueryStart(tracers.first.TraceQueryStart(ctx, conn, data), conn, data)
}

func (tracers bothTracers) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	tracers.first.TraceQueryEnd(ctx, conn, data)
	tracers.second.TraceQueryEnd(ctx, conn, data)
}

// TestAMessagesIDAnsweredAsAMissingCommentNamesItsCodeOnItsLine: a read of a comment by the id of a
// message no comment holds is answered as a comment that is not there, by the handler run at an id
// no row holds (answerAsUnheldID), and its access-log line names that answer's code as the line of a
// truly absent id does.
func TestAMessagesIDAnsweredAsAMissingCommentNamesItsCodeOnItsLine(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	database := storetest.Open(t)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database, Logger: logger})
	message := probeRig{handler: handler, database: database}.DirectMessage(t)
	for index, id := range []string{message, uuid.NewString()} {
		answer := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/comments/"+id, nil, "alice")
		code := apitest.RefusalCode(answer.Body.Bytes())
		if answer.Code != http.StatusNotFound || code != "COMMENT_NOT_FOUND" {
			t.Fatalf("GET /api/v2/comments/%s answered %d %s, want 404 COMMENT_NOT_FOUND", id, answer.Code, answer.Body.String())
		}
		if line := apitest.OneAccessLogLine(t, logged, index); !strings.Contains(line, " code="+code) {
			t.Errorf("the access-log line of GET /api/v2/comments/%s names no code=%s: %s", id, code, line)
		}
	}
}
