package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// transactionRuleRows is what a delete or a restore of the document could have written, read
// from the database: the document's row, its row of artifact_deletions, its stored appends
// (doc_updates), the events of its issue and of the document, and among those the artifact.removed
// events that carry the document.
type transactionRuleRows struct {
	Artifacts, Deletions, Updates, Events, Removals int
}

func readTransactionRuleRows(t *testing.T, database *store.Store, issueKey, artifactID string) transactionRuleRows {
	t.Helper()
	var rows transactionRuleRows
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*)::int from artifacts where id = $2::uuid),
			(select count(*)::int from artifact_deletions where artifact_id = $2::uuid),
			(select count(*)::int from doc_updates where artifact_id = $2::uuid),
			(select count(*)::int from events where issue_key = $1 or artifact_id = $2::uuid),
			(select count(*)::int from events
				where issue_key = $1 and type = 'artifact.removed' and payload->'artifact'->>'id' = $2::text)
	`, issueKey, artifactID).Scan(&rows.Artifacts, &rows.Deletions, &rows.Updates, &rows.Events, &rows.Removals); err != nil {
		t.Fatalf("read the rows of the document %s: %v", artifactID, err)
	}
	return rows
}

// transactionRuleWrites are the calls R10 of dispatch://INFRA-9179/spec bounds, each sent for the
// document artifactID through handler.
var transactionRuleWrites = []struct {
	name string
	send func(t *testing.T, handler http.Handler, artifactID string) *httptest.ResponseRecorder
}{
	{name: "a delete", send: removeDocument},
}

// R10 of dispatch://INFRA-9179/spec: a delete of a document runs under the bound of one server
// transaction (serverTransactionBound), counted from before the issue's owner lock, with
// Postgres's own limits set before that lock. The call reaches Postgres through a proxy that
// refuses every cancel request (postgresProxy), so only those limits can end its transaction on
// the server.
//
// Lock: a second transaction holds the issue's owner lock past the bound. The call answers 503
// TRANSACTION_TIMEOUT within the bound plus half a second and writes nothing, and by then Postgres
// holds no session or lock of its backend, while the owner lock is still held.
//
// Late lock wait: the owner lock is let go 3 s into the bound (lateLockWaitStart), and a second
// transaction holds the document's room lock past the bound, so the call's last wait starts late.
// The same answer, by the same time, and the backend gone by then too, so a later writer of the
// issue takes its owner lock: a limit counted from each wait, rather than from the transaction's
// start, would hold the backend there until 3 s past the bound.
//
// Commit: the proxy passes the call's COMMIT to Postgres and drops Postgres's answer to it. The
// call answers 503 TRANSACTION_OUTCOME_UNKNOWN, the removal stands, and the call sent again makes
// no second change: one change and one event of the two calls.
func TestDeleteAndRestoreMeetTheTransactionRule(t *testing.T) {
	// Not parallel: it holds each answer to a wall-clock bound, serverTransactionBound plus half a
	// second, which the package's parallel tests can make a loaded machine miss.
	limit := serverTransactionBound + 500*time.Millisecond
	for _, write := range transactionRuleWrites {
		t.Run(write.name+": lock", func(t *testing.T) {
			ctx := t.Context()
			handler, database, deps := newTestServer(t, testServerOptions{settle: pastTheRun})
			issue := createInteractionIssue(t, handler, "BOUND", "A write behind a held owner lock", "# Spec\n")
			document := emptyDocument(t, handler, issue.Key, "Draft notes")
			before := readTransactionRuleRows(t, database, issue.Key, document.ID)

			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction holding the issue's owner lock: %v", err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			if err := store.LockOwner(ctx, holder, store.IssueOwner(issue.Key)); err != nil {
				t.Fatalf("hold the issue's owner lock: %v", err)
			}

			proxy := newPostgresProxy(t, deps)
			callHandler, callPID := proxiedConnectionHandler(t, deps, proxy)
			started := time.Now()
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- write.send(t, callHandler, document.ID) }()
			if response, early := storetest.WaitForQueuedBehind(t, holder, callPID, answered); early {
				t.Fatalf("%s answered before it queued behind the issue's owner lock: status=%d body=%s",
					write.name, response.Code, response.Body.String())
			}
			response := answerWithin(t, write.name+" while the issue's owner lock stayed held", started, limit, answered)
			took := time.Since(started)
			if code, _ := refusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "TRANSACTION_TIMEOUT" {
				t.Fatalf("%s behind the held owner lock: status=%d body=%s, want 503 TRANSACTION_TIMEOUT",
					write.name, response.Code, response.Body.String())
			}
			if took < serverTransactionBound {
				t.Fatalf("%s answered 503 TRANSACTION_TIMEOUT after %s, before the bound of %s ran out",
					write.name, took, serverTransactionBound)
			}
			requireBackendGoneBy(t, database, callPID, started.Add(limit))

			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("let the issue's owner lock go: %v", err)
			}
			if after := readTransactionRuleRows(t, database, issue.Key, document.ID); after != before {
				t.Fatalf("%s that answered 503 TRANSACTION_TIMEOUT changed the document's rows from %+v to %+v",
					write.name, before, after)
			}
		})

		t.Run(write.name+": late lock wait", func(t *testing.T) {
			ctx := t.Context()
			handler, database, deps := newTestServer(t, testServerOptions{settle: pastTheRun})
			issue := createInteractionIssue(t, handler, "BOUND", "A write whose last lock wait starts late", "# Spec\n")
			document := emptyDocument(t, handler, issue.Key, "Draft notes")
			before := readTransactionRuleRows(t, database, issue.Key, document.ID)

			room, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction holding the document's room lock: %v", err)
			}
			defer func() { _ = room.Rollback(context.Background()) }()
			if err := docs.LockDocumentRoom(ctx, room, document.ID); err != nil {
				t.Fatalf("hold the document's room lock: %v", err)
			}
			owner, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction holding the issue's owner lock: %v", err)
			}
			defer func() { _ = owner.Rollback(context.Background()) }()
			if err := store.LockOwner(ctx, owner, store.IssueOwner(issue.Key)); err != nil {
				t.Fatalf("hold the issue's owner lock: %v", err)
			}

			proxy := newPostgresProxy(t, deps)
			callHandler, callPID := proxiedConnectionHandler(t, deps, proxy)
			started := time.Now()
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- write.send(t, callHandler, document.ID) }()
			if response, early := storetest.WaitForQueuedBehind(t, owner, callPID, answered); early {
				t.Fatalf("%s answered before it queued behind the issue's owner lock: status=%d body=%s",
					write.name, response.Code, response.Body.String())
			}
			late := time.NewTimer(time.Until(started.Add(lateLockWaitStart)))
			defer late.Stop()
			select {
			case <-late.C:
			case response := <-answered:
				t.Fatalf("%s answered while the issue's owner lock was held, before %s of its bound: status=%d body=%s",
					write.name, lateLockWaitStart, response.Code, response.Body.String())
			}
			if err := owner.Rollback(ctx); err != nil {
				t.Fatalf("let the issue's owner lock go: %v", err)
			}
			if response, early := storetest.WaitForQueuedBehind(t, room, callPID, answered); early {
				t.Fatalf("%s answered before it queued behind the document's room lock: status=%d body=%s",
					write.name, response.Code, response.Body.String())
			}
			response := answerWithin(t, write.name+" whose wait for the room lock began late", started, limit, answered)
			took := time.Since(started)
			if code, _ := refusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "TRANSACTION_TIMEOUT" {
				t.Fatalf("%s behind the held room lock: status=%d body=%s, want 503 TRANSACTION_TIMEOUT",
					write.name, response.Code, response.Body.String())
			}
			if took < serverTransactionBound {
				t.Fatalf("%s answered 503 TRANSACTION_TIMEOUT after %s, before the bound of %s ran out",
					write.name, took, serverTransactionBound)
			}
			requireBackendGoneBy(t, database, callPID, started.Add(limit))
			requireOwnerLockFree(t, database, issue.Key)

			if err := room.Rollback(ctx); err != nil {
				t.Fatalf("let the document's room lock go: %v", err)
			}
			if after := readTransactionRuleRows(t, database, issue.Key, document.ID); after != before {
				t.Fatalf("%s that answered 503 TRANSACTION_TIMEOUT changed the document's rows from %+v to %+v",
					write.name, before, after)
			}
		})

		t.Run(write.name+": commit", func(t *testing.T) {
			handler, database, deps := newTestServer(t, testServerOptions{settle: pastTheRun})
			issue := createInteractionIssue(t, handler, "BOUND", "A write whose commit answer is lost", "# Spec\n")
			document := emptyDocument(t, handler, issue.Key, "Draft notes")
			before := readTransactionRuleRows(t, database, issue.Key, document.ID)

			proxy := newPostgresProxy(t, deps)
			callHandler, callPID := proxiedConnectionHandler(t, deps, proxy)
			proxy.dropNextCommitAnswerOf(callPID)
			started := time.Now()
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- write.send(t, callHandler, document.ID) }()
			response := answerWithin(t, write.name+" whose COMMIT's answer the proxy drops", started, limit, answered)
			select {
			case <-proxy.commitAnswerDropped:
			default:
				t.Fatalf("%s answered status=%d body=%s, and the proxy dropped the answer to no COMMIT of its backend %d, so the case proves nothing",
					write.name, response.Code, response.Body.String(), callPID)
			}
			if code, _ := refusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "TRANSACTION_OUTCOME_UNKNOWN" {
				t.Fatalf("%s whose COMMIT reached Postgres and whose answer was lost: status=%d body=%s, want 503 TRANSACTION_OUTCOME_UNKNOWN: "+
					"the answer says that the outcome is unknown", write.name, response.Code, response.Body.String())
			}
			// Postgres ran the COMMIT whose answer was lost, so the one removal stands: the document's
			// row and its stored appends gone, and one artifact.removed event of it.
			removed := before
			removed.Artifacts, removed.Updates = 0, 0
			removed.Events++
			removed.Removals++
			testwait.Eventually(t, fmt.Sprintf("the removal whose COMMIT's answer was lost to stand: the document's rows %+v", removed), func() bool {
				return readTransactionRuleRows(t, database, issue.Key, document.ID) == removed
			})

			again := write.send(t, handler, document.ID)
			if code, _ := refusalOf(t, again); again.Code != http.StatusNotFound || code != "ARTIFACT_NOT_FOUND" {
				t.Fatalf("%s sent again after 503 TRANSACTION_OUTCOME_UNKNOWN: status=%d body=%s, want 404 ARTIFACT_NOT_FOUND for the document that went",
					write.name, again.Code, again.Body.String())
			}
			if after := readTransactionRuleRows(t, database, issue.Key, document.ID); after != removed {
				t.Fatalf("%s and its second send left the document's rows %+v, from %+v: want one change and one event of the two calls, %+v",
					write.name, after, before, removed)
			}
		})
	}
}

// A delete sent under an Idempotency-Key runs the keyed layer's step that marks the key committed
// inside its transaction, just before its COMMIT (markRequestKeyCommitted, store.WithBeforeCommit).
// The proxy passes that step's statement to Postgres and drops everything Postgres sends after it,
// so the bound ends the transaction while the step waits for its answer, and the COMMIT is never
// sent. The call answers 503 TRANSACTION_TIMEOUT, since nothing was written, not
// TRANSACTION_OUTCOME_UNKNOWN; once Postgres has ended the call's backend the document's rows are
// as they were, and the delete sent again under the same key removes the document.
func TestAKeyedDeleteStoppedInItsCommitStepAnswersTransactionTimeout(t *testing.T) {
	// Not parallel: it holds the answer to a wall-clock bound, serverTransactionBound plus half a
	// second, which the package's parallel tests can make a loaded machine miss.
	limit := serverTransactionBound + 500*time.Millisecond
	const key = "keyed-delete"
	handler, database, deps := newTestServer(t, testServerOptions{settle: pastTheRun})
	issue := createInteractionIssue(t, handler, "BOUND", "A keyed delete whose commit step the bound ends", "# Spec\n")
	document := emptyDocument(t, handler, issue.Key, "Draft notes")
	before := readTransactionRuleRows(t, database, issue.Key, document.ID)

	proxy := newPostgresProxy(t, deps)
	callHandler, callPID := proxiedConnectionHandler(t, deps, proxy)
	proxy.dropAnswersFromStatementOf(callPID, "update request_keys set committed_at")
	started := time.Now()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- keyedRequest(t, callHandler, http.MethodDelete, "/api/v2/artifacts/"+document.ID, nil, "alice", key)
	}()
	response := answerWithin(t, "a keyed delete whose commit step's answer the proxy drops", started, limit, answered)
	select {
	case <-proxy.statementAnswerDropped:
	default:
		t.Fatalf("the keyed delete answered status=%d body=%s, and the proxy dropped the answer to no commit step of its backend %d, so the case proves nothing",
			response.Code, response.Body.String(), callPID)
	}
	if code, _ := refusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "TRANSACTION_TIMEOUT" {
		t.Fatalf("a keyed delete the bound stopped in its commit step, before its COMMIT: status=%d body=%s, want 503 TRANSACTION_TIMEOUT: "+
			"nothing was written", response.Code, response.Body.String())
	}
	requireBackendGoneBy(t, database, callPID, started.Add(limit))
	if after := readTransactionRuleRows(t, database, issue.Key, document.ID); after != before {
		t.Fatalf("a keyed delete that answered 503 TRANSACTION_TIMEOUT changed the document's rows from %+v to %+v", before, after)
	}

	again := keyedRequest(t, handler, http.MethodDelete, "/api/v2/artifacts/"+document.ID, nil, "alice", key)
	if again.Code != http.StatusNoContent {
		t.Fatalf("the keyed delete sent again under the same key after 503 TRANSACTION_TIMEOUT: status=%d body=%s, want 204",
			again.Code, again.Body.String())
	}
	removed := before
	removed.Artifacts, removed.Updates = 0, 0
	removed.Events++
	removed.Removals++
	if after := readTransactionRuleRows(t, database, issue.Key, document.ID); after != removed {
		t.Fatalf("the keyed delete and its second send left the document's rows %+v, from %+v: want one change and one event, %+v",
			after, before, removed)
	}
}

// lateLockWaitStart is how far into the bound the late-lock-wait case lets the issue's owner lock
// go, so that the call's wait for the document's room lock starts there.
const lateLockWaitStart = 3 * time.Second

// requireBackendGoneBy fails t unless, by by, Postgres holds no session of the call's backend
// pid, read from pg_stat_activity and pg_locks: Postgres ended the call's transaction on the
// server, which the test's proxy, refusing every cancel request, leaves to Postgres's own limits.
// A read that began after by and still found the backend fails at once.
func requireBackendGoneBy(t *testing.T, database *store.Store, pid uint32, by time.Time) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("Postgres to hold no session or lock of the call's backend %d", pid), func() (string, bool) {
		read := time.Now()
		var open, locks bool
		if err := database.Pool.QueryRow(context.Background(), `
			select exists (select from pg_stat_activity where pid = $1),
				exists (select from pg_locks where pid = $1)`, pid,
		).Scan(&open, &locks); err != nil {
			t.Fatalf("read whether the call's backend %d is open: %v", pid, err)
		}
		if (open || locks) && read.After(by) {
			t.Fatalf("the call's session is gone by the bound plus 0.5 s: no, backend %d still had a session (%v) or locks (%v) %s past it, so Postgres did not end its transaction at the bound",
				pid, open, locks, read.Sub(by).Round(time.Millisecond))
		}
		return fmt.Sprintf("session=%v locks=%v", open, locks), !open && !locks
	})
}

// requireOwnerLockFree fails t unless a later writer of the issue takes its owner lock within
// 200 ms, as a comment or an upload of the issue would.
func requireOwnerLockFree(t *testing.T, database *store.Store, issueKey string) {
	t.Helper()
	ctx := context.Background()
	later, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a later writer of %s: %v", issueKey, err)
	}
	defer func() { _ = later.Rollback(ctx) }()
	if _, err := later.Exec(ctx, `set local lock_timeout = '200ms'`); err != nil {
		t.Fatalf("bound the later writer's lock wait: %v", err)
	}
	if err := store.LockOwner(ctx, later, store.IssueOwner(issueKey)); err != nil {
		t.Fatalf("a later writer of %s could not take the issue's owner lock within 200 ms: %v", issueKey, err)
	}
}

// answerWithin is the answer on answered, which must come within limit of started: "the answer
// comes before the bound".
func answerWithin(t *testing.T, what string, started time.Time, limit time.Duration, answered <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	deadline := time.NewTimer(time.Until(started.Add(limit)))
	defer deadline.Stop()
	select {
	case response := <-answered:
		return response
	case <-deadline.C:
		t.Fatalf("%s gave no answer within %s of its start, the bound of one server transaction plus 0.5 s: the answer comes before the bound",
			what, limit)
		return nil
	}
}

// proxiedConnectionHandler is oneConnectionHandler with its one connection, and every connection
// its store opens, reaching Postgres through proxy rather than directly.
func proxiedConnectionHandler(t *testing.T, deps Deps, proxy *postgresProxy) (http.Handler, uint32) {
	t.Helper()
	config := deps.Store.Pool.Config()
	config.ConnConfig.TLSConfig = nil
	config.ConnConfig.Fallbacks = nil
	config.ConnConfig.DialFunc = proxy.dial
	return oneConnectionHandlerOn(t, deps, config)
}

// Codes of the startup packets the proxy reads (PostgreSQL's protocol, "Message Formats").
const (
	postgresCancelRequestCode = 80877102
	postgresProtocolMajor3    = 3
)

// postgresProxy is a TCP proxy between a test's pool and Postgres. It passes every message both
// ways, with the faults of a network a test cannot otherwise make: it refuses every cancel request
// (the separate connection pgx opens to stop a statement when its context ends), so only Postgres's
// own limits end a statement on the server; armed for a backend (dropNextCommitAnswerOf), it
// passes that backend's next COMMIT to Postgres and drops everything Postgres sends on that
// connection after it, as a link that loses the answer would; and armed for a backend and a text
// (dropAnswersFromStatementOf), it does the same from that backend's next statement holding the
// text. It reads each connection's backend from the key data Postgres sends at its start, so a
// fault reaches the call's backend and no other connection of the store.
type postgresProxy struct {
	listener         net.Listener
	network, address string
	// armed is the backend whose next COMMIT's answer is dropped, 0 for none.
	armed atomic.Uint32
	// commitAnswerDropped is closed once an armed COMMIT has gone to Postgres with its answer to be
	// dropped.
	commitAnswerDropped chan struct{}
	// statementArmed is the backend whose next statement holding statementText has everything after
	// it dropped, 0 for none; statementText is set before statementArmed and read only once it
	// names the backend. statementAnswerDropped is closed once such a statement has gone to
	// Postgres.
	statementArmed         atomic.Uint32
	statementText          []byte
	statementAnswerDropped chan struct{}
	mu                     sync.Mutex
	open                   []net.Conn
	served                 sync.WaitGroup
}

// newPostgresProxy listens on a loopback port of its own and passes each connection to the
// database deps' pool reaches, until the test ends.
func newPostgresProxy(t *testing.T, deps Deps) *postgresProxy {
	t.Helper()
	config := deps.Store.Pool.Config().ConnConfig
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the proxy to Postgres: %v", err)
	}
	proxy := &postgresProxy{listener: listener, commitAnswerDropped: make(chan struct{}), statementAnswerDropped: make(chan struct{})}
	proxy.network, proxy.address = pgconn.NetworkAddress(config.Host, config.Port)
	proxy.served.Go(proxy.accept)
	testcleanup.Add(t, func() {
		_ = listener.Close()
		proxy.mu.Lock()
		for _, conn := range proxy.open {
			_ = conn.Close()
		}
		proxy.mu.Unlock()
		testwait.Returns(t, "every connection of the proxy to Postgres to end", proxy.served.Wait)
	})
	return proxy
}

// dial is the pool's DialFunc: whatever address pgx names, Postgres's or a cancel request's, it
// reaches the proxy.
func (p *postgresProxy) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	var dialer net.Dialer
	return dialer.DialContext(ctx, "tcp", p.listener.Addr().String())
}

// dropNextCommitAnswerOf arms the proxy for the backend pid.
func (p *postgresProxy) dropNextCommitAnswerOf(pid uint32) { p.armed.Store(pid) }

// dropAnswersFromStatementOf arms the proxy for the backend pid and text: the backend's next
// statement whose SQL holds text, sent as a simple query or parsed as an extended one, goes to
// Postgres, and everything Postgres sends on that connection after it is dropped.
func (p *postgresProxy) dropAnswersFromStatementOf(pid uint32, text string) {
	p.statementText = []byte(text)
	p.statementArmed.Store(pid)
}

func (p *postgresProxy) accept() {
	for {
		client, err := p.listener.Accept()
		if err != nil {
			return
		}
		p.track(client)
		p.served.Go(func() { p.serve(client) })
	}
}

func (p *postgresProxy) track(conn net.Conn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.open = append(p.open, conn)
}

// serve passes one client connection: a cancel request is refused, and any other startup goes to
// Postgres with the connection's messages after it.
func (p *postgresProxy) serve(client net.Conn) {
	defer func() { _ = client.Close() }()
	reader := bufio.NewReader(client)
	startup, err := readStartupPacket(reader)
	if err != nil || len(startup) < 8 {
		return
	}
	code := binary.BigEndian.Uint32(startup[4:8])
	if code == postgresCancelRequestCode || code>>16 != postgresProtocolMajor3 {
		return
	}
	upstream, err := net.Dial(p.network, p.address)
	if err != nil {
		return
	}
	p.track(upstream)
	defer func() { _ = upstream.Close() }()
	if _, err := upstream.Write(startup); err != nil {
		return
	}
	var pid atomic.Uint32
	var dropping atomic.Bool
	p.served.Go(func() {
		defer func() { _ = client.Close() }()
		p.answer(upstream, client, &pid, &dropping)
	})
	for {
		message, err := readTypedMessage(reader)
		if err != nil {
			return
		}
		backend := pid.Load()
		if message[0] == 'Q' && isCommitQuery(message[5:]) {
			if backend != 0 && p.armed.CompareAndSwap(backend, 0) {
				dropping.Store(true)
				close(p.commitAnswerDropped)
			}
		}
		if (message[0] == 'Q' || message[0] == 'P') && backend != 0 && p.statementArmed.Load() == backend &&
			bytes.Contains(message[5:], p.statementText) && p.statementArmed.CompareAndSwap(backend, 0) {
			dropping.Store(true)
			close(p.statementAnswerDropped)
		}
		if _, err := upstream.Write(message); err != nil {
			return
		}
	}
}

// answer passes what Postgres sends to the client: message by message until the backend key data
// names the connection's backend, then as it comes, dropping all of it once dropping holds.
func (p *postgresProxy) answer(upstream, client net.Conn, pid *atomic.Uint32, dropping *atomic.Bool) {
	reader := bufio.NewReader(upstream)
	for pid.Load() == 0 {
		message, err := readTypedMessage(reader)
		if err != nil {
			return
		}
		if message[0] == 'K' && len(message) >= 9 {
			pid.Store(binary.BigEndian.Uint32(message[5:9]))
		}
		if _, err := client.Write(message); err != nil {
			return
		}
	}
	buffer := make([]byte, 32<<10)
	for {
		n, err := reader.Read(buffer)
		if n > 0 && !dropping.Load() {
			if _, err := client.Write(buffer[:n]); err != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// readStartupPacket reads a packet that has no type byte: its length, itself included, then its
// body.
func readStartupPacket(reader *bufio.Reader) ([]byte, error) {
	var length [4]byte
	if _, err := io.ReadFull(reader, length[:]); err != nil {
		return nil, err
	}
	size := binary.BigEndian.Uint32(length[:])
	if size < 4 {
		return nil, fmt.Errorf("a startup packet of %d bytes", size)
	}
	packet := make([]byte, size)
	copy(packet, length[:])
	_, err := io.ReadFull(reader, packet[4:])
	return packet, err
}

// readTypedMessage reads one message after the startup: its type byte, its length, itself
// included, and its body, whole.
func readTypedMessage(reader *bufio.Reader) ([]byte, error) {
	var header [5]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return nil, err
	}
	size := binary.BigEndian.Uint32(header[1:])
	if size < 4 {
		return nil, fmt.Errorf("a message of %d bytes", size)
	}
	message := make([]byte, 1+size)
	copy(message, header[:])
	_, err := io.ReadFull(reader, message[5:])
	return message, err
}

// isCommitQuery says whether body, a simple query's, is the COMMIT pgx sends (pgx.Tx.Commit).
func isCommitQuery(body []byte) bool {
	return bytes.EqualFold(bytes.TrimSpace(bytes.TrimRight(body, "\x00")), []byte("commit"))
}

// A failure is answered 503 only where the request's own transaction bound (boundedTransaction)
// ended it. TRANSACTION_TIMEOUT is a statement the bound stopped before its COMMIT: by the
// context's deadline, by Postgres's own limits the bound set (query_canceled for statement_timeout,
// lock_not_available for lock_timeout, and transaction_timeout's FATAL, 25P04, at a statement or
// at the COMMIT), or a COMMIT the bound ended before it was sent, the end of a commit step that ran
// before it (store.BeforeCommitError) among them. TRANSACTION_OUTCOME_UNKNOWN is a COMMIT that was
// sent and whose answer the bound cut off (commitUnderBound). A deadline of another's, a limit of a
// request with no bound, and an error of the request's own once the bound has passed, keep the 500
// every failed statement answers.
func TestOnlyTheBoundOfABoundedTransactionAnswersTransactionTimeout(t *testing.T) {
	t.Parallel()
	past := time.Now().Add(-time.Second)
	ended, endBound := context.WithDeadlineCause(context.Background(), past, errTransactionPastBound)
	defer endBound()
	bound := context.WithValue(ended, transactionBoundKey{}, struct{}{})
	running, endRunning := context.WithTimeoutCause(context.Background(), time.Hour, errTransactionPastBound)
	defer endRunning()
	underWay := context.WithValue(running, transactionBoundKey{}, struct{}{})
	other, endOther := context.WithDeadline(context.Background(), past)
	defer endOther()
	commit := func(ctx context.Context, err error) error {
		return commitUnderBound(ctx, committerFunc(func(context.Context) error { return err }))
	}
	for _, row := range []struct {
		name   string
		ctx    context.Context
		err    error
		status int
		code   string
	}{
		{"the bound's deadline", bound, fmt.Errorf("lock the issue's owner: %w", context.DeadlineExceeded),
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"Postgres's statement_timeout under the bound", underWay, &pgconn.PgError{Code: "57014"},
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"Postgres's lock_timeout under the bound", underWay, fmt.Errorf("lock document room: %w", &pgconn.PgError{Code: "55P03"}),
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"Postgres's transaction_timeout under the bound", underWay, fmt.Errorf("lock document room: %w", &pgconn.PgError{Code: "25P04", Severity: "FATAL"}),
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"a COMMIT whose answer the bound cut off", bound, commit(bound, fmt.Errorf("commit: %w", context.DeadlineExceeded)),
			http.StatusServiceUnavailable, "TRANSACTION_OUTCOME_UNKNOWN"},
		{"a COMMIT the bound ended before it was sent", bound, commit(bound, unsentStatement{context.DeadlineExceeded}),
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"a commit step the bound ended before the COMMIT was sent", bound,
			commit(bound, &store.BeforeCommitError{Err: fmt.Errorf("mark an idempotency key committed: %w", context.DeadlineExceeded)}),
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"a COMMIT Postgres refused at its statement_timeout", underWay, commit(underWay, &pgconn.PgError{Code: "57014"}),
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"a COMMIT Postgres ended at its transaction_timeout", underWay, commit(underWay, &pgconn.PgError{Code: "25P04", Severity: "FATAL"}),
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"a deadline of another's", other, fmt.Errorf("lock the issue's owner: %w", context.DeadlineExceeded),
			http.StatusInternalServerError, "INTERNAL"},
		{"a lock_timeout of a request with no bound", other, &pgconn.PgError{Code: "55P03"},
			http.StatusInternalServerError, "INTERNAL"},
		{"an error of its own once the bound ended", bound, errors.New("remove the document: connection reset"),
			http.StatusInternalServerError, "INTERNAL"},
	} {
		response := httptest.NewRecorder()
		request := httptest.NewRequestWithContext(row.ctx, http.MethodDelete, "/api/v1/artifacts/a", nil)
		(&server{}).writeHandlerError(response, request, row.err)
		if refusal := decodeBody[refusedWrite](t, response); response.Code != row.status || refusal.Code != row.code {
			t.Errorf("%s: status=%d body=%s, want %d %s", row.name, response.Code, response.Body.String(), row.status, row.code)
		}
	}
}

// A context that keeps the bound's mark and has lost its deadline, as context.WithoutCancel of a
// boundedTransaction context has, sets no limits: there is no bound left to set, and the time left
// until no deadline would give every statement a limit of 1 ms. It returns before it sends a
// statement, so the transaction is never read.
func TestABoundsMarkWithNoDeadlineSetsNoLimits(t *testing.T) {
	t.Parallel()
	bounded, cancel := boundedTransaction(context.Background())
	defer cancel()
	if err := limitToTransactionBound(context.WithoutCancel(bounded), nil); err != nil {
		t.Fatalf("limits under a context with the bound's mark and no deadline: %v, want none set", err)
	}
}

// committerFunc is a COMMIT that answers what the function answers.
type committerFunc func(context.Context) error

func (commit committerFunc) Commit(ctx context.Context) error { return commit(ctx) }

// unsentStatement is a failure pgx reports for a statement it never sent, as it reports a context
// already done (pgconn.SafeToRetry).
type unsentStatement struct{ err error }

func (e unsentStatement) Error() string     { return "not sent: " + e.err.Error() }
func (e unsentStatement) Unwrap() error     { return e.err }
func (e unsentStatement) SafeToRetry() bool { return true }
