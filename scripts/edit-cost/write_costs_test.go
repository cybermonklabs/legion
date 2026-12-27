package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	writeCostsCasesEnv    = "DISPATCH_WRITE_COSTS"
	writeCostsVariantsEnv = "DISPATCH_WRITE_COSTS_VARIANTS"
	writeCostsAnalyzeEnv  = "DISPATCH_WRITE_COSTS_ANALYZE"
	writeCostsStatsEnv    = "DISPATCH_WRITE_COSTS_STATS"
	writeCostsLogEnv      = "DISPATCH_WRITE_COSTS_LOG"
	writeCostsIssueCount  = 1_000
	writeCostsRepeats     = 5
	writeCostsTuples      = 14_000
)

// TestOrdinaryWriteCosts times whole requests through the mounted routes, with every project public. It judges no
// time. It fails where a request fails or a stated precondition does not hold.
//
// DISPATCH_WRITE_COSTS names the cases, with commas between them, or is all. DISPATCH_WRITE_COSTS_VARIANTS names the
// variants (writeCostsVariants) in the same way, and is as-built where it is unset. Each variant of a case has a
// database of its own and makes one request that it does not report before the repeats.
//
// DISPATCH_WRITE_COSTS_ANALYZE is once, the default, or never: whether the edited documents get statistics after they
// are made and before the first edit. DISPATCH_WRITE_COSTS_STATS, where it is set, has the last repeat of each variant
// also write what the server's statistics views counted for it (writeCostsStatistics). DISPATCH_WRITE_COSTS_LOG, where it
// is set, has the server log every statement of that repeat, between two marks (writeCostsLog).
//
// It writes one JSON line for each repeat and one for each variant to the standard output. statements counts what the
// server sent, so also begin, commit and what installs the viewer. statements_ms adds up the times of statements that
// ran beside each other. The row counts include what the server wrote for the request after its answer. followed_ms is
// the time that work outside the request then took to bring the tuples of a session up to date.
//
// The file compiles on trees with and without row security, so it reaches the methods and tables of row security by
// name at run time.
//
//nolint:paralleltest // it times requests in wall-clock time, which tests beside it on the same server would stretch.
func TestOrdinaryWriteCosts(t *testing.T) {
	selected := os.Getenv(writeCostsCasesEnv)
	if selected == "" {
		t.Skipf("set %s to all, or to some of %s, to measure what ordinary writes cost, minutes of wall clock",
			writeCostsCasesEnv, writeCostsNames(writeCostsCases))
	}
	cases := writeCostsSelected(t, writeCostsCasesEnv, selected, writeCostsCases)
	variants := writeCostsVariants[:1]
	if named := os.Getenv(writeCostsVariantsEnv); named != "" {
		variants = writeCostsSelected(t, writeCostsVariantsEnv, named, writeCostsVariants)
	}
	for _, measured := range cases {
		t.Run(measured.name, func(t *testing.T) {
			for _, variant := range variants {
				t.Run(variant.name, func(t *testing.T) { writeCostsMeasure(t, measured, variant) })
			}
		})
	}
}

type writeCostsCase struct {
	name string
	open func(t *testing.T, trace *writeCostsTrace) writeCostsRun
}

func (c writeCostsCase) called() string { return c.name }

var writeCostsCases = []writeCostsCase{
	{name: "session-first-use", open: writeCostsFirstUse},
	{name: "session-first-project", open: writeCostsFirstProject},
	{name: "edit-1000-blocks-809kb", open: writeCostsEdit(1000, 809_000, false)},
	{name: "edit-1000-blocks-1000-issues", open: writeCostsEdit(1000, 809_000, true)},
	{name: "edit-75-blocks-58kb", open: writeCostsEdit(75, 58_000, false)},
	{name: "create-23-blocks", open: writeCostsCreate(23)},
	{name: "create-169-blocks", open: writeCostsCreate(169)},
	{name: "create-1000-blocks", open: writeCostsCreate(1000)},
	{name: "create-1000-blocks-809kb", open: writeCostsCreateBesideIssues(1000, 809_000, false)},
	{name: "create-1000-blocks-1000-issues", open: writeCostsCreateBesideIssues(1000, 809_000, true)},
	{name: "comment", open: writeCostsComment},
	{name: "comment-with-three-links", open: writeCostsLinkingComment},
	{name: "message", open: writeCostsMessage},
}

// A writeCostsVariant is a case with each trigger off for which triggers, a condition on pg_trigger t and pg_class c,
// holds. The conditions name what a tree may not have.
type writeCostsVariant struct{ name, triggers string }

func (v writeCostsVariant) called() string { return v.name }

var writeCostsVariants = []writeCostsVariant{
	{name: "as-built"},
	{name: "without-row-security", triggers: `starts_with(t.tgname::text, 'zz_row_security_')`},
	{name: "without-graph-row-security",
		triggers: `starts_with(t.tgname::text, 'zz_row_security_') and c.relname in ('graph_nodes', 'graph_tuples')`},
	{name: "without-mark-source", triggers: `t.tgfoid = to_regproc('public.comment_list_mark_source_capture')::oid`},
}

func writeCostsNames[T interface{ called() string }](all []T) string {
	names := make([]string, len(all))
	for index, one := range all {
		names[index] = one.called()
	}
	return strings.Join(names, ", ")
}

func writeCostsSelected[T interface{ called() string }](t *testing.T, variable, list string, all []T) []T {
	t.Helper()
	if list == "all" {
		return all
	}
	var selected []T
	for name := range strings.SplitSeq(list, ",") {
		index := slices.IndexFunc(all, func(one T) bool { return one.called() == name })
		if index < 0 {
			t.Fatalf("%s names %q, want all or some of %s", variable, name, writeCostsNames(all))
		}
		selected = append(selected, all[index])
	}
	return selected
}

