//go:build testhooks

package documents_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomowner"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type timedLoadStore struct {
	docs.VersionedStore
	loading func() error
	loaded  func(*docs.LoadedDocument)
}

func (s timedLoadStore) LoadForEdit(ctx context.Context, room string, client crdt.ClientID) (docs.LoadedDocument, error) {
	if err := s.loading(); err != nil {
		return docs.LoadedDocument{}, err
	}
	document, err := s.VersionedStore.LoadForEdit(ctx, room, client)
	if err == nil && s.loaded != nil {
		s.loaded(&document)
	}
	return document, err
}

func (s timedLoadStore) LoadRoom(ctx context.Context, room string) (docs.StoredLoad, error) {
	if err := s.loading(); err != nil {
		return docs.StoredLoad{}, err
	}
	return s.VersionedStore.LoadRoom(ctx, room)
}

func (s timedLoadStore) LoadDocument(ctx context.Context, room string) (docs.LoadedDocument, error) {
	if err := s.loading(); err != nil {
		return docs.LoadedDocument{}, err
	}
	return s.VersionedStore.LoadDocument(ctx, room)
}

type statementStart struct {
	holds string
	then  func()
}

func (s statementStart) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, s.holds) {
		s.then()
	}
	return ctx
}

func (statementStart) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func onceSet(set *atomic.Pointer[func()]) func() {
	return func() {
		if then := set.Swap(nil); then != nil {
			(*then)()
		}
	}
}

func readHistorySizesWithoutHurry(deps core.Deps) {
	deps.Docs.(*docs.Service).SetHistorySizeLimitForTest(time.Minute)
}

func noOperations(string) []map[string]any { return []map[string]any{} }

func changeSecond(string) []map[string]any {
	return []map[string]any{{"op": "replace", "find": "Second.", "with": "Changed."}}
}

func deleteRow(index int) func(table string) []map[string]any {
	return func(table string) []map[string]any {
		return []map[string]any{{"op": "delete_row", "block": table, "index": index}}
	}
}

func newEditRequest(ctx context.Context, t *testing.T, artifactID string, body map[string]any) *http.Request {
	t.Helper()
	return apitest.NewDispatchRequest(t, http.MethodPost, "/api/v2/artifacts/"+artifactID+"/edits", body, "alice").WithContext(ctx)
}

func createEditedIssue(t *testing.T, handler http.Handler, project string) (key, artifactID string) {
	t.Helper()
	issue := apitest.CreateInteractionIssue(t, handler, project, "Timed edit", "First.\n\nSecond.\n\n| A | B |\n| --- | --- |\n| 1 | 2 |\n| 3 | 4 |\n")
	if response := apitest.EditDocument(t, handler, issue.PrimaryArtifactID, map[string]any{
		"ops": []map[string]any{{"op": "replace", "find": "First.", "with": "Began."}},
	}); response.Code != http.StatusOK {
		t.Fatalf("the edit before the measured one = %d: %s", response.Code, response.Body.String())
	}
	return issue.Key, issue.PrimaryArtifactID
}

func openDocument(ctx context.Context, documents *docs.Service, artifactID string) error {
	if _, err := documents.SuggestionKind(ctx, artifactID, "absent"); !errors.Is(err, docs.ErrAnchorMissing) {
		return fmt.Errorf("look for an absent suggestion in the open document: %w", err)
	}
	return nil
}

func requireEditLineFields(t *testing.T, line string, want map[string]string) {
	t.Helper()
	if got := accesslogtest.EditFields(line); !maps.Equal(got, want) {
		t.Errorf("the edit's request line has the edit fields %v, want %v:\n%s", got, want, line)
	}
}

func requireEditedLine(t *testing.T, line string, handler http.Handler, artifactID string, operations, status int, want map[string]string) {
	t.Helper()
	want["edit_operations"] = strconv.Itoa(operations)
	if operations != 0 && status == http.StatusOK {
		want["edit_document_bytes"] = strconv.Itoa(len(testserver.DocumentMarkdown(t, handler, artifactID)))
		want["edit_whole_reads"] = "1"
	}
	requireEditLineFields(t, line, want)
}

