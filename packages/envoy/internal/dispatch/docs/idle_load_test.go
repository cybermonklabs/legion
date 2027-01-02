//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAWriteOutwaitsASlowDocumentLoad(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	for _, write := range []struct {
		name string
		run  func(ctx context.Context, service *Service, artifactID string) error
	}{
		{"an edit", func(ctx context.Context, service *Service, artifactID string) error {
			_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "Bravo", With: "Charlie"}}, alice, nil)
			return err
		}},
		{"a saved version", func(ctx context.Context, service *Service, artifactID string) error {
			_, err := service.SnapshotVersion(ctx, artifactID, alice)
			return err
		}},
		{"a comment on a quote", func(ctx context.Context, service *Service, artifactID string) error {
			_, err := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkComment, ID: "c-new", By: alice}, "Bravo", nil)
			return err
		}},
		{"a comment on a mark", func(ctx context.Context, service *Service, artifactID string) error {
			_, err := service.VerifyMark(ctx, artifactID, MarkComment, quotedForTheLoad)
			return err
		}},
		{"a rebuild", func(ctx context.Context, service *Service, artifactID string) error {
			if _, _, err := service.RebuildDocument(ctx, artifactID, nil, alice, nil); !errors.Is(err, ErrDocumentLoads) {
				return err
			}
			return nil
		}},
		{"a read of the text", func(ctx context.Context, service *Service, artifactID string) error {
			_, err := service.Text(ctx, artifactID)
			return err
		}},
	} {
		testAWriteBehindALoad(t, write.name+", for a fold slot", write.run, func(t *testing.T, versioned *PgVersioned) func() { return versioned.HoldFoldsForTest() })
		testAWriteBehindALoad(t, write.name+", for a connection", write.run, holdRoomsPool)
	}
}

type slowSourceStore struct {
	VersionedStore
	beforeSource func()
}

func (s *slowSourceStore) RebuildSource(ctx context.Context, room string) (RebuildSource, error) {
	s.beforeSource()
	return s.VersionedStore.RebuildSource(ctx, room)
}

func TestARebuildOutwaitsASlowReadOfItsStoredUpdates(t *testing.T) {
	t.Parallel()
	const bound = 400 * time.Millisecond
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Saved.\n")
	appendUpdates(t, NewPgVersioned(database), artifactID, newProofHistory(t, 1).write("One.\n"))
	impatient := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = "400"
	})
	service, held, _ := newUnloadableService(t, impatient)
	versioned := held.pgVersioned()
	reads := 0
	held.VersionedStore = &slowSourceStore{VersionedStore: versioned, beforeSource: func() {
		reads++
		release := holdRoomsPool(t, versioned)
		testcleanup.Add(t, release)
		time.AfterFunc(3*bound, release)
	}}
	held.broken.Store(true)
	var report RebuildReport
	began := time.Now()
	err := joinedWrite(service, func(ctx context.Context) error {
		var err error
		report, _, err = service.RebuildDocument(ctx, artifactID, nil, model.Actor{Kind: "user", ID: "alice"}, nil)
		if err != nil {
			return err
		}
		return requireIdleBound(ctx, "400ms")
	})
	if reads != 1 {
		t.Fatalf("the rebuild read its stored updates %d times, want 1", reads)
	}
	if err != nil {
		t.Fatalf("a rebuild whose stored updates waited %s for a connection: %v, want it rebuilt", 3*bound, err)
	}
	if took := time.Since(began); took < 3*bound {
		t.Fatalf("the rebuild took %s, want it to wait %s for its stored updates", took, 3*bound)
	}
	requireSource(t, report, FromStoredUpdates, 1)
	if text, err := service.Text(context.Background(), artifactID); err != nil || text != "One.\n" {
		t.Fatalf("the rebuilt document reads %q (%v), want %q", text, err, "One.\n")
	}
}