// A writeCostsRun is a case on its database, with everything written that its requests need. Run 0 is the one that is
// not reported.
type writeCostsRun struct {
	handler  http.Handler
	database *store.Store
	status   int
	// ready, where a case has one, writes or checks what must hold just before the request of run.
	ready   func(t *testing.T, run int)
	request func(t *testing.T, run int) *http.Request
	// missing, where a case has one, says what the request of run left unwritten though it answered status.
	missing func(t *testing.T, run int, response *httptest.ResponseRecorder) string
}

type writeCostsRecord struct {
	Case              string  `json:"case"`
	Variant           string  `json:"variant"`
	Analyze           string  `json:"analyze"`
	Login             string  `json:"login"`
	Superuser         bool    `json:"superuser"`
	Autovacuum        string  `json:"autovacuum"`
	TriggersOff       int     `json:"triggers_off"`
	Repeat            int     `json:"repeat"`
	Status            int     `json:"status"`
	ElapsedMS         float64 `json:"elapsed_ms"`
	Statements        int     `json:"statements"`
	StatementsMS      float64 `json:"statements_ms"`
	FollowedMS        float64 `json:"followed_ms"`
	NodeRows          int64   `json:"graph_nodes"`
	TupleRows         int64   `json:"graph_tuples"`
	BlockTextRows     int64   `json:"document_block_texts"`
	EventRows         int64   `json:"events"`
	KeyFills          string  `json:"key_fills"`
	ServerVersion     string  `json:"server_version"`
	Fsync             string  `json:"fsync"`
	SynchronousCommit string  `json:"synchronous_commit"`
}

func writeCostsMeasure(t *testing.T, measured writeCostsCase, variant writeCostsVariant) {
	if variant.triggers != "" && len(writeCostsTriggers(t, storetest.Open(t).Pool, variant.triggers)) == 0 {
		writeCostsPrint(t, map[string]any{"case": measured.name, "variant": variant.name,
			"not_measured": "this tree has none of the variant's triggers"})
		return
	}
	trace := &writeCostsTrace{}
	run := measured.open(t, trace)
	record := writeCostsRecord{Case: measured.name, Variant: variant.name, Analyze: writeCostsAnalyze(t), KeyFills: "none on this tree"}
	if writeCostsHasTable(t, run.database, "key_fills") {
		record.KeyFills = "done"
	}
	if err := run.database.Pool.QueryRow(t.Context(), `select current_setting('server_version'), current_setting('fsync'),
		current_setting('synchronous_commit'), current_setting('autovacuum'), current_user::text,
		(select rolsuper from pg_roles where rolname = current_user)`).Scan(&record.ServerVersion, &record.Fsync,
		&record.SynchronousCommit, &record.Autovacuum, &record.Login, &record.Superuser); err != nil {
		t.Fatalf("read the server's settings: %v", err)
	}
	if variant.triggers != "" {
		if err := pgx.BeginFunc(t.Context(), run.database.Pool, func(tx pgx.Tx) error {
			triggers := writeCostsTriggers(t, tx, variant.triggers)
			record.TriggersOff = len(triggers)
			return writeCostsSwitchOff(t.Context(), tx, triggers)
		}); err != nil {
			t.Fatalf("switch the triggers of %s off: %v", variant.name, err)
		}
	}
	var took []time.Duration
	failed := 0
	for index := range writeCostsRepeats + 1 {
		if run.ready != nil {
			run.ready(t, index)
		}
		writeCostsRequireFilled(t, run.database)
		awaitQuietDatabase(t, run.database, false)
		before := writeCostsRows(t, run.database)
		counted := index == writeCostsRepeats && os.Getenv(writeCostsStatsEnv) != ""
		var statistics map[string][]writeCostsCount
		if counted {
			statistics = writeCostsStatistics(t, run.database)
		}
		logged := index == writeCostsRepeats && os.Getenv(writeCostsLogEnv) != ""
		if logged {
			writeCostsLog(t, run.database, true, measured.name+" "+variant.name)
		}
		request, response := run.request(t, index), httptest.NewRecorder()
		trace.start()
		began := time.Now()
		run.handler.ServeHTTP(response, request)
		elapsed := time.Since(began)
		statements, spent := trace.stop()
		if logged {
			writeCostsLog(t, run.database, false, measured.name+" "+variant.name)
		}
		awaitQuietDatabase(t, run.database, false)
		if counted {
			writeCostsPrintStatistics(t, measured.name, variant.name, statistics, writeCostsStatistics(t, run.database))
		}
		after := writeCostsRows(t, run.database)
		var fault string
		if response.Code != run.status {
			fault = fmt.Sprintf("answered %d %.500s, want %d", response.Code, response.Body.String(), run.status)
		} else if run.missing != nil {
			fault = run.missing(t, index, response)
		}
		followed := writeCostsFollow(t, run.database)
		if fault != "" {
			t.Errorf("%s, %s, run %d after %s: the request %s", measured.name, variant.name, index, elapsed, fault)
		}
		if index == 0 {
			continue
		}
		record.Repeat, record.Status = index, response.Code
		record.ElapsedMS, record.FollowedMS = readMilliseconds(elapsed), readMilliseconds(followed)
		record.Statements, record.StatementsMS = statements, readMilliseconds(spent)
		for _, line := range writeCostsSlow {
			t.Log(line)
		}
		writeCostsSlow = nil
		record.NodeRows, record.TupleRows = after[0]-before[0], after[1]-before[1]
		record.BlockTextRows, record.EventRows = after[2]-before[2], after[3]-before[3]
		writeCostsPrint(t, record)
		if fault != "" {
			failed++
			continue
		}
		took = append(took, elapsed)
	}
	summary := map[string]any{"case": measured.name, "variant": variant.name, "analyze": record.Analyze, "triggers_off": record.TriggersOff,
		"repeats": writeCostsRepeats, "failed": failed}
	if len(took) != 0 {
		slices.Sort(took)
		summary["min_ms"], summary["max_ms"] = readMilliseconds(took[0]), readMilliseconds(took[len(took)-1])
		summary["median_ms"] = readMilliseconds((took[(len(took)-1)/2] + took[len(took)/2]) / 2)
	}
	writeCostsPrint(t, summary)
}

