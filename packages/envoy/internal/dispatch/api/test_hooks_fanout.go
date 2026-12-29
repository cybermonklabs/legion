package api

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pglisten"
)

const (
	testHooksChannel            = "dispatch_test_hooks"
	testHookAcksChannel         = "dispatch_test_hook_acks"
	testHookLockNamespace int32 = 0x484F4F4B
	testHookTimeout             = 10 * time.Second
	testHookPoll                = 100 * time.Millisecond
	testHookPartBytes           = 7900
	testHookMaxCallBytes        = 6*(maxJSONRequestBytes+contracts.AgentStreamHistoryCursorBytes) + 1024
	testHookMaxParts            = int((testHookMaxCallBytes + testHookPartBytes - 4) / (testHookPartBytes - 3))
)

const (
	hookDisconnectSockets = "live.disconnect"
	hookRotateSockets     = "live.rotate"
	hookQuiesceDocuments  = "artifacts.quiesce"
	hookPublishFrame      = "agents.publish"
	hookForgetDatabase    = "database.forget"
)

type testHookCall struct {
	Hook       string `json:"hook"`
	Session    string `json:"session,omitempty"`
	As         string `json:"as,omitempty"`
	Before     string `json:"before,omitempty"`
	Frame      string `json:"frame,omitempty"`
	Responding bool   `json:"responding,omitempty"`
}

type testHookAck struct {
	ID      string          `json:"id"`
	Key     int32           `json:"key"`
	Process string          `json:"process,omitempty"`
	Status  int             `json:"status"`
	Body    json.RawMessage `json:"body,omitempty"`
}

type testHookFanout struct {
	server   *server
	lifetime context.Context
	running  sync.WaitGroup

	mu      sync.Mutex
	key     int32
	partial map[string]*testHookParts
	waiting map[string]*testHookWait
}

type testHookParts struct {
	pieces []string
	have   int
}

type testHookWait struct {
	acks      map[string]testHookAck
	byProcess bool
	arrived   chan struct{}
}

func startTestHookFanout(s *server, lifetime context.Context) *testHookFanout {
	fanout := &testHookFanout{
		server:   s,
		lifetime: lifetime,
		partial:  map[string]*testHookParts{},
		waiting:  map[string]*testHookWait{},
	}
	listener := &pglisten.Listener{
		Owner:    "dispatch",
		Dial:     fanout.dial,
		Channels: []string{testHooksChannel, testHookAcksChannel, processes.DeregisteredChannel},
		OnNotify: fanout.onNotify,
	}
	fanout.running.Add(1)
	go func() { defer fanout.running.Done(); listener.Run(lifetime) }()
	return fanout
}

func (f *testHookFanout) wait() { f.running.Wait() }

func (f *testHookFanout) dial(ctx context.Context) (*pgx.Conn, error) {
	f.mu.Lock()
	f.key = 0
	clear(f.partial)
	f.mu.Unlock()
	conn, err := f.server.deps.Store.Pool.Dedicated(ctx, store.TestHooksListenerApplicationName)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, pglisten.DefaultPingTimeout)
	defer cancel()
	key := int32(conn.PgConn().PID())
	var held bool
	if _, err = conn.Exec(ctx, "listen "+testHooksChannel+"; listen "+testHookAcksChannel+"; listen "+processes.DeregisteredChannel); err == nil {
		err = conn.QueryRow(ctx, `select pg_try_advisory_lock($1, $2)`, testHookLockNamespace, key).Scan(&held)
	}
	if err == nil && !held {
		err = fmt.Errorf("test-hook lock %d is held by another connection", key)
	}
	if err != nil {
		closeCtx, cancelClose := context.WithTimeout(context.Background(), pglisten.DefaultPingTimeout)
		defer cancelClose()
		_ = conn.Close(closeCtx)
		return nil, fmt.Errorf("take the test-hook lock: %w", err)
	}
	f.mu.Lock()
	f.key = key
	f.mu.Unlock()
	return conn, nil
}

func (f *testHookFanout) onNotify(channel, payload string) {
	switch channel {
	case testHooksChannel:
		f.heard(payload)
	case testHookAcksChannel:
		f.acknowledged(payload)
	case processes.DeregisteredChannel:
		f.processDeregistered(payload)
	}
}

