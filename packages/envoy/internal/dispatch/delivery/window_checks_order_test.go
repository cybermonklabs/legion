package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

type windowChecksAnswer struct {
	name   string
	before string
	record cievents.Head
	writes bool
}

func windowChecksAnswers() []windowChecksAnswer {
	return []windowChecksAnswer{
		{"inserts head-7's checks row", "", windowGreenRecord, true},
		{"answers head-7's unread checks row", "unread", windowGreenRecord, true},
		{"writes head-7's read checks row again for a changed view", "read", windowChangedRecord(), true},
		{"finds head-7's read checks row at the view it holds", "read", windowGreenRecord, false},
	}
}

type windowChecksWriter struct {
	name      string
	preceding bool
	ask       bool
}

type windowMoment int

const (
	windowBeforeCapture windowMoment = iota
	windowDuringCIRead
	windowOnceReadWaits
	windowWhileReadHolds
	windowAfterRead
)

type windowChecksOrder struct {
	name       string
	begin, end windowMoment
	rollback   bool
}

var windowChecksOrders = []windowChecksOrder{
	{"committed before the read takes the row's version", windowBeforeCapture, windowBeforeCapture, false},
	{"begun before the read takes the version and committed during the CI read", windowBeforeCapture, windowDuringCIRead, false},
	{"begun and committed during the CI read", windowDuringCIRead, windowDuringCIRead, false},
	{"begun before the read takes the version and committed once the read waits on it", windowBeforeCapture, windowOnceReadWaits, false},
	{"begun during the CI read and committed once the read waits on it", windowDuringCIRead, windowOnceReadWaits, false},
	{"begun before the read takes the version and committed after the read", windowBeforeCapture, windowAfterRead, false},
	{"begun during the CI read and committed after the read", windowDuringCIRead, windowAfterRead, false},
	{"begun during the CI read and rolled back once the read waits on it", windowDuringCIRead, windowOnceReadWaits, true},
	{"begun during the CI read and committed while the read holds its reason uncommitted", windowDuringCIRead, windowWhileReadHolds, false},
	{"written while the read holds its mark and reason uncommitted, and committed after it", windowWhileReadHolds, windowAfterRead, false},
	{"begun after the read", windowAfterRead, windowAfterRead, false},
}

func (o windowChecksOrder) writeAt(a windowChecksAnswer, ask bool) windowMoment {
	switch {
	case o.end == windowAfterRead && o.begin != windowWhileReadHolds && (a.before != "" || ask):
		return windowAfterRead
	case o.begin == windowBeforeCapture && o.end != windowBeforeCapture:
		return windowDuringCIRead
	}
	return o.begin
}

func (o windowChecksOrder) infeasible(w windowChecksWriter, a windowChecksAnswer) string {
	switch {
	case o.end == windowOnceReadWaits && a.before == "" && !w.ask:
		return "a read that found no row waits only on the facts row, which an insert without an ask takes only in its commit's clearing trigger, where it waits on the read instead: the order while the read holds its reason"
	case o.end == windowWhileReadHolds && (a.before != "" || w.ask):
		return "a settlement begun during the CI read already holds the checks row (a row answer) or the facts row (its ask) that the read locks before its reason, so the read waits on it: the order once the read waits"
	case o.begin == windowWhileReadHolds && a.before == "" && !w.ask:
		return "an insert begun while the read holds its reason waits only in its commit, as the insert begun during the CI read does"
	case o.begin == windowWhileReadHolds && a.before == "":
		return "not driven: an insert with its ask begun while the read holds its reason waits at the ask, after its insert; its commit's clearing trigger then takes the read's key, as in the order without the ask"
	}
	return ""
}

func (o windowChecksOrder) leavesUnread(a windowChecksAnswer) bool {
	return o.end == windowBeforeCapture || o.rollback ||
		!a.writes && (o.end == windowDuringCIRead || o.end == windowOnceReadWaits)
}

func TestWindowChecksOrdersWithCurrentWriter(t *testing.T) {
	t.Parallel()
	testWindowChecksOrders(t, windowChecksWriter{name: "this build's settlement"})
}

