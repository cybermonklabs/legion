package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	alice = "alice@example.com"
	bob   = "bob@example.com"
)

// seeded is a reader's Inbox: two open asks waiting on alice and one waiting on bob, three of
// alice's threads (unread, read and dismissed) and one agent conversation of hers holding an
// unread reply.
type seeded struct {
	db                 *store.Store
	handler            http.Handler
	mine, others       []string
	unread, read, gone string
	agentRoot, project string
	issue              string
}

func seedInbox(t *testing.T) seeded {
	t.Helper()
	db := storetest.Open(t)
	handler := serveDispatch(t, db)
	s := seeded{db: db, handler: handler, project: "CORE"}
	created(t, send(t, handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": "CORE", "name": "Core"}, alice))
	s.issue = issueKey(t, handler, "Asks")
	for _, asked := range []string{alice, alice, bob} {
		ask := created(t, send(t, handler, http.MethodPost, "/api/v1/issues/"+s.issue+"/asks", map[string]any{
			"question": "Which way, " + asked + "?", "asked_of": asked, "actor": sessionActor,
		}, ""))
		id, _ := ask["id"].(string)
		if asked == alice {
			s.mine = append(s.mine, id)
		} else {
			s.others = append(s.others, id)
		}
	}
	threads := issueKey(t, handler, "Threads")
	thread := func() string {
		root := created(t, send(t, handler, http.MethodPost, "/api/v1/issues/"+threads+"/comments", map[string]any{"body": "Alice writes."}, alice))
		id, _ := root["id"].(string)
		created(t, send(t, handler, http.MethodPost, "/api/v1/issues/"+threads+"/comments", map[string]any{"body": "Bob answers.", "reply_to": id}, bob))
		return id
	}
	s.unread, s.read, s.gone = thread(), thread(), thread()
	exec(t, db, `update user_threads set read_through = now() where login = $1 and thread_id = $2`, alice, s.read)
	exec(t, db, `update user_threads set read_through = now(), dismissed_at = now() where login = $1 and thread_id = $2`, alice, s.gone)
	if err := db.Pool.QueryRow(t.Context(), `insert into messages (target, author, body) values ('session:s1', $1, 'Deploy is tonight.') returning id::text`,
		map[string]string{"kind": "user", "id": alice}).Scan(&s.agentRoot); err != nil {
		t.Fatal(err)
	}
	exec(t, db, `insert into messages (target, author, body, in_reply_to) values ('session:s1', '{"kind":"session","id":"s1"}', 'Noted.', $1::uuid)`, s.agentRoot)
	return s
}

func request(t *testing.T, reader, waitingOn, state string) inbox.Request {
	t.Helper()
	return inbox.Request{
		Reader: reader, Who: model.Actor{Kind: "user", ID: reader}, State: state, WaitingOn: waitingOn,
		Credential: credentialFor(t, model.BrowserActor(reader)), RewriteBound: time.Minute,
	}
}

func credentialFor(t *testing.T, actor model.Actor) []byte {
	t.Helper()
	credential, err := access.CredentialArgument(actor)
	if err != nil {
		t.Fatal(err)
	}
	return credential
}

func aliceCredential(t *testing.T, projects ...string) []byte {
	t.Helper()
	owner := alice
	return credentialFor(t, model.Actor{
		Kind: "session", ID: "session-alice", Owner: &owner,
		Credential: &model.Credential{Session: "session-alice", Scopes: []string{model.ScopePerson}, Projects: projects},
	})
}

// Alice is listed on SECRET but does not own it. Her browser can see it; a token that lists only
// CORE cannot.
func makeSecretPrivate(t *testing.T, db *store.Store) {
	t.Helper()
	exec(t, db, `update projects set visibility = 'private', owner = $1 where key = 'SECRET'`, bob)
	exec(t, db, `insert into project_access (project_key, principal_kind, principal, added_by)
		values ('SECRET', 'person', $1, '{"kind":"user","id":"bob@example.com"}')`, alice)
}

// TestReadKeepsTheViewersProjects: a viewer that does not see project SECRET gets none of its
// asks under waiting_on anyone or waiting_on the person they wait on, and none of the reader's
// threads of it, while CORE's ask and thread stay; a viewer that sees every project gets them.
func TestReadKeepsTheViewersProjects(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	created(t, send(t, s.handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": "SECRET", "name": "Secret"}, alice))
	secret := created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "SECRET", "title": "Hidden"}, alice))
	secretKey, _ := secret["key"].(string)
	secretAsk := idOf(created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues/"+secretKey+"/asks", map[string]any{
		"question": "Hidden?", "asked_of": bob, "actor": sessionActor,
	}, "")))
	created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues/"+secretKey+"/asks", map[string]any{
		"question": "Hidden for you?", "asked_of": alice, "actor": sessionActor,
	}, ""))
	makeSecretPrivate(t, s.db)
	var secretThread string
	if err := s.db.Pool.QueryRow(t.Context(), `
		insert into user_threads (login, thread_id, kind, project_key, issue_key, replied_at, read_through)
		values ($1, gen_random_uuid(), 'comment', 'SECRET', $2, now(), now() - interval '1 day')
		returning thread_id::text`, alice, secretKey).Scan(&secretThread); err != nil {
		t.Fatal(err)
	}
	holdsAsk := func(page inbox.Page, id string) bool {
		return slices.ContainsFunc(page.Asks, func(row inbox.AskRow) bool { return row.ID == id })
	}
	coreOnly, browser := aliceCredential(t, "CORE"), credentialFor(t, model.BrowserActor(alice))
	for _, waitingOn := range []string{inbox.WaitingOnAnyone, bob} {
		for _, test := range []struct {
			name       string
			credential []byte
			sees       bool
		}{{"a token that lists only CORE", coreOnly, false}, {"Alice's browser", browser, true}} {
			r := request(t, alice, waitingOn, inbox.StateInbox)
			r.Credential = test.credential
			page := read(t, s.db.Pool, r)
			wantProjects := []string{"CORE"}
			if test.sees {
				wantProjects = append(wantProjects, "SECRET")
			}
			assertProjectionViewer(t, page, wantProjects, true, true)
			if holdsAsk(page, secretAsk) != test.sees || holdsThread(page, secretThread) != test.sees {
				t.Fatalf("%s, waiting on %s: SECRET's ask held %t, its thread held %t; want %t", test.name, waitingOn,
					holdsAsk(page, secretAsk), holdsThread(page, secretThread), test.sees)
			}
			if !holdsThread(page, s.unread) || !holdsAsk(page, s.others[0]) {
				t.Fatalf("%s, waiting on %s: CORE's thread held %t, CORE's ask held %t; want both", test.name, waitingOn,
					holdsThread(page, s.unread), holdsAsk(page, s.others[0]))
			}
		}
	}
	// An ask of SECRET that waits on the reader is in no count of a viewer that does not see
	// SECRET, and in both shapes' counts of one that does: the counts alone and the list's counts
	// are one number for each viewer (R23).
	for _, test := range []struct {
		name        string
		credential  []byte
		asksWaiting int
	}{{"a token that lists only CORE", coreOnly, 2}, {"Alice's browser", browser, 3}} {
		for _, countsOnly := range []bool{false, true} {
			r := request(t, alice, inbox.WaitingOnMe, inbox.StateInbox)
			r.Credential, r.CountsOnly = test.credential, countsOnly
			page := read(t, s.db.Pool, r)
			if counts := page.Counts; counts.AsksWaiting != test.asksWaiting {
				t.Fatalf("%s, counts only %t: %d asks waiting, want %d (%+v)", test.name, countsOnly, counts.AsksWaiting, test.asksWaiting, counts)
			}
			if countsOnly {
				assertProjectionViewer(t, page, nil, false, false)
			}
		}
	}
}

