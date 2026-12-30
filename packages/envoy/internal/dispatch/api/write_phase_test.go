package api

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type gatedProjectMark struct {
	docs.API
	armed   atomic.Bool
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (g *gatedProjectMark) ProjectMark(ctx context.Context, artifactID, markID string, record docs.MarkRecord, actor model.Actor) error {
	if g.armed.Load() {
		g.once.Do(func() {
			close(g.entered)
			<-g.release
		})
	}
	return g.API.ProjectMark(ctx, artifactID, markID, record, actor)
}

// (refuseClosed, refusedWhenClosed): a comment and a message it takes, so neither would say
func TestACloseCommittedWhileAWriterWaitsOnTheOwnerLockIsRefused(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{documentClock: clocktest.New(time.Now())})
	issue := createInteractionIssue(t, handler, "TEST", "Closed while waiting", "A spec")
	awaitBackgroundWrites(t, served)
	before := databaseFingerprint(t, database)

	closer, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the close: %v", err)
	}
	defer func() { _ = closer.Rollback(context.Background()) }()
	if err := store.LockOwner(context.Background(), closer, store.IssueOwner(issue.Key)); err != nil {
		t.Fatalf("take the issue's owner lock: %v", err)
	}
	if _, err := closer.Exec(context.Background(), `
		update issues set status = 'done', closed_at = now() where key = $1
	`, issue.Key); err != nil {
		t.Fatalf("close the issue: %v", err)
	}
	responses := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		responses <- dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
			map[string]any{"question": "Opened while the issue closed?"}, "alice")
	}()
	waitForDatabaseLocks(t, closer, 1)
	if err := closer.Commit(context.Background()); err != nil {
		t.Fatalf("commit the close: %v", err)
	}

	response := awaitResponse(t, responses)
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"code":"ISSUE_CLOSED"`) {
		t.Fatalf("ask that waited out the close: status=%d body=%s, want 409 ISSUE_CLOSED", response.Code, response.Body.String())
	}
	after := databaseFingerprint(t, database)
	for _, closed := range []string{"issues", "delivery_rank_issue_revisions"} {
		delete(before, closed)
		delete(after, closed)
	}
	assertUnchanged(t, "an ask refused for a close it waited out", before, after)
}

func TestAThreadReadWaitsForAWritersReadPhase(t *testing.T) {
	t.Parallel()
	gate := &gatedProjectMark{entered: make(chan struct{}), release: make(chan struct{})}
	// The service's timers run on a fake clock nothing moves, so no settlement runs by itself and
	// takes the owner lock behind the test.
	handler, _, database := pooledDocumentHandlerWith(t, 8, docs.Deps{Clock: clocktest.Held()}, func(service *docs.Service) docs.API {
		gate.API = service
		return gate
	})
	handler = withDeadline(t, handler)
	var released sync.Once
	release := func() { released.Do(func() { close(gate.release) }) }
	defer release()
	issue := createInteractionIssue(t, handler, "TEST", "Read while replying", "alpha bravo charlie")
	root := createThreadComment(t, handler, issue.Key, map[string]any{
		"body": "Is alpha right?", "anchor": map[string]any{"artifact": "spec", "quote": "alpha"},
	}, "alice")

	gate.armed.Store(true)
	replies := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		replies <- sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
			"body": "Yes.", "reply_to": root.ID, "actor": sessionActor(),
		})
	}()
	testwait.Until(t, "the reply to reach its thread's projection", func() (bool, bool) {
		select {
		case <-gate.entered:
			return true, true
		case response := <-replies:
			t.Fatalf("the reply answered %d %s before projecting its thread", response.Code, response.Body.String())
		default:
		}
		return false, false
	})

	// The mark is read off the database's clock, the one the product clamps read_through to
	// (its now()), so the assertion below compares two stamps of one clock.
	mark := databaseNow(t, database.Pool)
	marks := make(chan *httptest.ResponseRecorder, 1)
	go func() { marks <- markThreadRead(t, handler, "alice", root.ID, mark) }()
	if response, early, _ := storetest.AwaitOwnerLockWaiter(t, database, "the thread read", marks); early {
		t.Fatalf("the thread read answered %d %s without waiting for the owner lock its writer holds", response.Code, response.Body.String())
	}
	release()

	reply := awaitResponse(t, replies)
	if reply.Code != http.StatusCreated {
		t.Fatalf("reply: status=%d body=%s, want 201", reply.Code, reply.Body.String())
	}
	marked := awaitResponse(t, marks)
	if marked.Code != http.StatusNoContent {
		t.Fatalf("thread read: status=%d body=%s, want 204", marked.Code, marked.Body.String())
	}
	written := decodeBody[model.Comment](t, reply)
	through, repliedAt := readThrough(t, database, root.ID)
	if through.Before(mark.Truncate(time.Microsecond)) {
		t.Fatalf("read mark %s lost the mark %s", through, mark)
	}
	if repliedAt == nil || repliedAt.Before(written.CreatedAt) {
		t.Fatalf("replied_at %v lost the reply at %s", repliedAt, written.CreatedAt)
	}
	if listsThread(getMyReplies(t, handler, "alice", ""), root.ID) {
		t.Fatalf("the thread is still unread after a mark made after the reply (read through %s, replied at %s)", through, written.CreatedAt)
	}
}

func transactionIDHolders(t *testing.T, database *store.Store) (int, string) {
	t.Helper()
	var holders int
	var running string
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*), coalesce(string_agg(query, ' | '), '') from pg_stat_activity
		where datname = current_database() and backend_xid is not null and pid <> pg_backend_pid()
	`).Scan(&holders, &running); err != nil {
		t.Fatalf("read pg_stat_activity: %v", err)
	}
	return holders, running
}