func TestWindowChecksOrdersWithCurrentWriterAndAsk(t *testing.T) {
	t.Parallel()
	testWindowChecksOrders(t, windowChecksWriter{name: "this build's settlement with its write of the readiness", ask: true})
}

func TestWindowChecksOrdersWithPrecedingWriter(t *testing.T) {
	t.Parallel()
	testWindowChecksOrders(t, windowChecksWriter{name: "the preceding build's settlement", preceding: true})
}

func TestWindowChecksOrdersWithPrecedingWriterAndAsk(t *testing.T) {
	t.Parallel()
	testWindowChecksOrders(t, windowChecksWriter{name: "the preceding build's settlement with readiness invalidation", preceding: true, ask: true})
}

func testWindowChecksOrders(t *testing.T, w windowChecksWriter) {
	t.Helper()
	base, _ := seedWindowChecksOrder(t, "read")
	if _, err := base.pool.Exec(t.Context(), `
		create table window_order_seed_facts as table pull_request_window_facts;
		create table window_order_seed_checks as table pull_request_event_window_checks;
	`); err != nil {
		t.Fatalf("save the healthy check-order fixture: %v", err)
	}
	for _, a := range windowChecksAnswers() {
		for _, o := range windowChecksOrders {
			if o.infeasible(w, a) != "" {
				continue
			}
			t.Run("against "+w.name+" that "+a.name+", "+o.name, func(t *testing.T) {
				r, ci := resetWindowChecksOrder(t, base.pool, a.before)
				testWindowChecksOrder(t, r, ci, w, a, o)
			})
		}
	}
}

func resetWindowChecksOrder(t *testing.T, pool *store.Pool, before string) (*WindowReconcile, *windowTestCI) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `
		delete from pull_request_event_window_checks;
		delete from pull_request_window_facts;
		insert into pull_request_window_facts select * from window_order_seed_facts;
		insert into pull_request_event_window_checks select * from window_order_seed_checks;
	`); err != nil {
		t.Fatalf("restore the healthy check-order fixture: %v", err)
	}
	ci := &windowTestCI{err: errors.New("the CI record could not be read")}
	r := &WindowReconcile{pool: pool, ci: ci, clock: clocktest.New(windowTestStart)}
	setWindowChecksBefore(t, r, before)
	return r, ci
}

func testWindowChecksFailuresPreserveReason(t *testing.T) {
	t.Helper()
	testWindowChecksVersions(t)
	t.Run("a successful CI record read whose answer fails keeps the earlier failure's reason", func(t *testing.T) {
		t.Parallel()
		r, ci := seedWindowChecksOrder(t, "read")
		runWindowChecksRead(t, r)
		for _, statement := range []string{
			`create function fail_window_checks_answer() returns trigger language plpgsql as $$
			begin
				raise exception 'the answer of head-7''s checks failed';
			end;
			$$`,
			`create trigger fail_window_checks_answer before update on pull_request_event_window_checks
				for each row when (old.unread and not new.unread) execute function fail_window_checks_answer()`,
		} {
			if _, err := r.pool.Exec(t.Context(), statement); err != nil {
				t.Fatal(err)
			}
		}
		ci.set(cievents.Head{}, true, nil)
		if _, err := r.readChecks(t.Context(), windowRepo{"acme/widgets", "acme", "widgets"}, 7, "head-7", &windowPassCost{}); err == nil {
			t.Fatal("the read whose answer the trigger refused succeeded")
		}
		assertWindowChecksState(t, r, true, true, failedWindowChecksRead, false)
	})
}

func seedWindowChecksOrder(t *testing.T, before string) (*WindowReconcile, *windowTestCI) {
	t.Helper()
	ci := &windowTestCI{present: true}
	r, _ := newWindowTestReconcile(t, ci)
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the healthy pass before the failed read: %v", err)
	}
	tag, err := r.pool.Exec(t.Context(), `update pull_request_window_facts
		set github_readiness = '{"head":"head-7","base_ref":"main","base":"base","review":"APPROVED","conflict":"MERGEABLE",
			"rules":{"ref":"main","required":["ci-ok"]}}'
		where repo = 'acme/widgets' and number = 7 and head_sha = 'head-7'`)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("seed the readiness record that a settlement invalidates: %v, %v", tag, err)
	}
	recordGreenChecks(t, t.Context(), r.pool, 7, "head-7")
	setWindowChecksBefore(t, r, before)
	ci.set(cievents.Head{}, false, errors.New("the CI record could not be read"))
	return r, ci
}

