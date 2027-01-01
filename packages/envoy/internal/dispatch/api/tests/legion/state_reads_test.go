//go:build testhooks

package legion_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/clock/clocktest"
	legionwire "github.com/sjawhar/envoy/dispatchwire/legion"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

const checkInTestPath = "/api/v2/projects/" + apitest.BrokerTestProject + "/legion/check-in"

func checkInTestBody() map[string]any {
	return map[string]any{
		"build": "fixture-build", "podUid": "fixture-pod", "stateContract": 24,
		"stateId": "fixture-store", "stateRun": "fixture-run", "stateSeq": 1,
	}
}

func TestStateReadCheckInRenewsTheExactProjectAndGrantsOnce(t *testing.T) {
	t.Parallel()
	rig, caller := stateReadTestRig(t)
	rig.Broker.Says("daemon", testserver.LiveDaemonToken(caller.Jkt))
	pool, project := rig.Database.Pool, apitest.BrokerTestProject
	send := func() *httptest.ResponseRecorder {
		return rig.Serve(caller.Presenting(t, http.MethodPut, checkInTestPath, "daemon", checkInTestBody()))
	}
	apitest.WantStatus(t, "the first check-in registers without a pending request", send(), http.StatusNoContent)
	id := seedStateReadRequest(t, rig)
	granted := apitest.WantStatus(t, "the second check-in finds the pending request", send(), http.StatusOK)
	deadline := apitest.DecodeBody[struct {
		RequestID string    `json:"requestId"`
		UploadBy  time.Time `json:"uploadBy"`
	}](t, granted)
	if deadline.RequestID != id || deadline.UploadBy.IsZero() {
		t.Fatalf("grant = %+v, want the pending request %s with a deadline", deadline, id)
	}
	apitest.WantStatus(t, "a repeated check-in cannot renew or reuse the grant", send(), http.StatusNoContent)
	var build, pod, storeID, run string
	var contract, seq, epoch int64
	var checkedAt, expiresAt time.Time
	err := pool.QueryRow(t.Context(), `select build, pod_uid, state_contract, state_id, state_run,
		state_seq, epoch, last_check_in_at, lease_until from legion_daemon_check_ins where project = $1`, project).
		Scan(&build, &pod, &contract, &storeID, &run, &seq, &epoch, &checkedAt, &expiresAt)
	if err != nil || build != "fixture-build" || pod != "fixture-pod" || contract != 24 ||
		storeID != "fixture-store" || run != "fixture-run" || seq != 1 || epoch != 0 || expiresAt.Sub(checkedAt) != 90*time.Second {
		t.Fatalf("stored check-in = %q %q %d %q %q %d, epoch %d, time %s to %s, error %v",
			build, pod, contract, storeID, run, seq, epoch, checkedAt, expiresAt, err)
	}
}

func TestStateReadCheckInRefusesStaleFenceAndExpiredGrant(t *testing.T) {
	t.Parallel()
	rig, caller := stateReadTestRig(t)
	rig.Broker.Says("daemon", testserver.LiveDaemonToken(caller.Jkt))
	ctx, pool := t.Context(), rig.Database.Pool
	const project = apitest.BrokerTestProject
	id := seedStateReadRequest(t, rig)
	if _, err := pool.Exec(ctx, `update legion_state_read_requests set grant_by = clock_timestamp() where project = $1`, project); err != nil {
		t.Fatal(err)
	}
	if _, err := legion.RaiseFence(ctx, pool, project, 1, "legion-daemon:"+project, legion.RaiseHooks{}); err != nil {
		t.Fatal(err)
	}
	checkIn := func() *http.Request {
		return caller.Presenting(t, http.MethodPut, checkInTestPath, "daemon", checkInTestBody())
	}
	requireStateReadProblem(t, rig.Serve(checkIn()), http.StatusConflict, "STALE_EPOCH")
	var count int
	if err := pool.QueryRow(ctx, `select count(*) from legion_daemon_check_ins where project = $1`, project).Scan(&count); err != nil || count != 0 {
		t.Fatalf("stale daemon created %d check-in rows, read error %v", count, err)
	}
	current := checkIn()
	current.Header.Set("Legion-Epoch", project+"/1")
	apitest.WantStatus(t, "the current daemon renews without acquiring the expired grant", rig.Serve(current), http.StatusNoContent)
	upload := caller.Presenting(t, http.MethodPut, stateReadTestPath(id), "daemon", stateReadSnapshot())
	upload.Header.Set("Legion-Epoch", project+"/1")
	probe := &stateReadBodyProbe{ReadCloser: upload.Body}
	upload.Body = probe
	requireStateReadProblem(t, rig.Serve(upload), http.StatusConflict, "STATE_STALE")
	if probe.reads != 0 {
		t.Fatalf("an expired upload read its body %d times", probe.reads)
	}
}

