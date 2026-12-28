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
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type transactionRuleRows struct {
	Artifacts, Deletions, Updates, Events, Removals int
	DeleteCount, Marked, Restores                   int
}

type transactionRuleSnapshot struct {
	transactionRuleRows
	DeletionRows, UpdateRows, EventRows string
}

func readTransactionRuleRows(t *testing.T, database *store.Store, issueKey, artifactID string) transactionRuleSnapshot {
	t.Helper()
	var rows transactionRuleSnapshot
	if err := database.Pool.QueryRow(context.Background(), `
		with deletion as (select * from artifact_deletions where artifact_id = $2::uuid),
		     updates as (select * from doc_updates where artifact_id = $2::uuid),
		     history as (select * from events where issue_key = $1 or artifact_id = $2::uuid)
		select (select count(*)::int from artifacts where id = $2::uuid),
			(select count(*)::int from deletion),
			(select count(*)::int from updates),
			count(*)::int,
			count(*) filter (where type = 'artifact.removed' and payload->'artifact'->>'id' = $2::text)::int,
			coalesce((select delete_count from deletion), 0),
			(select count(*)::int from deletion where deleted_at is not null),
			count(*) filter (where type = 'artifact.restored' and payload->'artifact'->>'id' = $2::text)::int,
			coalesce((select to_jsonb(deletion)::text from deletion), 'null'),
			coalesce((select jsonb_agg(updates order by version)::text from updates), '[]'),
			coalesce(jsonb_agg(history order by id)::text, '[]')
		from history
	`, issueKey, artifactID).Scan(&rows.Artifacts, &rows.Deletions, &rows.Updates, &rows.Events, &rows.Removals,
		&rows.DeleteCount, &rows.Marked, &rows.Restores, &rows.DeletionRows, &rows.UpdateRows, &rows.EventRows); err != nil {
		t.Fatalf("read the rows of the document %s: %v", artifactID, err)
	}
	return rows
}

var transactionRuleWrites = []struct {
	name               string
	send               func(t *testing.T, handler http.Handler, artifactID string) *httptest.ResponseRecorder
	markWrite, restore bool
}{
	{name: "a permanent removal", send: removeDocument},
	{name: "a marked delete", markWrite: true, send: removeDocument},
	{name: "a restore", markWrite: true, restore: true,
		send: func(t *testing.T, handler http.Handler, artifactID string) *httptest.ResponseRecorder {
			t.Helper()
			return dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/restores", nil, "alice")
		}},
}

func transactionRuleFixture(t *testing.T, markWrite, restore bool, title string) (http.Handler, *store.Store, Deps, string, model.Artifact) {
	t.Helper()
	options := testServerOptions{settle: pastTheRun}
	if markWrite {
		options.documentDeleteFile = documentDeleteOn(t)
	}
	handler, database, deps := newTestServer(t, options)
	issue := createInteractionIssue(t, handler, "BOUND", title, "# Spec\n")
	var document model.Artifact
	if markWrite {
		document = uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "Draft notes.md", "# Notes\n\nWritten before the delete.\n").Artifact
		if document.Kind != "doc" || document.ID == issue.PrimaryArtifactID {
			t.Fatalf("the written fixture is not a secondary document: %+v", document)
		}
		var written bool
		if err := database.Pool.QueryRow(t.Context(), `
			select exists (select from doc_updates where artifact_id = $1 and content_changed)
		`, document.ID).Scan(&written); err != nil || !written {
			t.Fatalf("written fixture %s has no stored content update: %v", document.ID, err)
		}
	} else {
		document = emptyDocument(t, handler, issue.Key, "Draft notes")
	}
	if restore {
		removedDocument(t, handler, document.ID)
		requireDeletedBy(t, database, document.ID, "user", "alice")
	}
	return handler, database, deps, issue.Key, document
}

const expectedTransactionBound = 5 * time.Second