func setWindowChecksBefore(t *testing.T, r *WindowReconcile, before string) {
	t.Helper()
	switch before {
	case "":
		if _, err := r.pool.Exec(t.Context(), `delete from pull_request_event_window_checks
			where repo = 'acme/widgets' and number = 7 and head_sha = 'head-7'`); err != nil {
			t.Fatal(err)
		}
	case "unread":
		precedingChecksMark(t, r, 7, "head-7")
	}
}

func windowChecksConnection(t *testing.T, pool *store.Pool, tracer pgx.QueryTracer) (*store.Pool, uint32) {
	t.Helper()
	one := storetest.Reopened(t, &store.Store{Pool: pool}, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		if tracer != nil {
			config.ConnConfig.Tracer = tracer
		}
	}).Pool
	var pid uint32
	if err := one.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return one, pid
}

type windowChecksSettlement struct {
	t            *testing.T
	pool         *store.Pool
	writer       windowChecksWriter
	record       cievents.Head
	view         cievents.WindowChecks
	ctx          context.Context
	cancel       context.CancelFunc
	pid          uint32
	tx           pgx.Tx
	running      bool
	reached      chan struct{}
	askErr       error
	release      chan bool
	done         chan struct{}
	err          error
	writeReached chan struct{}
	resumeWrite  func()
}

func newWindowChecksSettlement(t *testing.T, pool *store.Pool, w windowChecksWriter, record cievents.Head, delayWrite bool) *windowChecksSettlement {
	view := windowViewOf(record)
	view.Evidence = mustWindowEvidence(t, t.Context(), pool, "head-7")
	ctx, cancel := context.WithCancel(testwait.Context(t))
	s := &windowChecksSettlement{t: t, pool: pool, writer: w, record: record, view: view, ctx: ctx, cancel: cancel,
		reached: make(chan struct{}), release: make(chan bool, 1), done: make(chan struct{})}
	if w.preceding {
		return s
	}
	var tracer pgx.QueryTracer
	if delayWrite {
		s.writeReached = make(chan struct{})
		resume := make(chan struct{})
		s.resumeWrite = sync.OnceFunc(func() { close(resume) })
		gate := storetest.NewStatementGate()
		gate.Arm(func(data pgx.TraceQueryStartData) bool {
			return strings.Contains(data.SQL, "insert into pull_request_event_window_checks")
		}, func(ctx context.Context, _ *pgx.Conn) {
			close(s.writeReached)
			select {
			case <-resume:
			case <-ctx.Done():
			}
		})
		tracer = gate
	}
	s.pool, s.pid = windowChecksConnection(t, pool, tracer)
	return s
}

func (s *windowChecksSettlement) begin() {
	s.t.Helper()
	if !s.writer.preceding {
		s.observe()
		return
	}
	tx, err := s.pool.Begin(s.ctx)
	if err != nil {
		s.t.Fatal(err)
	}
	s.tx, s.pid = tx, storetest.ConnOf(tx).PgConn().PID()
}

func (s *windowChecksSettlement) observe() {
	s.running = true
	go func() {
		defer close(s.done)
		if !s.writer.preceding {
			_, s.err = recordWindowObservation(s.ctx, s.pool, "acme/widgets", 7, "head-7", s.view, s.hold)
			return
		}
		defer rollbackOnItsOwnContext(s.ctx, s.tx)
		if s.err = precedingChecksObservationWrite(s.ctx, s.tx, 7, "head-7", s.view); s.err != nil {
			return
		}
		if s.err = s.hold(s.tx); s.err != nil {
			return
		}
		s.err = s.tx.Commit(s.ctx)
	}()
}