func writeCostsAnalyze(t *testing.T) string {
	t.Helper()
	switch mode := cmp.Or(os.Getenv(writeCostsAnalyzeEnv), "once"); mode {
	case "once", "never":
		return mode
	default:
		t.Fatalf("%s is %q, want once or never", writeCostsAnalyzeEnv, mode)
		return ""
	}
}

// writeCostsLog switches the server's log of every statement and its time on or off, and marks the place in that log. The
// login needs the right to alter the two settings and to reload them.
func writeCostsLog(t *testing.T, database *store.Store, on bool, edit string) {
	t.Helper()
	run := func(statement string) {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if !on {
		run(`select 'write costs: the logged write ends'`)
		run(`alter system reset log_min_duration_statement`)
		run(`select pg_reload_conf()`)
		return
	}
	run(`alter system set log_parameter_max_length = 0`)
	run(`alter system set log_min_duration_statement = 0`)
	run(`select pg_reload_conf()`)
	time.Sleep(2 * time.Second)
	run(`select 'write costs: the logged write begins: ` + edit + `'`)
}

// A writeCostsCount is one row of a statistics view: what it counts, and its counters.
type writeCostsCount struct {
	Name     string             `json:"name"`
	Counters map[string]float64 `json:"counters"`
}

var writeCostsViews = map[string]string{
	"functions": `select funcname::text, jsonb_build_object('calls', calls, 'total_ms', total_time, 'self_ms', self_time)
		from pg_stat_user_functions where schemaname = 'public'`,
	"tables": `select relname::text, jsonb_build_object('inserted', n_tup_ins, 'updated', n_tup_upd, 'hot_updated', n_tup_hot_upd,
		'deleted', n_tup_del, 'seq_scans', seq_scan, 'seq_rows', seq_tup_read, 'index_scans', coalesce(idx_scan, 0)) from pg_stat_user_tables where schemaname = 'public'`,
	"statements": `select s.queryid::text || ' ' || s.toplevel::text || ' ' || left(regexp_replace(s.query, '\s+', ' ', 'g'), 400),
		jsonb_build_object('calls', sum(s.calls), 'total_ms', sum(s.total_exec_time), 'rows', sum(s.rows), 'buffers', sum(s.shared_blks_hit + s.shared_blks_read))
		from stats.pg_stat_statements s where s.dbid = (select oid from pg_database where datname = current_database()) and s.query not like '%pg_stat%'
		group by 1`,
}

// writeCostsStatistics reads the server's counters. A backend holds its own back for up to 10 seconds after a commit.
func writeCostsStatistics(t *testing.T, database *store.Store) map[string][]writeCostsCount {
	t.Helper()
	time.Sleep(11 * time.Second)
	read := map[string][]writeCostsCount{}
	for view, query := range writeCostsViews {
		rows, err := database.Pool.Query(t.Context(), query)
		if err != nil {
			t.Fatalf("read the server's counters of %s: %v", view, err)
		}
		read[view], err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (writeCostsCount, error) {
			var count writeCostsCount
			err := row.Scan(&count.Name, &count.Counters)
			return count, err
		})
		if err != nil {
			t.Fatalf("read the server's counters of %s: %v", view, err)
		}
	}
	return read
}

func writeCostsPrintStatistics(t *testing.T, name, variant string, before, after map[string][]writeCostsCount) {
	t.Helper()
	for view, counts := range after {
		held := map[string]map[string]float64{}
		for _, count := range before[view] {
			held[count.Name] = count.Counters
		}
		var moved []writeCostsCount
		for _, count := range counts {
			changed := false
			for counter, value := range count.Counters {
				count.Counters[counter] = value - held[count.Name][counter]
				changed = changed || count.Counters[counter] != 0
			}
			if changed {
				moved = append(moved, count)
			}
		}
		slices.SortFunc(moved, func(a, b writeCostsCount) int {
			return cmp.Or(cmp.Compare(b.Counters["total_ms"], a.Counters["total_ms"]), cmp.Compare(a.Name, b.Name))
		})
		writeCostsPrint(t, map[string]any{"case": name, "variant": variant, "view": view, "counts": moved})
	}
}

func writeCostsPrint(t *testing.T, line any) {
	t.Helper()
	encoded, err := json.Marshal(line)
	if err != nil {
		t.Fatalf("encode a measurement: %v", err)
	}
	fmt.Printf("%s\n", encoded)
}

type writeCostsTrace struct {
	mu         sync.Mutex
	counting   bool
	statements int
	spent      time.Duration
}

type writeCostsBegan struct{}

type writeCostsSentSQL struct{}

var writeCostsSlow []string

func (c *writeCostsTrace) start() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.counting, c.statements, c.spent = true, 0, 0
	writeCostsSlow = nil
}

func (c *writeCostsTrace) stop() (statements int, spent time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.counting = false
	return c.statements, c.spent
}

func (c *writeCostsTrace) sent(ctx context.Context, statements int) context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.counting {
		return ctx
	}
	c.statements += statements
	return context.WithValue(ctx, writeCostsBegan{}, time.Now())
}