func awaitNoTransactionIDHolder(t *testing.T, database *store.Store) {
	t.Helper()
	testwait.Until(t, "the TEST project's search term statistics to be refreshed (whether its search_term_totals row exists)", func() (bool, bool) {
		var refreshed bool
		if err := database.Pool.QueryRow(context.Background(), `
			select exists (select 1 from search_term_totals where project_key = 'TEST')
		`).Scan(&refreshed); err != nil {
			t.Fatalf("read search_term_totals: %v", err)
		}
		return refreshed, refreshed
	})
	type holding struct {
		Holders int
		Running string
	}
	testwait.Until(t, "no backend to hold a transaction id (the holders and what they run)", func() (holding, bool) {
		holders, running := transactionIDHolders(t, database)
		return holding{Holders: holders, Running: running}, holders == 0
	})
}

func TestTwoWritersOfOneOwnerSerializeWithoutATransactionID(t *testing.T) {
	t.Parallel()
	gate := &gatedMarkQuote{entered: make(chan struct{}), release: make(chan struct{})}
	// The service's timers run on a fake clock nothing moves, so no settlement runs by itself and
	// takes the owner lock behind the test.
	handler, _, database := pooledDocumentHandlerWith(t, 8, docs.Deps{Clock: clocktest.Held()}, func(service *docs.Service) docs.API {
		gate.API = service
		return gate
	})
	handler = withDeadline(t, handler)
	var released sync.Once
	release := func() { released.Do(func() { close(gate.release) }) }
	defer release()
	issue := createInteractionIssue(t, handler, "TEST", "Serialized writers", "alpha bravo charlie delta")
	awaitNoTransactionIDHolder(t, database)

	comment := func(quote, body string) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
			"anchor": map[string]string{"artifact": "spec", "quote": quote}, "body": body,
		}, "alice")
	}
	firsts := make(chan *httptest.ResponseRecorder, 1)
	go func() { firsts <- comment("alpha", "first") }()
	testwait.Until(t, "the first comment to reach its quote's mark", func() (bool, bool) {
		select {
		case <-gate.entered:
			return true, true
		case response := <-firsts:
			t.Fatalf("the first comment answered %d %s before marking its quote", response.Code, response.Body.String())
		default:
		}
		return false, false
	})
	holders, running := transactionIDHolders(t, database)
	if holders != 0 {
		t.Fatalf("%d backends hold a transaction id while the first comment is in its read phase, want none: %s", holders, running)
	}

	seconds := make(chan *httptest.ResponseRecorder, 1)
	go func() { seconds <- comment("bravo", "second") }()
	response, early, holdingXid := storetest.AwaitOwnerLockWaiter(t, database, "the second comment", seconds)
	if early {
		t.Fatalf("the second comment answered %d %s without waiting for the owner lock its writer holds", response.Code, response.Body.String())
	}
	if holdingXid != 0 {
		t.Fatalf("the second comment waits on the owner lock holding a transaction id")
	}
	release()

	first := awaitResponse(t, firsts)
	second := awaitResponse(t, seconds)
	if first.Code != http.StatusCreated || second.Code != http.StatusCreated {
		t.Fatalf("comments: first %d %s, second %d %s, want 201 each", first.Code, first.Body.String(), second.Code, second.Body.String())
	}
	firstID := decodeBody[model.Comment](t, first).ID
	secondID := decodeBody[model.Comment](t, second).ID

	rows, err := database.Pool.Query(context.Background(), `
		select seq, type, coalesce(payload->>'id', '') from events where issue_key = $1 order by seq
	`, issue.Key)
	if err != nil {
		t.Fatalf("read the issue's events: %v", err)
	}
	defer rows.Close()
	created := []string{}
	expected := 1
	for rows.Next() {
		var seq int
		var eventType, commentID string
		if err := rows.Scan(&seq, &eventType, &commentID); err != nil {
			t.Fatalf("scan event: %v", err)
		}
		if seq != expected {
			t.Fatalf("event %s has seq %d, want %d: the issue's sequence has a gap", eventType, seq, expected)
		}
		expected++
		if eventType == "comment.created" {
			created = append(created, commentID)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the issue's events: %v", err)
	}
	if len(created) != 2 || created[0] != firstID || created[1] != secondID {
		t.Fatalf("comment.created events = %v, want the first comment %s then the second %s", created, firstID, secondID)
	}
	var lastSeq int
	if err := database.Pool.QueryRow(context.Background(), `select last_seq from issues where key = $1`, issue.Key).Scan(&lastSeq); err != nil {
		t.Fatalf("read the issue's sequence: %v", err)
	}
	if lastSeq != expected-1 {
		t.Fatalf("issue last_seq = %d, want %d, the last event's", lastSeq, expected-1)
	}
}