// TestTheCountsAreTheListsCounts: for each viewer, state and waiting_on the fixtures cover, a
// private project's ask and thread included, the counts alone (CountsOnly) answer the counts the
// list answers beside its entries: the two shapes read the counts by different statements, and
// the Inbox number is one number however it is read (R23). Each viewer's counts are also held to
// what the seed wrote, so two shapes that both read nothing do not pass.
func TestTheCountsAreTheListsCounts(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	created(t, send(t, s.handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": "SECRET", "name": "Secret"}, alice))
	secret := created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "SECRET", "title": "Hidden"}, alice))
	secretKey, _ := secret["key"].(string)
	created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues/"+secretKey+"/asks", map[string]any{
		"question": "Hidden for you?", "asked_of": alice, "actor": sessionActor,
	}, ""))
	makeSecretPrivate(t, s.db)
	exec(t, s.db, `
		insert into user_threads (login, thread_id, kind, project_key, issue_key, replied_at, read_through)
		values ($1, gen_random_uuid(), 'comment', 'SECRET', $2, now(), now() - interval '1 day')`, alice, secretKey)
	for _, viewer := range []struct {
		name       string
		credential []byte
		want       inbox.Counts
	}{
		// Two asks of CORE wait on alice; her unread CORE thread and her agent conversation are
		// unread. SECRET adds one ask and one thread for a viewer that sees it.
		{"a token that lists only CORE", aliceCredential(t, "CORE"),
			inbox.Counts{AsksWaiting: 2, ThreadsUnread: 2, NeedsYou: 4, ByType: map[string]int{"question": 2, "thread": 2}}},
		{"Alice's browser", credentialFor(t, model.BrowserActor(alice)),
			inbox.Counts{AsksWaiting: 3, ThreadsUnread: 3, NeedsYou: 6, ByType: map[string]int{"question": 3, "thread": 3}}},
	} {
		for _, state := range []string{inbox.StateInbox, inbox.StateUnread} {
			for _, waitingOn := range []string{inbox.WaitingOnMe, inbox.WaitingOnAnyone} {
				r := request(t, alice, waitingOn, state)
				r.Credential = viewer.credential
				list := read(t, s.db.Pool, r).Counts
				r.CountsOnly = true
				counts := read(t, s.db.Pool, r).Counts
				if !reflect.DeepEqual(counts, list) {
					t.Fatalf("%s, state %s, waiting on %s: the counts alone are %+v, the list's counts %+v", viewer.name, state, waitingOn, counts, list)
				}
				if !reflect.DeepEqual(list, viewer.want) {
					t.Fatalf("%s, state %s, waiting on %s: the counts are %+v, want %+v", viewer.name, state, waitingOn, list, viewer.want)
				}
			}
		}
	}
}

func read(t *testing.T, pool *store.Pool, r inbox.Request) inbox.Page {
	t.Helper()
	page, err := inbox.Read(t.Context(), pool, r)
	if err != nil {
		var failed *pgconn.PgError
		if errors.As(err, &failed) && failed.Position > 0 {
			sent := &storetest.StatementRecorder{}
			_, _ = inbox.Read(t.Context(), storetest.Traced(t, pool, sent, nil), r)
			for _, statement := range sent.Statements() {
				if at := int(failed.Position) - 1; strings.HasPrefix(statement, "with recursive") && at < len(statement) {
					t.Logf("in a half's statement:\n%s<<HERE>>%s", statement[max(0, at-600):at], statement[at:min(len(statement), at+200)])
				}
			}
		}
		t.Fatalf("read %+v: %v", r, err)
	}
	return page
}

func assertProjectionViewer(t *testing.T, page inbox.Page, sees []string, open, private bool) {
	t.Helper()
	if !slices.Equal(page.Viewer.Sees, sees) || page.Viewer.Open != open || page.Viewer.AnyPrivate != private {
		t.Fatalf("projection viewer=%+v, want sees=%v open=%t private=%t", page.Viewer, sees, open, private)
	}
}

// statements records the text and the arguments of each statement a pool sends (a pgx.QueryTracer).
type statements struct {
	mu   sync.Mutex
	sent []string
	args [][]any
}