func (s *windowChecksSettlement) hold(tx pgx.Tx) error {
	switch {
	case s.writer.ask && s.writer.preceding:
		s.askErr = precedingReadinessHold(s.ctx, tx, 7, "head-7")
	case s.writer.ask:
		s.askErr = recordHeadChecks(s.ctx, tx, "acme/widgets", 7, "head-7", s.record)
	}
	close(s.reached)
	if s.askErr != nil {
		return s.askErr
	}
	select {
	case commit := <-s.release:
		if commit {
			return nil
		}
	case <-s.ctx.Done():
	}
	s.cancel()
	return s.ctx.Err()
}

func precedingReadinessHold(ctx context.Context, tx pgx.Tx, number int, head string) error {
	_, err := tx.Exec(ctx, `select f.number from pull_request_window_facts f
		where f.repo = 'acme/widgets' and f.number = $1 and $2 in (f.head_sha, f.github_readiness->>'head')
		order by f.number for update of f`, number, head)
	return err
}

func (s *windowChecksSettlement) held() {
	s.t.Helper()
	if !windowChecksFirst(s.t, "the settlement to hold its write", s.reached, s.done) {
		s.t.Fatalf("the settlement ended before it held its write: %v", s.err)
	}
	if s.askErr != nil {
		s.t.Fatalf("the settlement's ask: %v", s.askErr)
	}
}

func (s *windowChecksSettlement) endAsync(rollback bool) {
	s.release <- !rollback
}

func (s *windowChecksSettlement) ended(rollback bool) {
	s.t.Helper()
	testwait.Receive(s.t, "the settlement's end", s.done)
	if s.err != nil && (!rollback || !errors.Is(s.err, context.Canceled)) {
		s.t.Fatalf("the settlement: %v", s.err)
	}
}

func (s *windowChecksSettlement) close() {
	s.cancel()
	if s.running {
		testwait.Receive(s.t, "the settlement to end once cancelled", s.done)
	} else if s.tx != nil {
		rollbackOnItsOwnContext(s.ctx, s.tx)
	}
}

func windowChecksFirst(t *testing.T, what string, want, ended <-chan struct{}) bool {
	t.Helper()
	return testwait.Until(t, what, func() (string, bool) {
		select {
		case <-want:
			return "reached", true
		default:
		}
		select {
		case <-ended:
			return "ended first", true
		default:
		}
		return "neither yet", false
	}) == "reached"
}

type windowChecksWait struct {
	Statement string
	Blockers  []int32
	Waiting   bool
	Finished  bool
	Reached   bool
}

func waitForWindowChecksBackend(t *testing.T, pool *store.Pool, pid, blocker uint32, done, reached <-chan struct{}) windowChecksWait {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("backend %d to wait on backend %d, or its call to end", pid, blocker), func() (windowChecksWait, bool) {
		var state windowChecksWait
		select {
		case <-done:
			state.Finished = true
			return state, true
		case <-reached:
			state.Reached = true
			return state, true
		default:
		}
		err := pool.QueryRow(context.Background(), `
			select query, `+lockwaittest.Waiting+`, pg_blocking_pids(pid)
			from pg_stat_activity where datname = current_database() and pid = $1`, pid).
			Scan(&state.Statement, &state.Waiting, &state.Blockers)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(err)
		}
		if !state.Waiting || !slices.Contains(state.Blockers, int32(blocker)) {
			return state, false
		}
		if err := pool.QueryRow(context.Background(), `select query from pg_stat_activity where pid = $1`, pid).Scan(&state.Statement); err != nil {
			t.Fatal(err)
		}
		return state, true
	})
}

