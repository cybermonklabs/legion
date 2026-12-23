package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// writePathCount is what one write sent on its request: its round trips, where a query, a copy
// and a whole batch are one each, and its statements, where each statement of a batch is one.
type writePathCount struct {
	roundTrips, statements int
}

// TestWritePathStatementCounts counts the round trips and statements of each write a person makes
// from the browser (INFRA-6722's write path), each sent with a signed-in person's cookie through
// the real server and database. A statement counts where the access log counts it in the line's
// db_calls: on the request's own context (accesslog.TimingOf), not on work the request detached.
// The writes run three times, each time on new rows, and the counts are the third time's, with the
// server's caches warm; the closes run once each, on a server of their own, as the measurement the
// rows' first counts come from did (dispatch://INFRA-6722/artifact/write-path-research-md, its
// sections 1 and 3). Each write is a route the sight gate judges, so each one sends the gate's
// resolve of its caller's viewer (isViewerResolve) before its handler runs. The count requires
// that statement exactly once and leaves it out, as the read counts do (withoutViewerResolve): it
// is the gate's cost of a request, the same for every route, and none of the write's own. Nine
// writes read their caller's viewer themselves before the gate did, and now take the gate's read
// instead (viewerAt), so each sends the same statements as before and its row is one round trip
// and one statement below its count without the gate: the creates' related check after the commit
// (relatedCheckOf, through callerViewer), the Spec tab's read mark's document check after the
// document's project lookup (readsDocumentProjectOf, from withinSeenDocument, through
// requestViewer), and the check of the issue or the ask that the comment, the ask's reply, answer
// and decline, the inbox dismissal and the thread's read mark name (withinSeenTarget,
// markHiddenTargets, through requestViewer), which reads nothing more for this caller, who sees
// every row (viewerSeesEveryRow). A resolve sent inside a transaction is no gate's: it is the read
// of what the caller sees that a snapshot holds its rows to (snapshotViewerOf), which the creates'
// related check makes in its keyword stage's transaction once it has picked a term, and it counts
// as a statement and a round trip of the write's own; that read raised each create's row by one
// of each. Each task of the write path that changes a write lowers
// its row here in its own pull request, which states the counts before and after.
//
// A write that waits for a lock another process can hold waits before its transaction begins
// (store.Pool.BeginHolding), so its row counts what that wait sends: the reads on the pool that name
// the keys it holds, and the database's time where its read mark is the time before the wait; each
// try of a key under its lock bound (store.SessionLockTry), a close's document rooms all in one try
// (store.HoldRooms); the reads that check what the hold was built from once it holds; and the
// transaction's first round trip, which takes each key again at transaction level and gives the
// session's hold back. A close also counts the reads of its documents that it prepares before its
// transaction (docs.Preparation), every document's in one snapshot of two statements, and the one
// read inside its transaction that brings every prepared document to the store's state. A close
// that settles a loaded room reads the reply lists that name its asks' parts twice, one statement
// each: before its transaction, to hold their rows there, and inside it, to find a list the hold
// missed (docs' replyListsOf, settlementHold and checkReplyLists).
func TestWritePathStatementCounts(t *testing.T) {
	t.Parallel()
	want := map[string]writePathCount{
		"create-title":   {47, 72},
		"create-spec":    {51, 88},
		"comment":        {13, 41},
		"ask-reply":      {13, 40},
		"answer":         {15, 41},
		"decline":        {16, 36},
		"patch-priority": {28, 39},
		"patch-status":   {22, 27},
		"status-change":  {39, 48},
		"dismiss":        {17, 21},
		"thread-read":    {11, 16},
		"issue-state":    {10, 15},
		"document-read":  {5, 7},
		"close-asks-0":   {86, 109},
		"close-asks-5":   {98, 147},
		"close-asks-20":  {113, 237},
		"close-docs-10":  {96, 175},
		"close-docs-50":  {256, 615},
	}
	got := writePathWrites(t)
	maps.Copy(got, writePathCloses(t))
	for _, name := range slices.Sorted(maps.Keys(want)) {
		t.Run(name, func(t *testing.T) {
			counted, ok := got[name]
			if !ok {
				t.Fatalf("%s: no request of the row was measured", name)
			}
			t.Logf("%s: %d round trips, %d statements", name, counted.roundTrips, counted.statements)
			if counted.roundTrips != want[name].roundTrips {
				t.Errorf("%s: round trips = %d, want %d", name, counted.roundTrips, want[name].roundTrips)
			}
			if counted.statements != want[name].statements {
				t.Errorf("%s: statements = %d, want %d", name, counted.statements, want[name].statements)
			}
		})
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			t.Errorf("%s: measured, and no row wants its counts", name)
		}
	}
}