func TestARebuildsWriteStartsItsIdleLimitAgainOnceItsTextIsRead(t *testing.T) {
	t.Parallel()
	type session struct {
		writer int
		read   time.Time
	}
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Saved.\n")
	appendUpdates(t, NewPgVersioned(database), artifactID, newProofHistory(t, 1).write("One.\n"))
	service, held, _ := newUnloadableService(t, database)
	var writer int
	judging, judge := make(chan session, 1), make(chan struct{})
	letJudge := sync.OnceFunc(func() { close(judge) })
	held.afterSourceRead = func(source RebuildSource) {
		at := session{writer: writer}
		if err := database.Pool.QueryRow(context.Background(), `select clock_timestamp()`).Scan(&at.read); err != nil {
			t.Errorf("read the time at which the stored updates were read: %v", err)
		}
		holds := make(chan struct{})
		go source.Doc.Transact(func(*crdt.Transaction) {
			close(holds)
			<-judge
		})
		<-holds
		judging <- at
	}
	held.broken.Store(true)
	var report RebuildReport
	rebuilt := make(chan error, 1)
	var workers sync.WaitGroup
	testcleanup.Add(t, workers.Wait)
	testcleanup.Add(t, letJudge)
	workers.Go(func() {
		rebuilt <- joinedWrite(service, func(ctx context.Context) (err error) {
			tx, joined := txFromContext(ctx)
			if !joined {
				return errUnjoined
			}
			if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&writer); err != nil {
				return err
			}
			report, _, err = service.RebuildDocument(ctx, artifactID, nil, model.Actor{Kind: "user", ID: "alice"}, nil)
			return err
		})
	})
	at := testwait.Receive(t, "the rebuild to read its stored updates", judging)
	testwait.Until(t, "the write to set its longer limit again before it judges the text that it read", func() (string, bool) {
		var state, last string
		var sinceRead bool
		if err := database.Pool.QueryRow(context.Background(), `
			select state, query, state_change > $2 from pg_stat_activity where pid = $1
		`, at.writer, at.read).Scan(&state, &last, &sinceRead); err != nil {
			t.Fatalf("read the write's session: %v", err)
		}
		return state + ": " + last, sinceRead && state == "idle in transaction" && strings.Contains(last, "set_config('idle_in_transaction_session_timeout'")
	})
	letJudge()
	if err := testwait.Receive(t, "the rebuild to end once it may judge its text", rebuilt); err != nil {
		t.Fatalf("rebuild the document: %v", err)
	}
	requireSource(t, report, FromStoredUpdates, 1)
}

func holdRoomsPool(t *testing.T, versioned *PgVersioned) (release func()) {
	t.Helper()
	rooms, err := versioned.store.Pool.Rooms()
	if err != nil {
		t.Fatalf("open the rooms pool: %v", err)
	}
	var held []*pgxpool.Conn
	for range rooms.Config().MaxConns {
		conn, err := rooms.Acquire(context.Background())
		if err != nil {
			t.Fatalf("hold a connection of the rooms pool: %v", err)
		}
		held = append(held, conn)
	}
	return sync.OnceFunc(func() {
		for _, conn := range held {
			conn.Release()
		}
	})
}

const quotedForTheLoad = "c-quoted"

func testAWriteBehindALoad(t *testing.T, name string, write func(ctx context.Context, service *Service, artifactID string) error, hold func(*testing.T, *PgVersioned) func()) {
	t.Helper()
	const held = 1200 * time.Millisecond
	alice := model.Actor{Kind: "user", ID: "alice"}
	t.Run(name, func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		artifactID := createDocument(t, database, "Alpha paragraph.\n\nBravo paragraph.\n")
		seeding := newReadCacheService(t, database, NewPgVersioned(database))
		seedServiceText(t, seeding, artifactID, "Alpha paragraph.\n\nBravo paragraph.\n")
		if err := joinedWrite(seeding, func(ctx context.Context) error {
			_, err := seeding.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkComment, ID: quotedForTheLoad, By: alice}, "Alpha", nil)
			return err
		}); err != nil {
			t.Fatalf("mark the comment's quote: %v", err)
		}
		closeDocumentRoom(t, seeding, artifactID)
		recorder := &roundTripRecorder{}
		bounded := storetest.Reopened(t, database, func(config *pgxpool.Config) {
			config.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = strconv.FormatInt(store.IdleTransactionTimeout.Milliseconds(), 10)
			config.ConnConfig.Tracer = recorder
		})
		versioned := NewPgVersioned(bounded)
		service := newReadCacheService(t, bounded, versioned)
		release := hold(t, versioned)
		testcleanup.Add(t, release)
		sessions, wrote := make(chan *pgx.Conn, 1), make(chan error, 1)
		go func() {
			wrote <- joinedWrite(service, func(ctx context.Context) error {
				tx, _ := txFromContext(ctx)
				sessions <- store.ConnForTest(tx)
				if err := write(ctx, service, artifactID); err != nil {
					return err
				}
				return requireIdleBound(ctx, store.IdleTransactionTimeout.String())
			})
		}()
		session := testwait.Receive(t, "the write's session", sessions)
		mayOutwaitALoad := func() bool { return lastIdleLimit(recorder.recorded(), session) == idleLimitOfALoad }
		testwait.Until(t, "the write to let its session sit idle for as long as a load may take", func() (string, bool) {
			select {
			case err := <-wrote:
				t.Fatalf("the write ended before its document loaded: %v", err)
			default:
			}
			return lastIdleLimit(recorder.recorded(), session), mayOutwaitALoad()
		})
		testwait.Quiet(t, "the write's end", wrote, held, "the wait is the load that the write sits idle for")
		if !mayOutwaitALoad() {
			t.Errorf("the write still waits for its load, and its session may sit idle for %q ms, want %s", lastIdleLimit(recorder.recorded(), session), idleLimitOfALoad)
		}
		release()
		if err := testwait.Receive(t, "the write to end once its document loads", wrote); err != nil {
			t.Fatalf("the write behind a load of %s: %v, want it to wait", held, err)
		}
		if !slices.ContainsFunc(recorder.recorded(), func(trip roundTrip) bool {
			return trip.conn != session && lastIdleLimit([]roundTrip{trip}, trip.conn) == idleLimitOfALoad
		}) {
			t.Errorf("no transaction of the load may sit idle for %s ms", idleLimitOfALoad)
		}
	})
}