func TestStateReadRoutesProveDaemonBeforeReadingBody(t *testing.T) {
	t.Parallel()
	rig, caller := stateReadTestRig(t)
	rig.Broker.Says("agent", apitest.LiveNamedToken(caller.Jkt))
	path := stateReadTestPath(uuid.NewString())

	accept := caller.Presenting(t, http.MethodPut, checkInTestPath, "agent", checkInTestBody())
	checkInBody := &stateReadBodyProbe{ReadCloser: accept.Body}
	accept.Body = checkInBody
	requireStateReadProblem(t, rig.Serve(accept), http.StatusForbidden, "ROLE_HOLDER_FORBIDDEN")
	if checkInBody.reads != 0 {
		t.Fatalf("the refused check-in read its body %d times", checkInBody.reads)
	}

	upload := caller.Presenting(t, http.MethodPut, path, "agent", map[string]any{})
	body := &stateReadBodyProbe{ReadCloser: upload.Body}
	upload.Body = body
	upload.Header.Set(contracts.IdempotencyKeyHeader, "must-not-spool-snapshot")
	requireStateReadProblem(t, rig.Serve(upload), http.StatusForbidden, "ROLE_HOLDER_FORBIDDEN")
	if body.reads != 0 {
		t.Fatalf("the refused upload read its body %d times", body.reads)
	}
}

func TestStateReadRoutesRequireTheProjectDaemonsProof(t *testing.T) {
	t.Parallel()
	rig, caller := stateReadTestRig(t)
	rig.Broker.Says("daemon", testserver.LiveDaemonToken(caller.Jkt))
	path := stateReadTestPath(seedStateReadRequest(t, rig))
	accept := func() *http.Request {
		return caller.Presenting(t, http.MethodPut, checkInTestPath, "daemon", checkInTestBody())
	}
	unsigned := accept()
	unsigned.Header.Del("DPoP")
	requireStateReadProblem(t, rig.Serve(unsigned), http.StatusUnauthorized, "BROKER_TOKEN_PROOF_INVALID")
	apitest.WantStatus(t, "the same daemon accepts with proof", rig.Serve(accept()), http.StatusOK)

	upload := func() *http.Request {
		return caller.Presenting(t, http.MethodPut, path, "daemon", stateReadSnapshot())
	}
	unsigned = upload()
	unsigned.Header.Del("DPoP")
	body := &stateReadBodyProbe{ReadCloser: unsigned.Body}
	unsigned.Body = body
	requireStateReadProblem(t, rig.Serve(unsigned), http.StatusUnauthorized, "BROKER_TOKEN_PROOF_INVALID")
	if body.reads != 0 {
		t.Fatalf("the upload without proof read its body %d times", body.reads)
	}
	apitest.WantStatus(t, "the same daemon uploads with proof", testserver.RecordRouteResponse(rig.Handler, upload()), http.StatusNoContent)
	duplicate := upload()
	probe := &stateReadBodyProbe{ReadCloser: duplicate.Body}
	duplicate.Body = probe
	requireStateReadProblem(t, rig.Serve(duplicate), http.StatusConflict, "STATE_STALE")
	if probe.reads != 0 {
		t.Fatalf("a second upload read its body %d times", probe.reads)
	}
}