func TestDeleteAndRestoreMeetTheTransactionRule(t *testing.T) {
	limit := expectedTransactionBound + 500*time.Millisecond
	for _, write := range transactionRuleWrites {
		t.Run(write.name+": lock", func(t *testing.T) {
			ctx := t.Context()
			_, database, deps, issueKey, document := transactionRuleFixture(t, write.markWrite, write.restore, "A write behind a held owner lock")
			before := readTransactionRuleRows(t, database, issueKey, document.ID)

			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction holding the issue's owner lock: %v", err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			if err := store.LockOwner(ctx, holder, store.IssueOwner(issueKey)); err != nil {
				t.Fatalf("hold the issue's owner lock: %v", err)
			}

			proxy := newPostgresProxy(t, deps)
			callHandler, callPID := proxiedConnectionHandler(t, deps, proxy)
			started, answered := startTransactionRuleCall(func() *httptest.ResponseRecorder {
				return write.send(t, callHandler, document.ID)
			})
			by := started.Add(limit)
			if response, early := storetest.WaitForQueuedBehind(t, holder, callPID, answered); early {
				t.Fatalf("%s answered before it queued behind the issue's owner lock: status=%d body=%s",
					write.name, response.Code, response.Body.String())
			}
			answer, inTime := testwait.Within(answered, time.Until(by))
			if !inTime {
				if err := holder.Rollback(ctx); err != nil {
					t.Errorf("let the issue's owner lock go: %v", err)
				}
				if late, ok := testwait.Within(answered, limit); ok {
					t.Fatalf("%s: the answer comes before the bound: got status=%d body=%s after %s, only once the owner lock was released",
						write.name, late.Code, late.Body.String(), late.at.Sub(started))
				}
				t.Fatalf("%s: the answer comes before the bound: no answer within %s while the owner lock stayed held",
					write.name, limit)
			}
			response := requireTransactionRuleAnswerBy(t, write.name+" behind the owner lock", started, by, answer)
			if code, _ := refusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "TRANSACTION_TIMEOUT" {
				t.Fatalf("%s behind the held owner lock: status=%d body=%s, want 503 TRANSACTION_TIMEOUT",
					write.name, response.Code, response.Body.String())
			}
			requireBackendGoneBy(t, database, callPID, by)
			testwait.Span(t, time.Until(by), "the owner lock must stay held through the deadline")
			if after := readTransactionRuleRows(t, database, issueKey, document.ID); after != before {
				t.Fatalf("%s that answered 503 TRANSACTION_TIMEOUT changed the document's rows from %+v to %+v",
					write.name, before, after)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("the issue's owner lock did not stay held through the deadline: %v", err)
			}
		})

		// Leave less than one full statement timeout for the second lock. A timeout
		// that restarts at each statement would let this backend outlive the call.
		t.Run(write.name+": late lock wait", func(t *testing.T) {
			ctx := t.Context()
			handler, database, deps, issueKey, document := transactionRuleFixture(t, write.markWrite, write.restore, "A write whose last lock wait starts late")
			before := readTransactionRuleRows(t, database, issueKey, document.ID)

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
			if err := store.LockOwner(ctx, owner, store.IssueOwner(issueKey)); err != nil {
				t.Fatalf("hold the issue's owner lock: %v", err)
			}

			proxy := newPostgresProxy(t, deps)
			callHandler, callPID := proxiedConnectionHandler(t, deps, proxy)
			proxy.keepBackend.Store(callPID)
			started, answered := startTransactionRuleCall(func() *httptest.ResponseRecorder {
				return write.send(t, callHandler, document.ID)
			})
			by := started.Add(limit)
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
			requireBackendGoneBy(t, database, callPID, by)
			response := answerWithin(t, write.name+" whose wait for the room lock began late", started, limit, answered)
			if code, _ := refusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "TRANSACTION_TIMEOUT" {
				t.Fatalf("%s behind the held room lock: status=%d body=%s, want 503 TRANSACTION_TIMEOUT",
					write.name, response.Code, response.Body.String())
			}
			testwait.Span(t, time.Until(by), "the room lock must stay held beyond the whole-transaction observation window")
			if after := readTransactionRuleRows(t, database, issueKey, document.ID); after != before {
				t.Fatalf("%s that answered 503 TRANSACTION_TIMEOUT changed the document's rows from %+v to %+v",
					write.name, before, after)
			}
			requireLaterIssueWrite(t, handler, issueKey)
			if err := room.Rollback(ctx); err != nil {
				t.Fatalf("the document's room lock did not stay held through the later issue write: %v", err)
			}
		})

		t.Run(write.name+": commit", func(t *testing.T) {
			handler, database, deps, issueKey, document := transactionRuleFixture(t, write.markWrite, write.restore, "A write whose commit answer is lost")
			before := readTransactionRuleRows(t, database, issueKey, document.ID)

			proxy := newPostgresProxy(t, deps)
			callHandler, callPID := proxiedConnectionHandler(t, deps, proxy)
			proxy.dropNextCommitAnswerOf(callPID)
			started, answered := startTransactionRuleCall(func() *httptest.ResponseRecorder {
				return write.send(t, callHandler, document.ID)
			})
			response := answerWithin(t, write.name+" whose COMMIT's answer the proxy drops", started, limit, answered)
			select {
			case <-proxy.commitAnswerDropped:
			default:
				t.Fatalf("%s answered status=%d body=%s, but the proxy discarded no COMMIT success response from Postgres backend %d",
					write.name, response.Code, response.Body.String(), callPID)
			}
			if code, _ := refusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "TRANSACTION_OUTCOME_UNKNOWN" {
				t.Fatalf("%s whose COMMIT reached Postgres and whose answer was lost: status=%d body=%s, want 503 TRANSACTION_OUTCOME_UNKNOWN: "+
					"the answer says that the outcome is unknown", write.name, response.Code, response.Body.String())
			}
			written := before.transactionRuleRows
			written.Events++
			switch {
			case write.restore:
				written.Marked = 0
				written.Restores++
			case write.markWrite:
				written.Deletions, written.DeleteCount, written.Marked = 1, 1, 1
				written.Removals++
			default:
				written.Artifacts, written.Updates = 0, 0
				written.Removals++
			}
			requireBackendGoneBy(t, database, callPID, started.Add(limit))
			committed := readTransactionRuleRows(t, database, issueKey, document.ID)
			if committed.transactionRuleRows != written {
				t.Fatalf("%s whose COMMIT answer was lost left document rows %+v, want %+v", write.name, committed.transactionRuleRows, written)
			}
			if write.markWrite && committed.UpdateRows != before.UpdateRows {
				t.Fatalf("%s whose COMMIT answer was lost changed doc_updates from %s to %s",
					write.name, before.UpdateRows, committed.UpdateRows)
			}

			again := write.send(t, handler, document.ID)
			switch {
			case write.restore:
				if again.Code != http.StatusOK {
					t.Fatalf("retry of a committed restore: status=%d body=%s, want 200", again.Code, again.Body.String())
				}
			case write.markWrite:
				if again.Code != http.StatusNoContent {
					t.Fatalf("retry of a committed marked delete: status=%d body=%s, want 204", again.Code, again.Body.String())
				}
			default:
				if code, _ := refusalOf(t, again); again.Code != http.StatusNotFound || code != "ARTIFACT_NOT_FOUND" {
					t.Fatalf("retry of a committed permanent removal: status=%d body=%s, want 404 ARTIFACT_NOT_FOUND", again.Code, again.Body.String())
				}
			}
			if after := readTransactionRuleRows(t, database, issueKey, document.ID); after != committed {
				t.Fatalf("%s changed rows on its second send: after its first send: %+v; after its second send: %+v",
					write.name, committed, after)
			}
		})
	}
}