const idleLimitOfALoad = "75000"

func lastIdleLimit(trips []roundTrip, session *pgx.Conn) string {
	limit := ""
	for _, trip := range trips {
		if trip.conn != session || trip.prepare {
			continue
		}
		for _, sql := range trip.sql {
			if strings.Contains(sql, "set_config('idle_in_transaction_session_timeout', $1") {
				limit = fmt.Sprint(trip.args...)
			} else if _, set, found := strings.Cut(sql, "set local idle_in_transaction_session_timeout = "); found {
				value, _, _ := strings.Cut(set, ";")
				limit = strings.Trim(value, "' \n")
			}
		}
	}
	return limit
}

func requireIdleBound(ctx context.Context, want string) error {
	tx, joined := txFromContext(ctx)
	if !joined {
		return errUnjoined
	}
	var bound string
	if err := tx.QueryRow(ctx, `select current_setting('idle_in_transaction_session_timeout')`).Scan(&bound); err != nil {
		return err
	}
	if bound != want {
		return fmt.Errorf("the write's transaction may now sit idle for %s, want %s", bound, want)
	}
	return nil
}

func TestAWriteOutwaitsThePreviousWriterOfItsDocument(t *testing.T) {
	t.Parallel()
	const bound = 400 * time.Millisecond
	alice := model.Actor{Kind: "user", ID: "alice"}
	for _, wait := range []struct {
		name    string
		timeout time.Duration
		want    error
	}{
		{"within the wait's limit", time.Minute, nil},
		{"past the wait's limit", 2 * bound, ErrServiceUnavailable},
	} {
		t.Run(wait.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "Alpha paragraph.\n\nBravo paragraph.\n")
			impatient := storetest.Reopened(t, database, func(config *pgxpool.Config) {
				config.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = "400"
			})
			service := newReadCacheService(t, impatient, NewPgVersioned(impatient))
			service.SetWriterWaitForTest(wait.timeout, bound/3)
			seedServiceText(t, service, artifactID, "Alpha paragraph.\n\nBravo paragraph.\n")
			replace := func(find, with string) error {
				return joinedWrite(service, func(ctx context.Context) error {
					_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: find, With: with}}, alice, nil)
					return errors.Join(err, requireIdleBound(ctx, "400ms"))
				})
			}
			publishing, release := make(chan struct{}), make(chan struct{})
			var held sync.Once
			service.beforePublish = func(*liveWrite) {
				held.Do(func() {
					close(publishing)
					<-release
				})
			}
			letGo := sync.OnceFunc(func() { close(release) })
			testcleanup.Add(t, letGo)
			first, second := make(chan error, 1), make(chan error, 1)
			go func() { first <- replace("Alpha", "Charlie") }()
			testwait.Receive(t, "the first write to publish", publishing)
			go func() { second <- replace("Bravo", "Delta") }()
			if wait.want == nil {
				testwait.Quiet(t, "the second write's answer", second, 3*bound, "the wait is the previous writer that the write sits idle for")
				letGo()
			}
			if err := testwait.Receive(t, "the second write to end", second); !errors.Is(err, wait.want) {
				t.Errorf("the write behind the previous writer = %v, want %v", err, wait.want)
			} else if wait.want != nil && strings.Contains(err.Error(), "may now sit idle") {
				t.Errorf("the write that gave up its wait: %v", err)
			}
			letGo()
			if err := testwait.Receive(t, "the first write to end", first); err != nil {
				t.Errorf("the first write: %v", err)
			}
		})
	}
}

func TestAWriteThatLosesItsSessionDuringALoadFailsNoRoom(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Alpha paragraph.\n")
	versioned := NewPgVersioned(database)
	service := newReadCacheService(t, database, versioned)
	service.hooks = newTestHooks()
	seedServiceText(t, service, artifactID, "Alpha paragraph.\n")
	closeDocumentRoom(t, service, artifactID)
	release := versioned.HoldFoldsForTest()
	testcleanup.Add(t, release)
	waiting, wrote := make(chan uint32, 1), make(chan error, 1)
	go func() {
		wrote <- joinedWrite(service, func(ctx context.Context) error {
			tx, _ := txFromContext(ctx)
			waiting <- store.ConnForTest(tx).PgConn().PID()
			_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "Alpha", With: "Bravo"}}, model.Actor{Kind: "user", ID: "alice"}, nil)
			return err
		})
	}()
	pid := testwait.Receive(t, "the write's session", waiting)
	testwait.Until(t, "the write to sit idle while its document loads, its longer limit set", func() (string, bool) {
		var state, last string
		if err := database.Pool.QueryRow(context.Background(), `select state, query from pg_stat_activity where pid = $1`, int64(pid)).Scan(&state, &last); err != nil {
			t.Fatalf("read the write's session: %v", err)
		}
		return state + ": " + last, state == "idle in transaction" && strings.Contains(last, "set_config('idle_in_transaction_session_timeout'")
	})
	if _, err := database.Pool.Exec(context.Background(), `select pg_terminate_backend($1)`, int64(pid)); err != nil {
		t.Fatalf("end the write's session: %v", err)
	}
	testwait.Until(t, "the write's session to end", func() (storetest.Backend, bool) {
		backend := storetest.ReadBackend(database, pid)
		return backend, backend.Err == nil && !backend.There
	})
	release()
	if err := testwait.Receive(t, "the write to end", wrote); !errors.Is(err, errWaitingTransaction) {
		t.Errorf("the write whose session ended while its document loaded = %v, want %v", err, errWaitingTransaction)
	}
	if failures := requireRoomCounters(t, service, artifactID).RoomFailures; failures != 0 {
		t.Error("a write that lost its session failed the room of its document, whose load was fine")
	}
}

