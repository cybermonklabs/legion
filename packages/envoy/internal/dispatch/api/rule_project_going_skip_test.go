package api

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func init() {
	ruleProjectSourceInventories["the_share_hold_makes_the_going_node_try_lock_skip"] = testGoingNodeLookupSkip
}

const goingSkipRequestRead = `select id::text, author, project, words, created_at, ends_at from going_requests where id = $1::uuid for no key update`

func goingSkipSQL(sql string) string { return strings.Join(strings.Fields(strings.ToLower(sql)), " ") }

type goingSkipSession struct {
	pid                          uint32
	role, person, isolation, run string
	err                          error
}

func readGoingSkipSession(ctx context.Context, conn *pgx.Conn, run string) goingSkipSession {
	observed := goingSkipSession{pid: conn.PgConn().PID()}
	observed.err = conn.QueryRow(ctx, `select current_setting('role'),
		coalesce(current_setting('dispatch.viewer_person', true), ''), current_setting('transaction_isolation'), $1::uuid::text`, run).
		Scan(&observed.role, &observed.person, &observed.isolation, &observed.run)
	return observed
}

type goingSkipTraceRow struct {
	sql, phase string
	args       []any
	rows       int64
	err        error
}

type goingSkipQueryKey struct{}

type goingSkipTrace struct {
	mu            sync.Mutex
	run           string
	gate          *storetest.StatementGate
	atRequest     chan goingSkipSession
	resumeRequest chan struct{}
	atFallback    chan goingSkipSession
	resumeTry     chan struct{}
	tried         chan goingSkipTraceRow
	atRetry       chan struct{}
	rows          []goingSkipTraceRow
	initials      int
	fallbacks     int
}

func newGoingSkipTrace(run string) *goingSkipTrace {
	trace := &goingSkipTrace{
		run: run, gate: storetest.NewStatementGate(),
		atRequest: make(chan goingSkipSession, 1), resumeRequest: make(chan struct{}),
		atFallback: make(chan goingSkipSession, 1), resumeTry: make(chan struct{}),
		tried: make(chan goingSkipTraceRow, 1), atRetry: make(chan struct{}, 1),
	}
	trace.gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return goingSkipSQL(data.SQL) == goingSkipRequestRead
	}, func(ctx context.Context, conn *pgx.Conn) {
		trace.atRequest <- readGoingSkipSession(ctx, conn, run)
		select {
		case <-trace.resumeRequest:
		case <-ctx.Done():
		}
	})
	return trace
}

func (trace *goingSkipTrace) add(row goingSkipTraceRow) {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	trace.rows = append(trace.rows, row)
}

func (trace *goingSkipTrace) snapshot() []goingSkipTraceRow {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	return slices.Clone(trace.rows)
}

func (trace *goingSkipTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	row := goingSkipTraceRow{sql: goingSkipSQL(data.SQL), phase: "start", args: slices.Clone(data.Args)}
	trace.add(row)
	if row.sql == goingSkipSQL(graphstore.NodeRowLockSQL) {
		trace.mu.Lock()
		trace.initials++
		retry := trace.initials == 2
		trace.mu.Unlock()
		if retry {
			trace.atRetry <- struct{}{}
		}
	}
	if row.sql == goingSkipSQL(goingRunNodeTaken) {
		trace.mu.Lock()
		trace.fallbacks++
		first := trace.fallbacks == 1
		trace.mu.Unlock()
		if first {
			trace.atFallback <- readGoingSkipSession(ctx, conn, trace.run)
			select {
			case <-trace.resumeTry:
			case <-ctx.Done():
			}
		}
	}
	ctx = trace.gate.TraceQueryStart(ctx, conn, data)
	return context.WithValue(ctx, goingSkipQueryKey{}, row)
}

func (trace *goingSkipTrace) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	row, _ := ctx.Value(goingSkipQueryKey{}).(goingSkipTraceRow)
	row.phase, row.rows, row.err = "end", data.CommandTag.RowsAffected(), data.Err
	trace.add(row)
	trace.gate.TraceQueryEnd(ctx, conn, data)
	if row.sql == goingSkipSQL(goingRunNodeTaken) {
		trace.tried <- row
	}
}