func (c *writeCostsTrace) answered(ctx context.Context, conn *pgx.Conn) {
	began, sent := ctx.Value(writeCostsBegan{}).(time.Time)
	c.mu.Lock()
	defer c.mu.Unlock()
	if sent && c.counting {
		if text, ok := ctx.Value(writeCostsSentSQL{}).(string); ok {
			writeCostsNoteSlow(conn, time.Since(began), text)
		}
		c.spent += time.Since(began)
	}
}

func writeCostsNoteSlow(conn *pgx.Conn, took time.Duration, text string) {
	if took <= 5*time.Millisecond {
		return
	}
	role := cmp.Or(conn.Config().RuntimeParams["role"], "owner")
	writeCostsSlow = append(writeCostsSlow, fmt.Sprintf("SLOW %8.1f ms  %s  %s", readMilliseconds(took), role, text))
}

func (c *writeCostsTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(c.sent(ctx, 1), writeCostsSentSQL{}, writeCostsShort(data.SQL))
}

func (c *writeCostsTrace) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) {
	c.answered(ctx, conn)
}

func (c *writeCostsTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	text := fmt.Sprintf("batch of %d: ", data.Batch.Len())
	if data.Batch.Len() > 0 {
		text += writeCostsShort(data.Batch.QueuedQueries[0].SQL)
	}
	return context.WithValue(c.sent(ctx, data.Batch.Len()), writeCostsSentSQL{}, text)
}

// TraceBatchQuery names a slow statement of a batch, whose own line names only the first one.
func (c *writeCostsTrace) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	took := time.Since(data.ReadStartTime)
	_, sent := ctx.Value(writeCostsBegan{}).(time.Time)
	c.mu.Lock()
	defer c.mu.Unlock()
	if sent && c.counting {
		writeCostsNoteSlow(conn, took, "in a batch: "+writeCostsShort(data.SQL))
	}
}

func (c *writeCostsTrace) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceBatchEndData) {
	c.answered(ctx, conn)
}