func TestACloseStopsWaitingForALoadingRoomWhenItsTimeEnds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Alpha paragraph.\n")
	versioned := NewPgVersioned(database)
	service := newReadCacheService(t, database, versioned)
	seedServiceText(t, service, artifactID, "Alpha paragraph.\n")
	closeDocumentRoom(t, service, artifactID)
	release := versioned.HoldFoldsForTest()
	testcleanup.Add(t, release)
	loaded := make(chan error, 1)
	go func() { loaded <- service.warmLiveDocument(context.Background(), artifactID) }()
	testwait.Eventually(t, "the document's room to load", func() bool { return service.roomHeld(artifactID) })
	limited, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	closed := make(chan error, 1)
	go func() { closed <- service.srv.closeRoom(limited, artifactID, true) }()
	if err := testwait.Receive(t, "the close to give up its wait for the loading room", closed); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the close of a room that still loads = %v, want %v", err, context.DeadlineExceeded)
	}
	release()
	if err := testwait.Receive(t, "the room to load", loaded); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	if service.srv.GetDoc(artifactID) == nil {
		t.Error("the close that gave up closed the room all the same")
	}
}

//nolint:paralleltest // it writes the package variable coldReadTimeout.
func TestALoadPastItsLimitIsServiceUnavailableAndFailsNoRoom(t *testing.T) {
	database := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = strconv.FormatInt(store.IdleTransactionTimeout.Milliseconds(), 10)
	})
	artifactID := createDocument(t, database, "Alpha paragraph.\n")
	versioned := NewPgVersioned(database)
	logs, logger := testLogger(slog.LevelWarn)
	versioned.logger = logger
	service := newReadCacheService(t, database, versioned)
	service.hooks = newTestHooks()
	seedServiceText(t, service, artifactID, "Alpha paragraph.\n")
	closeDocumentRoom(t, service, artifactID)
	usual := coldReadTimeout
	testcleanup.Add(t, func() { coldReadTimeout = usual })
	for _, load := range []struct {
		name string
		run  func(ctx context.Context) error
	}{
		{"an edit's", func(ctx context.Context) error {
			_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "Alpha", With: "Bravo"}}, model.Actor{Kind: "user", ID: "alice"}, nil)
			return err
		}},
		{"a read's", func(ctx context.Context) error {
			_, err := service.Text(ctx, artifactID)
			return err
		}},
		{"a room's", func(ctx context.Context) error { return service.warmLiveDocument(ctx, artifactID) }},
	} {
		coldReadTimeout = 300 * time.Millisecond
		release := versioned.HoldFoldsForTest()
		if err := joinedWrite(service, func(ctx context.Context) error {
			if err := load.run(ctx); !errors.Is(err, ErrServiceUnavailable) || errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("%s load past its limit = %v, want ErrServiceUnavailable and not the deadline of the load", load.name, err)
			}
			return requireIdleBound(ctx, store.IdleTransactionTimeout.String())
		}); err != nil {
			t.Errorf("the write after %s load that passed its limit: %v", load.name, err)
		}
		if failures := requireRoomCounters(t, service, artifactID).RoomFailures; failures != 0 {
			t.Fatalf("%s load that passed its limit failed the document's room", load.name)
		}
		release()
		coldReadTimeout = usual
		if err := joinedWrite(service, load.run); err != nil {
			t.Errorf("%s load once it ends in time: %v", load.name, err)
		}
		closeDocumentRoom(t, service, artifactID)
	}
	if reported := linesHolding(logs.String(), "reached its own limit"); !strings.Contains(reported, "docs.(*PgVersioned).loadStored (persistence.go:") {
		t.Errorf("the loads that passed their limit logged %q, want a line with the place", reported)
	}
}