func TestStateReadRoutesRefuseAnotherProjectsDaemon(t *testing.T) {
	t.Parallel()
	rig, caller := stateReadTestRig(t)
	const foreignProject = "FOREIGN"
	testserver.SeedProject(t, rig, foreignProject, "Another daemon project")
	rig.Broker.Says("foreign-daemon", testserver.LiveDaemonTokenOf(caller.Jkt, foreignProject))
	path := stateReadTestPath(seedStateReadRequest(t, rig))

	accept := caller.Presenting(t, http.MethodPut, checkInTestPath, "foreign-daemon", checkInTestBody())
	requireStateReadProblem(t, rig.Serve(accept), http.StatusForbidden, "PROJECT_SCOPE")

	upload := caller.Presenting(t, http.MethodPut, path, "foreign-daemon", map[string]any{})
	body := &stateReadBodyProbe{ReadCloser: upload.Body}
	upload.Body = body
	requireStateReadProblem(t, rig.Serve(upload), http.StatusForbidden, "PROJECT_SCOPE")
	if body.reads != 0 {
		t.Fatalf("a foreign daemon's upload read its body %d times", body.reads)
	}
}

func TestStateReadPreviousIntakeGenerationCannotFinishAnAcceptedRequest(t *testing.T) {
	t.Parallel()
	rig, caller := stateReadTestRig(t)
	rig.Broker.Says("daemon", testserver.LiveDaemonToken(caller.Jkt))
	id := seedStateReadRequest(t, rig)
	path := stateReadTestPath(id)
	accept := func() *http.Request {
		return caller.Presenting(t, http.MethodPut, checkInTestPath, "daemon", checkInTestBody())
	}
	apitest.WantStatus(t, "accept in the current intake generation", rig.Serve(accept()), http.StatusOK)
	if _, err := duty.AdvanceGeneration(t.Context(), rig.Database.Pool, "state-read-api-test"); err != nil {
		t.Fatal(err)
	}
	apitest.WantStatus(t, "check-in renews without granting an earlier intake request", rig.Serve(accept()), http.StatusNoContent)

	upload := caller.Presenting(t, http.MethodPut, path, "daemon", map[string]any{})
	body := &stateReadBodyProbe{ReadCloser: upload.Body}
	upload.Body = body
	requireStateReadProblem(t, rig.Serve(upload), http.StatusConflict, "STATE_STALE")
	if body.reads != 0 {
		t.Fatalf("a request of the previous intake generation read its body %d times", body.reads)
	}
}

func TestStateReadUploadRechecksTheDaemonFenceAfterReadingTheBody(t *testing.T) {
	t.Parallel()
	rig, caller := stateReadTestRig(t)
	rig.Broker.Says("daemon", testserver.LiveDaemonToken(caller.Jkt))
	id := seedStateReadRequest(t, rig)
	path := stateReadTestPath(id)
	const project = apitest.BrokerTestProject
	accept := caller.Presenting(t, http.MethodPut, checkInTestPath, "daemon", checkInTestBody())
	apitest.WantStatus(t, "accept at the unraised fence", rig.Serve(accept), http.StatusOK)
	upload := caller.Presenting(t, http.MethodPut, path, "daemon", stateReadSnapshot())
	body := &stateReadBodyProbe{ReadCloser: upload.Body, beforeFirst: func() {
		if _, err := legion.RaiseFence(t.Context(), rig.Database.Pool, project, 1, "legion-daemon:"+project, legion.RaiseHooks{}); err != nil {
			t.Fatalf("raise the fence while the upload body is being read: %v", err)
		}
	}}
	upload.Body = body
	requireStateReadProblem(t, testserver.RecordRouteResponse(rig.Handler, upload), http.StatusConflict, "STALE_EPOCH")
	if body.reads == 0 {
		t.Fatal("the upload was refused before it reached the body-read control")
	}
	var hasSnapshot bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `select snapshot is not null
		from legion_state_read_requests where project = $1 and request_id = $2`, project, id).Scan(&hasSnapshot); err != nil || hasSnapshot {
		t.Fatalf("the stale upload stored a snapshot: %t (read error %v)", hasSnapshot, err)
	}
}