// writePathWrites measures each write but the closes three times, on a project that already holds
// issues with comments, and answers the third time's counts.
func writePathWrites(t *testing.T) map[string]writePathCount {
	t.Helper()
	rig := newWritePathRig(t)
	createReferenceAPIProject(t, rig.signedIn(), "PRESS")
	titles := []string{"Ledger export drifts", "Webhook retries stall", "Billing totals wrong",
		"Calendar sync lags", "Search ranks stale", "Avatar upload fails"}
	seeded := make([]string, 0, len(titles))
	for i, title := range titles {
		key := rig.createAsSession(t, "s2", map[string]any{"project": "PRESS", "title": title,
			"spec": "A spec for " + title + "."})
		if response := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{
			"body":  "Seed comment " + strconv.Itoa(i) + " of the write path's statement count.",
			"actor": map[string]any{"kind": "session", "id": "s2"},
		}); response.Code != http.StatusCreated {
			t.Fatalf("seed a comment on %s: status=%d body=%s", key, response.Code, response.Body.String())
		}
		seeded = append(seeded, key)
	}

	const runs = 3
	counts := map[string]writePathCount{}
	for run := 1; run <= runs; run++ {
		r := strconv.Itoa(run)
		measure := func(name, method, path string, body any, status int) []byte {
			t.Helper()
			count, answer := rig.measure(t, name, method, path, body, status)
			if run == runs {
				counts[name] = count
			}
			return answer
		}
		// The new-issue dialog's create: a project and a title.
		measure("create-title", http.MethodPost, "/api/v1/issues", map[string]any{"project": "PRESS",
			"title": []string{"Printer queue jams nightly", "Mobile login loops forever", "Export button greyed out"}[run-1]},
			http.StatusCreated)
		// A create with a spec that holds a reference and some Markdown.
		created := measure("create-spec", http.MethodPost, "/api/v1/issues", map[string]any{"project": "PRESS",
			"title": []string{"Timezone math off by one hour", "Dark mode contrast too low", "Invoice PDF missing logo"}[run-1],
			"spec":  "The **problem**, as the person sees it.\n\nSee dispatch://" + seeded[0] + " for the earlier work.\n\n- one\n- two\n",
		}, http.StatusCreated)
		var issue struct {
			Key               string `json:"key"`
			PrimaryArtifactID string `json:"primary_artifact_id"`
		}
		if err := json.Unmarshal(created, &issue); err != nil || issue.Key == "" || issue.PrimaryArtifactID == "" {
			t.Fatalf("decode the created issue: %v %s", err, created)
		}
		key := seeded[run%len(seeded)]
		// A comment on an issue that cites another issue.
		posted := measure("comment", http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{
			"body": "The write path's **comment** number " + r + ", see dispatch://" + issue.Key + ".",
		}, http.StatusCreated)
		var comment struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(posted, &comment); err != nil || comment.ID == "" {
			t.Fatalf("decode the comment: %v %s", err, posted)
		}
		// An agent replies in the person's comment thread, so the thread is unread in their Inbox.
		agentReply := func(body string) {
			t.Helper()
			if response := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{
				"body": body, "reply_to": comment.ID, "actor": map[string]any{"kind": "session", "id": "s1"},
			}); response.Code != http.StatusCreated {
				t.Fatalf("an agent's reply: status=%d body=%s", response.Code, response.Body.String())
			}
			awaitQuietDatabase(t, rig.database, false)
		}
		agentReply("The write path's agent reply " + r + ".")
		var threadID string
		if err := rig.database.Pool.QueryRow(t.Context(),
			`select thread_id::text from user_threads where login = $1 order by replied_at desc nulls last limit 1`,
			signedInLogin).Scan(&threadID); err != nil {
			t.Fatalf("read the person's thread: %v", err)
		}
		// The Inbox row's read mark, as opening the thread moves it.
		measure("thread-read", http.MethodPut, "/api/v1/me/threads/"+threadID+"/read",
			map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339Nano)}, http.StatusNoContent)
		agentReply("The write path's second agent reply " + r + ".")
		// The thread's dismissal from the Inbox, with the version the page drew.
		measure("dismiss", http.MethodPost, "/api/v1/me/inbox/dismiss",
			dismissBody(t, rig.database, signedInLogin, []string{"reply:" + threadID}), http.StatusOK)
		// The issue page's read mark.
		measure("issue-state", http.MethodPut, "/api/v1/me/issues/"+key+"/state",
			map[string]any{"last_read_seq": 1000 * run}, http.StatusOK)
		// The Spec tab's read mark.
		measure("document-read", http.MethodPut, "/api/v1/me/documents/"+issue.PrimaryArtifactID+"/read",
			map[string]any{"version": 1}, http.StatusOK)
		// The answer to an agent's ask of two options, with a reply in its thread.
		askID := openAskAs(t, rig.handler, key, "s1", "Proceed with the write path's **sample** "+r+"?")
		replyToAskAs(t, rig.handler, key, askID, "s1", "Context for the write path's ask "+r+".")
		measure("answer", http.MethodPost, "/api/v1/asks/"+askID+"/answer",
			map[string]any{"selected": []string{"Yes"}, "text": "Proceed, the sample is fine " + r + "."}, http.StatusOK)
		// A reply in the answered ask's thread.
		measure("ask-reply", http.MethodPost, "/api/v1/issues/"+key+"/comments",
			map[string]any{"body": "One more thing on the write path's ask " + r + ".", "ask_id": askID}, http.StatusCreated)
		// The decline of an ask the person will not answer.
		declined := openAskAs(t, rig.handler, key, "s1", "Should the write path's decline "+r+" wait?")
		measure("decline", http.MethodPost, "/api/v1/asks/"+declined+"/decline", map[string]any{}, http.StatusOK)
		// Priority, then status, from the issue page's controls, and the status change with the
		// parent rule.
		measure("patch-priority", http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"priority": run % 4}, http.StatusOK)
		measure("patch-status", http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"status": "todo"}, http.StatusOK)
		measure("status-change", http.MethodPost, "/api/v1/issues/"+issue.Key+"/status-change",
			map[string]any{"status": "in_progress"}, http.StatusOK)
	}
	return counts
}