//nolint:paralleltest // it writes the package variable coldReadTimeout.
func TestAnEditThatGetsNoConnectionBeforeItsLockIsServiceUnavailable(t *testing.T) {
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Alpha paragraph.\n")
	versioned := NewPgVersioned(database)
	service := newReadCacheService(t, database, versioned)
	seedServiceText(t, service, artifactID, "Alpha paragraph.\n")
	usual := coldReadTimeout
	testcleanup.Add(t, func() { coldReadTimeout = usual })
	coldReadTimeout = 300 * time.Millisecond
	release := holdRoomsPool(t, versioned)
	testcleanup.Add(t, release)
	if _, err := loadEdit(testwait.Context(t), service, artifactID); !errors.Is(err, ErrServiceUnavailable) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("an edit's preparation with every connection held = %v, want ErrServiceUnavailable and not the deadline of its wait", err)
	}
	release()
	coldReadTimeout = usual
	if _, err := loadEdit(testwait.Context(t), service, artifactID); err != nil {
		t.Fatalf("the preparation once a connection is free: %v", err)
	}
}

type statementEnd struct {
	*storetest.StatementGate
	mu        sync.Mutex
	statement context.Context
	at        func(ctx context.Context, data pgx.TraceQueryEndData)
}

func (e *statementEnd) hold(statement context.Context, at func(ctx context.Context, data pgx.TraceQueryEndData)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.statement, e.at = statement, at
}

func (e *statementEnd) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	e.mu.Lock()
	var at func(ctx context.Context, data pgx.TraceQueryEndData)
	if e.at != nil && ctx == e.statement {
		at, e.at = e.at, nil
	}
	e.mu.Unlock()
	if at != nil {
		at(ctx, data)
	}
	e.StatementGate.TraceQueryEnd(ctx, conn, data)
}

//nolint:paralleltest // it writes the package variable coldReadTimeout.
func TestAnAppendWhoseReadOfTheStoredDocumentPassesItsLimitStoresNothing(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Alpha paragraph.\n")
	service, _ := newTestServiceInstance(t, database)
	seedServiceText(t, service, artifactID, "Alpha paragraph.\n")
	waitForLandedAppends(t, service, artifactID)
	gate := &statementEnd{StatementGate: storetest.NewStatementGate()}
	versioned := NewPgVersioned(storetest.Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = gate }))
	logs, logger := testLogger(slog.LevelWarn)
	versioned.logger = logger
	read, err := readAppendGate(ctx, database.Pool, artifactID, nil)
	if err != nil {
		t.Fatal(err)
	}
	typed := newProofHistory(t, 991).write("Typed on the replaced history.\n")
	appendTyped := func() error {
		stale := withRoomCursor(ctx, &roomCursor{generation: read.generation - 1})
		_, err := versioned.AppendUpdatesWithCredit(stale, artifactID, []BrowserUpdate{{Update: typed, ContentChanged: true}})
		return err
	}
	usual := coldReadTimeout
	testcleanup.Add(t, func() { coldReadTimeout = usual })
	head := read.latest
	for _, end := range []struct {
		name, before string
		reach        func(ctx context.Context, holder pgx.Tx)
	}{
		{"between two statements", readsStoredUpdates, func(ctx context.Context, _ pgx.Tx) {
			testwait.Receive(t, "the read's own limit to end it", ctx.Done())
		}},
		{"in a statement", "from doc_guarded_ranges g", func(ctx context.Context, holder pgx.Tx) {
			if _, err := holder.Exec(ctx, `lock table doc_guarded_ranges in access exclusive mode`); err != nil {
				t.Fatalf("hold up the read: %v", err)
			}
		}},
		{"after its last row", readsStoredUpdates, func(ctx context.Context, _ pgx.Tx) {
			gate.hold(ctx, func(ctx context.Context, data pgx.TraceQueryEndData) {
				if data.Err != nil || data.CommandTag.RowsAffected() == 0 || ctx.Err() != nil {
					t.Fatalf("the read of the stored updates ended with %d rows, error %v and its limit %v, want every row in time",
						data.CommandTag.RowsAffected(), data.Err, ctx.Err())
				}
				testwait.Receive(t, "the read's own limit to end", ctx.Done())
			})
		}},
	} {
		holder, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the transaction that holds up the read: %v", err)
		}
		testcleanup.Add(t, func() { _ = holder.Rollback(ctx) })
		coldReadTimeout = 2 * time.Second
		reached := false
		gate.Arm(func(data pgx.TraceQueryStartData) bool { return strings.Contains(data.SQL, end.before) }, func(ctx context.Context, _ *pgx.Conn) {
			reached = true
			if deadline, limited := ctx.Deadline(); !limited || time.Until(deadline) > coldReadTimeout {
				t.Fatal("the append's read of the stored document has no limit of its own")
			}
			end.reach(ctx, holder)
		})
		if err := appendTyped(); !errors.Is(err, ErrServiceUnavailable) || errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the append whose read reached its limit %s = %v, want ErrServiceUnavailable and not the deadline of the read", end.name, err)
		}
		if !reached {
			t.Fatalf("the append never sent the statement %q of its read", end.before)
		}
		if stored := storedHead(t, database, artifactID); stored != head {
			t.Fatalf("the append whose read reached its limit %s moved the head from %d to %d, want nothing stored", end.name, head, stored)
		}
		if err := holder.Rollback(ctx); err != nil {
			t.Fatalf("let the read go: %v", err)
		}
		coldReadTimeout = usual
		if err := appendTyped(); err != nil {
			t.Fatalf("the same append once its read ends in time: %v", err)
		}
		if head++; storedHead(t, database, artifactID) != head {
			t.Fatalf("the same append once its read ends in time left the head at %d, want %d", storedHead(t, database, artifactID), head)
		}
	}
	if reported := linesHolding(logs.String(), "reached its own limit"); strings.Count(reported, "an append's read of the stored document") != 3 {
		t.Errorf("the three reads that passed their limit logged %q, want a line for each", reported)
	}
}