func TestStateReadUploadRechecksTheCredentialBeforeStoring(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	snapshotWrite := apitest.NewHeldStatement(t, "update legion_state_read_requests set snapshot")
	snapshotWrite.When = func(context.Context, *pgx.Conn) bool {
		fake.Advance(apitest.RevokedWithin)
		return false
	}
	rig, caller := stateReadTestRigOn(t, testserver.TestServerOptions{Clock: fake, Tracer: snapshotWrite},
		func(options *ciphertoken.Options) { options.Now = fake.Now })
	rig.Broker.Says("daemon", testserver.LiveDaemonToken(caller.Jkt))
	id := seedStateReadRequest(t, rig)
	path := stateReadTestPath(id)
	accept := caller.Presenting(t, http.MethodPut, checkInTestPath, "daemon", checkInTestBody())
	apitest.WantStatus(t, "accept while the daemon credential is live", rig.Serve(accept), http.StatusOK)

	upload := caller.Presenting(t, http.MethodPut, path, "daemon", stateReadSnapshot())
	upload.Body = &stateReadBodyProbe{ReadCloser: upload.Body, beforeFirst: func() {
		requireStateReadTransfer(t, rig, id, false)
		rig.Broker.Says("daemon", ciphertoken.Introspection{Active: false})
	}}
	requireStateReadProblem(t, testserver.RecordRouteResponse(rig.Handler, upload), http.StatusUnauthorized, "BROKER_TOKEN_NOT_ACTIVE")
	requireStateReadTransfer(t, rig, id, false)
}

func TestStateReadUploadSharesTheLargeBodyLimits(t *testing.T) {
	t.Parallel()
	for _, capacity := range []string{"bytes exhausted", "handler room exhausted", "available"} {
		t.Run(capacity, func(t *testing.T) {
			t.Parallel()
			rig, caller := stateReadTestRig(t)
			rig.Broker.Says("daemon", testserver.LiveDaemonToken(caller.Jkt))
			pathID := seedStateReadRequest(t, rig)
			path := stateReadTestPath(pathID)
			accept := caller.Presenting(t, http.MethodPut, checkInTestPath, "daemon", checkInTestBody())
			apitest.WantStatus(t, "accept before reading the large body", rig.Serve(accept), http.StatusOK)

			bodies := api.ServerLargeBodiesForTest(rig.Served)
			switch capacity {
			case "bytes exhausted":
				bodies.MostKept = 3 * core.LargeBodyBytes
				if err := bodies.Keep(2 * core.LargeBodyBytes); err != nil {
					t.Fatalf("hold bytes for a competing body: %v", err)
				}
				defer bodies.GiveBack(2 * core.LargeBodyBytes)
			case "handler room exhausted":
				leave, err := bodies.Enter(t.Context(), core.LargeBodyRoom)
				if err != nil {
					t.Fatalf("hold room for a competing handler: %v", err)
				}
				defer leave()
				bodies.Wait = time.Millisecond
			}
			kept := bodies.Kept()
			upload := caller.Presenting(t, http.MethodPut, path, "daemon", stateReadSnapshot())
			payload, err := io.ReadAll(upload.Body)
			upload.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			payload = append(payload, strings.Repeat(" ", core.LargeBodyBytes+1)...)
			body := &stateReadBodyProbe{ReadCloser: io.NopCloser(bytes.NewReader(payload)), beforeFirst: func() {
				requireStateReadTransfer(t, rig, pathID, false)
			}}
			upload.Body, upload.ContentLength = body, int64(len(payload))
			response := testserver.RecordRouteResponse(rig.Handler, upload)
			if capacity == "available" {
				apitest.WantStatus(t, "upload with spare capacity", response, http.StatusNoContent)
			} else {
				requireStateReadProblem(t, response, http.StatusServiceUnavailable, "REQUEST_BODIES_BUSY")
				if response.Header().Get("Retry-After") == "" {
					t.Error("the overload refusal has no Retry-After")
				}
			}
			if body.reads == 0 {
				t.Fatal("the transfer never reached its first body read")
			}
			requireStateReadTransfer(t, rig, pathID, capacity == "available")
			if got := bodies.Kept(); got != kept {
				t.Errorf("the upload left %d bytes accounted, want %d", got, kept)
			}
		})
	}
}

func TestStateReadUploadRequiresAWholeObservedSnapshot(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		edit func(map[string]any)
	}{
		{name: "missing issues", edit: func(body map[string]any) { delete(body, "issues") }},
		{name: "null issues", edit: func(body map[string]any) { body["issues"] = nil }},
		{name: "missing admission", edit: func(body map[string]any) { delete(body, "admission") }},
		{name: "null admission", edit: func(body map[string]any) { body["admission"] = nil }},
		{name: "empty issues with admission"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, caller := stateReadTestRig(t)
			rig.Broker.Says("daemon", testserver.LiveDaemonToken(caller.Jkt))
			id := seedStateReadRequest(t, rig)
			path := stateReadTestPath(id)
			accept := caller.Presenting(t, http.MethodPut, checkInTestPath, "daemon", checkInTestBody())
			apitest.WantStatus(t, "accept before reading the snapshot", rig.Serve(accept), http.StatusOK)
			body := stateReadSnapshot()
			if row.edit != nil {
				row.edit(body)
			}
			upload := caller.Presenting(t, http.MethodPut, path, "daemon", body)
			response := testserver.RecordRouteResponse(rig.Handler, upload)
			if row.edit == nil {
				apitest.WantStatus(t, "store a complete snapshot with empty issues", response, http.StatusNoContent)
			} else {
				requireStateReadProblem(t, response, http.StatusBadRequest, "INVALID_JSON")
			}
			requireStateReadTransfer(t, rig, id, row.edit == nil)
		})
	}
}