func parkWindowChecksReason(t *testing.T, pool *store.Pool) (unpark func(), pid uint32) {
	t.Helper()
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Release)
	if _, err := conn.Exec(t.Context(), `select pg_advisory_lock(9102)`); err != nil {
		t.Fatal(err)
	}
	unpark = sync.OnceFunc(func() {
		if _, err := conn.Exec(context.Background(), `select pg_advisory_unlock(9102)`); err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(unpark)
	for _, statement := range []string{
		`create function park_window_checks_reason() returns trigger language plpgsql as $$
		begin
			perform pg_advisory_xact_lock(9102);
			return null;
		end;
		$$`,
		`create trigger park_window_checks_reason after update of unread_causes on pull_request_window_facts
			for each row when (new.unread_causes ? 'event-checks@head-7' and not coalesce(old.unread_causes ? 'event-checks@head-7', false))
			execute function park_window_checks_reason()`,
	} {
		if _, err := pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), `
			drop trigger park_window_checks_reason on pull_request_window_facts;
			drop function park_window_checks_reason();
		`); err != nil {
			t.Errorf("remove the check-order trigger: %v", err)
		}
	})
	return unpark, conn.Conn().PgConn().PID()
}

func testWindowChecksOrder(t *testing.T, r *WindowReconcile, ci *windowTestCI, w windowChecksWriter, a windowChecksAnswer, o windowChecksOrder) {
	readerPool, readPID := windowChecksConnection(t, r.pool, nil)
	reader := &WindowReconcile{pool: readerPool, ci: ci, clock: r.clock}
	delayWrite := !w.preceding && o.end == windowAfterRead &&
		(o.begin == windowBeforeCapture || o.begin == windowDuringCIRead) && (a.before != "" || w.ask)
	s := newWindowChecksSettlement(t, r.pool, w, a.record, delayWrite)
	var unpark func()
	var parkPID uint32
	if o.begin == windowWhileReadHolds || o.end == windowWhileReadHolds {
		unpark, parkPID = parkWindowChecksReason(t, r.pool)
	}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	inCI, leaveCI, readDone := make(chan struct{}), make(chan struct{}), make(chan struct{})
	leave := sync.OnceFunc(func() { close(leaveCI) })
	var readErr error
	reading := false
	defer func() {
		if unpark != nil {
			unpark()
		}
		leave()
		cancel()
		s.close()
		if reading {
			testwait.Receive(t, "the failed read to end once its locks were let go", readDone)
		}
	}()
	step := func(moment windowMoment) {
		if o.begin == moment {
			s.begin()
			switch {
			case delayWrite:
				if !windowChecksFirst(t, "the settlement's transaction to reach its first write", s.writeReached, s.done) {
					t.Fatalf("the settlement ended before its first write: %v", s.err)
				}
			case !w.preceding:
				s.held()
			}
		}
		if w.preceding && o.writeAt(a, w.ask) == moment {
			s.observe()
			s.held()
		}
		if delayWrite && moment == windowAfterRead {
			s.resumeWrite()
			s.held()
		}
		if o.end == moment {
			s.endAsync(o.rollback)
			s.ended(o.rollback)
		}
	}
	version := windowStoredChecks(t, r).version
	step(windowBeforeCapture)
	ci.during = func() {
		close(inCI)
		select {
		case <-leaveCI:
		case <-ctx.Done():
		}
	}
	reading = true
	go func() {
		defer close(readDone)
		_, readErr = reader.readChecks(ctx, windowRepo{"acme/widgets", "acme", "widgets"}, 7, "head-7", &windowPassCost{})
	}()
	if !windowChecksFirst(t, "the read to ask CI once it took the row's version", inCI, readDone) {
		t.Fatalf("the read ended before it asked CI: %v", readErr)
	}
	step(windowDuringCIRead)
	if !a.writes && o.end == windowDuringCIRead {
		after := windowStoredChecks(t, r).version
		if version == nil || after == nil || *version != *after {
			t.Errorf("an unchanged observation changed the version from %v to %v", windowValue(version), windowValue(after))
		}
	}
	leave()
	switch {
	case o.end == windowOnceReadWaits:
		statement := windowChecksVersionLock
		if a.before == "" {
			statement = windowFactsLock
		}
		if wait := waitForWindowChecksBackend(t, r.pool, readPID, s.pid, readDone, nil); wait.Finished {
			t.Errorf("the read ended without waiting on the settlement: %v", readErr)
		} else if wait.Statement != statement {
			t.Errorf("the read waited on the settlement in %q, want %q", wait.Statement, statement)
		}
		s.endAsync(o.rollback)
		s.ended(o.rollback)
	case o.end == windowWhileReadHolds || o.begin == windowWhileReadHolds:
		wait := waitForWindowChecksBackend(t, r.pool, readPID, parkPID, readDone, nil)
		if wait.Finished {
			t.Fatalf("the read ended without holding its reason uncommitted: %v", readErr)
		}
		if !strings.Contains(wait.Statement, "update pull_request_window_facts set unread_causes") {
			t.Fatalf("the read waited on the test's trigger in %q, want its reason write", wait.Statement)
		}
		if o.end == windowWhileReadHolds {
			s.endAsync(false)
			waitForWindowChecksBackend(t, r.pool, s.pid, readPID, s.done, nil)
		} else {
			s.begin()
			if w.preceding {
				s.observe()
			}
			if wait := waitForWindowChecksBackend(t, r.pool, s.pid, readPID, s.done, s.reached); wait.Finished || wait.Reached ||
				!strings.Contains(wait.Statement, "pull_request_event_window_checks") {
				t.Errorf("the settlement %+v, want it waiting on the checks row the read holds", wait)
			}
		}
		unpark()
	}
	testwait.Receive(t, "the failed read's commit", readDone)
	if readErr != nil {
		t.Fatalf("the failed read: %v", readErr)
	}
	switch {
	case o.begin == windowWhileReadHolds:
		s.held()
		s.endAsync(false)
		s.ended(false)
	case o.end == windowWhileReadHolds:
		s.ended(false)
	default:
		step(windowAfterRead)
	}
	unread := o.leavesUnread(a)
	cause := ""
	if unread {
		cause = failedWindowChecksRead
	}
	assertWindowChecksState(t, r, a.before != "" || !o.rollback, unread, cause, a.before == "read" && a.writes && !o.rollback)
}