func TestAWriteThatComputesPastTheIdleLimitKeepsItsSession(t *testing.T) {
	t.Parallel()
	const bound = 3 * time.Second
	alice := model.Actor{Kind: "user", ID: "alice"}
	unguarded := func(*testing.T, *Service, string) *model.EditPrecondition { return nil }
	last := model.EditOp{Op: "replace", Find: "Charlie", With: "Foxtrot"}
	const stored = "Delta paragraph.\n\nEcho paragraph.\n\nFoxtrot paragraph.\n"
	for _, guard := range []struct {
		name  string
		last  model.EditOp
		want  string
		steps int
		by    func(t *testing.T, service *Service, artifactID string) *model.EditPrecondition
	}{
		{"with no precondition", last, stored, 6, unguarded},
		{
			"with a later replacement that defines a footnote, which first runs the edits as a trial",
			model.EditOp{Op: "replace", Find: "Charlie paragraph.", With: "Foxtrot paragraph.[^1]\n\n[^1]: A note."},
			"Delta paragraph.\n\nEcho paragraph.\n\nFoxtrot paragraph.[^1]\n\n[^1]: A note.\n", 9, unguarded,
		},
		{"with block preconditions", last, stored, 6, func(t *testing.T, service *Service, artifactID string) *model.EditPrecondition {
			blocks, err := service.Blocks(context.Background(), artifactID)
			if err != nil {
				t.Fatalf("read the blocks' tokens: %v", err)
			}
			named := &model.EditPrecondition{}
			for _, block := range blocks {
				named.Blocks = append(named.Blocks, model.EditBlockPrecondition{ID: block.ID, Token: block.Token})
			}
			return named
		}},
	} {
		t.Run(guard.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newImpatientDocument(t, bound, "Alpha paragraph.\n\nBravo paragraph.\n\nCharlie paragraph.\n")
			precondition := guard.by(t, service, artifactID)
			steps := 0
			service.whileComputing = func() {
				switch steps++; steps {
				case 1:
					testwait.Span(t, stillWorkingEvery, "the write says that it still computes only once this time has passed")
				case 2:
					testwait.Span(t, bound+time.Second, "the span is one step that computes for longer than the session's usual limit")
				}
			}
			if err := joinedWrite(service, func(ctx context.Context) error {
				_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{
					{Op: "replace", Find: "Alpha", With: "Delta"},
					{Op: "replace", Find: "Bravo", With: "Echo"},
					guard.last,
				}, alice, precondition)
				return errors.Join(err, requireIdleBound(ctx, "75s"))
			}); err != nil {
				t.Fatalf("an edit with one step that computed for longer than %s: %v, want it stored", bound, err)
			}
			if steps < guard.steps {
				t.Errorf("the write said %d times that it still computes, want at least %d: before each edit of each run, and before its result", steps, guard.steps)
			}
			waitForDocumentText(t, service, artifactID, guard.want)
		})
	}
}