func stateReadSnapshot() map[string]any {
	return map[string]any{
		"daemon":   map[string]any{"project": apitest.BrokerTestProject, "stateId": "fixture-store", "stateRun": "fixture-run", "stateSeq": 1},
		"settings": map[string]any{"dispatch_url": apitest.TestServerURL},
		"admission": map[string]any{
			"cap": 1, "active": []string{}, "waiting": []string{}, "trees": []string{}, "blocked": []any{}, "held": []any{},
		},
		"issues": map[string]any{},
	}
}

func requireStateReadTransfer(t *testing.T, rig *testserver.BrokerTokenRig, id string, wantSnapshot bool) {
	t.Helper()
	var uploading, hasSnapshot bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `select uploading, snapshot is not null
		from legion_state_read_requests where project = $1 and request_id = $2 for update nowait`,
		apitest.BrokerTestProject, id).Scan(&uploading, &hasSnapshot); err != nil {
		t.Fatalf("read the upload reservation without waiting on a transaction: %v", err)
	}
	if !uploading || hasSnapshot != wantSnapshot {
		t.Fatalf("uploading = %t, snapshot stored = %t, want true and %t", uploading, hasSnapshot, wantSnapshot)
	}
}

func TestStateReadUploadRefusesTruncatedAndOversizedBodies(t *testing.T) {
	t.Parallel()
	rig, caller := stateReadTestRig(t)
	rig.Broker.Says("daemon", testserver.LiveDaemonToken(caller.Jkt))
	id := seedStateReadRequest(t, rig)
	path := stateReadTestPath(id)
	accept := caller.Presenting(t, http.MethodPut, checkInTestPath, "daemon", checkInTestBody())
	apitest.WantStatus(t, "accept the bounded upload", rig.Serve(accept), http.StatusOK)
	upload := caller.Presenting(t, http.MethodPut, path, "daemon", map[string]any{})
	body := &stateReadBodyProbe{ReadCloser: upload.Body}
	upload.Body = body
	upload.ContentLength = legionwire.StateReadMaxBytes + 1
	requireStateReadProblem(t, rig.Serve(upload), http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE")
	if body.reads != 0 {
		t.Fatalf("the declared oversized upload read its body %d times", body.reads)
	}

	upload = caller.Presenting(t, http.MethodPut, path, "daemon", map[string]any{})
	upload.Body.Close()
	upload.Body = io.NopCloser(bytes.NewBufferString(`{"daemon":`))
	upload.ContentLength = -1
	requireStateReadProblem(t, testserver.RecordRouteResponse(rig.Handler, upload), http.StatusBadRequest, "INVALID_JSON")
	var hasSnapshot bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `select snapshot is not null
		from legion_state_read_requests where project = $1 and request_id = $2`,
		apitest.BrokerTestProject, id).Scan(&hasSnapshot); err != nil || hasSnapshot {
		t.Fatalf("an invalid body stored a snapshot: %t (read error %v)", hasSnapshot, err)
	}
}

