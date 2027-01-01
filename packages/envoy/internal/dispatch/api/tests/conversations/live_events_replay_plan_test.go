//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type replayStatement struct {
	kind string
	sql  string
	args []any
}

type replayStatements struct {
	armed atomic.Bool
	mu    sync.Mutex
	taken []replayStatement
}

func (r *replayStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !r.armed.Load() {
		return ctx
	}
	var kind string
	switch {
	case strings.Contains(data.SQL, ") as behind"):
		kind = "count"
	case strings.Contains(data.SQL, "from events c where c.id = $2 and c.created_at = $3"):
		kind = "read"
	default:
		return ctx
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.taken = append(r.taken, replayStatement{kind: kind, sql: data.SQL, args: slices.Clone(data.Args)})
	return ctx
}

func (*replayStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *replayStatements) take() []replayStatement {
	r.mu.Lock()
	defer r.mu.Unlock()
	taken := r.taken
	r.taken = nil
	return taken
}

type planNode struct {
	Type      string     `json:"Node Type"`
	Relation  string     `json:"Relation Name"`
	Alias     string     `json:"Alias"`
	Index     string     `json:"Index Name"`
	Cond      string     `json:"Index Cond"`
	Rows      float64    `json:"Actual Rows"`
	Loops     float64    `json:"Actual Loops"`
	Filtered  float64    `json:"Rows Removed by Filter"`
	Rechecked float64    `json:"Rows Removed by Index Recheck"`
	Plans     []planNode `json:"Plans"`
}

func (n planNode) walk(visit func(planNode)) {
	visit(n)
	for _, child := range n.Plans {
		child.walk(visit)
	}
}

var (
	idFloor   = regexp.MustCompile(`\bid >=? `)
	idCeiling = regexp.MustCompile(`\bid <=? `)
)

func replayRangeProblems(plan planNode, bound float64) []string {
	var problems []string
	var scans []planNode
	plan.walk(func(node planNode) {
		if node.Relation != "events" {
			return
		}
		if node.Type == "Seq Scan" {
			problems = append(problems, "a Seq Scan on events "+node.Alias)
		}
		if node.Alias != "c" {
			scans = append(scans, node)
		}
	})
	if len(scans) != 1 {
		return append(problems, fmt.Sprintf("%d scans of the events it replays, want one", len(scans)))
	}
	scan := scans[0]
	if read := (scan.Rows + scan.Filtered + scan.Rechecked) * scan.Loops; read > bound {
		problems = append(problems, fmt.Sprintf("the %s on events %s read %.0f rows, want at most %.0f", scan.Type, scan.Alias, read, bound))
	}
	index, kind := scan, scan.Type
	if scan.Type == "Bitmap Heap Scan" && len(scan.Plans) == 1 {
		index, kind = scan.Plans[0], scan.Type+" over a "+scan.Plans[0].Type
	}
	switch {
	case index.Type != "Index Scan" && index.Type != "Index Only Scan" && index.Type != "Bitmap Index Scan":
		problems = append(problems, fmt.Sprintf("events %s is read by a %s, want one range of events_pkey", scan.Alias, kind))
	case index.Index != "events_pkey" || !idFloor.MatchString(index.Cond) || !idCeiling.MatchString(index.Cond):
		problems = append(problems, fmt.Sprintf("events %s is read by a %s of %s on %q, want a range of events_pkey bounded below and above", scan.Alias, kind, index.Index, index.Cond))
	}
	return problems
}

func planLiteral(t *testing.T, arg any) string {
	t.Helper()
	switch value := arg.(type) {
	case int:
		return strconv.Itoa(value)
	case int64:
		return strconv.FormatInt(value, 10)
	case time.Time:
		return "'" + value.UTC().Format(time.RFC3339Nano) + "'::timestamptz"
	}
	t.Fatalf("the replay's statement took the argument %#v, which this test cannot write as a literal", arg)
	return ""
}

func explainReplay(t *testing.T, conn *pgx.Conn, mode string, statement replayStatement) (planNode, string) {
	t.Helper()
	ctx := t.Context()
	literals := make([]string, len(statement.args))
	for i, arg := range statement.args {
		literals[i] = planLiteral(t, arg)
	}
	execute := "execute replay_plan(" + strings.Join(literals, ", ") + ")"
	for _, step := range []string{"set plan_cache_mode = " + mode, "prepare replay_plan as " + statement.sql} {
		if _, err := conn.Exec(ctx, step, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}
	defer func() {
		if _, err := conn.Exec(context.WithoutCancel(ctx), "deallocate replay_plan", pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Errorf("deallocate the replay's %s: %v", statement.kind, err)
		}
	}()
	var document string
	if err := conn.QueryRow(ctx, "explain (analyze, format json) "+execute, pgx.QueryExecModeSimpleProtocol).Scan(&document); err != nil {
		t.Fatalf("explain the replay's %s under %s: %v", statement.kind, mode, err)
	}
	var plans []struct {
		Plan planNode `json:"Plan"`
	}
	if err := json.Unmarshal([]byte(document), &plans); err != nil || len(plans) != 1 {
		t.Fatalf("read the plan of the replay's %s under %s: %d plans, %v", statement.kind, mode, len(plans), err)
	}
	rows, err := conn.Query(ctx, "explain (analyze) "+execute, pgx.QueryExecModeSimpleProtocol)
	if err != nil {
		t.Fatalf("explain the replay's %s under %s as text: %v", statement.kind, mode, err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the text plan of the replay's %s under %s: %v", statement.kind, mode, err)
	}
	return plans[0].Plan, strings.Join(lines, "\n")
}

func privateConn(t *testing.T, database *store.Store) *pgx.Conn {
	t.Helper()
	config := database.Pool.Config().ConnConfig.Copy()
	config.Tracer = nil
	conn, err := pgx.ConnectConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("open a connection of the test's own: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func seedReplayPlanLog(t *testing.T, pool *store.Pool, issue string, past int64, logged int) {
	t.Helper()
	ctx := t.Context()
	if err := storetest.WithoutStatementTimeout(ctx, pool, func(tx pgx.Tx) error {
		// Take the lock needed to change the trigger before inserting the first event.
		// The rest of the fixture has the same issue, actor and event type, and only
		// the sequence changes in the payload. Copy the first event's security stamp
		// and leave the other triggers active, including the issue's last-event update.
		for _, step := range []struct {
			name string
			sql  string
			args []any
		}{
			{name: "lock the event table", sql: `lock table events in share row exclusive mode`},
			{name: "move event ids past 2^32", sql: `select setval(pg_get_serial_sequence('events', 'id'), $1::bigint)`, args: []any{past}},
			{name: "insert the first event", sql: `
				insert into events (issue_key, seq, type, actor, payload, notify)
				select key, last_seq + 1, 'decision.kept', jsonb_build_object('kind', 'user', 'id', 'seed'), jsonb_build_object('seq', 1), false
				from issues where key = $1`, args: []any{issue}},
			{name: "pause stamping", sql: `alter table events disable trigger zz_row_security_stamp`},
			{name: "copy the first event's stamp", sql: `
				insert into events (
					issue_key, seq, type, actor, payload, notify, created_at,
					subject_project, owner, parties, target_project_keys, target_owner_required, target_parties,
					copied_project_keys, copied_owner_required, copied_parties, writer_project, writer_person,
					writer_recorded, writer_decides, writer_project_known, writer_origin, recipient_project
				)
				select seed.issue_key, seed.seq + (value - 1), seed.type, seed.actor, jsonb_build_object('seq', value), seed.notify, seed.created_at,
					seed.subject_project, seed.owner, seed.parties, seed.target_project_keys, seed.target_owner_required, seed.target_parties,
					seed.copied_project_keys, seed.copied_owner_required, seed.copied_parties, seed.writer_project, seed.writer_person,
					seed.writer_recorded, seed.writer_decides, seed.writer_project_known, seed.writer_origin, seed.recipient_project
				from events seed, generate_series(2, $2::int) as value
				where seed.id = $1`, args: []any{past + 1, logged}},
			{name: "restore stamping", sql: `alter table events enable trigger zz_row_security_stamp`},
		} {
			if _, err := tx.Exec(ctx, step.sql, step.args...); err != nil {
				return fmt.Errorf("%s: %w", step.name, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the log: %v", err)
	}
}

// The count and the read of a replay each scan only the ids they replay, as one range of the events
// table's primary key: in the plan PostgreSQL makes for a call's own values, and in the generic plan
// that a connection keeps for the statement once it has run it often enough, whose scan would
// otherwise start at the first event of the log. The log holds 100,000 events whose ids are past
// 2^32, and the replay answers each of them that it owes.
func TestTheReplayReadsOnlyItsRangeOfTheLogInEveryPlan(t *testing.T) {
	t.Parallel()
	traced := &replayStatements{}
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Tracer: traced}, nil)
	issue := testserver.CreatePlainIssue(t, rig.Handler, "PLAN")
	const logged, past = 100_000, int64(5_000_000_000)
	seedReplayPlanLog(t, rig.Database.Pool, issue, past, logged)
	apitest.SeedExec(t, rig.Database, "move the issue's sequence past the log", `update issues set last_seq = last_seq + $2::int where key = $1`, issue, logged)
	head := apitest.EventHead(t, rig.Database)
	if head != past+logged {
		t.Fatalf("the log's head is %d, want %d", head, past+logged)
	}
	conn := privateConn(t, rig.Database)
	if _, err := conn.Exec(t.Context(), "analyze events", pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("analyze the events: %v", err)
	}
	at := eventCreatedAt(t, rig.Database, head)
	for _, behind := range []int64{0, 10, access.MaxLiveReplayForTest} {
		from := head - behind
		traced.armed.Store(true)
		ids, start, complete, err := api.ServerReplayThroughForTest(rig.Served, t.Context(), from, head, at, false, -1)
		traced.armed.Store(false)
		statements := traced.take()
		if want := ordinaryIDs(t, rig.Database, from, head); err != nil || !slices.Equal(ids, want) || start != from || complete {
			t.Fatalf("the replay from %d through %d answered %d ids from %d, complete %t, %v; want the %d ids after %d, incomplete", from, head, len(ids), start, complete, err, len(want), from)
		}
		if len(statements) != 2 || statements[0].kind != "count" || statements[1].kind != "read" {
			t.Fatalf("the replay from %d through %d sent %d of its statements, want its count then its read", from, head, len(statements))
		}
		for _, statement := range statements {
			for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
				plan, text := explainReplay(t, conn, mode, statement)
				if problems := replayRangeProblems(plan, float64(behind+1)); len(problems) > 0 {
					t.Errorf("the replay's %s from %d through %d, %d behind, under %s: %s; its plan:\n%s", statement.kind, from, head, behind, mode, strings.Join(problems, "; "), text)
				} else if statement.kind == "read" && behind == 10 {
					t.Logf("the replay's read from %d through %d, 10 behind, under %s:\n%s", from, head, mode, text)
				}
			}
		}
	}
}

const (
	replayRangeBefore = `(e.id > $1 or e.id = $2) and e.id <= $2`
	replayRangeAfter  = `e.id >= least($1::bigint + 1, $2) and e.id <= $2`
)

// The replay's range selects exactly the ids that its condition before did, and the ids after from
// through published with published itself: with from above published, at it, one below it, below it
// across ids the log lacks, and with a published or a from the log lacks, on ids past 2^31.
func TestTheReplayRangeSelectsWhatTheOldConditionDid(t *testing.T) {
	t.Parallel()
	conn := privateConn(t, storetest.Open(t))
	ctx := t.Context()
	stored := []int64{1, 2, 3, 5, 8, 9, 10, 2147483646, 2147483647, 2147483648, 5000000000, 5000000005}
	for _, step := range []struct {
		sql  string
		args []any
	}{
		{sql: `create temporary table replay_ids (id bigint primary key)`},
		{sql: `insert into replay_ids select unnest($1::bigint[])`, args: []any{stored}},
	} {
		if _, err := conn.Exec(ctx, step.sql, step.args...); err != nil {
			t.Fatalf("%s: %v", step.sql, err)
		}
	}
	selected := func(condition string, from, published int64) []int64 {
		t.Helper()
		rows, err := conn.Query(ctx, `select e.id from replay_ids e where `+condition+` order by e.id`, from, published)
		if err != nil {
			t.Fatalf("select the ids of %s from %d through %d: %v", condition, from, published, err)
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			t.Fatalf("collect the ids of %s from %d through %d: %v", condition, from, published, err)
		}
		return ids
	}
	for _, replay := range []struct {
		name            string
		from, published int64
	}{
		{"from above published", 9, 5},
		{"from above published, past 2^31", 5000000005, 5000000000},
		{"from above a published the log lacks", 10, 7},
		{"from at published", 5, 5},
		{"from at published, past 2^31", 2147483648, 2147483648},
		{"from one below published", 8, 9},
		{"from one below published, across 2^31", 2147483647, 2147483648},
		{"from below published across ids the log lacks", 3, 8},
		{"from below published across ids the log lacks, past 2^31", 10, 5000000000},
		{"a published the log lacks", 2, 7},
		{"a published the log lacks, past 2^31", 5, 4000000000},
		{"a published the log lacks, from zero", 0, 4},
		{"a from the log lacks", 4, 9},
		{"from zero", 0, 10},
		{"an empty log's head", 0, 0},
	} {
		want := []int64{}
		for _, id := range stored {
			if (id > replay.from && id <= replay.published) || id == replay.published {
				want = append(want, id)
			}
		}
		before, after := selected(replayRangeBefore, replay.from, replay.published), selected(replayRangeAfter, replay.from, replay.published)
		if !slices.Equal(before, want) || !slices.Equal(after, want) {
			t.Errorf("%s, from %d through %d: the condition before selected %v and the range %v, want %v", replay.name, replay.from, replay.published, before, after, want)
		}
	}
}