func TestAWriteThatFreezesBetweenTwoEditsLosesItsSession(t *testing.T) {
	t.Parallel()
	const bound = 400 * time.Millisecond
	alice := model.Actor{Kind: "user", ID: "alice"}
	const text = "Alpha paragraph.\n\n::::decision{#d1}\nBravo paragraph.\n\n:::reading{#r1}\nThe agent reads it as Friday.\n:::\n::::\n"
	for _, frozen := range []struct {
		name  string
		at    int
		steps int
		ops   []model.EditOp
	}{
		{"in the edits themselves", 2, 2, []model.EditOp{
			{Op: "replace", Find: "Alpha", With: "Delta"},
			{Op: "replace", Find: "Bravo", With: "Echo"},
		}},
		{"in the retry of an insert that does not fit", 3, 5, []model.EditOp{
			{Op: "insert", After: "block:r1", Markdown: "Echo paragraph."},
			{Op: "replace", Find: "Alpha", With: "Delta"},
		}},
	} {
		t.Run(frozen.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newImpatientDocument(t, bound, text)
			before, err := service.Text(context.Background(), artifactID)
			if err != nil {
				t.Fatal(err)
			}
			steps := 0
			err = joinedWrite(service, func(ctx context.Context) error {
				tx, _ := txFromContext(ctx)
				var backend int
				if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&backend); err != nil {
					return err
				}
				service.whileComputing = func() {
					if steps++; steps != frozen.at {
						return
					}
					testwait.Until(t, "Postgres to end the frozen write's session", func() (bool, bool) {
						var open bool
						err := service.store.Pool.QueryRow(context.Background(), `select exists (select from pg_stat_activity where pid = $1)`, backend).Scan(&open)
						return open, err == nil && !open
					})
					testwait.Span(t, stillWorkingEvery, "the write says that it still computes only once this time has passed")
				}
				_, err := service.ApplyOps(ctx, artifactID, frozen.ops, alice, nil)
				return err
			})
			if !store.ReadSQLState(err).Is(pgerrcode.IdleInTransactionSessionTimeout) {
				t.Fatalf("a write that froze for longer than %s: %v, want the error of its lost session", bound, err)
			}
			var refusal *ErrInsertDoesNotFit
			if errors.As(err, &refusal) {
				t.Errorf("the write that lost its session answers %v, want no refusal of its edits", refusal)
			}
			if steps < frozen.steps {
				t.Errorf("the write said %d times that it still computes, want at least %d: before each edit of each run, and after the retries", steps, frozen.steps)
			}
			waitForDocumentText(t, service, artifactID, before)
		})
	}
}

func TestAWriteThatDropsItsImageLinksSaysThatItStillComputes(t *testing.T) {
	t.Parallel()
	const bound = 10 * time.Second
	linked := strings.Repeat("[![](i)](https://u.com/"+strings.Repeat("a", 9_900)+")\n\n", 104)
	prose := strings.TrimSpace(strings.Repeat("word ", 6_000))
	alice := model.Actor{Kind: "user", ID: "alice"}
	for _, write := range []struct {
		name, before    string
		dropping, steps int
		run             func(t *testing.T, service *Service, artifactID string) func(ctx context.Context) error
	}{
		{"an edit", linked + "Before.\n", 5, 8, func(_ *testing.T, service *Service, artifactID string) func(ctx context.Context) error {
			return func(ctx context.Context) error {
				_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: prose}}, alice, nil)
				return err
			}
		}},
		{"an upload over the document", "Before.\n", 4, 5, func(t *testing.T, service *Service, artifactID string) func(ctx context.Context) error {
			precondition, err := replacementPrecondition(context.Background(), service, artifactID)
			if err != nil {
				t.Fatal(err)
			}
			return func(ctx context.Context) error {
				_, err := service.ReplaceText(ctx, artifactID, linked+prose+"\n", alice, precondition)
				return err
			}
		}},
		{"a new document", "Before.\n", 2, 2, func(t *testing.T, service *Service, _ string) func(ctx context.Context) error {
			created := createIssueDocument(t, service.store, 2, "New.\n")
			return func(ctx context.Context) error {
				_, err := service.SeedText(ctx, created, linked+prose+"\n", alice)
				return err
			}
		}},
	} {
		t.Run(write.name+" that computes for long", func(t *testing.T) {
			t.Parallel()
			service, artifactID := newImpatientDocument(t, bound, write.before)
			run, steps := write.run(t, service, artifactID), 0
			service.whileComputing = func() {
				if steps++; steps == write.dropping {
					testwait.Span(t, stillWorkingEvery, "the write says that it still computes only once this time has passed")
				}
			}
			if err := joinedWrite(service, func(ctx context.Context) error {
				return errors.Join(run(ctx), requireIdleBound(ctx, "75s"))
			}); err != nil {
				t.Fatalf("the write = %v, want it taken, and its transaction free to sit idle", err)
			}
			if steps != write.steps {
				t.Errorf("the write said %d times that it still computes, want %d: before and after each reading, between each two steps over the whole text without its links, and before the write", steps, write.steps)
			}
		})
		t.Run(write.name+" that loses its session", func(t *testing.T) {
			t.Parallel()
			service, artifactID := newImpatientDocument(t, bound, write.before)
			run, steps := write.run(t, service, artifactID), 0
			err := joinedWrite(service, func(ctx context.Context) error {
				tx, _ := txFromContext(ctx)
				var backend int
				if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&backend); err != nil {
					return err
				}
				service.whileComputing = func() {
					if steps++; steps != write.dropping {
						return
					}
					if _, err := tx.Exec(ctx, `set local idle_in_transaction_session_timeout = '100ms'`); err != nil {
						t.Errorf("shorten the session's idle limit: %v", err)
					}
					testwait.Until(t, "Postgres to end the frozen write's session", func() (bool, bool) {
						var open bool
						err := service.store.Pool.QueryRow(context.Background(), `select exists (select from pg_stat_activity where pid = $1)`, backend).Scan(&open)
						return open, err == nil && !open
					})
					testwait.Span(t, stillWorkingEvery, "the write says that it still computes only once this time has passed")
				}
				return run(ctx)
			})
			if !store.ReadSQLState(err).Is(pgerrcode.IdleInTransactionSessionTimeout) {
				t.Fatalf("the write = %v, want the error of its lost session", err)
			}
			var tooLarge *renderingRefusal
			if errors.As(err, &tooLarge) {
				t.Errorf("the write that lost its session answers %v, want no refusal of its size", tooLarge)
			}
			if steps != write.dropping {
				t.Errorf("the write went on for %d steps, want it to end at step %d, where its session was lost", steps, write.dropping)
			}
			if stored, err := service.Text(context.Background(), artifactID); err != nil || stored != write.before {
				t.Errorf("after the lost write the document reads %d bytes (%v), want its %d from before", len(stored), err, len(write.before))
			}
		})
	}
}