func (s *statements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, strings.TrimSpace(data.SQL))
	s.args = append(s.args, data.Args)
	return ctx
}

func (*statements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *statements) since(from int) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.sent[from:])
}

func (s *statements) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sent)
}

func (s *statements) argsOf(at int) []any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.args[at]
}

// TestReadIsTwoStatementsOverOneSnapshot analyzes every table that the read names: where autovacuum has
// analyzed only some, the planner can join every open ask to every thread, which outlasts the
// statement timeout.
func TestReadIsTwoStatementsOverOneSnapshot(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	for range 497 {
		created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues/"+s.issue+"/asks", map[string]any{
			"question": "Another?", "asked_of": alice, "actor": sessionActor,
		}, ""))
	}
	exec(t, s.db, `
		insert into user_threads (login, thread_id, kind, project_key, issue_key, replied_at, read_through)
		select $1, gen_random_uuid(), 'comment', 'CORE', $2, now() - (n || ' seconds')::interval,
		       case when n % 4 = 0 then now() - interval '1 day' else now() end
		from generate_series(1, 2000) n`, alice, s.issue)
	if err := testdb.ExecSetupMaintenance(t.Context(), s.db.Pool, `analyze asks, ask_blocks, ask_block_state, ask_followers, events, graph_nodes, graph_tuples,
		issues, projects, artifacts, comments, messages, user_threads`); err != nil {
		t.Fatalf("analyze the seeded rows: %v", err)
	}
	recorded := &statements{}
	shared := storetest.Traced(t, s.db.Pool, recorded, nil)
	single := storetest.Reopened(t, s.db, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = recorded
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
	}).Pool
	requestPool, err := store.OpenRequestPoolForTest(t.Context(), shared)
	if err != nil {
		t.Fatal(err)
	}
	viewer := store.Viewer{Person: alice, Sees: []string{"CORE"}, Open: true}
	requestCtx := store.WithViewer(t.Context(), viewer)
	var resolves atomic.Int64
	resolvingCtx := store.WithTransactionViewerSource(requestCtx, func(ctx context.Context, _ pgx.Tx, _ pgx.TxOptions) (context.Context, *store.PreparedViewer, error) {
		resolves.Add(1)
		prepared, err := store.Prepare(viewer)
		return ctx, prepared, err
	})
	// Each pool opens its connections on a read before the counted ones, so no connection's setup
	// is counted as the read's.
	for _, warm := range []struct {
		ctx  context.Context
		pool *store.Pool
	}{{inbox.WithImportFirst(t.Context()), shared}, {t.Context(), single}, {inbox.WithImportFirst(requestCtx), requestPool}} {
		if _, err := inbox.Read(warm.ctx, warm.pool, request(t, alice, inbox.WaitingOnMe, inbox.StateInbox)); err != nil {
			t.Fatal(err)
		}
	}
	type shape struct {
		name                                 string
		pool                                 *store.Pool
		ctx                                  context.Context
		countsOnly                           bool
		exports, imports, begins, statements int
	}
	for _, want := range []shape{
		{"import", shared, inbox.WithImportFirst(t.Context()), false, 1, 1, 2, 7},
		{"request import", requestPool, inbox.WithImportFirst(requestCtx), false, 1, 1, 2, 7},
		{"request import of a resolved viewer", requestPool, inbox.WithImportFirst(resolvingCtx), false, 1, 1, 2, 7},
		{"one connection", single, t.Context(), false, 1, 0, 1, 5},
		{"counts", shared, t.Context(), true, 0, 0, 0, 2},
	} {
		for _, trees := range []bool{false, true} {
			r := request(t, alice, inbox.WaitingOnMe, inbox.StateInbox)
			r.CountsOnly, r.Trees = want.countsOnly, trees
			before := recorded.count()
			page, err := inbox.Read(want.ctx, want.pool, r)
			if err != nil {
				t.Fatalf("%s, trees %t: %v", want.name, trees, err)
			}
			sent := recorded.since(before)
			if want.countsOnly {
				assertProjectionViewer(t, page, nil, false, false)
			} else {
				assertProjectionViewer(t, page, []string{"CORE"}, true, false)
			}
			var reads, exports, imports, begins int
			for _, statement := range sent {
				switch {
				case strings.HasPrefix(statement, "with recursive"):
					reads++
				case statement == "select pg_export_snapshot()":
					exports++
				case strings.HasPrefix(statement, "begin isolation level repeatable read read only"):
					begins++
				}
				if strings.Contains(statement, "set transaction snapshot '") {
					imports++
				}
			}
			if reads != 2 || exports != want.exports || imports != want.imports || begins != want.begins || len(sent) != want.statements {
				t.Fatalf("%s, trees %t: %d reads, %d exports, %d imports, %d repeatable-read begins, %d statements; want 2, %d, %d, %d, %d:\n%v",
					want.name, trees, reads, exports, imports, begins, len(sent), want.exports, want.imports, want.begins, want.statements, sent)
			}
			if !want.countsOnly && (len(page.Asks) != 499 || len(page.Threads) < 2002) {
				t.Fatalf("%s: Read answered %d asks and %d threads, want 499 and at least 2,002", want.name, len(page.Asks), len(page.Threads))
			}
		}
	}
	if got := resolves.Load(); got != 2 {
		t.Fatalf("the two lists of a request that resolves its viewer resolved it %d times, want once each", got)
	}
}