func (f *testHookFanout) heard(payload string) {
	id, part, parts, piece, ok := parseTestHookPart(payload)
	if !ok {
		slog.Warn("dispatch: a test-hook notification is malformed; ignored", "payload_bytes", len(payload))
		return
	}
	if parts > testHookMaxParts {
		slog.Warn("dispatch: a test-hook notification names more parts than any call is split into; ignored",
			"call", id, "parts", parts, "max_parts", testHookMaxParts)
		return
	}
	f.mu.Lock()
	partial := f.partial[id]
	if partial == nil {
		partial = &testHookParts{pieces: make([]string, parts)}
		f.partial[id] = partial
	}
	if len(partial.pieces) != parts || partial.pieces[part-1] != "" {
		delete(f.partial, id)
		f.mu.Unlock()
		slog.Warn("dispatch: a test-hook call's parts disagree; ignored", "call", id)
		return
	}
	partial.pieces[part-1] = piece
	partial.have++
	whole := partial.have == parts
	if whole {
		delete(f.partial, id)
	}
	key := f.key
	f.mu.Unlock()
	if !whole {
		return
	}
	ack := testHookAck{ID: id, Key: key, Status: http.StatusOK}
	var call testHookCall
	if err := json.Unmarshal([]byte(strings.Join(partial.pieces, "")), &call); err != nil {
		ack.Status, ack.Body = testHookFailure(http.StatusInternalServerError, "TEST_HOOK_FAILED", "process "+strconv.Itoa(int(key))+" could not read the call: "+err.Error())
	} else {
		if call.Hook == hookForgetDatabase && f.server.deps.TestHookProcessID != nil {
			ack.Process = f.server.deps.TestHookProcessID()
		}
		ctx, cancel := context.WithTimeout(f.lifetime, testHookTimeout)
		ack.Status, ack.Body = f.server.runTestHook(ctx, call)
		cancel()
	}
	f.acknowledge(ack)
}

func (f *testHookFanout) acknowledge(ack testHookAck) {
	payload, err := json.Marshal(ack)
	if err == nil && len(payload) > testHookPartBytes {
		ack.Status, ack.Body = testHookFailure(http.StatusInternalServerError, "TEST_HOOK_FAILED",
			fmt.Sprintf("process %d answered the hook %d with a body too long for a notification", ack.Key, ack.Status))
		payload, err = json.Marshal(ack)
	}
	if err != nil {
		slog.Warn("dispatch: encode a test-hook acknowledgement", "call", ack.ID, "error", err)
		return
	}
	ctx, cancel := context.WithTimeout(f.lifetime, testHookTimeout)
	defer cancel()
	if _, err := f.server.deps.Store.Pool.Exec(ctx, `select pg_notify($1, $2)`, testHookAcksChannel, string(payload)); err != nil {
		slog.Warn("dispatch: send a test-hook acknowledgement", "call", ack.ID, "error", err)
	}
}