func TestStateReadUploadStopsBlockedBodyAtReservationDeadline(t *testing.T) {
	t.Parallel()
	rig, caller := stateReadTestRig(t)
	rig.Broker.Says("daemon", testserver.LiveDaemonToken(caller.Jkt))
	pool := rig.Database.Pool
	id := seedStateReadRequest(t, rig)
	path := stateReadTestPath(id)
	accept := caller.Presenting(t, http.MethodPut, checkInTestPath, "daemon", checkInTestBody())
	reply := apitest.WantStatus(t, "accept the state read", rig.Serve(accept), http.StatusOK)
	accepted := apitest.DecodeBody[legionwire.StateReadGrant](t, reply)
	if accepted.UploadBy.IsZero() {
		t.Fatal("acceptance omitted uploadBy")
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr = apitest.BrokerTestAddress
		rig.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	upload := caller.Presenting(t, http.MethodPut, path, "daemon", nil)
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `update legion_state_read_requests
		set upload_by = clock_timestamp() + interval '3 seconds' where project = $1 and request_id = $2`,
		apitest.BrokerTestProject, id); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(conn, "PUT %s HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: 20\r\nExpect: 100-continue\r\nIdempotency-Key: must-not-spool-snapshot\r\nAuthorization: %s\r\nDPoP: %s\r\n\r\n",
		path, upload.Host, upload.Header.Get("Authorization"), upload.Header.Get("DPoP")); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	interim, err := http.ReadResponse(reader, upload)
	if err != nil {
		t.Fatal(err)
	}
	interim.Body.Close()
	if interim.StatusCode != http.StatusContinue {
		t.Fatalf("before the upload deadline, got %s, want 100 Continue", interim.Status)
	}
	var reserved bool
	if err := pool.QueryRow(t.Context(), `select uploading from legion_state_read_requests
		where project = $1 and request_id = $2`, apitest.BrokerTestProject, id).Scan(&reserved); err != nil || !reserved {
		t.Fatalf("before the first body read, uploading = %v, error = %v", reserved, err)
	}

	response, err := http.ReadResponse(reader, upload)
	if err != nil {
		t.Fatalf("wait for the server to end the blocked upload: %v", err)
	}
	defer response.Body.Close()
	var problem struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(response.Body).Decode(&problem); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusConflict || problem.Code != "STATE_STALE" || response.Header.Get("Content-Type") != "application/problem+json" {
		t.Fatalf("blocked upload answered %s, %q, %q; want 409 STATE_STALE as a problem", response.Status, problem.Code, response.Header.Get("Content-Type"))
	}
}

func seedStateReadRequest(t *testing.T, rig *testserver.BrokerTokenRig) string {
	t.Helper()
	pool := rig.Database.Pool
	fence, err := duty.AdvanceGeneration(t.Context(), pool, "state-read-api-test")
	if err != nil {
		t.Fatal(err)
	}
	lease, cancel := duty.WithFence(t.Context(), fence)
	defer cancel()
	name, generation, _ := duty.FenceIdentity(lease)
	id := uuid.NewString()
	if _, err := pool.Exec(t.Context(), `insert into legion_state_read_requests
		(project, request_id, lease, generation, grant_by)
		values ($1, $2, $3, $4, clock_timestamp() + interval '45 seconds')`,
		apitest.BrokerTestProject, id, name, generation); err != nil {
		t.Fatal(err)
	}
	return id
}

func stateReadTestRig(t *testing.T) (*testserver.BrokerTokenRig, *testserver.BrokerCaller) {
	t.Helper()
	return stateReadTestRigOn(t, testserver.TestServerOptions{})
}

func stateReadTestRigOn(t *testing.T, options testserver.TestServerOptions, brokerOptions ...func(*ciphertoken.Options)) (*testserver.BrokerTokenRig, *testserver.BrokerCaller) {
	t.Helper()
	options.IssueCreateScope = true
	rig := testserver.NewBrokerTokenRigOn(t, options, brokerOptions...)
	response := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": apitest.BrokerTestProject, "name": "State read"})
	apitest.WantStatus(t, "create the daemon's project", response, http.StatusCreated)
	return rig, testserver.NewBrokerCaller(t)
}

func stateReadTestPath(id string) string {
	return "/api/v2/projects/" + apitest.BrokerTestProject + "/legion/state-reads/" + id
}

func requireStateReadProblem(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if got := response.Header().Get("Content-Type"); got != "application/problem+json" {
		t.Fatalf("Content-Type = %q, body = %s", got, response.Body.String())
	}
	apitest.RequireRefused(t, response, status, code)
}

type stateReadBodyProbe struct {
	io.ReadCloser
	reads       int
	beforeFirst func()
}

func (r *stateReadBodyProbe) Read(p []byte) (int, error) {
	if r.reads == 0 && r.beforeFirst != nil {
		r.beforeFirst()
	}
	r.reads++
	return r.ReadCloser.Read(p)
}