func TestAnUploadSaysThatItStillComputesAfterEachStepOverTheWholeText(t *testing.T) {
	t.Parallel()
	const bound = 5 * time.Second
	alice := model.Actor{Kind: "user", ID: "alice"}
	for at, long := range []string{"its reading", "the placing of its anchors", "the marking of its anchors"} {
		t.Run("after "+long, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newImpatientDocument(t, bound, "Alpha paragraph.\n\nBravo paragraph.\n")
			insertAnchoredCommentWithID(t, service, artifactID, "00000000-0000-4000-8000-000000000002", "Bravo")
			steps := 0
			service.whileComputing = func() {
				if steps++; steps == at+2 {
					testwait.Span(t, stillWorkingEvery, "the upload says that it still computes only once this time has passed")
				}
			}
			const uploaded = "Charlie paragraph.\n\nBravo paragraph.\n"
			if err := joinedWrite(service, func(ctx context.Context) error {
				precondition, err := replacementPrecondition(ctx, service, artifactID)
				if err != nil {
					return err
				}
				_, err = service.ReplaceText(ctx, artifactID, uploaded, alice, precondition)
				return errors.Join(err, requireIdleBound(ctx, "75s"))
			}); err != nil {
				t.Fatalf("the upload that computed for long in %s: %v, want it taken, and its transaction free to sit idle", long, err)
			}
			if steps != 4 {
				t.Errorf("the upload said %d times that it still computes, want 4: before its reading, and after its reading, its placing and its marking", steps)
			}
			waitForDocumentText(t, service, artifactID, uploaded)
		})
	}
}

func newImpatientDocument(t *testing.T, idle time.Duration, markdown string) (*Service, string) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, markdown)
	impatient := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = strconv.FormatInt(idle.Milliseconds(), 10)
	})
	service := newReadCacheService(t, impatient, NewPgVersioned(impatient))
	seedServiceText(t, service, artifactID, markdown)
	return service, artifactID
}

func TestACompactionOutwaitsItsFoldSlot(t *testing.T) {
	t.Parallel()
	const bound = 400 * time.Millisecond
	database, _, artifactID := newHeldCompactionDocument(t)
	versioned := NewPgVersioned(storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = "400"
	}))
	release := versioned.HoldFoldsForTest()
	testcleanup.Add(t, release)
	compacted := make(chan error, 1)
	go func() {
		deleted, err := versioned.Compact(context.Background(), artifactID, 1)
		if err == nil && deleted == 0 {
			err = errors.New("the compaction deleted no row")
		}
		compacted <- err
	}()
	testwait.Quiet(t, "the compaction's end", compacted, 3*bound, "its read sits idle in its transaction for a fold slot")
	release()
	if err := testwait.Receive(t, "the compaction to end once it has a fold slot", compacted); err != nil {
		t.Fatalf("a compaction that waited %s for a fold slot: %v, want it to compact", 3*bound, err)
	}
}

type slowlyComputedChecks struct {
	store.Snapshots
	compute func()
}

func (db slowlyComputedChecks) Snapshot(ctx context.Context) (pgx.Tx, error) {
	tx, err := db.Snapshots.Snapshot(ctx)
	return slowlyComputedTx{tx, db.compute}, err
}

type slowlyComputedTx struct {
	pgx.Tx
	compute func()
}

func (tx slowlyComputedTx) Commit(ctx context.Context) error {
	tx.compute()
	return tx.Tx.Commit(ctx)
}

func TestAStoredOrderCheckOutlastsTheIdleLimit(t *testing.T) {
	t.Parallel()
	const bound = 400 * time.Millisecond
	database, _, artifactID := newHeldCompactionDocument(t)
	short := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = "400"
	})
	slow := slowlyComputedChecks{short.Pool, func() {
		testwait.Span(t, 3*bound, "the span is the computing that the check's transaction sits idle for")
	}}
	report, err := CheckStoredOrder(context.Background(), slow, artifactID, time.Time{})
	if err != nil || !report.Checked() {
		t.Fatalf("a stored-order check that computed for %s: checked %t, %v, want it to end", 3*bound, report.Checked(), err)
	}
}