type windowChecksStored struct {
	found   bool
	unread  bool
	version *int64
	view    cievents.WindowChecks
}

func windowStoredChecks(t *testing.T, r *WindowReconcile) windowChecksStored {
	t.Helper()
	var row windowChecksStored
	var raw []byte
	err := r.pool.QueryRow(t.Context(), `select unread, version, settlement from pull_request_event_window_checks
		where repo = 'acme/widgets' and number = 7 and head_sha = 'head-7'`).Scan(&row.unread, &row.version, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return row
	}
	if err != nil {
		t.Fatal(err)
	}
	row.found = true
	if err := json.Unmarshal(raw, &row.view); err != nil {
		t.Fatal(err)
	}
	return row
}

func assertWindowChecksState(t *testing.T, r *WindowReconcile, present, unread bool, cause string, changed bool) {
	t.Helper()
	row := windowStoredChecks(t, r)
	stored := storedUnreadCause(t, r, 7, "event-checks@head-7")
	if row.found != present || row.found && row.unread != unread {
		t.Errorf("checks row there %t, unread %t; want there %t, unread %t", row.found, row.unread, present, unread)
	}
	if cause == "" && stored != nil || cause != "" && (stored == nil || *stored != cause) {
		t.Errorf("stored checks reason %v; want %q, and no key for none", windowValue(stored), cause)
	}
	if row.found {
		runs := []cievents.RunRef{{ID: 2, Name: "CodeQL", Status: "completed", Conclusion: "success"},
			{ID: 1, Name: "ci-ok", Status: "completed", Conclusion: "success"}}
		generation := uint64(1)
		if changed {
			runs = append(runs, cievents.RunRef{ID: 3, Name: "lint", Status: "completed", Conclusion: "success"})
			generation = 2
		}
		if !slices.Equal(row.view.Runs, runs) || row.view.Generation != generation || len(row.view.Failed) != 0 {
			t.Errorf("stored checks view %+v; want generation %d with runs %+v and nothing failed", row.view, generation, runs)
		}
	}
	facts := windowOpenFactsOf(t, r, 7)
	if slices.Contains(facts.Unread, mergewindow.UnreadChecks) != unread || facts.UnreadCauses[mergewindow.UnreadChecks] != cause {
		t.Errorf("rendered facts %+v; want checks unread %t with reason %q", facts, unread, cause)
	}
}