// TestReadOnOneConnectionAnswersTheSharedPoolsPage reads the list on a pool of one connection,
// which the exporter holds while the importer asks for a second: the ask half reads the thread
// half itself on the exporter's transaction, and the page is the one the shared pool answers.
// Before the importer could be dropped, the exporter's rollback ended its snapshot before the
// import and the read failed with "invalid snapshot identifier".
func TestReadOnOneConnectionAnswersTheSharedPoolsPage(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	single := storetest.SingleConnection(t, s.db).Pool
	for _, r := range []inbox.Request{
		request(t, alice, inbox.WaitingOnMe, inbox.StateInbox),
		request(t, alice, inbox.WaitingOnAnyone, inbox.StateUnread),
	} {
		want, got := read(t, s.db.Pool, r), read(t, single, r)
		assertProjectionViewer(t, want, []string{"CORE"}, true, false)
		assertProjectionViewer(t, got, []string{"CORE"}, true, false)
		if !reflect.DeepEqual(entryKeys(got), entryKeys(want)) || !reflect.DeepEqual(got.Counts, want.Counts) || got.Total != want.Total {
			t.Fatalf("waiting on %q, %s: on one connection %v, counts %+v, total %d; on the shared pool %v, %+v, %d",
				r.WaitingOn, r.State, entryKeys(got), got.Counts, got.Total, entryKeys(want), want.Counts, want.Total)
		}
	}
}

type sentStatementKey struct{}

const exportSnapshot = "select pg_export_snapshot()"

type importStops struct {
	exporter, importer          atomic.Pointer[pgx.Conn]
	exported, exporterEnded     chan struct{}
	importerReads               chan struct{}
	switched, projectRestricted chan struct{}
}

func (s *importStops) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	sent := strings.TrimSpace(data.SQL)
	switch {
	case sent == exportSnapshot:
		s.exporter.Store(conn)
	case strings.Contains(sent, "set transaction snapshot '"):
		s.importer.Store(conn)
	case strings.HasPrefix(sent, "with recursive") && conn == s.importer.Load():
		close(s.importerReads)
		awaitClosed(ctx, s.projectRestricted)
	}
	return context.WithValue(ctx, sentStatementKey{}, sent)
}

func (s *importStops) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) {
	if conn != s.exporter.Load() {
		return
	}
	switch ctx.Value(sentStatementKey{}) {
	case exportSnapshot:
		close(s.exported)
		awaitClosed(ctx, s.switched)
	case "rollback":
		close(s.exporterEnded)
	}
}

func awaitClosed(ctx context.Context, stop <-chan struct{}) {
	select {
	case <-stop:
	case <-ctx.Done():
	}
}

// TestAnImportFromBeforeTheSwitchReadsNothingWrittenAfterIt: row security is turned on between the read's two
// transactions. The second begins after that, so a write that makes a project private does not wait for it, and by the
// snapshot that it imported it works as store.OpenRole all the same. It may show what everybody saw at that snapshot,
// and nothing from after it.
func TestAnImportFromBeforeTheSwitchReadsNothingWrittenAfterIt(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	exec(t, s.db, `update projects set owner = $1 where key = 'CORE'`, bob)
	comment := func(body map[string]any, login string) string {
		t.Helper()
		return idOf(created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues/"+s.issue+"/comments", body, login)))
	}
	answeredLater := comment(map[string]any{"body": "Alice asks around."}, alice)
	r := request(t, alice, inbox.WaitingOnMe, inbox.StateInbox)
	want := entryKeys(read(t, s.db.Pool, r))
	stops := &importStops{
		exported: make(chan struct{}), exporterEnded: make(chan struct{}), importerReads: make(chan struct{}),
		switched: make(chan struct{}), projectRestricted: make(chan struct{}),
	}
	storetest.AskAsStepTwo(t, s.db)
	stopped, err := store.OpenRequestPoolForTest(t.Context(), storetest.Traced(t, s.db.Pool, stops, nil))
	if err != nil {
		t.Fatal(err)
	}
	type answer struct {
		page inbox.Page
		err  error
	}
	answered := make(chan answer, 1)
	var before storetest.RequestRoles
	go func() {
		ctx := store.WithViewer(t.Context(), store.Viewer{Person: alice, Sees: []string{"CORE"}, Open: true})
		page, err := inbox.Read(inbox.WithImportFirst(before.Watch(ctx, "the read across the switch")), stopped, r)
		answered <- answer{page, err}
	}()
	reach := func(what string, stop <-chan struct{}) {
		t.Helper()
		testwait.UntilBeforeAnswer(t, what, "the Inbox read", answered, func() (struct{}, bool) {
			select {
			case <-stop:
				return struct{}{}, true
			default:
				return struct{}{}, false
			}
		})
	}

	reach("the first transaction has exported its snapshot", stops.exported)
	comment(map[string]any{"body": "Bob answers later.", "reply_to": answeredLater}, bob)
	storetest.TurnRowSecurityOn(t, s.db)
	close(stops.switched)
	reach("the second transaction is about to read", stops.importerReads)
	reach("the first transaction has ended", stops.exporterEnded)
	storetest.WriteAccess(t, s.db, "make CORE private while the second transaction is open", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, events.NewBroker(), "CORE", model.ProjectPrivate, model.BrowserActor(bob))
		return err
	})
	close(stops.projectRestricted)

	got := testwait.Receive(t, "the Inbox read's answer", answered)
	if got.err != nil {
		t.Fatal(got.err)
	}
	before.Require(t, "in a snapshot from before the switch", store.OpenRole)
	if holdsThread(got.page, answeredLater) {
		t.Errorf("the read shows thread %s, which was answered after its snapshot", answeredLater)
	}
	if keys := entryKeys(got.page); !slices.Equal(keys, want) {
		t.Errorf("the read answers %v, want %v, as at its snapshot", keys, want)
	}

	var after storetest.RequestRoles
	r.HidesRows = true
	next, err := inbox.Read(after.Watch(store.WithViewer(t.Context(), store.Viewer{Person: alice, Open: true}), "the next read"),
		storetest.RequestAsReleased(t, s.db).Pool, r)
	if err != nil {
		t.Fatal(err)
	}
	after.Require(t, "once CORE is private", store.RequestRole)
	if len(next.Asks) != 0 || len(next.Threads) != 0 {
		t.Errorf("once CORE is private, the next read holds %v, want no ask and no thread of it", entryKeys(next))
	}
	exec(t, s.db, `update projects set visibility = 'public' where key = 'CORE'`)
	if r.HidesRows = false; !holdsThread(read(t, s.db.Pool, r), answeredLater) {
		t.Error("control: with CORE public again the reader does not find the answered thread, so its absence above proves nothing")
	}
}