// writePathCloseDocuments is how many documents the issue of each close-docs row holds, in the
// order the rows are measured.
var writePathCloseDocuments = []int{50, 10}

// writePathCloses measures, once each on a server of its own, a person's close of an issue that
// holds 0, 5 and 20 open asks an agent opened, and of issues that hold 50 and 10 documents of which
// none owes a settlement and none is loaded in a room. The document service unloads a room a
// minute after its last use, by the wall clock, so whether the uploads' rooms are still loaded at
// the close would turn on the runner's speed; each such row unloads them first (Evict), as
// TestExpertPressStatementCounts does for its one document, and so measures the close on unloaded
// rooms every time.
func writePathCloses(t *testing.T) map[string]writePathCount {
	t.Helper()
	rig := newWritePathRig(t)
	createReferenceAPIProject(t, rig.signedIn(), "PRESS")
	counts := map[string]writePathCount{}
	titles := map[int]string{0: "Close with no asks", 5: "Close with five asks", 20: "Close with twenty asks"}
	for _, asks := range []int{0, 5, 20} {
		key := rig.createAsSession(t, "s2", map[string]any{"project": "PRESS", "title": titles[asks],
			"spec": "A spec for " + titles[asks] + "."})
		for i := range asks {
			openAskAs(t, rig.handler, key, "s1", "Question "+strconv.Itoa(i)+" about "+titles[asks]+"?")
		}
		name := "close-asks-" + strconv.Itoa(asks)
		counts[name], _ = rig.measure(t, name, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"}, http.StatusOK)
	}

	for _, size := range writePathCloseDocuments {
		name := "close-docs-" + strconv.Itoa(size)
		counts[name] = writePathCloseOfDocuments(t, rig, size)
	}
	return counts
}

// writePathCloseOfDocuments measures the close of an issue of size documents, its spec and
// size-1 uploads, settled and unloaded first (writePathCloses).
func writePathCloseOfDocuments(t *testing.T, rig *writePathRig, size int) writePathCount {
	t.Helper()
	name := "close-docs-" + strconv.Itoa(size)
	key := rig.createAsSession(t, "s2", map[string]any{"project": "PRESS", "title": "Close with " + strconv.Itoa(size) + " documents",
		"spec": "A spec for the close with " + strconv.Itoa(size) + " documents."})
	for i := 2; i <= size; i++ {
		if response := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", map[string]any{
			"name":    fmt.Sprintf("notes-%02d.md", i),
			"content": fmt.Sprintf("# Notes %d\n\nThe write path's document number %d.\n", i, i),
			"actor":   map[string]any{"kind": "session", "id": "s2"},
		}); response.Code != http.StatusCreated {
			t.Fatalf("upload document %d onto %s: status=%d body=%s", i, key, response.Code, response.Body.String())
		}
	}
	awaitQuietDatabase(t, rig.database, false)
	if err := rig.documents.SettleIssueDocuments(t.Context(), key); err != nil {
		t.Fatalf("settle the documents of %s: %v", key, err)
	}
	var documents, owing int
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select count(*), count(*) filter (where exists (
			select 1 from doc_settlements_pending p where p.artifact_id = a.id))
		from artifacts a where a.issue_key = $1 and a.kind = 'doc'
	`, key).Scan(&documents, &owing); err != nil {
		t.Fatalf("count the documents of %s: %v", key, err)
	}
	if documents != size || owing != 0 {
		t.Fatalf("%s holds %d documents, %d of them owing a settlement; want %d and 0", key, documents, owing, size)
	}
	documentRows, err := rig.database.Pool.Query(t.Context(),
		`select id::text from artifacts where issue_key = $1 and kind = 'doc'`, key)
	if err != nil {
		t.Fatalf("list the documents of %s: %v", key, err)
	}
	documentIDs, err := pgx.CollectRows(documentRows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the documents of %s: %v", key, err)
	}
	for _, id := range documentIDs {
		if err := rig.documents.Evict(t.Context(), id); err != nil {
			t.Fatalf("unload the room of document %s: %v", id, err)
		}
	}
	if resident := rig.documents.ResidentRooms(); slices.ContainsFunc(documentIDs, func(id string) bool {
		return slices.Contains(resident, id)
	}) {
		t.Fatalf("a room of %s's documents is still loaded after its eviction: %v", key, resident)
	}
	count, _ := rig.measure(t, name, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"}, http.StatusOK)
	return count
}

// writePathRig is a server on a database of its own whose pool, and the cookie lookup's, count
// what each measured request sends (writePathTracer), with a person signed in by a real cookie.
type writePathRig struct {
	database  *store.Store
	handler   http.Handler
	documents *docs.Service
	cookie    *http.Cookie
}

func newWritePathRig(t *testing.T) *writePathRig {
	t.Helper()
	database := storetest.Open(t)
	rig := &writePathRig{database: database}
	listener, _ := newBroadcastListener(t, agentSessions)
	tracer := writePathTracer{}
	sessions := peoplestore.NewPgSessionStore(storetest.Traced(t, database.Pool, tracer, nil))
	generation, err := sessions.EnsureSession(t.Context(), signedInLogin)
	if err != nil {
		t.Fatalf("establish the cookie's session: %v", err)
	}
	seedPeople(t, database, signedInLogin)
	rig.cookie, err = http.ParseSetCookie(auth.IssueSessionCookie(signedInLogin, generation, testSigningKey, true))
	if err != nil {
		t.Fatalf("parse the session cookie: %v", err)
	}
	// The settle delay is past every -timeout this package runs under, so no settlement runs on
	// its own timer during the test; the close row settles its documents itself. The near-copy
	// gate and the related-item check run past the run too (nearCopyVerdictBound,
	// meaningVerdictBound): a create's count holds the work each does, and under production's
	// 2 s and 5 s limits a slow runner's spent limit would end that work early and change the
	// create rows' counts. The server is one whose process runs the search items worker, as
	// production's does (searchItemsWorkerRuns), so a create's related-item check sends no drain of
	// search_items_queue (relatedStatementsNow), which only a server without that worker sends.
	var deps Deps
	rig.handler, _, deps = newTestServer(t, testServerOptions{
		store:                 database,
		tracer:                tracer,
		identity:              identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions},
		envoyURL:              listener.URL,
		settle:                xidFixtureSettlesNothing,
		duplicateBound:        nearCopyVerdictBound(t),
		relatedBound:          meaningVerdictBound(t),
		searchItemsWorkerRuns: true,
	})
	var ok bool
	if rig.documents, ok = deps.Docs.(*docs.Service); !ok {
		t.Fatalf("the test server's document service is a %T, want *docs.Service", deps.Docs)
	}
	return rig
}

// signedIn serves a setup request as the signed-in person, with the cookie the measured requests
// carry.
func (rig *writePathRig) signedIn() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Del("X-Dispatch-User")
		r.AddCookie(rig.cookie)
		rig.handler.ServeHTTP(w, r)
	})
}

// createAsSession files an issue of body as the agent session, outside any measured request, and
// answers its key.
func (rig *writePathRig) createAsSession(t *testing.T, session string, body map[string]any) string {
	t.Helper()
	body["force"] = true
	body["actor"] = map[string]any{"kind": "session", "id": session}
	response := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", body)
	if response.Code != http.StatusCreated {
		t.Fatalf("create an issue as %s: status=%d body=%s", session, response.Code, response.Body.String())
	}
	key := decodeBody[struct {
		Key string `json:"key"`
	}](t, response).Key
	if key == "" {
		t.Fatalf("the create as %s answered no key: %s", session, response.Body.String())
	}
	return key
}

// measure serves one write as the signed-in person's browser sends it, with its cookie, its login
// header and a request key of its own, and answers what the request sent and its body. It waits
// out the work the server runs past its requests before the write, so none of it runs beside the
// write, and after it, so the next write starts on a quiet database.
func (rig *writePathRig) measure(t *testing.T, name, method, path string, body any, status int) (writePathCount, []byte) {
	t.Helper()
	awaitQuietDatabase(t, rig.database, false)
	request := newDispatchRequest(t, method, path, body, "")
	request.AddCookie(rig.cookie)
	request.Header.Set(contracts.DispatchLoginHeader, signedInLogin)
	request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	trace := &writePathTrace{}
	request = request.WithContext(context.WithValue(t.Context(), writePathTraceKey{}, trace))
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, request)
	if response.Code != status {
		t.Fatalf("%s: status=%d, want %d; body=%s", name, response.Code, status, response.Body.String())
	}
	awaitQuietDatabase(t, rig.database, false)
	if resolves := trace.viewerResolves(); resolves != 1 {
		t.Fatalf("%s: the request resolved its caller's viewer %d times, want the sight gate's once", name, resolves)
	}
	return trace.count(), response.Body.Bytes()
}

type writePathTraceKey struct{}

// writePathTrace is what one measured request sent on its own context: the round trips and
// statements it counts, and apart from them each resolve of the caller's viewer sent as a query of
// its own outside a transaction (isViewerResolve), the gate's. A resolve inside a transaction is a
// snapshot's read (snapshotViewerOf) and counts as any other statement. A resolve in a batch counts
// both ways, and fails the measure anyway.
type writePathTrace struct {
	mu       sync.Mutex
	counted  writePathCount
	resolves int
}

// sent records one round trip that carried statements statements, resolves of them the viewer's.
func (trace *writePathTrace) sent(statements, resolves int) {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	trace.counted.roundTrips++
	trace.counted.statements += statements
	trace.resolves += resolves
}

// resolved records one resolve of the caller's viewer sent as a query of its own.
func (trace *writePathTrace) resolved() {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	trace.resolves++
}

func (trace *writePathTrace) count() writePathCount {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	return trace.counted
}

func (trace *writePathTrace) viewerResolves() int {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	return trace.resolves
}

// writePathTracer records each query, copy and batch of a measured request that the access log
// counts: one sent on a context that carries the request's timing (accesslog.TimingOf), which
// work the request detaches (detachedFrom) does not carry.
type writePathTracer struct{}

func writePathTraceOf(ctx context.Context) *writePathTrace {
	trace, _ := ctx.Value(writePathTraceKey{}).(*writePathTrace)
	if trace == nil || accesslog.TimingOf(ctx) == nil {
		return nil
	}
	return trace
}

func (writePathTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if trace := writePathTraceOf(ctx); trace != nil {
		// pgx's status of the connection is the one its last statement left: 'I' outside a
		// transaction, so a resolve on any other is the read a snapshot makes in its own.
		if isViewerResolve(data.SQL) && (conn == nil || conn.PgConn().TxStatus() == 'I') {
			trace.resolved()
		} else {
			trace.sent(1, 0)
		}
	}
	return ctx
}

func (writePathTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (writePathTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if trace := writePathTraceOf(ctx); trace != nil {
		resolves := 0
		for _, queued := range data.Batch.QueuedQueries {
			if isViewerResolve(queued.SQL) {
				resolves++
			}
		}
		trace.sent(len(data.Batch.QueuedQueries), resolves)
	}
	return ctx
}

func (writePathTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (writePathTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (writePathTracer) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceCopyFromStartData) context.Context {
	if trace := writePathTraceOf(ctx); trace != nil {
		trace.sent(1, 0)
	}
	return ctx
}

func (writePathTracer) TraceCopyFromEnd(context.Context, *pgx.Conn, pgx.TraceCopyFromEndData) {}