func TestTwoPatchesOfOneIssueSerializeOnItsOwnerLockAndLoseNoUpdate(t *testing.T) {
	t.Parallel()
	// The seeded spec's settlement takes the issue's owner lock too; its document service runs on a
	// fake clock nothing moves, so only the two PATCHes wait on the lock the test holds.
	handler, database, _ := newTestServer(t, testServerOptions{documentClock: clocktest.New(time.Now())})
	issue := createInteractionIssue(t, handler, "TEST", "Two patches", "A spec")
	awaitNoTransactionIDHolder(t, database)

	holder, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the lock holder: %v", err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := store.LockOwner(context.Background(), holder, store.IssueOwner(issue.Key)); err != nil {
		t.Fatalf("take the issue's owner lock: %v", err)
	}

	addLabel := func(label string, answered chan<- *httptest.ResponseRecorder) {
		answered <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key,
			map[string]any{"labels_add": []string{label}}, "alice")
	}
	answers := make(chan *httptest.ResponseRecorder, 2)
	go addLabel("alpha", answers)
	go addLabel("bravo", answers)
	testwait.Until(t, "two PATCHes to wait on the issue's owner lock (the waiters)", func() (int, bool) {
		select {
		case response := <-answers:
			t.Fatalf("a PATCH answered %d %s while another transaction held the issue's owner lock", response.Code, response.Body.String())
		default:
		}
		waiting, holdingXid := storetest.OwnerLockWaiters(t, database)
		if holdingXid != 0 {
			t.Fatalf("%d of %d PATCHes wait on the issue's owner lock holding a transaction id, want none", holdingXid, waiting)
		}
		return waiting, waiting >= 2
	})
	var lastSeqBefore int
	if err := database.Pool.QueryRow(context.Background(), `select last_seq from issues where key = $1`, issue.Key).Scan(&lastSeqBefore); err != nil {
		t.Fatalf("read the issue's sequence: %v", err)
	}
	if err := holder.Commit(context.Background()); err != nil {
		t.Fatalf("release the issue's owner lock: %v", err)
	}
	for range 2 {
		if response := awaitResponse(t, answers); response.Code != http.StatusOK {
			t.Fatalf("PATCH answered %d %s, want 200", response.Code, response.Body.String())
		}
	}

	var labels []string
	var lastSeq int
	if err := database.Pool.QueryRow(context.Background(), `select labels, last_seq from issues where key = $1`, issue.Key).Scan(&labels, &lastSeq); err != nil {
		t.Fatalf("read the issue: %v", err)
	}
	if !slices.Contains(labels, "alpha") || !slices.Contains(labels, "bravo") {
		t.Fatalf("issue labels = %v, want both alpha and bravo: one PATCH overwrote the other's label", labels)
	}
	if lastSeq < lastSeqBefore+2 {
		t.Fatalf("issue last_seq = %d, want at least %d: two PATCHes, an event each", lastSeq, lastSeqBefore+2)
	}
	var events, maxSeq int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*), coalesce(max(seq), 0) from events where issue_key = $1
	`, issue.Key).Scan(&events, &maxSeq); err != nil {
		t.Fatalf("read the issue's events: %v", err)
	}
	if events != maxSeq || maxSeq != lastSeq {
		t.Fatalf("issue events = %d with max seq %d and last_seq %d, want one event per seq up to last_seq", events, maxSeq, lastSeq)
	}
}

func TestAFailedWritePhaseLeavesNothing(t *testing.T) {
	t.Parallel()
	// Each row's document service runs its timers on a fake clock nothing moves, so no settlement
	// runs by itself: one would write a version and an event between the fingerprints a row
	// compares. Each row builds a server, a database and a document service of its own, and the
	// helpers below keep nothing between calls, so the rows run beside one another.
	suggest := func(t *testing.T, handler http.Handler) (issueKey, artifactID, commentID string) {
		t.Helper()
		issue := createInteractionIssue(t, handler, "TEST", "Failed write phase", "foo")
		created := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
			"body": "Replace foo.", "anchor": map[string]any{"artifact": "spec", "quote": "foo"},
			"suggestion": map[string]string{"replace_with": "foo2"}, "actor": sessionActor(),
		})
		if created.Code != http.StatusCreated {
			t.Fatalf("create suggestion: status=%d body=%s", created.Code, created.Body.String())
		}
		return issue.Key, issue.PrimaryArtifactID, decodeBody[model.Comment](t, created).ID
	}
	assertDocumentUnchanged := func(t *testing.T, service *docs.Service, artifactID string) {
		t.Helper()
		for _, where := range []string{"live room", "reloaded room"} {
			if where == "reloaded room" {
				if err := service.Evict(context.Background(), artifactID); err != nil {
					t.Fatalf("evict the document: %v", err)
				}
			}
			markdown, err := service.Text(context.Background(), artifactID)
			if err != nil {
				t.Fatalf("read the %s: %v", where, err)
			}
			if markdown != "foo\n" {
				t.Fatalf("%s after the failed accept = %q, want foo", where, markdown)
			}
		}
	}

	t.Run("a refused guard", func(t *testing.T) {
		t.Parallel()
		var service *docs.Service
		var gate *firstReplaceGate
		handler, database, _, served := newInteractionServer(t, func(database *store.Store) docs.API {
			service = docs.New(docs.Deps{Store: database, Clock: clocktest.Held()})
			testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), service) })
			gate = &firstReplaceGate{
				API: service, firstEntered: make(chan struct{}), releaseFirst: make(chan struct{}), secondEntered: make(chan struct{}),
			}
			return gate
		})
		handler = withDeadline(t, handler)
		var released sync.Once
		release := func() { released.Do(func() { close(gate.releaseFirst) }) }
		defer release()
		_, artifactID, commentID := suggest(t, handler)
		awaitBackgroundWrites(t, served)

		responses := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			responses <- dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+commentID+"/accept", map[string]any{}, "alice")
		}()
		testwait.Until(t, "the accept to reach the replacement", func() (bool, bool) {
			select {
			case <-gate.firstEntered:
				return true, true
			case response := <-responses:
				t.Fatalf("the accept answered %d %s before replacing the quote", response.Code, response.Body.String())
			default:
			}
			return false, false
		})
		decided := make(chan error, 1)
		go func() {
			_, err := database.Pool.Exec(t.Context(), `
			update comments set suggestion = jsonb_set(suggestion, '{accepted}', 'false'::jsonb) where id = $1
		`, commentID)
			decided <- err
		}()
		if err := testwait.Receive(t, "the update that decides the suggestion behind the accept", decided); err != nil {
			t.Fatalf("decide the suggestion behind the accept: %v", err)
		}
		before := databaseFingerprint(t, database)
		release()

		response := awaitResponse(t, responses)
		if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"code":"ALREADY_ACTIONED"`) {
			t.Fatalf("accept of a suggestion decided behind it: status=%d body=%s, want 409 ALREADY_ACTIONED", response.Code, response.Body.String())
		}
		assertUnchanged(t, "an accept whose guard refused in its write phase", before, databaseFingerprint(t, database))
		assertDocumentUnchanged(t, service, artifactID)
	})

	t.Run("a unique violation", func(t *testing.T) {
		t.Parallel()
		var service *docs.Service
		handler, database, _, served := newInteractionServer(t, func(database *store.Store) docs.API {
			service = docs.New(docs.Deps{Store: database, Clock: clocktest.Held()})
			testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), service) })
			return service
		})
		handler = withDeadline(t, handler)
		issueKey, artifactID, commentID := suggest(t, handler)
		if _, err := database.Pool.Exec(context.Background(), `
			insert into events (issue_key, seq, type, actor, payload, notify)
			select key, last_seq + 1, 'test.seq_taken', '{"kind":"session","id":"seq-taken"}'::jsonb, '{}'::jsonb, false
			from issues where key = $1
		`, issueKey); err != nil {
			t.Fatalf("take the issue's next sequence number: %v", err)
		}
		awaitBackgroundWrites(t, served)
		before := databaseFingerprint(t, database)

		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+commentID+"/accept", map[string]any{}, "alice")
		if response.Code != http.StatusInternalServerError || !strings.Contains(response.Body.String(), `"code":"INTERNAL"`) {
			t.Fatalf("accept whose event append collides: status=%d body=%s, want 500 INTERNAL", response.Code, response.Body.String())
		}
		assertUnchanged(t, "an accept whose event append failed in its write phase", before, databaseFingerprint(t, database))
		assertDocumentUnchanged(t, service, artifactID)
	})

	takeNextSeq := func(t *testing.T, database *store.Store, issueKey string) {
		t.Helper()
		if _, err := database.Pool.Exec(context.Background(), `
			insert into events (issue_key, seq, type, actor, payload, notify)
			select key, last_seq + 1, 'test.seq_taken', '{"kind":"session","id":"seq-taken"}'::jsonb, '{}'::jsonb, false
			from issues where key = $1
		`, issueKey); err != nil {
			t.Fatalf("take the issue's next sequence number: %v", err)
		}
	}
	assertFailedFirstUse := func(t *testing.T, database *store.Store, before map[string]string, from time.Time) map[string]string {
		t.Helper()
		const session = "session-0123456789abcdef"
		var exact bool
		var stored string
		if err := database.Pool.QueryRow(t.Context(), `
			select count(*) = 1 and coalesce(bool_and(
				s.id = $1 and s.first_at between $2 and clock_timestamp()
				and to_jsonb(s) - 'first_at' = jsonb_build_object(
					'id', $1::text, 'project_key', null, 'placed_by_broker', null, 'person', null,
					'target_project_keys', '[]'::jsonb, 'used_without_list_by', null, 'seen_before', false, 'placed_by_edge', false,
					'owner', 'session:' || $1::text, 'parties', '[]'::jsonb,
					'session_use_times', '{}'::jsonb, 'session_person_times', '{"": null}'::jsonb, 'session_use_activation', null,
					'session_projects_unknown', false, 'broker_history', null, 'broker_principals', '[]'::jsonb,
					'broker_use_placement', null, 'broker_sealed', false, 'ever_registered', null, 'transcript_sources', null,
					'transcript_sources_at', null, 'transcript_registration', null, 'transcript_registered_at', null, 'restore_closed', null)
			), false), coalesce(jsonb_agg(to_jsonb(s))::text, '')
			from agent_sessions s
		`, session, from).Scan(&exact, &stored); err != nil || !exact {
			t.Fatalf("the projectless token's first failed write recorded other than its one use row: %s error=%v", stored, err)
		}
		after := databaseFingerprint(t, database)
		if before["agent_sessions"] == after["agent_sessions"] {
			t.Fatal("the first failed write recorded no session use")
		}
		other := maps.Clone(after)
		maps.DeleteFunc(other, func(table, _ string) bool { return slices.Contains(asOfFirstUseTables, table) })
		assertUnchanged(t, "the first failed write, apart from its session use", before, other)
		return after
	}

	t.Run("a comment whose event collides", func(t *testing.T) {
		t.Parallel()
		var service *docs.Service
		handler, database, _, served := newInteractionServer(t, func(database *store.Store) docs.API {
			service = docs.New(docs.Deps{Store: database, Clock: clocktest.Held()})
			testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), service) })
			return service
		})
		handler = withDeadline(t, handler)
		issue := createInteractionIssue(t, handler, "TEST", "Failed comment write phase", "foo")
		takeNextSeq(t, database, issue.Key)
		awaitBackgroundWrites(t, served)
		before := databaseFingerprint(t, database)
		var from time.Time
		if err := database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&from); err != nil {
			t.Fatal(err)
		}
		// The shared token is held to no project, so recording its use propagates no project change.
		send := func() *httptest.ResponseRecorder {
			return sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
				"body": "See dispatch://" + issue.Key + ".", "anchor": map[string]any{"artifact": "spec", "quote": "foo"},
				"actor": sessionActor(),
			})
		}
		response := send()
		if response.Code != http.StatusInternalServerError || !strings.Contains(response.Body.String(), `"code":"INTERNAL"`) {
			t.Fatalf("comment whose event append collides: status=%d body=%s, want 500 INTERNAL", response.Code, response.Body.String())
		}
		after := assertFailedFirstUse(t, database, before, from)
		assertDocumentUnchanged(t, service, issue.PrimaryArtifactID)
		repeated := send()
		if repeated.Code != response.Code || repeated.Body.String() != response.Body.String() {
			t.Errorf("the repeated failed comment answered %d %s, want %d %s", repeated.Code, repeated.Body.String(), response.Code, response.Body.String())
		}
		assertUnchanged(t, "the same failed comment from the now-known session", after, databaseFingerprint(t, database))
		assertDocumentUnchanged(t, service, issue.PrimaryArtifactID)
	})

	t.Run("a message whose event collides", func(t *testing.T) {
		t.Parallel()
		handler, database, _, served := newInteractionServer(t, func(database *store.Store) docs.API {
			service := docs.New(docs.Deps{Store: database, Clock: clocktest.Held()})
			testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), service) })
			return service
		})
		handler = withDeadline(t, handler)
		issue := createInteractionIssue(t, handler, "TEST", "Failed message write phase", "foo")
		takeNextSeq(t, database, issue.Key)
		awaitBackgroundWrites(t, served)
		before := databaseFingerprint(t, database)
		var from time.Time
		if err := database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&from); err != nil {
			t.Fatal(err)
		}
		send := func() *httptest.ResponseRecorder {
			return sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
				"body": "Status: see dispatch://" + issue.Key + ".", "actor": sessionActor(),
			})
		}
		response := send()
		if response.Code != http.StatusInternalServerError || !strings.Contains(response.Body.String(), `"code":"INTERNAL"`) {
			t.Fatalf("message whose event append collides: status=%d body=%s, want 500 INTERNAL", response.Code, response.Body.String())
		}
		after := assertFailedFirstUse(t, database, before, from)
		repeated := send()
		if repeated.Code != response.Code || repeated.Body.String() != response.Body.String() {
			t.Errorf("the repeated failed message answered %d %s, want %d %s", repeated.Code, repeated.Body.String(), response.Code, response.Body.String())
		}
		assertUnchanged(t, "the same failed message from the now-known session", after, databaseFingerprint(t, database))
	})
}