func writeCostsRows(t *testing.T, database *store.Store) [4]int64 {
	t.Helper()
	var rows [4]int64
	if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from graph_nodes), (select count(*) from graph_tuples),
		(select count(*) from document_block_texts), (select count(*) from events)`).Scan(&rows[0], &rows[1], &rows[2], &rows[3]); err != nil {
		t.Fatalf("count the rows of the measured tables: %v", err)
	}
	return rows
}

func writeCostsHasTable(t *testing.T, database *store.Store, name string) bool {
	t.Helper()
	return countRows(t, database, `select count(*) from pg_class where oid = to_regclass('public.' || $1::text)`, name) == 1
}

type writeCostsTrigger struct{ table, name, mode string }

func writeCostsTriggers(t *testing.T, q store.Queryer, condition string) []writeCostsTrigger {
	t.Helper()
	rows, err := q.Query(t.Context(), `
		select format('public.%I', c.relname), quote_ident(t.tgname), t.tgenabled::text
		from pg_trigger t join pg_class c on c.oid = t.tgrelid
		where c.relnamespace = 'public'::regnamespace and not t.tgisinternal and t.tgparentid = 0 and t.tgenabled <> 'D'
			and (`+condition+`)
		order by c.relname, t.tgname`)
	if err != nil {
		t.Fatalf("list the triggers where %s: %v", condition, err)
	}
	triggers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (writeCostsTrigger, error) {
		var trigger writeCostsTrigger
		err := row.Scan(&trigger.table, &trigger.name, &trigger.mode)
		return trigger, err
	})
	if err != nil {
		t.Fatalf("list the triggers where %s: %v", condition, err)
	}
	return triggers
}

func writeCostsSwitchOff(ctx context.Context, tx pgx.Tx, triggers []writeCostsTrigger) error {
	for _, trigger := range triggers {
		if _, err := tx.Exec(ctx, `alter table `+trigger.table+` disable trigger `+trigger.name); err != nil {
			return fmt.Errorf("switch %s of %s off: %w", trigger.name, trigger.table, err)
		}
	}
	return nil
}

func writeCostsSwitchOn(ctx context.Context, tx pgx.Tx, triggers []writeCostsTrigger) error {
	for _, trigger := range triggers {
		enable := map[string]string{"O": "enable", "A": "enable always", "R": "enable replica"}[trigger.mode]
		if _, err := tx.Exec(ctx, `alter table `+trigger.table+` `+enable+` trigger `+trigger.name); err != nil {
			return fmt.Errorf("switch %s of %s on: %w", trigger.name, trigger.table, err)
		}
	}
	return nil
}

type writeCostsKeyFiller interface {
	FillKeys(ctx context.Context, log *slog.Logger) error
	KeyFillsDone(ctx context.Context) (bool, error)
}

func writeCostsFiller(t *testing.T, database *store.Store) (filler writeCostsKeyFiller, fills bool) {
	t.Helper()
	if !writeCostsHasTable(t, database, "key_fills") {
		return nil, false
	}
	filler, fills = any(database).(writeCostsKeyFiller)
	if !fills {
		t.Fatal("this tree has key_fills, but its Store does not have FillKeys and KeyFillsDone as writeCostsKeyFiller states them")
	}
	return filler, true
}

func writeCostsFill(t *testing.T, database *store.Store) {
	t.Helper()
	if filler, fills := writeCostsFiller(t, database); fills {
		if err := filler.FillKeys(testwait.Context(t), testServerLogger(t)); err != nil {
			t.Fatalf("fill the stored keys: %v", err)
		}
	}
}

func writeCostsRequireFilled(t *testing.T, database *store.Store) {
	t.Helper()
	if filler, fills := writeCostsFiller(t, database); fills {
		if done, err := filler.KeyFillsDone(t.Context()); err != nil || !done {
			t.Fatalf("before the clock starts the key fills are done: %t (%v), want true", done, err)
		}
	}
}

type writeCostsTupleDrainer interface {
	DrainSessionTuplesInBackground(ctx context.Context, log *slog.Logger, c clock.Clock, wait func(time.Duration, int64) time.Duration) error
}

func writeCostsFollow(t *testing.T, database *store.Store) time.Duration {
	t.Helper()
	const marks = `select count(*) from session_tuple_marks`
	if !writeCostsHasTable(t, database, "session_tuple_marks") || countRows(t, database, marks) == 0 {
		return 0
	}
	drainer, drains := any(database).(writeCostsTupleDrainer)
	if !drains {
		t.Fatal("this tree has session_tuple_marks, but its Store does not have DrainSessionTuplesInBackground as writeCostsTupleDrainer states it")
	}
	began := time.Now()
	atOnce := func(time.Duration, int64) time.Duration { return 0 }
	if err := drainer.DrainSessionTuplesInBackground(testwait.Context(t), testServerLogger(t), clock.Real(), atOnce); err != nil {
		t.Fatalf("bring the tuples of the marked sessions up to date: %v", err)
	}
	took := time.Since(began)
	if left := countRows(t, database, marks); left != 0 {
		t.Fatalf("%d sessions still have a mark after their tuples were brought up to date", left)
	}
	return took
}

func writeCostsSession(run int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", run) }

// writeCostsNamedSessions holds one session for each run, which nothing used yet and 14,000 tuples name. The product
// writes the first tuple of each session and the node of its source. The others are copies of those rows, with the
// triggers off, so they hold the stored keys that this tree gives them. Each source has one tuple to each session,
// and a copied source is a node without a comment.
func writeCostsNamedSessions(t *testing.T) storetest.Filled {
	t.Helper()
	return storetest.Filled{
		Key: "api sessions that nothing used and 14,000 tuples each name (writeCostsNamedSessions)",
		Fill: func(ctx context.Context, database *store.Store) error {
			writeCostsFill(t, database)
			handler, _, _, stop := newStoppableTestServer(t, testServerOptions{store: database})
			defer stop()
			issue := createInteractionIssue(t, handler, brokerTestProject, "An issue that the sessions write on", "A spec.\n")
			comment := writeCostsPost(t, handler, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "A comment."})
			stop()
			sessions := make([]string, writeCostsRepeats+1)
			for run := range sessions {
				sessions[run] = writeCostsSession(run)
			}
			if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
					for _, session := range sessions {
						if err := graphstore.QueueAuthored(b, graphstore.KindComment, comment,
							model.Actor{Kind: "session", ID: session}, time.Now(), graphstore.NoEvent); err != nil {
							return err
						}
					}
					return nil
				})
			}); err != nil {
				return fmt.Errorf("write the first tuple of each session: %w", err)
			}
			nodeColumns, nodeValues := writeCostsColumns(t, database, "graph_nodes")
			tupleColumns, tupleValues := writeCostsColumns(t, database, "graph_tuples")
			const source = `jsonb_build_object($2::text, md5('write-costs-source-' || n)::uuid::text)`
			if err := storetest.WithoutStatementTimeout(ctx, database.Pool, func(tx pgx.Tx) error {
				triggers := writeCostsTriggers(t, tx, `c.relname in ('graph_nodes', 'graph_tuples')`)
				if err := writeCostsSwitchOff(ctx, tx, triggers); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `insert into graph_nodes (`+nodeColumns+`) select `+nodeValues+`
					from graph_nodes origin cross join generate_series(2, $1::int) n cross join lateral jsonb_populate_record(origin, `+source+`) copied
					where origin.kind = 'comment' and origin.id = $3`, writeCostsTuples, "id", comment); err != nil {
					return fmt.Errorf("copy the node of the first source: %w", err)
				}
				if _, err := tx.Exec(ctx, `insert into graph_tuples (`+tupleColumns+`) select `+tupleValues+`
					from graph_tuples origin cross join generate_series(2, $1::int) n cross join lateral jsonb_populate_record(origin, `+source+`) copied
					where origin.from_kind = 'comment' and origin.from_id = $3 and origin.to_kind = 'session' and origin.to_id = any($4::text[])`,
					writeCostsTuples, "from_id", comment, sessions); err != nil {
					return fmt.Errorf("copy the first tuple of each session: %w", err)
				}
				return writeCostsSwitchOn(ctx, tx, triggers)
			}); err != nil {
				return err
			}
			for _, table := range []string{"graph_nodes", "graph_tuples"} {
				seedExec(t, database, "the statistics of "+table, `analyze public.`+table)
			}
			return nil
		},
	}
}

// writeCostsColumns lists the columns of table that a copy of a row sets, and their values in the row copied.
func writeCostsColumns(t *testing.T, database *store.Store, table string) (columns, values string) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `
		select string_agg(quote_ident(attname), ', ' order by attnum), string_agg('copied.' || quote_ident(attname), ', ' order by attnum)
		from pg_attribute
		where attrelid = to_regclass('public.' || $1::text) and attnum > 0 and not attisdropped and attgenerated = '' and attname <> 'seq'`,
		table).Scan(&columns, &values); err != nil {
		t.Fatalf("list the columns of %s: %v", table, err)
	}
	return columns, values
}

type writeCostsSessions struct {
	*brokerTokenRig
	caller *brokerCaller
	// records is whether this tree has agent_sessions, which records a session's use and its project. A tree without
	// it ties the session to its person in session_owners, and stores no project of a session.
	records bool
}

func newWriteCostsSessions(t *testing.T, trace *writeCostsTrace) *writeCostsSessions {
	t.Helper()
	rig := newBrokerTokenRigOn(t, testServerOptions{
		store: storetest.OpenFilled(t, writeCostsNamedSessions(t)), tracer: trace, settle: time.Hour,
	})
	sessions := &writeCostsSessions{brokerTokenRig: rig, caller: newBrokerCaller(t), records: writeCostsHasTable(t, rig.database, "agent_sessions")}
	for run := range writeCostsRepeats + 1 {
		unplaced, placed := personScopedTokenAnswer(sessions.caller.jkt), liveNamedToken(sessions.caller.jkt)
		unplaced.Session, placed.Session = writeCostsSession(run), writeCostsSession(run)
		rig.broker.Says("unplaced-"+unplaced.Session, unplaced)
		rig.broker.Says("placed-"+placed.Session, placed)
	}
	return sessions
}

// present authenticates the session of run with a broker's token, which is the request that records its use. An
// unplaced token acts for its person and is held to no project, and a placed one is held to one project.
func (s *writeCostsSessions) present(t *testing.T, token string, run int) *http.Request {
	t.Helper()
	return s.caller.presenting(t, http.MethodGet, "/api/v1/whoami", token+"-"+writeCostsSession(run), nil)
}

func (s *writeCostsSessions) used(t *testing.T, run int) int64 {
	t.Helper()
	if !s.records {
		return countRows(t, s.database, `select count(*) from session_owners where session_id = $1`, writeCostsSession(run))
	}
	return countRows(t, s.database, `select count(*) from agent_sessions where id = $1`, writeCostsSession(run))
}

func (s *writeCostsSessions) placed(t *testing.T, run int) int64 {
	t.Helper()
	if !s.records {
		return 0
	}
	return countRows(t, s.database, `select count(*) from agent_sessions where id = $1 and project_key is not null`, writeCostsSession(run))
}

func (s *writeCostsSessions) requireUnmeasured(t *testing.T, run int, used int64) {
	t.Helper()
	tuples := countRows(t, s.database, `select count(*) from graph_tuples where to_kind = 'session' and to_id = $1`, writeCostsSession(run))
	if got, placed := s.used(t, run), s.placed(t, run); tuples != writeCostsTuples || got != used || placed != 0 {
		t.Fatalf("before run %d the session has %d tuples, %d records of its use and %d of its project, want %d, %d and 0",
			run, tuples, got, placed, writeCostsTuples, used)
	}
}

func writeCostsFirstUse(t *testing.T, trace *writeCostsTrace) writeCostsRun {
	sessions := newWriteCostsSessions(t, trace)
	return writeCostsRun{
		handler: sessions.handler, database: sessions.database, status: http.StatusOK,
		ready:   func(t *testing.T, run int) { sessions.requireUnmeasured(t, run, 0) },
		request: func(t *testing.T, run int) *http.Request { return sessions.present(t, "unplaced", run) },
		missing: func(t *testing.T, run int, _ *httptest.ResponseRecorder) string {
			if used := sessions.used(t, run); used != 1 {
				return fmt.Sprintf("left %d records of the session's use, want 1", used)
			}
			return ""
		},
	}
}

// writeCostsFirstProject gives a project to a session that was used without one. Where the tree does not store a
// session's project, it times the same request, which then stores nothing for the session.
func writeCostsFirstProject(t *testing.T, trace *writeCostsTrace) writeCostsRun {
	sessions := newWriteCostsSessions(t, trace)
	for run := range writeCostsRepeats + 1 {
		if used := sessions.serve(sessions.present(t, "unplaced", run)); used.Code != http.StatusOK {
			t.Fatalf("use the session of run %d: %d %s", run, used.Code, used.Body.String())
		}
	}
	writeCostsFollow(t, sessions.database)
	return writeCostsRun{
		handler: sessions.handler, database: sessions.database, status: http.StatusOK,
		ready:   func(t *testing.T, run int) { sessions.requireUnmeasured(t, run, 1) },
		request: func(t *testing.T, run int) *http.Request { return sessions.present(t, "placed", run) },
		missing: func(t *testing.T, run int, _ *httptest.ResponseRecorder) string {
			if placed := sessions.placed(t, run); sessions.records && placed != 1 {
				return fmt.Sprintf("left %d records of the session's project, want 1", placed)
			}
			return ""
		},
	}
}

const writeCostsProject = "COSTS"

// newWriteCostsServer serves an empty database whose key fills are done. Its documents settle after the test, so no
// settlement runs beside a request.
func newWriteCostsServer(t *testing.T, trace *writeCostsTrace) (http.Handler, *store.Store) {
	t.Helper()
	database := storetest.Open(t)
	writeCostsFill(t, database)
	handler, traced, _ := newTestServer(t, testServerOptions{store: database, tracer: trace, settle: time.Hour})
	writeCostsPost(t, handler, "/api/v1/projects", map[string]any{"key": writeCostsProject, "name": "Write costs"})
	return handler, traced
}

// writeCostsPost creates what target creates and answers its key, or its id where it has no key.
func writeCostsPost(t *testing.T, handler http.Handler, target string, body map[string]any) string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, target, body, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("POST %s before the clock starts: %d %.500s", target, response.Code, response.Body.String())
	}
	created := decodeBody[struct {
		Key string `json:"key"`
		ID  string `json:"id"`
	}](t, response)
	return cmp.Or(created.Key, created.ID)
}

func writeCostsIssues(t *testing.T, handler http.Handler, title string) []string {
	t.Helper()
	issues := make([]string, writeCostsRepeats+1)
	for run := range issues {
		issues[run] = writeCostsPost(t, handler, "/api/v1/issues", map[string]any{
			"project": writeCostsProject, "title": fmt.Sprintf("%s %d", title, run), "spec": "A spec.\n", "force": true,
		})
	}
	return issues
}

// writeCostsText is a document of paragraphs that each cite an issue, one sentence each, or filled up to size bytes in
// all where size is not 0.
func writeCostsText(cited func(paragraph int) string, paragraphs, size int) string {
	filler := strings.Repeat("a save writes each block that its author changed and ", 20)
	var text strings.Builder
	for paragraph := range paragraphs {
		line := fmt.Sprintf("Paragraph %d cites dispatch://%s and creates a graph block.", paragraph, cited(paragraph))
		if room := size/paragraphs - len(line) - len(" \n\n"); room > 0 {
			line += " " + filler[:room]
		}
		text.WriteString(line + "\n\n")
	}
	return text.String()
}

func writeCostsBlockTexts(t *testing.T, database *store.Store, artifact string) int64 {
	t.Helper()
	return countRows(t, database, `select count(*) from document_block_texts where artifact_id = $1`, artifact)
}

func writeCostsDocumentName(run int) string { return fmt.Sprintf("measured-%d.md", run) }

// writeCostsLinkedIssues is a project of 1,000 issues, so each edit runs beside as many on every tree.
func writeCostsLinkedIssues(t *testing.T) storetest.Filled {
	t.Helper()
	return storetest.Filled{
		Key: "api a project of 1,000 issues (writeCostsLinkedIssues)",
		Fill: func(_ context.Context, database *store.Store) error {
			writeCostsFill(t, database)
			handler, _, _, stop := newStoppableTestServer(t, testServerOptions{store: database, settle: time.Hour})
			defer stop()
			writeCostsPost(t, handler, "/api/v1/projects", map[string]any{"key": writeCostsProject, "name": "Write costs"})
			for number := 1; number <= writeCostsIssueCount; number++ {
				if key := writeCostsPost(t, handler, "/api/v1/issues", map[string]any{
					"project": writeCostsProject, "title": fmt.Sprintf("Linked %d", number), "force": true,
				}); key != writeCostsLinkedIssue(number) {
					return fmt.Errorf("issue %d has the key %s, want %s", number, key, writeCostsLinkedIssue(number))
				}
			}
			return nil
		},
	}
}

func writeCostsLinkedIssue(number int) string { return fmt.Sprintf("%s-%d", writeCostsProject, number) }

// writeCostsCited is the issue that each paragraph cites: issue, or one of the linked issues each.
func writeCostsCited(issue string, linksMany bool) func(paragraph int) string {
	return func(paragraph int) string {
		if linksMany {
			return writeCostsLinkedIssue(paragraph%writeCostsIssueCount + 1)
		}
		return issue
	}
}

// writeCostsDocuments holds a document for each run. Its paragraphs cite the document's own issue, or one of the
// linked issues each.
func writeCostsDocuments(t *testing.T, paragraphs, size int, linksMany bool) storetest.Filled {
	t.Helper()
	analyze, base := writeCostsAnalyze(t), writeCostsLinkedIssues(t)
	return storetest.Filled{
		Key:  fmt.Sprintf("api documents of %d paragraphs and %d bytes, many issues %t, analyze %s (writeCostsDocuments)", paragraphs, size, linksMany, analyze),
		From: &base,
		Fill: func(_ context.Context, database *store.Store) error {
			handler, _, _, stop := newStoppableTestServer(t, testServerOptions{store: database, settle: time.Hour})
			defer stop()
			for run, issue := range writeCostsIssues(t, handler, "Edited") {
				document := createIssueDocument(t, handler, issue, writeCostsDocumentName(run), writeCostsText(writeCostsCited(issue, linksMany), paragraphs, size))
				if texts := writeCostsBlockTexts(t, database, document.ID); texts != int64(paragraphs) {
					return fmt.Errorf("the document of run %d has %d block texts, want %d", run, texts, paragraphs)
				}
			}
			if analyze == "once" {
				seedExec(t, database, "the statistics of every table", `analyze`)
			}
			return nil
		},
	}
}

// writeCostsEdit changes the middle paragraph of a document. An edit of its first paragraph runs just before, so each
// measured request finds the document loaded, as it is while somebody works on it.
func writeCostsEdit(paragraphs, size int, linksMany bool) func(*testing.T, *writeCostsTrace) writeCostsRun {
	return func(t *testing.T, trace *writeCostsTrace) writeCostsRun {
		handler, database, _ := newTestServer(t, testServerOptions{
			store: storetest.OpenFilled(t, writeCostsDocuments(t, paragraphs, size, linksMany)), tracer: trace, settle: time.Hour,
		})
		documents := make([]string, writeCostsRepeats+1)
		for run := range documents {
			if err := database.Pool.QueryRow(t.Context(), `select id::text from artifacts where name = $1`,
				writeCostsDocumentName(run)).Scan(&documents[run]); err != nil {
				t.Fatalf("find the document of run %d: %v", run, err)
			}
		}
		edit := func(t *testing.T, run, paragraph int) *http.Request {
			return newDispatchRequest(t, http.MethodPost, "/api/v1/artifacts/"+documents[run]+"/edits", map[string]any{
				"ops": []map[string]any{{"op": "replace",
					"find": fmt.Sprintf("Paragraph %d cites", paragraph), "with": fmt.Sprintf("Paragraph %d now cites", paragraph)}},
			}, "alice")
		}
		unwritten := func(t *testing.T, _ int, response *httptest.ResponseRecorder) string {
			if edited := decodeBody[editArtifactResponse](t, response); edited.Applied != 1 || !edited.Changed || edited.Version == nil {
				return fmt.Sprintf("applied %d edits, changed the document: %t, and wrote a version: %t, want 1, true and true",
					edited.Applied, edited.Changed, edited.Version != nil)
			}
			return ""
		}
		return writeCostsRun{
			handler: handler, database: database, status: http.StatusOK,
			ready: func(t *testing.T, run int) {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, edit(t, run, 0))
				if response.Code != http.StatusOK {
					t.Fatalf("load the document of run %d with an edit: %d %.500s", run, response.Code, response.Body.String())
				}
				if fault := unwritten(t, run, response); fault != "" {
					t.Fatalf("the edit that loads the document of run %d %s", run, fault)
				}
			},
			request: func(t *testing.T, run int) *http.Request { return edit(t, run, paragraphs/2) },
			missing: unwritten,
		}
	}
}

func writeCostsCreate(paragraphs int) func(*testing.T, *writeCostsTrace) writeCostsRun {
	return func(t *testing.T, trace *writeCostsTrace) writeCostsRun {
		handler, database := newWriteCostsServer(t, trace)
		issues := writeCostsIssues(t, handler, "Written")
		if writeCostsAnalyze(t) == "once" {
			seedExec(t, database, "the statistics of every table", `analyze`)
		}
		return writeCostsCreating(handler, database, issues, paragraphs, 0, false)
	}
}

// writeCostsCreateBesideIssues creates the document that writeCostsEdit edits, in the same project of 1,000 issues.
func writeCostsCreateBesideIssues(paragraphs, size int, linksMany bool) func(*testing.T, *writeCostsTrace) writeCostsRun {
	return func(t *testing.T, trace *writeCostsTrace) writeCostsRun {
		database := storetest.OpenFilled(t, writeCostsLinkedIssues(t))
		handler, traced, _ := newTestServer(t, testServerOptions{store: database, tracer: trace, settle: time.Hour})
		issues := writeCostsIssues(t, handler, "Written")
		if writeCostsAnalyze(t) == "once" {
			seedExec(t, traced, "the statistics of every table", `analyze`)
		}
		return writeCostsCreating(handler, traced, issues, paragraphs, size, linksMany)
	}
}

func writeCostsCreating(handler http.Handler, database *store.Store, issues []string, paragraphs, size int, linksMany bool) writeCostsRun {
	return writeCostsRun{
		handler: handler, database: database, status: http.StatusCreated,
		request: func(t *testing.T, run int) *http.Request {
			return newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+issues[run]+"/artifacts", map[string]any{
				"name": writeCostsDocumentName(run), "content": writeCostsText(writeCostsCited(issues[run], linksMany), paragraphs, size),
			}, "alice")
		},
		missing: func(t *testing.T, _ int, response *httptest.ResponseRecorder) string {
			created := decodeBody[struct {
				Artifact model.Artifact `json:"artifact"`
			}](t, response).Artifact
			if texts := writeCostsBlockTexts(t, database, created.ID); texts != int64(paragraphs) {
				return fmt.Sprintf("left %d block texts, want %d", texts, paragraphs)
			}
			return ""
		},
	}
}

func writeCostsCommentRequest(t *testing.T, issue, body string) *http.Request {
	t.Helper()
	return newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": body}, "alice")
}

func writeCostsComment(t *testing.T, trace *writeCostsTrace) writeCostsRun {
	handler, database := newWriteCostsServer(t, trace)
	issues := writeCostsIssues(t, handler, "Discussed")
	return writeCostsRun{
		handler: handler, database: database, status: http.StatusCreated,
		request: func(t *testing.T, run int) *http.Request {
			return writeCostsCommentRequest(t, issues[run], "The build passes on both machines.")
		},
	}
}

// writeCostsLinkingComment links to an issue, to its spec and to a comment on it.
func writeCostsLinkingComment(t *testing.T, trace *writeCostsTrace) writeCostsRun {
	handler, database := newWriteCostsServer(t, trace)
	issues, linked := writeCostsIssues(t, handler, "Discussed"), writeCostsIssues(t, handler, "Linked")
	comments := make([]string, len(linked))
	for run, issue := range linked {
		comments[run] = writeCostsPost(t, handler, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A comment to link to."})
	}
	return writeCostsRun{
		handler: handler, database: database, status: http.StatusCreated,
		request: func(t *testing.T, run int) *http.Request {
			return writeCostsCommentRequest(t, issues[run], fmt.Sprintf("See dispatch://%[1]s and dispatch://%[1]s/spec and dispatch://%[1]s/comment/%[2]s for the reasons.",
				linked[run], comments[run]))
		},
		missing: func(t *testing.T, _ int, response *httptest.ResponseRecorder) string {
			comment := decodeBody[model.Comment](t, response).ID
			if links := countRows(t, database, `select count(*) from refs where from_kind = 'comment' and from_id = $1`, comment); links != 3 {
				return fmt.Sprintf("left %d links of the comment, want 3", links)
			}
			return ""
		},
	}
}

// writeCostsMessage times the send up to its commit: no relay runs beside the server, so the answer waits for no
// delivery.
func writeCostsMessage(t *testing.T, trace *writeCostsTrace) writeCostsRun {
	handler, database := newWriteCostsServer(t, trace)
	return writeCostsRun{
		handler: handler, database: database, status: http.StatusCreated,
		request: func(t *testing.T, run int) *http.Request {
			return newDispatchRequest(t, http.MethodPost, "/api/v1/agents/"+writeCostsSession(run)+"/messages",
				map[string]any{"body": "Please check the build.", "delivery": "btw"}, "alice")
		},
	}
}

func writeCostsShort(sql string) string {
	var out []rune
	space := false
	for _, r := range sql {
		if r == ' ' || r == '\n' || r == '\t' {
			space = true
			continue
		}
		if space && len(out) > 0 {
			out = append(out, ' ')
		}
		space = false
		out = append(out, r)
		if len(out) > 420 {
			break
		}
	}
	return string(out)
}