// entryKeys names each of page's entries by its kind and the id of its row, in the page's order.
func entryKeys(page inbox.Page) []string {
	keys := make([]string, 0, len(page.Entries))
	for _, entry := range page.Entries {
		switch entry.Kind {
		case inbox.KindAsk:
			keys = append(keys, "ask "+page.Asks[entry.Index].ID)
		case inbox.KindThread:
			keys = append(keys, "thread "+page.Threads[entry.Index].ThreadID)
		default:
			keys = append(keys, entry.Kind+" "+page.Agents[entry.Index].RootID)
		}
	}
	return keys
}

func TestReadRowsAreTheReadersOwn(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	for _, test := range []struct {
		name                  string
		r                     inbox.Request
		asks, threads, agents int
	}{
		{"waiting on me", request(t, alice, inbox.WaitingOnMe, inbox.StateInbox), 2, 2, 1},
		{"waiting on anyone", request(t, alice, inbox.WaitingOnAnyone, inbox.StateInbox), 3, 2, 1},
		{"waiting on bob", request(t, alice, bob, inbox.StateInbox), 1, 2, 1},
		{"unread", request(t, alice, inbox.WaitingOnMe, inbox.StateUnread), 2, 1, 1},
	} {
		page := read(t, s.db.Pool, test.r)
		if len(page.Asks) != test.asks || len(page.Threads) != test.threads || len(page.Agents) != test.agents {
			t.Fatalf("%s: %d asks, %d threads, %d agents; want %d, %d, %d", test.name,
				len(page.Asks), len(page.Threads), len(page.Agents), test.asks, test.threads, test.agents)
		}
		if len(page.Entries) != test.asks+test.threads+test.agents || page.Total != len(page.Entries) {
			t.Fatalf("%s: %d entries, total %d; want every row once", test.name, len(page.Entries), page.Total)
		}
		for index := 1; index < len(page.Entries); index++ {
			if page.Entries[index].At.After(page.Entries[index-1].At) {
				t.Fatalf("%s: entry %d is newer than the one before it: %+v", test.name, index, page.Entries)
			}
		}
		for _, row := range page.Asks {
			if !row.Row.Held() || !row.Reach.Held() {
				t.Fatalf("%s: ask %s holds no row or no reach", test.name, row.ID)
			}
		}
		for _, row := range page.Threads {
			if row.ThreadID == s.gone || !row.Row.Held() {
				t.Fatalf("%s: thread %s is the dismissed thread or holds no row", test.name, row.ThreadID)
			}
		}
		if test.agents == 1 && (page.Agents[0].RootID != s.agentRoot || !page.Agents[0].Row.Held()) {
			t.Fatalf("%s: agent row %+v, want the conversation %s with its row", test.name, page.Agents[0], s.agentRoot)
		}
	}
	if page := read(t, s.db.Pool, request(t, alice, bob, inbox.StateInbox)); page.Asks[0].ID != s.others[0] {
		t.Fatalf("waiting on bob answered ask %s, want %s", page.Asks[0].ID, s.others[0])
	}
}

func TestReadAnswersOnlyTheAsksARequestNames(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	for _, test := range []struct {
		name    string
		askIDs  []string
		want    []string
		waiting int
	}{
		{"no list", nil, []string{s.mine[0], s.mine[1], s.others[0]}, 2},
		{"an empty list", []string{}, nil, 0},
		{"one of the reader's asks and bob's", []string{s.mine[1], s.others[0]}, []string{s.mine[1], s.others[0]}, 1},
	} {
		for _, countsOnly := range []bool{false, true} {
			r := request(t, alice, inbox.WaitingOnAnyone, inbox.StateInbox)
			r.AskIDs, r.CountsOnly = test.askIDs, countsOnly
			page := read(t, s.db.Pool, r)
			if counts := page.Counts; counts.AsksWaiting != test.waiting || counts.ThreadsUnread != 2 {
				t.Errorf("%s, counts only %t: counts %+v, want %d asks waiting and 2 unread threads", test.name, countsOnly, counts, test.waiting)
			}
			if countsOnly {
				continue
			}
			var got []string
			for _, row := range page.Asks {
				got = append(got, row.ID)
			}
			slices.Sort(got)
			slices.Sort(test.want)
			if !slices.Equal(got, test.want) {
				t.Errorf("%s: asks %v, want %v", test.name, got, test.want)
			}
			if entries := len(test.want) + 3; len(page.Entries) != entries || page.Total != entries {
				t.Errorf("%s: %d entries and total %d, want %d of each", test.name, len(page.Entries), page.Total, entries)
			}
		}
	}
}

func TestReadCounts(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	for _, waitingOn := range []string{inbox.WaitingOnMe, inbox.WaitingOnAnyone, bob} {
		for _, countsOnly := range []bool{false, true} {
			r := request(t, alice, waitingOn, inbox.StateInbox)
			r.CountsOnly = countsOnly
			counts := read(t, s.db.Pool, r).Counts
			if counts.AsksWaiting != 2 || counts.ThreadsUnread != 2 || counts.NeedsYou != 4 {
				t.Fatalf("waiting on %s, counts only %t: counts %+v, want 2 asks, 2 threads, 4", waitingOn, countsOnly, counts)
			}
		}
	}
	exec(t, s.db, `insert into user_ask_snooze (ask_id, login, snoozed_until) values ($1::uuid, $2, now() + interval '1 day')`, s.mine[0], alice)
	if counts := read(t, s.db.Pool, request(t, alice, inbox.WaitingOnMe, inbox.StateInbox)).Counts; counts.AsksWaiting != 1 || counts.NeedsYou != 3 {
		t.Fatalf("counts %+v after a snooze past now, want 1 ask waiting and 3 in all", counts)
	}
}