func testWindowChecksVersions(t *testing.T) {
	for _, answered := range []bool{false, true} {
		name := "a failed CI record read takes an old checks row's null version as unchanged"
		if answered {
			name = "a failed CI record read that took an old row's null version yields to an earlier build's answer during it"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, ci := seedWindowChecksOrder(t, "read")
			for _, statement := range []string{
				`alter table pull_request_event_window_checks disable trigger user`,
				`update pull_request_event_window_checks set version = null where repo = 'acme/widgets' and number = 7 and head_sha = 'head-7'`,
				`alter table pull_request_event_window_checks enable trigger user`,
			} {
				if _, err := r.pool.Exec(t.Context(), statement); err != nil {
					t.Fatal(err)
				}
			}
			if row := windowStoredChecks(t, r); row.version != nil {
				t.Fatalf("the old row's version = %d, want null", *row.version)
			}
			if answered {
				ci.during = func() { precedingChecksCommit(t, r, precedingChecksRewriteIn) }
			}
			runWindowChecksRead(t, r)
			cause := failedWindowChecksRead
			if answered {
				cause = ""
			}
			assertWindowChecksState(t, r, true, !answered, cause, answered)
			if row := windowStoredChecks(t, r); row.version == nil {
				t.Error("the write of the old row left its version null")
			}
		})
	}
	for _, again := range []bool{false, true} {
		name := "a checks row deleted during a failed CI record read takes neither its mark nor its reason"
		if again {
			name = "a checks row deleted and inserted again during a failed CI record read takes a new version"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, ci := seedWindowChecksOrder(t, "read")
			before := windowStoredChecks(t, r)
			ci.during = func() {
				precedingChecksCommit(t, r, func(ctx context.Context, tx pgx.Tx, number int, head string) error {
					if _, err := tx.Exec(ctx, `delete from pull_request_event_window_checks
						where repo = 'acme/widgets' and number = $1 and head_sha = $2`, number, head); err != nil || !again {
						return err
					}
					return precedingChecksAnswerWrite(ctx, tx, number, head)
				})
			}
			runWindowChecksRead(t, r)
			assertWindowChecksState(t, r, again, !again, "", false)
			if after := windowStoredChecks(t, r); again && (before.version == nil || after.version == nil || *before.version == *after.version) {
				t.Errorf("versions before and after the insert again %v, %v; want two versions, not one", windowValue(before.version), windowValue(after.version))
			}
		})
	}
	t.Run("a same-view SQL update is a write unlike an unchanged observation", func(t *testing.T) {
		t.Parallel()
		r, ci := seedWindowChecksOrder(t, "read")
		before := windowStoredChecks(t, r).version
		ci.during = func() {
			if _, err := r.pool.Exec(t.Context(), `update pull_request_event_window_checks
				set settlement = settlement, unread = false, updated_at = updated_at
				where repo = 'acme/widgets' and number = 7 and head_sha = 'head-7'`); err != nil {
				t.Fatal(err)
			}
		}
		runWindowChecksRead(t, r)
		assertWindowChecksState(t, r, true, false, "", false)
		after := windowStoredChecks(t, r).version
		if before == nil || after == nil || *before == *after {
			t.Errorf("same-view UPDATE versions before %v, after %v; want distinct non-null tokens", windowValue(before), windowValue(after))
		}
	})
}

func precedingChecksCommit(t *testing.T, r *WindowReconcile, write func(context.Context, pgx.Tx, int, string) error) {
	t.Helper()
	ctx := t.Context()
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := write(ctx, tx, 7, "head-7"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func runWindowChecksRead(t *testing.T, r *WindowReconcile) {
	t.Helper()
	if _, err := r.readChecks(t.Context(), windowRepo{"acme/widgets", "acme", "widgets"}, 7, "head-7", &windowPassCost{}); err != nil {
		t.Fatalf("the failed CI record read: %v", err)
	}
}