// The keyed write waits for a database statement before it sends COMMIT, so losing that statement's answer is not an unknown commit.
func TestAKeyedDeleteStoppedInItsCommitStepAnswersTransactionTimeout(t *testing.T) {
	limit := expectedTransactionBound + 500*time.Millisecond
	const key = "keyed-delete"
	handler, database, deps := newTestServer(t, testServerOptions{settle: pastTheRun})
	issue := createInteractionIssue(t, handler, "BOUND", "A keyed delete whose commit step the bound ends", "# Spec\n")
	document := emptyDocument(t, handler, issue.Key, "Draft notes")
	before := readTransactionRuleRows(t, database, issue.Key, document.ID)

	proxy := newPostgresProxy(t, deps)
	callHandler, callPID := proxiedConnectionHandler(t, deps, proxy)
	proxy.dropAnswersFromStatementOf(callPID, "update request_keys set committed_at")
	started, answered := startTransactionRuleCall(func() *httptest.ResponseRecorder {
		return keyedRequest(t, callHandler, http.MethodDelete, "/api/v2/artifacts/"+document.ID, nil, "alice", key)
	})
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
	removed := before.transactionRuleRows
	removed.Artifacts, removed.Updates = 0, 0
	removed.Events++
	removed.Removals++
	if after := readTransactionRuleRows(t, database, issue.Key, document.ID); after.transactionRuleRows != removed {
		t.Fatalf("the keyed delete and its second send left the document's rows %+v, from %+v: want one change and one event, %+v",
			after.transactionRuleRows, before.transactionRuleRows, removed)
	}
}