// TestCountReadJoinsNoEntryColumns: the counts alone are plain counts: neither half's statement
// plans an entry, a table only an entry draws, or the thread and agent rows the entries rest on.
func TestCountReadJoinsNoEntryColumns(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	r := request(t, alice, inbox.WaitingOnMe, inbox.StateInbox)
	r.CountsOnly, r.Trees = true, true
	counting := &statements{}
	read(t, storetest.Traced(t, s.db.Pool, counting, nil), r)
	halves := map[string]bool{}
	for at, statement := range counting.since(0) {
		if !strings.HasPrefix(statement, "with recursive") {
			continue
		}
		if halves[statement] {
			t.Fatalf("the count read sent the statement of one half twice:\n%s", statement)
		}
		halves[statement] = true
		rows, err := s.db.Pool.Query(t.Context(), "explain "+statement, counting.argsOf(at)...)
		if err != nil {
			t.Fatal(err)
		}
		var plan strings.Builder
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			plan.WriteString(line + "\n")
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		for _, read := range []string{"text_trees", "priority_members", "artifact_reviews", "ask_followers", "comment_deliveries",
			"ask_blocks", "CTE entries", "CTE thread_rows", "CTE agent_rows", "CTE paged"} {
			if strings.Contains(plan.String(), read) {
				t.Fatalf("a half's count statement reads %s, which only an entry draws:\n%s\n%s", read, plan.String(), statement)
			}
		}
	}
	if len(halves) != 2 {
		t.Fatalf("the count read sent %d count statements, want one for each half", len(halves))
	}
}

// TestReadClosedIssueAsk: an open ask on a closed issue is no ask row and in no ask count, and
// its thread is a thread row for the reader, who wrote in it.
func TestReadClosedIssueAsk(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	closing := issueKey(t, s.handler, "Closing")
	ask := idOf(created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues/"+closing+"/asks", map[string]any{
		"question": "Still?", "asked_of": alice, "actor": sessionActor,
	}, "")))
	created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues/"+closing+"/comments", map[string]any{"body": "Thinking.", "ask_id": ask}, alice))
	created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues/"+closing+"/comments", map[string]any{"body": "Any news?", "ask_id": ask}, bob))
	exec(t, s.db, `update issues set closed_at = now() where key = $1`, closing)
	page := read(t, s.db.Pool, request(t, alice, inbox.WaitingOnMe, inbox.StateInbox))
	if len(page.Asks) != 2 || page.Counts.AsksWaiting != 2 {
		t.Fatalf("an open ask on a closed issue: %d ask rows, %d waiting; want 2 and 2", len(page.Asks), page.Counts.AsksWaiting)
	}
	if !holdsThread(page, ask) {
		t.Fatalf("the closed issue's ask %s is no thread row of the reader who wrote in it: %+v", ask, page.Threads)
	}
}

// TestReadKeepsAnsweredOutAndRepliedIn: an ask the reader answered leaves their asks, their ask
// count and their Inbox's threads (R19); a thread of an ask waiting on someone else, which the
// reader replied in and somebody wrote in after, is one of their thread rows (R4).
func TestReadKeepsAnsweredOutAndRepliedIn(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	if response := send(t, s.handler, http.MethodPost, "/api/v1/asks/"+s.mine[0]+"/answer", map[string]any{"text": "Left.", "expected_edited_at": nil}, alice); response.Code != http.StatusOK {
		t.Fatalf("answer: status=%d body=%s", response.Code, response.Body.String())
	}
	created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues/"+s.issue+"/comments", map[string]any{"body": "Bob knows.", "ask_id": s.others[0]}, alice))
	created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues/"+s.issue+"/comments", map[string]any{"body": "I do.", "ask_id": s.others[0]}, bob))
	page := read(t, s.db.Pool, request(t, alice, inbox.WaitingOnMe, inbox.StateInbox))
	if len(page.Asks) != 1 || page.Asks[0].ID != s.mine[1] || page.Counts.AsksWaiting != 1 {
		t.Fatalf("after an answer: asks %+v, %d waiting; want %s alone", page.Asks, page.Counts.AsksWaiting, s.mine[1])
	}
	if holdsThread(page, s.mine[0]) {
		t.Fatalf("the reader's own answer left the ask's thread %s in their Inbox", s.mine[0])
	}
	if !holdsThread(page, s.others[0]) {
		t.Fatalf("the thread of ask %s, which the reader replied in, is no thread row: %+v", s.others[0], page.Threads)
	}
}

// TestReadFollowsAHandOn: an ask the reader hands on to bob leaves the reader's asks and is
// bob's.
func TestReadFollowsAHandOn(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	if response := send(t, s.handler, http.MethodPut, "/api/v1/asks/"+s.mine[0]+"/asked-of", map[string]any{"asked_of": bob}, alice); response.Code != http.StatusOK {
		t.Fatalf("hand on: status=%d body=%s", response.Code, response.Body.String())
	}
	mine := read(t, s.db.Pool, request(t, alice, inbox.WaitingOnMe, inbox.StateInbox))
	if len(mine.Asks) != 1 || mine.Asks[0].ID != s.mine[1] || mine.Counts.AsksWaiting != 1 {
		t.Fatalf("the reader's asks after a hand-on: %+v, %d waiting; want %s alone", mine.Asks, mine.Counts.AsksWaiting, s.mine[1])
	}
	bobs := read(t, s.db.Pool, request(t, bob, inbox.WaitingOnMe, inbox.StateInbox))
	if len(bobs.Asks) != 2 || bobs.Counts.AsksWaiting != 2 {
		t.Fatalf("bob's asks after a hand-on: %+v, %d waiting; want 2", bobs.Asks, bobs.Counts.AsksWaiting)
	}
}