func storedHistoryBytesOf(t *testing.T, database *store.Store, artifactID string) string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select update from doc_updates where artifact_id = $1`, artifactID)
	if err != nil {
		t.Fatalf("read the stored history of %s: %v", artifactID, err)
	}
	updates, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatalf("read the stored history of %s: %v", artifactID, err)
	}
	total := 0
	for _, update := range updates {
		total += len(update)
	}
	if len(updates) < 2 || total == 0 {
		t.Fatalf("document %s has %d stored updates, want two or more, so that their sum is no single one's size", artifactID, len(updates))
	}
	return strconv.Itoa(total)
}

func TestAnEditsRequestLineShowsWhereItsTimeWent(t *testing.T) {
	t.Parallel()
	const (
		otherWriter = 3 * time.Second
		load        = 200 * time.Millisecond
		commit      = 50 * time.Millisecond
	)
	requests := clocktest.New(time.Now())
	logged, logger := apitest.ServerLog()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		Clock: requests, DocumentClock: clocktest.New(time.Now()), Logger: logger,
		DocsTestOptions: apitest.DocsTestOptions{
			NoCompactionQueue: true,
			BrowserPeers:      true,
			Persistence: func(database *store.Store) docs.VersionedStore {
				return timedLoadStore{VersionedStore: docs.NewPgVersioned(database), loading: func() error {
					requests.Advance(load)
					return nil
				}}
			},
		},
	})
	readHistorySizesWithoutHurry(deps)
	replaceSecond := map[string]any{"ops": changeSecond("")}

	for _, test := range []struct {
		name          string
		project       string
		body          map[string]any
		open          bool
		otherWrites   string
		clientLeft    bool
		cancelRefused bool
		limit         time.Duration
		status        int
		want          map[string]string
	}{
		{
			name: "a document that is not open", project: "SHUT", body: replaceSecond, status: http.StatusOK,
			want: map[string]string{
				"edit_queue_wait_ms": "0", "edit_load_ms": "200", "edit_document_open": "false", "edit_lock_wait_ms": "3000", "edit_lock_held_ms": "50",
			},
		},
		{
			name: "a document that a page has open", project: "OPEN", open: true, body: replaceSecond, status: http.StatusOK,
			want: map[string]string{"edit_queue_wait_ms": "0", "edit_document_open": "true", "edit_lock_wait_ms": "3000", "edit_lock_held_ms": "50"},
		},
		{
			name: "refused on the document it loaded", project: "FIND", status: http.StatusNotFound,
			body: map[string]any{"ops": []map[string]any{{"op": "replace", "find": "Nowhere.", "with": "Changed."}}},
			want: map[string]string{
				"edit_queue_wait_ms": "0", "edit_load_ms": "200", "edit_document_open": "false", "edit_lock_wait_ms": "3000", "edit_lock_held_ms": "0",
			},
		},
		{
			name: "refused under the lock, before it used the document that it loaded", project: "DONE", body: replaceSecond, status: http.StatusConflict,
			otherWrites: `update issues set status = 'done', closed_at = now() where key = $1`,
			want: map[string]string{
				"edit_queue_wait_ms": "0", "edit_load_ms": "200", "edit_document_open": "false", "edit_lock_wait_ms": "3000",
			},
		},
		{
			name: "ended by its client before it had the lock", project: "LEFT", body: replaceSecond, clientLeft: true, status: http.StatusInternalServerError,
			want: map[string]string{"edit_queue_wait_ms": "0", "edit_load_ms": "200", "edit_document_open": "false", "edit_lock_wait_ms": "3000"},
		},
		{
			name: "ended by its client while the database takes no cancel, so the lock never answers", project: "GONE", body: replaceSecond,
			clientLeft: true, cancelRefused: true, status: http.StatusInternalServerError,
			want: map[string]string{"edit_queue_wait_ms": "0", "edit_load_ms": "200", "edit_document_open": "false", "edit_lock_wait_ms": "3000"},
		},
		{
			name: "ended by its own time limit before it had the lock", project: "LATE", body: replaceSecond, limit: 2 * time.Second, status: http.StatusTooManyRequests,
			want: map[string]string{"edit_queue_wait_ms": "0", "edit_load_ms": "200", "edit_document_open": "false", "edit_lock_wait_ms": "3000"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			key, artifactID := createEditedIssue(t, handler, test.project)
			if test.open {
				testcleanup.Add(t, apitest.ConnectBrowserPeer(t, deps.Docs.(*docs.Service), artifactID).Close)
			}
			before := len(apitest.AccessLines(t, logged))
			for _, line := range apitest.AccessLines(t, logged) {
				if fields := accesslogtest.EditFields(line); accesslogtest.Field(line, "route") != "/api/v2/artifacts/{id}/edits" && len(fields) != 0 {
					t.Errorf("the line of a request that edits no document has the edit fields %v:\n%s", fields, line)
				}
			}
			test.want["edit_history_bytes"] = storedHistoryBytesOf(t, database, artifactID)

			hold, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatalf("begin the other writer: %v", err)
			}
			defer hold.Rollback(context.Background())
			if err := store.LockOwner(t.Context(), hold, store.IssueOwner(key)); err != nil {
				t.Fatalf("take the issue's lock for the other writer: %v", err)
			}
			config := deps.Store.Pool.Config()
			dial := config.ConnConfig.DialFunc
			var refuseDials atomic.Bool
			config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
				if refuseDials.Load() {
					return nil, errors.New("the database takes no new connection")
				}
				return dial(ctx, network, address)
			}
			_, editHandler, pid := testserver.OneConnectionServerOn(t, deps, config)
			ctx, closeRequest := context.WithCancel(store.WithTurnWait(store.WithBeforeCommit(t.Context(), func(context.Context, pgx.Tx) error {
				requests.Advance(commit)
				return nil
			}), test.limit))
			defer closeRequest()
			request := newEditRequest(ctx, t, artifactID, test.body)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				editHandler.ServeHTTP(response, request)
				answered <- response
			}()
			if response, early := storetest.WaitForQueuedBehind(t, hold, pid, answered); early {
				t.Fatalf("the edit answered %d before it waited for the lock: %s", response.Code, response.Body.String())
			}
			requests.Advance(otherWriter)
			if test.otherWrites != "" {
				if _, err := hold.Exec(t.Context(), test.otherWrites, key); err != nil {
					t.Fatalf("write under the held lock: %v", err)
				}
			}
			if test.clientLeft {
				refuseDials.Store(test.cancelRefused)
				closeRequest()
			} else if test.limit == 0 {
				if err := hold.Commit(t.Context()); err != nil {
					t.Fatalf("commit the other writer: %v", err)
				}
			}
			if response := apitest.AwaitResponse(t, answered); response.Code != test.status {
				t.Fatalf("edit = %d, want %d: %s", response.Code, test.status, response.Body.String())
			}
			requireEditedLine(t, apitest.OneAccessLogLine(t, logged, before), handler, artifactID, 1, test.status, test.want)
		})
	}
}

func TestAnEditsRequestLineCountsEachLoadOfItsDocument(t *testing.T) {
	t.Parallel()
	const (
		load        = 200 * time.Millisecond
		copied      = 30 * time.Millisecond
		missingRows = 20 * time.Millisecond
		openCheck   = 10 * time.Millisecond
	)
	requests := clocktest.New(time.Now())
	logged, logger := apitest.ServerLog()
	var duringLoad, atOpenCheck, atLoadWait atomic.Pointer[func()]
	var loadFails atomic.Bool
	var between atomic.Pointer[func(*docs.LoadedDocument)]
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		Clock: requests, DocumentClock: clocktest.New(time.Now()), Logger: logger,
		DocsTestOptions: apitest.DocsTestOptions{
			NoCompactionQueue: true,
			Persistence: func(database *store.Store) docs.VersionedStore {
				return timedLoadStore{VersionedStore: docs.NewPgVersioned(database), loading: func() error {
					if open := duringLoad.Swap(nil); open != nil {
						(*open)()
						return nil
					}
					requests.Advance(load)
					if loadFails.Swap(false) {
						return fmt.Errorf("%w: the test fails this load", docs.ErrServiceUnavailable)
					}
					return nil
				}, loaded: func(document *docs.LoadedDocument) {
					if change := between.Swap(nil); change != nil {
						(*change)(document)
					}
				}}
			},
		},
	})
	readHistorySizesWithoutHurry(deps)
	documents := deps.Docs.(*docs.Service)
	documents.OnForkPointPositionForTest(func(string) { requests.Advance(copied) })
	documents.OnRowsBehindReadForTest(func(string) { requests.Advance(missingRows) })
	documents.OnColdForkDecodedForTest(func(string) { requests.Advance(copied) })
	documents.OnReadPointDrainForTest(func(room string) {
		if room == "" {
			t.Error("an edit read the position of an open document without the document's name")
		}
	})
	config := database.Pool.Config()
	config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer,
		statementStart{holds: "left join doc_updates stored", then: func() { requests.Advance(missingRows) }},
		statementStart{holds: "select coalesce(i.closed_at is null, true)", then: onceSet(&atOpenCheck)},
		statementStart{holds: "select bound, set_config('idle_in_transaction_session_timeout'", then: onceSet(&atLoadWait)},
	)
	_, editHandler, _ := testserver.OneConnectionServerOn(t, deps, config)
	for _, test := range []struct {
		name            string
		project         string
		ops             func(table string) []map[string]any
		conditional     bool
		open            bool
		behind          bool
		replaced        bool
		folds           bool
		opensDuringLoad bool
		anotherLoads    bool
		closesUnloaded  bool
		clientLeft      bool
		status          int
		want            map[string]string
	}{
		{
			name: "an empty list of operations", project: "NONE", want: map[string]string{"edit_lock_held_ms": "200", "edit_load_ms": "200"},
			ops: noOperations,
		},
		{
			name: "a row deleted with a precondition, which is looked up and deleted in the copy loaded before the lock", project: "ROWS", conditional: true,
			want: map[string]string{"edit_lock_held_ms": "20", "edit_load_ms": "220"},
			ops:  deleteRow(1),
		},
		{
			name: "an empty list of operations for a document that is open", project: "BARE", open: true,
			want: map[string]string{"edit_lock_held_ms": "0"},
			ops:  noOperations,
		},
		{
			name: "a row deleted with a precondition from a document that is open, in the copy made before the lock", project: "LIVE", open: true, conditional: true,
			want: map[string]string{"edit_lock_held_ms": "0"},
			ops:  deleteRow(1),
		},
		{
			name: "an empty list of operations for an open document that lacks a stored update", project: "BEHIND", open: true, behind: true,
			want: map[string]string{"edit_lock_held_ms": "20", "edit_load_ms": "20"},
			ops:  noOperations,
		},
		{
			name: "a row deleted with a precondition from an open document that lacks a stored update, which it takes before the lock", project: "LACKS", open: true, behind: true, conditional: true,
			want: map[string]string{"edit_lock_held_ms": "0", "edit_load_ms": "0"},
			ops:  deleteRow(1),
		},
		{
			name: "a page opens during the load before the lock, so the edit changes the open document", project: "FIRST", conditional: true, opensDuringLoad: true,
			want: map[string]string{"edit_lock_held_ms": "0", "edit_load_ms": "200"},
			ops:  deleteRow(1),
		},
		{
			name: "a refused row prevalidation", project: "REFUSED", conditional: true, status: http.StatusBadRequest,
			want: map[string]string{"edit_lock_held_ms": "20", "edit_load_ms": "220"},
			ops:  deleteRow(99),
		},
		{
			name: "a history that is replaced between the load and the lock, so the document is loaded again under it", project: "AGAIN", replaced: true,
			want: map[string]string{"edit_lock_held_ms": "220", "edit_load_ms": "420", "edit_again_under_lock": "replaced_history"},
			ops:  changeSecond,
		},
		{
			name: "a page opens while the document is loaded again under the lock", project: "COPY", replaced: true, opensDuringLoad: true,
			want: map[string]string{"edit_lock_held_ms": "220", "edit_load_ms": "420", "edit_again_under_lock": "replaced_history"},
			ops:  changeSecond,
		},
		{
			name: "a history that no edit can own as it is stored, so it is loaded again and folded before the lock", project: "FOLD", folds: true,
			want: map[string]string{"edit_lock_held_ms": "20", "edit_load_ms": "420"},
			ops:  changeSecond,
		},
		{
			name: "a document that another request is loading, which the edit waits for under its lock", project: "WAITS", anotherLoads: true,
			want: map[string]string{"edit_lock_held_ms": "200"},
			ops:  noOperations,
		},
		{
			name: "an open document that closes before it is read, and whose load then fails", project: "CLOSES", open: true, closesUnloaded: true, status: http.StatusServiceUnavailable,
			want: map[string]string{"edit_lock_held_ms": "200", "edit_load_ms": "200"},
			ops:  noOperations,
		},
		{
			name: "ended by its client before the load of a document that is not open", project: "LEFT", clientLeft: true, status: http.StatusInternalServerError,
			want: map[string]string{"edit_lock_held_ms": "10"},
			ops:  noOperations,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, artifactID := createEditedIssue(t, handler, test.project)
			blocks := apitest.ReadDocumentPreconditionBlocks(t, handler, artifactID)
			body := map[string]any{"ops": test.ops(blocks[len(blocks)-1].ID)}
			if test.conditional {
				body["precondition"] = apitest.UploadBase(t, handler, artifactID)
			}
			if test.open {
				if err := openDocument(t.Context(), documents, artifactID); err != nil {
					t.Fatalf("open the document before the edit: %v", err)
				}
			}
			if test.behind {
				if err := docs.AppendStoredChangeForTest(t.Context(), database, artifactID, func(transaction *crdt.Transaction, _ *crdt.YXmlFragment) error {
					docs.FillItemsForTest(transaction, "beside the open document", 1)
					return nil
				}); err != nil {
					t.Fatalf("store an update that the open document lacks: %v", err)
				}
			}
			open := func() {
				if err := openDocument(context.Background(), documents, artifactID); err != nil {
					t.Errorf("open the page during a load: %v", err)
				}
			}
			if test.opensDuringLoad && !test.replaced {
				duringLoad.Store(&open)
			}
			if test.anotherLoads {
				loading, loaded, opened := make(chan struct{}), make(chan struct{}), make(chan struct{})
				held := func() {
					close(loading)
					<-loaded
				}
				duringLoad.Store(&held)
				go func() {
					defer close(opened)
					open()
				}()
				testwait.Receive(t, "the other request to load the document", loading)
				finish := func() {
					requests.Advance(load)
					close(loaded)
				}
				atLoadWait.Store(&finish)
				defer testwait.Receive(t, "the other request to have the document", opened)
			}
			ctx, closeRequest := context.WithCancel(t.Context())
			defer closeRequest()
			if test.closesUnloaded || test.clientLeft {
				change := func() {
					if test.clientLeft {
						requests.Advance(openCheck)
						closeRequest()
						return
					}
					loadFails.Store(true)
					if err := documents.Evict(testwait.Context(t), artifactID); err != nil {
						t.Errorf("close the document before the edit reads it: %v", err)
					}
				}
				atOpenCheck.Store(&change)
			}
			if test.replaced || test.folds {
				change := func(document *docs.LoadedDocument) {
					if test.folds {
						*document = docs.LoadedDocument{}
						return
					}
					if _, err := database.Pool.Exec(context.Background(), `update doc_room_state set generation = generation + 1 where artifact_id = $1`, artifactID); err != nil {
						t.Errorf("replace the history after the load: %v", err)
					}
					if test.opensDuringLoad {
						duringLoad.Store(&open)
					}
				}
				between.Store(&change)
			}
			test.want["edit_queue_wait_ms"], test.want["edit_lock_wait_ms"], test.want["edit_document_open"] = "0", "0", strconv.FormatBool(test.open)
			test.want["edit_history_bytes"] = storedHistoryBytesOf(t, database, artifactID)
			before := len(apitest.AccessLines(t, logged))
			status := test.status
			if status == 0 {
				status = http.StatusOK
			}
			response := httptest.NewRecorder()
			editHandler.ServeHTTP(response, newEditRequest(ctx, t, artifactID, body))
			if response.Code != status {
				t.Fatalf("edit = %d, want %d: %s", response.Code, status, response.Body.String())
			}
			requireEditedLine(t, apitest.OneAccessLogLine(t, logged, before), handler, artifactID, len(test.ops("")), status, test.want)
		})
	}
}

type silentRooms struct{ roombus.Transport }

func (silentRooms) Request(ctx context.Context, _ string, _ []byte, _ envoybus.QueueBound, _ func(envoybus.RoomMessage) bool) (envoybus.Replies, error) {
	<-ctx.Done()
	return envoybus.Replies{}, ctx.Err()
}

func TestAnEditsRequestLineCountsItsWaitForASilentServer(t *testing.T) {
	t.Parallel()
	const (
		answerWait = 500 * time.Millisecond
		waited     = 300 * time.Millisecond
	)
	requests, documents := clocktest.New(time.Now()), clocktest.New(time.Now())
	logged, logger := apitest.ServerLog()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		Clock: requests, DocumentClock: documents, Logger: logger,
		DocsTestOptions: apitest.DocsTestOptions{NoCompactionQueue: true, Rooms: silentRooms{roombus.None()}},
	})
	readHistorySizesWithoutHurry(deps)
	_, artifactID := createEditedIssue(t, handler, "TEST")
	silent := roomowner.New(uuid.NewString(), func(context.Context, string) error { return roombus.ErrOwnerGone })
	claim, err := silent.Judge(t.Context(), database.Pool, artifactID)
	if err == nil {
		_, err = silent.Take(t.Context(), database.Pool, claim)
	}
	if err != nil {
		t.Fatalf("make the silent server the document's owner: %v", err)
	}
	before := len(apitest.AccessLines(t, logged))
	historyBytes := storedHistoryBytesOf(t, database, artifactID)

	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- apitest.EditDocument(t, handler, artifactID, map[string]any{"ops": changeSecond("")})
	}()
	documents.AwaitArmedAt(t, "the question for text the edit would lose, its wait for the silent server", documents.Now().Add(answerWait))
	requests.Advance(waited)
	documents.Advance(answerWait)
	if response := apitest.AwaitResponse(t, answered); response.Code != http.StatusOK {
		t.Fatalf("edit beside a silent server = %d: %s", response.Code, response.Body.String())
	}
	requireEditedLine(t, apitest.OneAccessLogLine(t, logged, before), handler, artifactID, 1, http.StatusOK, map[string]string{
		"edit_queue_wait_ms": "0", "edit_lock_wait_ms": "0", "edit_lock_held_ms": "300", "edit_load_ms": "0", "edit_servers_wait_ms": "300",
		"edit_document_open": "false", "edit_history_bytes": historyBytes,
	})
}

func TestAnEditsRequestLineShowsItsWaitForTheWriteBeforeIt(t *testing.T) {
	t.Parallel()
	const (
		otherWrite = 2 * time.Second
		load       = 200 * time.Millisecond
	)
	requests := clocktest.New(time.Now())
	logged, logger := apitest.ServerLog()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		Clock: requests, DocumentClock: clocktest.New(time.Now()), Logger: logger,
		DocsTestOptions: apitest.DocsTestOptions{
			NoCompactionQueue: true,
			Persistence: func(database *store.Store) docs.VersionedStore {
				return timedLoadStore{VersionedStore: docs.NewPgVersioned(database), loading: func() error {
					requests.Advance(load)
					return nil
				}}
			},
		},
	})
	readHistorySizesWithoutHurry(deps)

	for _, test := range []struct {
		name       string
		project    string
		busy       bool
		clientLeft bool
		status     int
		want       map[string]string
	}{
		{
			name: "no other write of its issue", project: "FREE", status: http.StatusOK,
			want: map[string]string{
				"edit_queue_wait_ms": "0", "edit_lock_wait_ms": "0", "edit_lock_held_ms": "0", "edit_load_ms": "200", "edit_document_open": "false",
			},
		},
		{
			name: "it goes on once the other write is done", project: "NEXT", busy: true, status: http.StatusOK,
			want: map[string]string{
				"edit_queue_wait_ms": "2000", "edit_lock_wait_ms": "0", "edit_lock_held_ms": "0", "edit_load_ms": "200", "edit_document_open": "false",
			},
		},
		{
			name: "its client leaves while it waits", project: "LEFT", busy: true, clientLeft: true, status: http.StatusInternalServerError,
			want: map[string]string{"edit_queue_wait_ms": "2000"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			key, artifactID := createEditedIssue(t, handler, test.project)
			test.want["edit_history_bytes"] = storedHistoryBytesOf(t, database, artifactID)
			before := len(apitest.AccessLines(t, logged))
			var other pgx.Tx
			if test.busy {
				var err error
				other, err = database.Pool.BeginInTurn(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
					return store.LockOwner(ctx, tx, store.IssueOwner(key))
				})
				if err != nil {
					t.Fatalf("open the other write of the issue: %v", err)
				}
				defer other.Rollback(context.Background())
			}
			ctx, closeRequest := context.WithCancel(t.Context())
			defer closeRequest()
			request := newEditRequest(ctx, t, artifactID, map[string]any{"ops": changeSecond("")})
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				answered <- response
			}()
			if test.busy {
				testwait.UntilBeforeAnswer(t, "the edit to wait behind the other write (the writers in memory)", "the edit", answered, func() (int, bool) {
					waiting := database.Pool.WritersInMemoryForTest()
					return waiting, waiting == 1
				})
				requests.Advance(otherWrite)
				if test.clientLeft {
					closeRequest()
				} else if err := other.Rollback(t.Context()); err != nil {
					t.Fatalf("end the other write: %v", err)
				}
			}
			if response := apitest.AwaitResponse(t, answered); response.Code != test.status {
				t.Fatalf("edit = %d, want %d: %s", response.Code, test.status, response.Body.String())
			}
			requireEditedLine(t, apitest.OneAccessLogLine(t, logged, before), handler, artifactID, 1, test.status, test.want)
		})
	}
}

func TestAnEditGoesOnWithoutAHistorySizeThatTakesTooLong(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		Clock: clocktest.New(time.Now()), DocumentClock: clocktest.New(time.Now()), Logger: logger,
		DocsTestOptions: apitest.DocsTestOptions{NoCompactionQueue: true},
	})
	_, artifactID := createEditedIssue(t, handler, "SLOW")
	config := database.Pool.Config()
	config.ConnConfig.RuntimeParams["statement_timeout"] = "0"
	_, editHandler, _ := testserver.OneConnectionServerOn(t, deps, config)
	if response := apitest.EditDocument(t, editHandler, artifactID, map[string]any{
		"ops": []map[string]any{{"op": "replace", "find": "Began.", "with": "Begun."}},
	}); response.Code != http.StatusOK {
		t.Fatalf("the edit that prepares the read = %d: %s", response.Code, response.Body.String())
	}
	if err := openDocument(t.Context(), deps.Docs.(*docs.Service), artifactID); err != nil {
		t.Fatalf("open the document before the edit: %v", err)
	}
	before := len(apitest.AccessLines(t, logged))

	hold, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the transaction that holds up the read: %v", err)
	}
	defer hold.Rollback(context.Background())
	if _, err := hold.Exec(t.Context(), `lock table doc_updates in access exclusive mode`); err != nil {
		t.Fatalf("hold up the read of the history's size: %v", err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- apitest.EditDocument(t, editHandler, artifactID, map[string]any{"ops": changeSecond("")})
	}()
	testwait.UntilBeforeAnswer(t, "the read of the history's size to end at its limit", "the edit", answered, func() (bool, bool) {
		ended := strings.Contains(logged.String(), "stored history for its request line")
		return ended, ended
	})
	if err := hold.Rollback(t.Context()); err != nil {
		t.Fatalf("let the edit read the history: %v", err)
	}
	if response := apitest.AwaitResponse(t, answered); response.Code != http.StatusOK {
		t.Fatalf("edit = %d, want %d: %s", response.Code, http.StatusOK, response.Body.String())
	}
	requireEditedLine(t, apitest.OneAccessLogLine(t, logged, before), handler, artifactID, 1, http.StatusOK, map[string]string{
		"edit_queue_wait_ms": "0", "edit_lock_wait_ms": "0", "edit_lock_held_ms": "0", "edit_document_open": "true",
	})
}

//nolint:paralleltest // it counts the read-backs of the whole process (pmdoc.CountReadBacksForTest).
func TestAnEditsRequestLineCountsTheWholeTextsThatItReadBack(t *testing.T) {
	logged, logger := apitest.ServerLog()
	handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		Clock: clocktest.New(time.Now()), DocumentClock: clocktest.New(time.Now()), Logger: logger,
		DocsTestOptions: apitest.DocsTestOptions{NoCompactionQueue: true, BrowserPeers: true},
	})
	var long strings.Builder
	for line := range 40 {
		fmt.Fprintf(&long, "Line %02d of a document in which a change is a small part.\n\n", line)
	}
	var read atomic.Int64
	testcleanup.Add(t, pmdoc.CountReadBacksForTest(func(int) { read.Add(1) }))
	for _, test := range []struct {
		name, project, markdown string
		open, typed             bool
		want                    int64
	}{
		{name: "a closed document", project: "SHUT", markdown: long.String()},
		{name: "a document that a page opened", project: "OPEN", markdown: long.String(), open: true},
		{name: "a document that a person typed in", project: "TYPED", markdown: long.String(), open: true, typed: true, want: 1},
		{name: "changes that are most of their document", project: "SMALL", markdown: "Line 03 and\n\nLine 20.\n", want: 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			artifactID := apitest.CreateInteractionIssue(t, handler, test.project, "Counted edit", test.markdown).PrimaryArtifactID
			if test.open {
				page := apitest.ConnectBrowserPeer(t, deps.Docs.(*docs.Service), artifactID)
				testcleanup.Add(t, page.Close)
				if test.typed {
					page.Edit(t, func(tree *pmdoc.Node) error {
						tree.Children[30].Children[0].Text += "q"
						return nil
					})
					page.Barrier(t)
				}
			}
			before, from := len(apitest.AccessLines(t, logged)), read.Load()
			if response := apitest.EditDocument(t, handler, artifactID, map[string]any{"ops": []map[string]any{
				{"op": "replace", "find": "Line 03", "with": "Row 03"},
				{"op": "insert", "after": "Line 20", "markdown": "Put in."},
			}}); response.Code != http.StatusOK {
				t.Fatalf("edit = %d: %s", response.Code, response.Body.String())
			}
			counted, line := read.Load()-from, apitest.OneAccessLogLine(t, logged, before)
			if got := accesslogtest.Field(line, "edit_whole_reads"); counted != test.want || got != strconv.FormatInt(counted, 10) {
				t.Errorf("the edit read %d whole texts back and its line says %q, want %d:\n%s", counted, got, test.want, line)
			}
		})
	}
}