const lateLockWaitStart = 3 * time.Second

func requireBackendGoneBy(t *testing.T, database *store.Store, pid uint32, by time.Time) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("Postgres to hold no session or lock of the call's backend %d", pid), func() (string, bool) {
		var open, locks bool
		if err := database.Pool.QueryRow(context.Background(), `
			select exists (select from pg_stat_activity where pid = $1),
				exists (select from pg_locks where pid = $1)`, pid,
		).Scan(&open, &locks); err != nil {
			t.Fatalf("read whether the call's backend %d is open: %v", pid, err)
		}
		read := time.Now()
		if read.After(by) {
			if open || locks {
				t.Fatalf("the call's session is gone by the bound plus 0.5 s: backend %d still had session=%v locks=%v at %s past the deadline",
					pid, open, locks, read.Sub(by).Round(time.Millisecond))
			}
			t.Fatalf("backend %d had no session or locks, but the observation arrived %s past the deadline", pid, read.Sub(by).Round(time.Millisecond))
		}
		return fmt.Sprintf("session=%v locks=%v", open, locks), !open && !locks
	})
}

func requireLaterIssueWrite(t *testing.T, handler http.Handler, issueKey string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments",
		map[string]any{"body": "The later issue write took its owner lock."}, "alice").WithContext(ctx)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("a later write to %s could not take the issue's owner lock: status=%d body=%s",
			issueKey, response.Code, response.Body.String())
	}
}

type transactionRuleAnswer struct {
	*httptest.ResponseRecorder
	at time.Time
}

func startTransactionRuleCall(send func() *httptest.ResponseRecorder) (time.Time, <-chan transactionRuleAnswer) {
	started := time.Now()
	answered := make(chan transactionRuleAnswer, 1)
	go func() {
		answered <- transactionRuleAnswer{send(), time.Now()}
	}()
	return started, answered
}

func answerWithin(t *testing.T, what string, started time.Time, limit time.Duration, answered <-chan transactionRuleAnswer) *httptest.ResponseRecorder {
	t.Helper()
	by := started.Add(limit)
	answer, ok := testwait.Within(answered, time.Until(by))
	if !ok {
		t.Fatalf("%s: the answer comes before the bound: no answer within %s of the call's start", what, limit)
	}
	return requireTransactionRuleAnswerBy(t, what, started, by, answer)
}

func requireTransactionRuleAnswerBy(t *testing.T, what string, started, by time.Time, answer transactionRuleAnswer) *httptest.ResponseRecorder {
	t.Helper()
	if answer.at.After(by) {
		t.Fatalf("%s: the answer comes before the bound: got status=%d body=%s after %s, want within %s",
			what, answer.Code, answer.Body.String(), answer.at.Sub(started), by.Sub(started))
	}
	if elapsed := answer.at.Sub(started); elapsed < expectedTransactionBound {
		t.Fatalf("%s answered in %s, before the %s transaction bound ended", what, elapsed, expectedTransactionBound)
	}
	return answer.ResponseRecorder
}

func proxiedConnectionHandler(t *testing.T, deps Deps, proxy *postgresProxy) (http.Handler, uint32) {
	t.Helper()
	config := deps.Store.Pool.Config()
	config.ConnConfig.TLSConfig = nil
	config.ConnConfig.Fallbacks = nil
	config.ConnConfig.DialFunc = proxy.dial
	_, handler, pid := oneConnectionServerOn(t, deps, config)
	return handler, pid
}

const (
	postgresCancelRequestCode = 80877102
	postgresProtocolMajor3    = 3
)

const (
	passPostgresAnswers uint32 = iota
	dropPostgresCommitAnswer
	dropPostgresStatementAnswers
)