// TestReadPriorityRank: each ask row carries the highest-ranked live priority its issue advances,
// its own or inherited from a parent, and none where it advances none.
func TestReadPriorityRank(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	for _, priority := range []string{"first", "second"} {
		created(t, send(t, s.handler, http.MethodPost, "/api/v1/priorities", map[string]any{"id": priority, "title": "The " + priority}, alice))
	}
	issue := func(title string, fields map[string]any) string {
		fields["project"], fields["title"] = "CORE", title
		key, _ := created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues", fields, alice))["key"].(string)
		return key
	}
	both := issue("Both", map[string]any{"advances": []string{"second", "first"}})
	second := issue("Second", map[string]any{"advances": []string{"second"}})
	inherited := issue("Inherited", map[string]any{"parent": both})
	want := map[string]string{}
	for key, rank := range map[string]string{both: "first", second: "second", inherited: "first", s.issue: ""} {
		if key != s.issue {
			want[idOf(created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{
				"question": "Ranked?", "asked_of": alice, "actor": sessionActor,
			}, "")))] = rank
		}
	}
	want[s.mine[0]], want[s.mine[1]] = "", ""
	page := read(t, s.db.Pool, request(t, alice, inbox.WaitingOnMe, inbox.StateInbox))
	if len(page.Asks) != len(want) {
		t.Fatalf("%d ask rows, want %d", len(page.Asks), len(want))
	}
	for _, row := range page.Asks {
		id, err := textAt(row.Row, -4)
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		if id != nil {
			got = *id
		}
		if got != want[row.ID] {
			t.Fatalf("ask %s carries the priority %q, want %q", row.ID, got, want[row.ID])
		}
	}
}

// TestReadApprovalGate: an approval request on a gated issue is an ask row of type approval, and
// the statement reads its issue's gate: the issue's documents and the open request on them.
func TestReadApprovalGate(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	issue := created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "Gated", "spec": "The spec.\n", "assignee": alice,
	}, alice))
	key, _ := issue["key"].(string)
	document, _ := issue["primary_artifact_id"].(string)
	requested := send(t, s.handler, http.MethodPost, "/api/v1/artifacts/"+document+"/approval-requests", map[string]any{"actor": sessionActor}, "")
	if requested.Code != http.StatusCreated {
		t.Fatalf("request approval: status=%d body=%s", requested.Code, requested.Body.String())
	}
	page := read(t, s.db.Pool, request(t, alice, inbox.WaitingOnMe, inbox.StateInbox))
	approval := ""
	for _, entry := range page.Entries {
		if entry.Kind == inbox.KindAsk && entry.Type == inbox.TypeApproval {
			approval = page.Asks[entry.Index].ID
		}
	}
	if approval == "" {
		t.Fatalf("no ask entry of type approval: %+v", page.Entries)
	}
	if !keyedBy(t, page.Gates.Versions, 0, key) || !keyedBy(t, page.Gates.Versions, 2, document) {
		t.Fatalf("the gate's documents name no row of issue %s and document %s", key, document)
	}
	if !keyedBy(t, page.Gates.Requests, 0, approval) {
		t.Fatalf("the gate's open requests hold no row of the approval request %s", approval)
	}
}

// TestReadAtACutLeavesOutAnAskBeforeItsIssuesFirstState: an ask that stood at the cut, on an issue whose first state
// was recorded after it, is neither listed nor counted there. The present read lists it.
func TestReadAtACutLeavesOutAnAskBeforeItsIssuesFirstState(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	exec(t, s.db, `update events set created_at = created_at + interval '1 hour' where issue_key = $1 and type in ('issue.created', 'issue.updated')`, s.issue)
	var at time.Time
	if err := s.db.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&at); err != nil {
		t.Fatal(err)
	}
	r := request(t, alice, inbox.WaitingOnMe, inbox.StateInbox)
	r.Credential = aliceCredential(t)
	if present := read(t, s.db.Pool, r); len(present.Asks) != 2 {
		t.Fatalf("at the present: %d asks, want 2", len(present.Asks))
	}
	for _, countsOnly := range []bool{false, true} {
		r.CountsOnly = countsOnly
		past, err := inbox.Read(asof.WithCut(t.Context(), asof.CutAt(at)), s.db.Pool, r)
		if err != nil {
			t.Fatalf("counts only %t: read at the cut: %v", countsOnly, err)
		}
		if len(past.Asks) != 0 || past.Counts.AsksWaiting != 0 {
			t.Errorf("counts only %t: at the cut %d asks and %d waiting, want none without their issue", countsOnly, len(past.Asks), past.Counts.AsksWaiting)
		}
	}
}