func (trace *goingSkipTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		trace.add(goingSkipTraceRow{sql: goingSkipSQL(query.SQL), phase: "batch", args: slices.Clone(query.Arguments)})
	}
	return ctx
}

func (*goingSkipTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (*goingSkipTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}

type goingSkipResult struct {
	sequence int
	err      error
}

func awaitGoingSkipStage[T any](t *testing.T, what string, stage <-chan T, done chan goingSkipResult) T {
	t.Helper()
	return testwait.Until(t, what, func() (T, bool) {
		select {
		case value := <-stage:
			return value, true
		default:
		}
		select {
		case result := <-done:
			select {
			case value := <-stage:
				done <- result
				return value, true
			default:
				t.Fatalf("going writer returned before %s: %+v", what, result)
			}
		default:
		}
		var empty T
		return empty, false
	})
}

func requireGoingSkipSession(t *testing.T, session goingSkipSession, run string, sweep bool) {
	t.Helper()
	if session.err != nil || session.pid == 0 || session.run != run || session.isolation != "read committed" {
		t.Fatalf("going writer session = %+v, want canonical run %s at READ COMMITTED", session, run)
	}
	if sweep {
		if session.role != "none" || session.person != "" {
			t.Fatalf("maintenance writer = %+v, want the system path with no viewer", session)
		}
	} else if session.role != "dispatch_app" || session.person != "owner@example.com" {
		t.Fatalf("frame writer = %+v, want dispatch_app under the run's author", session)
	}
}

func requireGoingSkipExistingBranch(t *testing.T, trace *goingSkipTrace, run string) {
	t.Helper()
	var initial, requests, nodes int
	for _, row := range trace.snapshot() {
		if row.phase == "batch" || strings.Contains(row.sql, "insert into graph_nodes") ||
			strings.Contains(row.sql, "update graph_nodes") || strings.Contains(row.sql, "dispatch_rule_project_lock_interval") ||
			strings.Contains(row.sql, "rule_project_repair") {
			t.Fatalf("the existing-node branch sent node/interval/repair work before its fallback: %+v", row)
		}
		if row.phase != "end" {
			continue
		}
		switch {
		case row.sql == goingSkipSQL(graphstore.NodeRowLockSQL):
			initial++
			if row.err != nil || row.rows != 0 || !slices.Equal(row.args, []any{graphstore.KindInteraction, run}) {
				t.Fatalf("the first actual LockInteraction did not find N absent: %+v", row)
			}
		case row.sql == goingSkipRequestRead:
			requests++
			if row.err != nil || row.rows != 1 || !slices.Equal(row.args, []any{run}) {
				t.Fatalf("WriteRun did not lock the original request R: %+v", row)
			}
		case strings.Contains(row.sql, "from graph_nodes where kind = $1 and id = $2"):
			nodes++
			if row.err != nil || row.rows != 1 || !slices.Equal(row.args, []any{graphstore.KindInteraction, run}) {
				t.Fatalf("WriteRun's fresh ReadNode did not see C's N: %+v", row)
			}
		}
	}
	if initial != 1 || requests != 1 || nodes != 1 {
		t.Fatalf("before the actual fallback: absent locks=%d request reads=%d existing-node reads=%d; trace=%+v", initial, requests, nodes, trace.snapshot())
	}
}

func goingSkipProbe(t *testing.T, database *store.Store, table, key, mode string, args ...any) string {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	_, err = tx.Exec(t.Context(), `select 1 from `+table+` where `+key+` for `+mode+` nowait`, args...)
	if err != nil && copiedProjectSQLState(err) == "" {
		t.Fatalf("probe %s's %s hold: %v", table, mode, err)
	}
	return copiedProjectSQLState(err)
}

func goingSkipNodeVersion(t *testing.T, database *store.Store, run string) string {
	t.Helper()
	return copiedProjectValue(t, database.Pool, `select xmin::text || ':' || to_jsonb(n)::text from graph_nodes n where kind = 'interaction' and id = $1`, run)
}

func testGoingNodeLookupSkip(t *testing.T, inventory *ruleProjectInventory) {
	if len(inventory.childTriggers("graph_tuples", []string{"from_rule_project"})) == 0 {
		t.Fatal("the head has no actual graph-tuple P4 lookup trigger")
	}
	for _, level := range []pgx.TxIsoLevel{pgx.ReadCommitted, pgx.RepeatableRead} {
		t.Run(string(level), func(t *testing.T) {
			for _, sweep := range []bool{false, true} {
				path := "appendGoingEvent"
				if sweep {
					path = "maintenancePass"
				}
				t.Run(path, func(t *testing.T) {
					for _, head := range []bool{false, true} {
						t.Run(fmt.Sprintf("head=%t", head), func(t *testing.T) {
							driveGoingNodeLookupSkip(t, level, sweep, head)
						})
					}
				})
			}
		})
	}
}

func driveGoingNodeLookupSkip(t *testing.T, level pgx.TxIsoLevel, sweep, head bool) {
	var database *store.Store
	if head {
		database = storetest.Open(t)
	} else {
		database = openRuleProjectBase(t)
	}
	// A project or party would send feature-only interval SQL on the pure-base arm too.
	author := model.Actor{Kind: "user", ID: "owner@example.com"}
	var run string
	if err := database.Pool.QueryRow(t.Context(), `insert into going_requests(author, project, words, created_at, ends_at)
		values ($1::jsonb, '', 'an older build recorded this run',
			case when $2 then now() - make_interval(secs => $3) else now() end,
			now() + make_interval(secs => $4)) returning id::text`,
		`{"kind":"user","id":"owner@example.com"}`, sweep, contracts.GoingRequestTTL.Seconds()+60,
		2*contracts.GoingRequestTTL.Seconds()).Scan(&run); err != nil {
		t.Fatal(err)
	}
	if _, held, err := graphstore.ReadNode[graphstore.InteractionAttributes](t.Context(), database.Pool, graphstore.KindInteraction, run); err != nil || held {
		t.Fatalf("committed R must start without N: held=%t err=%v", held, err)
	}
	if sweep {
		rows, err := database.Pool.Query(t.Context(), goingRunsPastTheHour, contracts.GoingRequestTTL.Seconds(), goingGoneBatch, nil)
		if err != nil {
			t.Fatal(err)
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || !slices.Equal(ids, []string{run}) {
			t.Fatalf("the actual sweep selection = %v (%v), want eligible R %s", ids, err, run)
		}
	}

	trace := newGoingSkipTrace(run)
	releaseRequest := sync.OnceFunc(func() { close(trace.resumeRequest) })
	releaseTry := sync.OnceFunc(func() { close(trace.resumeTry) })
	defer releaseRequest()
	defer releaseTry()
	traced := storetest.TracedStore(t, database, trace)
	requests := storetest.Request(t, traced)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	viewer := personViewer(t, database, author.ID)
	writer := store.WithViewer(ctx, viewer)
	if sweep {
		writer = store.WithSystemWork(ctx)
	}
	done := make(chan goingSkipResult, 1)
	go func() {
		if sweep {
			maintenancePass(writer, requests.Pool, nil)
			done <- goingSkipResult{}
			return
		}
		sequence, err := appendGoingEvent(writer, requests.Pool, run, going.Text("the frame after the race"))
		done <- goingSkipResult{sequence, err}
	}()
	first := awaitGoingSkipStage(t, "the request-row SELECT before it is sent", trace.atRequest, done)
	requireGoingSkipSession(t, first, run, sweep)
	if got := goingSkipProbe(t, database, "going_requests", "id = $1::uuid", "no key update", run); got != "" {
		t.Fatalf("W locked R before its request-row SELECT was sent: %s", got)
	}

	creatorRequests := storetest.Request(t, database)
	creatorCtx := store.WithViewer(t.Context(), viewer)
	creator, err := creatorRequests.Pool.Begin(creatorCtx)
	if err != nil {
		t.Fatal(err)
	}
	defer creator.Rollback(context.Background())
	creatorPID := creator.Conn().PgConn().PID()
	written, err := graphstore.WriteRun(creatorCtx, creator, run)
	if err != nil || !written.Held || written.Nodes == 0 || written.Tuples == 0 {
		t.Fatalf("C's real WriteRun did not materialize N: %+v (%v)", written, err)
	}
	if err := creator.Commit(creatorCtx); err != nil {
		t.Fatal(err)
	}
	node, held, err := graphstore.ReadNode[graphstore.InteractionAttributes](t.Context(), database.Pool, graphstore.KindInteraction, run)
	if err != nil || !held || node.ID != run || node.Kind != graphstore.KindInteraction || node.Project != "" ||
		len(node.Parties) != 0 || node.Visibility != graphstore.VisibilityAuthor || !node.MadeBy.SameCredential(author) ||
		node.Attributes.(graphstore.InteractionAttributes).Source != graphstore.SourceGoingRequests {
		t.Fatalf("C committed a different N: %+v, held=%t err=%v", node, held, err)
	}
	person, held, err := graphstore.ReadNode[graphstore.NoAttributes](t.Context(), database.Pool, graphstore.KindPerson, author.ID)
	if err != nil || !held || person.Project != "" || len(person.Parties) != 0 {
		t.Fatalf("C's author node unexpectedly requires a scoped-node interval: %+v held=%t err=%v", person, held, err)
	}
	createdVersion := goingSkipNodeVersion(t, database, run)
	createdFacts := copiedProjectValue(t, database.Pool, `select count(*)::text from graph_tuples where from_kind='interaction' and from_id=$1`, run)

	holder, err := database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: level})
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if holder.Conn().PgConn().PID() == first.pid || holder.Conn().PgConn().PID() == creatorPID || creatorPID == first.pid {
		t.Fatal("W, C and H must use distinct PostgreSQL backends")
	}
	var holderIsolation string
	if err := holder.QueryRow(t.Context(), `show transaction_isolation`).Scan(&holderIsolation); err != nil || holderIsolation != string(level) {
		t.Fatalf("H's actual isolation = %q (%v), want %s", holderIsolation, err, level)
	}
	batch := &pgx.Batch{}
	holdValue := `{"sequence":987654,"name":"text","data":{"text":"a distinct uncommitted P4 child"}}`
	if err := graphstore.QueueFrameTuple(batch, graphstore.FrameTuple(run, holdValue, node.MadeAt)); err != nil {
		t.Fatal(err)
	}
	results := holder.SendBatch(t.Context(), batch)
	inserted, err := results.Exec()
	if err != nil {
		_ = results.Close()
		t.Fatalf("H's actual graph-tuple child insertion: %v", err)
	}
	if inserted.RowsAffected() != 1 {
		_ = results.Close()
		t.Fatalf("H's actual child insertion wrote %d rows, want one", inserted.RowsAffected())
	}
	if err := results.Close(); err != nil {
		t.Fatal(err)
	}
	if head {
		if got := copiedProjectValue(t, holder, `select from_rule_project from graph_tuples
			where from_kind='interaction' and from_id=$1 and kind='frame' and to_kind='value' and to_id=$2`, run, holdValue); got != "" {
			t.Fatalf("H's actual P4 child copied a project the authored N does not hold: %q", got)
		}
	}
	for _, mode := range []string{"update", "no key update"} {
		want := ""
		if head && (mode == "update" || level == pgx.RepeatableRead) {
			want = "55P03"
		}
		if got := goingSkipProbe(t, database, "graph_nodes", "kind = $1 and id = $2", mode, graphstore.KindInteraction, run); got != want {
			t.Fatalf("H's P4 %s hold at %s: got %s, want %s (head=%t)", mode, level, got, want, head)
		}
	}

	releaseRequest()
	fallback := awaitGoingSkipStage(t, "the actual goingRunNodeTaken send", trace.atFallback, done)
	requireGoingSkipSession(t, fallback, run, sweep)
	if fallback.pid != first.pid {
		t.Fatalf("WriteRun and the fallback changed transaction backends: %+v -> %+v", first, fallback)
	}
	requireGoingSkipExistingBranch(t, trace, run)
	if got := goingSkipNodeVersion(t, database, run); got != createdVersion {
		t.Fatalf("W rewrote N before the fallback: %s -> %s", createdVersion, got)
	}
	if got := goingSkipProbe(t, database, "going_requests", "id = $1::uuid", "no key update", run); got != "55P03" {
		t.Fatalf("the actual WriteRun did not hold R at the fallback: %s", got)
	}
	releaseTry()
	tried := awaitGoingSkipStage(t, "the actual goingRunNodeTaken result", trace.tried, done)
	skipped := head && level == pgx.RepeatableRead
	wantTaken := int64(1)
	if skipped {
		wantTaken = 0
	}
	if tried.err != nil || tried.rows != wantTaken || !slices.Equal(tried.args, []any{graphstore.KindInteraction, run}) {
		t.Fatalf("actual going fallback = %+v, want %d row for N", tried, wantTaken)
	}
	if skipped {
		if err := testwait.Receive(t, "beginGoingFrame/goRunGone rolling back the skipped attempt", trace.gate.RolledBack()); err != nil {
			t.Fatal(err)
		}
		if got := goingSkipProbe(t, database, "going_requests", "id = $1::uuid", "no key update", run); got != "" {
			t.Fatalf("the skipped attempt retained R's lock across rollback: %s", got)
		}
	}
	// The retry's initial blocking node lock may already be waiting for H.
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if skipped && !sweep {
		awaitGoingSkipStage(t, "appendGoingEvent's one retry at its initial node lock", trace.atRetry, done)
	}
	result := testwait.Receive(t, "the going caller after H releases its real P4 hold", done)
	if result.err != nil || (!sweep && result.sequence != 1) {
		t.Fatalf("going caller = %+v", result)
	}
	var initials, fallbacks, rollback, retry int
	for index, row := range trace.snapshot() {
		if row.phase == "end" && row.sql == "rollback" && row.err == nil && rollback == 0 {
			rollback = index + 1
		}
		if row.phase == "start" && row.sql == goingSkipSQL(graphstore.NodeRowLockSQL) {
			initials++
			if initials == 2 {
				retry = index + 1
			}
		}
		if row.phase == "start" && row.sql == goingSkipSQL(goingRunNodeTaken) {
			fallbacks++
		}
	}
	wantInitials := 1
	if skipped && !sweep {
		wantInitials = 2
		if rollback == 0 || rollback >= retry {
			t.Fatalf("appendGoingEvent retried before beginGoingFrame rolled back: rollback=%d retry=%d", rollback, retry)
		}
	}
	if initials != wantInitials || fallbacks != 1 {
		t.Fatalf("initial lock attempts=%d fallback sends=%d, want %d/1", initials, fallbacks, wantInitials)
	}
	if sweep {
		requestsLeft, _ := runRows(t, database, run)
		if skipped {
			if requestsLeft != 1 || goingSkipNodeVersion(t, database, run) != createdVersion {
				t.Fatal("goRunGone did work instead of deferring the held, eligible run")
			}
			if got := copiedProjectValue(t, database.Pool, `select count(*)::text from graph_tuples where from_kind='interaction' and from_id=$1`, run); got != createdFacts {
				t.Fatal("goRunGone appended facts instead of returning zero work")
			}
			maintenancePass(store.WithSystemWork(t.Context()), requests.Pool, nil)
		}
		requestsLeft, eventsLeft := runRows(t, database, run)
		gone, held, err := graphstore.ReadNode[graphstore.InteractionAttributes](t.Context(), database.Pool, graphstore.KindInteraction, run)
		if err != nil || !held || gone.State != graphstore.StateGone || requestsLeft != 0 || eventsLeft != 0 {
			t.Fatalf("the next eligible system sweep did not finish R: node=%+v held=%t rows=%d/%d err=%v", gone, held, requestsLeft, eventsLeft, err)
		}
	} else {
		requireFramesHeldAsValues(t, database, run, 1)
		if got := goingSkipNodeVersion(t, database, run); got != createdVersion {
			t.Fatal("the frame writer changed N instead of using the existing-node branch")
		}
		if _, found, err := refs.Node(store.WithViewer(t.Context(), viewer), creatorRequests.Pool, author, graphstore.KindInteraction, run, true); err != nil || !found {
			t.Fatalf("the real author cannot read the completed run: found=%t err=%v", found, err)
		}
	}
	t.Logf("head=%t H=%s W=%s/%s node=%s fallback_rows=%d initial_attempts=%d system_sweep=%t", head, holderIsolation, fallback.role, fallback.isolation, run, tried.rows, initials, sweep)
}