type postgresProxy struct {
	listener               net.Listener
	network, address       string
	keepBackend            atomic.Uint32
	armed                  atomic.Uint32
	commitAnswerDropped    chan struct{}
	statementArmed         atomic.Uint32
	statementText          []byte
	statementAnswerDropped chan struct{}
	mu                     sync.Mutex
	open                   []net.Conn
	served                 sync.WaitGroup
}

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

func (p *postgresProxy) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	var dialer net.Dialer
	return dialer.DialContext(ctx, "tcp", p.listener.Addr().String())
}

func (p *postgresProxy) dropNextCommitAnswerOf(pid uint32) { p.armed.Store(pid) }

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
	var pid atomic.Uint32
	defer func() {
		// The late-wait case must see PostgreSQL end its own wait, not react to a lost client.
		if backend := pid.Load(); backend == 0 || backend != p.keepBackend.Load() {
			_ = upstream.Close()
		}
	}()
	if _, err := upstream.Write(startup); err != nil {
		return
	}
	var dropping atomic.Uint32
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
		if message[0] == 'X' && backend != 0 && backend == p.keepBackend.Load() {
			return
		}
		if message[0] == 'Q' && isCommitQuery(message[5:]) && backend != 0 && p.armed.CompareAndSwap(backend, 0) {
			dropping.Store(dropPostgresCommitAnswer)
		}
		if (message[0] == 'Q' || message[0] == 'P') && backend != 0 && p.statementArmed.Load() == backend &&
			bytes.Contains(message[5:], p.statementText) && p.statementArmed.CompareAndSwap(backend, 0) {
			dropping.Store(dropPostgresStatementAnswers)
			close(p.statementAnswerDropped)
		}
		if _, err := upstream.Write(message); err != nil {
			return
		}
	}
}

func (p *postgresProxy) answer(upstream, client net.Conn, pid, dropping *atomic.Uint32) {
	reader := bufio.NewReader(upstream)
	for {
		message, err := readTypedMessage(reader)
		if err != nil {
			return
		}
		if message[0] == 'K' && len(message) >= 9 {
			pid.Store(binary.BigEndian.Uint32(message[5:9]))
		}
		switch dropping.Load() {
		case passPostgresAnswers:
			if _, err := client.Write(message); err != nil {
				return
			}
		case dropPostgresCommitAnswer:
			if message[0] == 'C' && bytes.Equal(message[5:], []byte("COMMIT\x00")) {
				close(p.commitAnswerDropped)
			}
		}
	}
}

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

func isCommitQuery(body []byte) bool {
	return bytes.EqualFold(bytes.TrimSpace(bytes.TrimRight(body, "\x00")), []byte("commit"))
}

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
		{"a COMMIT whose answer the bound cut off", bound, boundedCommitError(bound, fmt.Errorf("commit: %w", context.DeadlineExceeded)),
			http.StatusServiceUnavailable, "TRANSACTION_OUTCOME_UNKNOWN"},
		{"a COMMIT the bound ended before it was sent", bound, boundedCommitError(bound, unsentStatement{context.DeadlineExceeded}),
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"a commit step the bound ended before the COMMIT was sent", bound,
			boundedCommitError(bound, &store.BeforeCommitError{Err: fmt.Errorf("mark an idempotency key committed: %w", context.DeadlineExceeded)}),
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"a COMMIT Postgres refused at its statement_timeout", underWay, boundedCommitError(underWay, &pgconn.PgError{Code: "57014"}),
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"a COMMIT Postgres ended at its transaction_timeout", underWay, boundedCommitError(underWay, &pgconn.PgError{Code: "25P04", Severity: "FATAL"}),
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

func TestABoundsMarkWithNoDeadlineSetsNoLimits(t *testing.T) {
	t.Parallel()
	bounded, cancel := boundedTransaction(context.Background())
	defer cancel()
	if err := limitToTransactionBound(context.WithoutCancel(bounded), nil); err != nil {
		t.Fatalf("limits under a context with the bound's mark and no deadline: %v, want none set", err)
	}
}

type unsentStatement struct{ err error }

func (e unsentStatement) Error() string     { return "not sent: " + e.err.Error() }
func (e unsentStatement) Unwrap() error     { return e.err }
func (e unsentStatement) SafeToRetry() bool { return true }