// TestReadAtACut: a read at a cut answers the asks open at the cut and their count, no thread and
// no agent conversation, and names what it leaves out.
func TestReadAtACut(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	var at time.Time
	if err := s.db.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&at); err != nil {
		t.Fatal(err)
	}
	// The answer and the new ask must come after the cut: wait for the database's clock, which
	// stamps them, to read past it.
	testwait.Until(t, "the database clock to read past the cut", func() (time.Time, bool) {
		var now time.Time
		if err := s.db.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&now); err != nil {
			t.Fatal(err)
		}
		return now, now.After(at)
	})
	if response := send(t, s.handler, http.MethodPost, "/api/v1/asks/"+s.mine[0]+"/answer", map[string]any{"text": "Later.", "expected_edited_at": nil}, alice); response.Code != http.StatusOK {
		t.Fatalf("answer: status=%d body=%s", response.Code, response.Body.String())
	}
	later := idOf(created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues/"+s.issue+"/asks", map[string]any{
		"question": "After the cut?", "asked_of": alice, "actor": sessionActor,
	}, "")))
	ctx := asof.WithCut(t.Context(), asof.CutAt(at))
	r := request(t, alice, inbox.WaitingOnMe, inbox.StateInbox)
	r.Credential = aliceCredential(t)
	page, err := inbox.Read(ctx, s.db.Pool, r)
	if err != nil {
		t.Fatalf("read at the cut: %v", err)
	}
	assertProjectionViewer(t, page, []string{"CORE"}, true, false)
	ids := map[string]bool{}
	for _, row := range page.Asks {
		ids[row.ID] = true
	}
	if len(page.Asks) != 2 || !ids[s.mine[0]] || !ids[s.mine[1]] || ids[later] || page.Counts.AsksWaiting != 2 {
		t.Fatalf("at the cut: asks %v, %d waiting; want %s and %s", ids, page.Counts.AsksWaiting, s.mine[0], s.mine[1])
	}
	if len(page.Threads) != 0 || len(page.Agents) != 0 || page.Counts.ThreadsUnread != 0 {
		t.Fatalf("at the cut: %d threads, %d agents, %d unread; want none", len(page.Threads), len(page.Agents), page.Counts.ThreadsUnread)
	}
	if strings.Join(page.Absent, ",") != strings.Join(inbox.AbsentAtACut, ",") || !page.AsOf.Equal(asof.CutAt(at).Time()) {
		t.Fatalf("at the cut: absent %v as of %s; want %v as of the cut", page.Absent, page.AsOf, inbox.AbsentAtACut)
	}
	present := read(t, s.db.Pool, r)
	if len(present.Asks) != 2 || present.Absent != nil {
		t.Fatalf("at the present: %d asks, absent %v; want 2 and none", len(present.Asks), present.Absent)
	}
	countRequest := r
	countRequest.CountsOnly = true
	counted, err := inbox.Read(ctx, s.db.Pool, countRequest)
	if err != nil {
		t.Fatalf("count at the cut: %v", err)
	}
	assertProjectionViewer(t, counted, nil, false, false)
	if len(counted.Asks) != 0 || counted.Counts.AsksWaiting != 2 {
		t.Fatalf("count at the cut: %d ask rows, %d waiting; want 0 rows and 2 waiting", len(counted.Asks), counted.Counts.AsksWaiting)
	}
	// Reuse the same credential and cut. Old ask rows are still there, but the project is
	// private now and the token does not list it.
	exec(t, s.db, `update projects set visibility = 'private', owner = $1 where key = 'CORE'`, alice)
	for _, countsOnly := range []bool{false, true} {
		r.CountsOnly = countsOnly
		hidden, err := inbox.Read(ctx, s.db.Pool, r)
		if err != nil {
			t.Fatalf("read at the cut after CORE became private: %v", err)
		}
		if countsOnly {
			assertProjectionViewer(t, hidden, nil, false, false)
		} else {
			assertProjectionViewer(t, hidden, nil, true, true)
		}
		if len(hidden.Asks) != 0 || hidden.Counts.AsksWaiting != 0 {
			t.Fatalf("counts only %t: historical read returned %d asks and counted %d now-private asks", countsOnly, len(hidden.Asks), hidden.Counts.AsksWaiting)
		}
	}
}

func idOf(body map[string]any) string {
	if ask, nested := body["ask"].(map[string]any); nested {
		body = ask
	}
	id, _ := body["id"].(string)
	return id
}

func holdsThread(page inbox.Page, id string) bool {
	for _, row := range page.Threads {
		if row.ThreadID == id {
			return true
		}
	}
	return false
}

// keyedBy says whether one of records holds want in its field at.
func keyedBy(t *testing.T, records []inbox.Record, at int, want string) bool {
	t.Helper()
	for _, record := range records {
		got, err := textAt(record, at)
		if err != nil {
			t.Fatal(err)
		}
		if got != nil && *got == want {
			return true
		}
	}
	return false
}

const mostPostgresColumns = 1664

func textAt(record inbox.Record, at int) (*string, error) {
	fields := []any{}
	for err := record.Scan(fields...); err != nil; err = record.Scan(fields...) {
		if len(fields) == mostPostgresColumns {
			return nil, err
		}
		fields = append(fields, nil)
	}
	if at < 0 {
		at += len(fields)
	}
	if at < 0 || at >= len(fields) {
		return nil, fmt.Errorf("a record of %d fields has no field %d", len(fields), at)
	}
	var value pgtype.Text
	fields[at] = &value
	if err := record.Scan(fields...); err != nil || !value.Valid {
		return nil, err
	}
	return &value.String, nil
}

// serveDispatch is Dispatch's API on db, as a deployment registers it, for alice, bob and the
// shared agent token.
func serveDispatch(t *testing.T, db *store.Store) http.Handler {
	t.Helper()
	people := peoplestore.NewPgPeopleStore(db.Pool, auth.SingleSigningKey("inbox-tests"), nil)
	for _, login := range []string{alice, bob} {
		if err := people.Record(t.Context(), login); err != nil {
			t.Fatal(err)
		}
	}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: db, Events: broker, Origins: text.NewOrigins("https://dispatch.example"), Settle: 20 * time.Millisecond})
	testcleanup.Add(t, func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	tokens, err := auth.ParseSharedAgentTokens("agent-token")
	if err != nil {
		t.Fatal(err)
	}
	deps, err := api.NewDeps(api.DepsInput{
		Store: db, Docs: documents, Events: broker, Identity: identity.HeaderIdentity{People: people},
		AgentTokens: tokens, ServerURL: "https://dispatch.example",
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	testcleanup.Add(t, api.Register(mux, t.Context(), deps).Wait)
	return mux
}

var sessionActor = map[string]any{"kind": "session", "id": "session-0123456789abcdef"}

// send serves one JSON request: as login, or from the shared agent token where login is empty.
func send(t *testing.T, handler http.Handler, method, target string, body any, login string) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(method, target, bytes.NewReader(data))
	r.Header.Set("Content-Type", "application/json")
	if login == "" {
		r.Header.Set("Authorization", "Bearer agent-token")
	} else {
		r.Header.Set("X-Dispatch-User", login)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, r)
	return response
}

func created(t *testing.T, response *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body
}

func issueKey(t *testing.T, handler http.Handler, title string) string {
	t.Helper()
	issue := created(t, send(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "CORE", "title": title}, alice))
	key, _ := issue["key"].(string)
	return key
}

func exec(t *testing.T, db *store.Store, statement string, args ...any) {
	t.Helper()
	if _, err := db.Pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}