func (f *testHookFanout) acknowledged(payload string) {
	var ack testHookAck
	if err := json.Unmarshal([]byte(payload), &ack); err != nil {
		slog.Warn("dispatch: a test-hook acknowledgement is malformed; ignored", "error", err)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if wait := f.waiting[ack.ID]; wait != nil {
		key := strconv.Itoa(int(ack.Key))
		if wait.byProcess {
			key = ack.Process
		}
		wait.acks[key] = ack
		signal(wait.arrived)
	}
}

func (f *testHookFanout) processDeregistered(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, wait := range f.waiting {
		if !wait.byProcess {
			continue
		}
		if _, acked := wait.acks[id]; !acked {
			wait.acks[id] = testHookAck{Status: http.StatusOK}
			signal(wait.arrived)
		}
	}
}

func (f *testHookFanout) call(ctx context.Context, call testHookCall) (int, []byte) {
	encoded, err := json.Marshal(call)
	if err != nil {
		return testHookFailure(http.StatusInternalServerError, "TEST_HOOK_FAILED", "encode the call: "+err.Error())
	}
	id := rand.Text()
	parts := splitTestHookCall(id, string(encoded))
	ctx, cancel := f.server.clock().WithTimeout(ctx, testHookTimeout)
	defer cancel()

	forget := call.Hook == hookForgetDatabase
	wait := &testHookWait{
		acks: map[string]testHookAck{}, arrived: make(chan struct{}, 1),
		byProcess: forget && f.server.deps.TestHookProcessID != nil,
	}
	f.mu.Lock()
	f.waiting[id] = wait
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		delete(f.waiting, id)
		f.mu.Unlock()
	}()

	awaited, err := f.awaitOwnLock(ctx)
	if err != nil {
		return f.unanswered(ctx, err, "this process's test-hook listener did not take its lock")
	}
	participant := "listener backend PID"
	if wait.byProcess {
		participant = "registration ID"
		awaited, err = f.registeredProcesses(ctx)
		if err != nil {
			return f.unanswered(ctx, err, "the test-hook processes could not be read from the registry")
		}
		if !slices.Contains(awaited, f.server.deps.TestHookProcessID()) {
			return testHookFailure(http.StatusServiceUnavailable, "TEST_HOOK_UNAVAILABLE",
				"the process answering the forget hook is absent from the serving registry")
		}
	}
	if err := pgx.BeginFunc(ctx, f.server.deps.Store.Pool, func(tx pgx.Tx) error {
		for _, part := range parts {
			if _, err := tx.Exec(ctx, `select pg_notify($1, $2)`, testHooksChannel, part); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return f.unanswered(ctx, err, "the call could not be sent")
	}

	timedOut := func(missing []string) (int, []byte) {
		if !forget {
			return testHookFailure(http.StatusGatewayTimeout, "TEST_HOOK_TIMEOUT",
				fmt.Sprintf("no acknowledgement within %v from the test-hook process(es) holding lock key %s (each key is the backend pid of that process's listening connection)",
					testHookTimeout, strings.Join(missing, ", ")))
		}
		return testHookFailure(http.StatusGatewayTimeout, "TEST_HOOK_TIMEOUT",
			fmt.Sprintf("no acknowledgement from test-hook process(es) by %s: %s", participant, strings.Join(missing, ", ")))
	}
	var poll *clock.Ticker
	var pollC <-chan time.Time
	if !forget {
		poll = clock.NewTicker(f.server.clock(), testHookPoll, false)
		defer poll.Stop()
		pollC = poll.C()
	}
	polled := false
	for {
		f.mu.Lock()
		var missing []string
		var failed *testHookAck
		for _, key := range awaited {
			ack, acked := wait.acks[key]
			switch {
			case !acked:
				missing = append(missing, key)
			case ack.Status != http.StatusOK && failed == nil:
				failed = &ack
			}
		}
		f.mu.Unlock()
		if len(missing) == 0 {
			if failed != nil {
				return failed.Status, failed.Body
			}
			return http.StatusOK, nil
		}
		if polled {
			poll.Next()
			polled = false
		}
		select {
		case <-wait.arrived:
		case <-pollC:
			poll.Took()
			held, err := f.heldKeys(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return timedOut(missing)
				}
				return f.unanswered(ctx, err, "the processes holding a test-hook lock could not be read")
			}
			awaited = slices.DeleteFunc(awaited, func(key string) bool { return !slices.Contains(held, key) })
			polled = true
		case <-ctx.Done():
			return timedOut(missing)
		}
	}
}

func (f *testHookFanout) awaitOwnLock(ctx context.Context) ([]string, error) {
	for {
		held, err := f.heldKeys(ctx)
		if err != nil {
			return nil, err
		}
		f.mu.Lock()
		own := f.key
		f.mu.Unlock()
		if own != 0 && slices.Contains(held, strconv.Itoa(int(own))) {
			return held, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(testHookPoll):
		}
	}
}

func (f *testHookFanout) heldKeys(ctx context.Context) ([]string, error) {
	rows, err := f.server.deps.Store.Pool.Query(ctx, `
		select objid::text
		from pg_locks
		where locktype = 'advisory' and objsubid = 2 and granted
		  and classid::bigint = $1
		  and database = (select oid from pg_database where datname = current_database())`,
		int64(testHookLockNamespace))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (f *testHookFanout) registeredProcesses(ctx context.Context) ([]string, error) {
	rows, err := f.server.deps.Store.Pool.Query(ctx, `select instance::text from server_processes order by instance`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (f *testHookFanout) unanswered(ctx context.Context, err error, what string) (int, []byte) {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		f.mu.Lock()
		own := f.key
		f.mu.Unlock()
		return testHookFailure(http.StatusGatewayTimeout, "TEST_HOOK_TIMEOUT",
			fmt.Sprintf("%s within %v (lock key %d)", what, testHookTimeout, own))
	}
	return testHookFailure(http.StatusServiceUnavailable, "TEST_HOOK_UNAVAILABLE", what+": "+err.Error())
}

type testHookOK struct {
	OK bool `json:"ok"`
}

func (s *server) runTestHookEverywhere(w http.ResponseWriter, r *http.Request, call testHookCall) {
	var status int
	var body []byte
	if s.testHooks == nil {
		status, body = s.runTestHook(r.Context(), call)
	} else {
		status, body = s.testHooks.call(r.Context(), call)
	}
	if status == http.StatusOK {
		WriteJSON(w, http.StatusOK, testHookOK{OK: true})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func (s *server) runTestHook(ctx context.Context, call testHookCall) (int, []byte) {
	switch call.Hook {
	case hookDisconnectSockets:
		s.shutAllLiveSockets(gws.CloseServiceRestart, "")
	case hookRotateSockets:
		s.shutAllLiveSockets(contracts.LiveSocketMaxAgeClose, liveSocketMaxAgeReason)
	case hookQuiesceDocuments:
		if err := s.deps.Docs.Quiesce(ctx); err != nil {
			answer := &errorAnswer{header: http.Header{}}
			s.writeHandlerError(answer, nil, err)
			return answer.status, answer.body.Bytes()
		}
		if memory, ok := s.deps.AgentStream.(*agentstream.Memory); ok {
			memory.ResetAnswers()
		}
		s.deps.IdentityCache.ForgetAll()
	case hookForgetDatabase:
		s.forgetDatabaseReads()
	case hookPublishFrame:
		if set := s.deps.ProcessRoles; set != 0 && !set.Has(roles.API) {
			break
		}
		memory, ok := s.deps.AgentStream.(*agentstream.Memory)
		if !ok {
			return testHookFailure(http.StatusServiceUnavailable, "STREAM_UNAVAILABLE",
				"a process's relay takes frames from sessions, not from a test hook")
		}
		switch call.As {
		case "replay":
			memory.SetReplay(call.Session, agentstream.Frame(call.Frame))
		case "history":
			memory.SetHistory(call.Session, call.Before, agentstream.Frame(call.Frame))
		case "drop":
			memory.Drop(call.Session)
		case "responder":
			memory.SetResponder(call.Session, call.Responding)
		default:
			memory.Publish(call.Session, agentstream.Frame(call.Frame))
		}
	default:
		return testHookFailure(http.StatusInternalServerError, "TEST_HOOK_FAILED", "a process does not know the hook "+call.Hook)
	}
	return http.StatusOK, nil
}

func testHookFailure(status int, code, message string) (int, []byte) {
	body, _ := json.Marshal(errorBody{Code: code, Error: message})
	return status, body
}

func splitTestHookCall(id, encoded string) []string {
	var pieces []string
	for len(encoded) > testHookPartBytes {
		cut := testHookPartBytes
		for !utf8.RuneStart(encoded[cut]) {
			cut--
		}
		pieces = append(pieces, encoded[:cut])
		encoded = encoded[cut:]
	}
	pieces = append(pieces, encoded)
	parts := make([]string, len(pieces))
	for index, piece := range pieces {
		parts[index] = fmt.Sprintf("%s %d %d %s", id, index+1, len(pieces), piece)
	}
	return parts
}

func parseTestHookPart(payload string) (id string, part, parts int, piece string, ok bool) {
	fields := strings.SplitN(payload, " ", 4)
	if len(fields) != 4 {
		return "", 0, 0, "", false
	}
	part, partErr := strconv.Atoi(fields[1])
	parts, partsErr := strconv.Atoi(fields[2])
	if partErr != nil || partsErr != nil || parts < 1 || part < 1 || part > parts {
		return "", 0, 0, "", false
	}
	return fields[0], part, parts, fields[3], true
}
