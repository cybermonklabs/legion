package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type relationReads struct {
	heap, entries, scans float64
	indexes              map[string]bool
	seqScan              bool
}

type planReads map[string]*relationReads

func (p planReads) of(relation string) *relationReads {
	reads := p[relation]
	if reads == nil {
		reads = &relationReads{indexes: map[string]bool{}}
		p[relation] = reads
	}
	return reads
}

func (p planReads) heap(relation string) int {
	if reads := p[relation]; reads != nil {
		return int(math.Round(reads.heap))
	}
	return 0
}

// String names every table read, with its heap rows, its index entries and the indexes read.
func (p planReads) String() string {
	if len(p) == 0 {
		return "no table"
	}
	var parts []string
	for _, relation := range slices.Sorted(maps.Keys(p)) {
		reads := p[relation]
		through := slices.Sorted(maps.Keys(reads.indexes))
		if reads.seqScan {
			through = append(through, "a sequential scan")
		}
		parts = append(parts, fmt.Sprintf("%s %d heap rows, %d index entries, %d scans/probes (%s)",
			relation, int(math.Round(reads.heap)), int(math.Round(reads.entries)), int(math.Round(reads.scans)), strings.Join(through, ", ")))
	}
	return strings.Join(parts, "; ")
}

var heapReadingScans = map[string]bool{
	"Seq Scan": true, "Index Scan": true, "Bitmap Heap Scan": true, "Tid Scan": true, "Tid Range Scan": true, "Sample Scan": true,
}

func countReads(t testing.TB, plan json.RawMessage, into planReads) {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	for at := range nodes {
		countPlanRead(nodes, at, into)
	}
}

func countPlanRead(nodes []explaintest.Node, at int, into planReads) {
	node := nodes[at]
	switch {
	case heapReadingScans[node.Type]:
		reads := into.of(node.Relation)
		reads.scans += node.Loops
		reads.heap += (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck) * node.Loops
		if node.Index != "" {
			reads.entries += (node.Rows + node.RowsRemovedByFilter) * node.Loops
			reads.indexes[node.Index] = true
		}
		reads.seqScan = reads.seqScan || node.Type == "Seq Scan"
	case node.Type == "Index Only Scan":
		reads := into.of(node.Relation)
		reads.scans += node.Loops
		reads.heap += node.HeapFetches
		reads.entries += (node.Rows + node.RowsRemovedByFilter) * node.Loops
		reads.indexes[node.Index] = true
	case node.Type == "Bitmap Index Scan":
		relation := ""
		for at := node.Parent; at >= 0 && relation == ""; at = nodes[at].Parent {
			if nodes[at].Type == "Bitmap Heap Scan" {
				relation = nodes[at].Relation
			}
		}
		reads := into.of(relation)
		reads.scans += node.Loops
		reads.entries += node.Rows * node.Loops
		reads.indexes[node.Index] = true
	}
}

type statementReads struct {
	sql                       string
	skipped                   string
	custom, generic           planReads
	answered                  float64
	customNodes, genericNodes []explaintest.Node
}

type requestReads struct {
	custom, generic planReads
	statements      []statementReads
}

func (r requestReads) plans() []struct {
	name  string
	reads planReads
} {
	return []struct {
		name  string
		reads planReads
	}{{"custom plan", r.custom}, {"generic plan", r.generic}}
}

// String is both kinds of plan's reads.
func (r requestReads) String() string {
	return fmt.Sprintf("custom plan: %s; generic plan: %s", r.custom, r.generic)
}

func (r requestReads) log(t testing.TB, what string) {
	t.Helper()
	t.Logf("rows read by %s: custom plan: %s", what, r.custom)
	t.Logf("rows read by %s: generic plan: %s", what, r.generic)
	for _, statement := range r.statements {
		if statement.skipped != "" {
			t.Logf("rows read by %s: not counted, %s: %s", what, statement.skipped, oneLine(statement.sql))
		}
	}
}

func statementVerb(sql string) string {
	text := sql
	for {
		text = strings.TrimSpace(text)
		switch {
		case strings.HasPrefix(text, "--"):
			end := strings.IndexByte(text, '\n')
			if end < 0 {
				return ""
			}
			text = text[end+1:]
		case strings.HasPrefix(text, "/*"):
			end := strings.Index(text, "*/")
			if end < 0 {
				return ""
			}
			text = text[end+2:]
		default:
			return strings.ToLower(leadingWord.FindString(text))
		}
	}
}

var leadingWord = regexp.MustCompile(`^[A-Za-z]+`)

var readVerbs = map[string]bool{"select": true, "with": true, "values": true, "table": true}

const sqlstateReadOnly = "25006"

func measureRequest(t testing.TB, database *store.Store, statements []storetest.SentStatement) requestReads {
	t.Helper()
	ctx := context.Background()
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the measure's connection: %v", err)
	}
	defer connection.Release()
	measured := requestReads{custom: planReads{}, generic: planReads{}}
	for number, statement := range statements {
		read := statementReads{sql: statement.SQL, custom: planReads{}, generic: planReads{}}
		switch verb := statementVerb(statement.SQL); {
		case statement.SQL == storetest.PoolPing:
			continue
		case statement.Failed:
			read.skipped = "the server refused it (SQLSTATE " + statement.Code + ")"
		case !readVerbs[verb]:
			read.skipped = "no read (" + verb + ")"
		default:
			measureStatement(t, ctx, connection, number, statement, &read)
		}
		if read.skipped == "" {
			for relation, reads := range read.custom {
				addReads(measured.custom.of(relation), reads)
			}
			for relation, reads := range read.generic {
				addReads(measured.generic.of(relation), reads)
			}
		}
		measured.statements = append(measured.statements, read)
	}
	return measured
}

func addReads(into, reads *relationReads) {
	into.heap += reads.heap
	into.entries += reads.entries
	into.scans += reads.scans
	into.seqScan = into.seqScan || reads.seqScan
	for index := range reads.indexes {
		into.indexes[index] = true
	}
}

func measureStatement(t testing.TB, ctx context.Context, connection *pgxpool.Conn, number int, statement storetest.SentStatement, read *statementReads) {
	t.Helper()
	if statement.SQL == store.RestoreStatementTimeout {
		read.skipped = "it restores a setting that only the request's own transaction saved"
		return
	}
	conn := connection.Conn().PgConn()
	described, err := conn.Prepare(ctx, "", statement.SQL, nil)
	if err != nil {
		t.Fatalf("prepare a statement the request sent, to measure it: %v\n%s", err, statement.SQL)
	}
	oids := described.ParamOIDs
	values := make([][]byte, len(oids))
	formats := make([]int16, len(oids))
	literals := make([]string, len(oids))
	for index, oid := range oids {
		text, bound := statement.Text(index)
		if !bound {
			literals[index] = "null"
			continue
		}
		values[index] = []byte(text)
		formats[index], literals[index] = boundLiteral(t, ctx, conn, oid, values[index], statement.SQL, index)
	}
	var typeNames []string
	if err := connection.QueryRow(ctx,
		`select coalesce(array_agg(format_type(type, null) order by position), '{}') from unnest($1::oid[]) with ordinality as p(type, position)`,
		oids).Scan(&typeNames); err != nil {
		t.Fatalf("name the types of a measured statement's parameters: %v", err)
	}

	if _, err := connection.Exec(ctx, "begin transaction read only"); err != nil {
		t.Fatalf("begin the measure's read-only transaction: %v", err)
	}
	result := conn.ExecParams(ctx, "explain (analyze, buffers, verbose, format json) "+statement.SQL, values, oids, formats, []int16{0}).Read()
	if _, err := connection.Exec(ctx, "rollback"); err != nil {
		t.Fatalf("roll the measure's transaction back: %v", err)
	}
	var refused *pgconn.PgError
	switch {
	case errors.As(result.Err, &refused) && refused.Code == sqlstateReadOnly:
		read.skipped = "a write the read-only transaction refused"
		return
	case result.Err != nil:
		t.Fatalf("explain a statement the request sent: %v\n%s", result.Err, statement.SQL)
	case len(result.Rows) != 1:
		t.Fatalf("explain a statement the request sent answered %d rows, want 1\n%s", len(result.Rows), statement.SQL)
	}
	custom := explaintest.OnePlan(t, result.Rows[0][0])
	read.customNodes = explaintest.Nodes(t, custom)
	countReads(t, custom, read.custom)
	if nodes := explaintest.Nodes(t, custom); len(nodes) > 0 {
		read.answered = nodes[0].Rows * nodes[0].Loops
	}
	if len(oids) == 0 {
		countReads(t, custom, read.generic)
		read.genericNodes = read.customNodes
		return
	}
	tx, err := connection.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin the generic plan's read-only transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	generic := explaintest.AnalyzedGenericPlan(t, ctx, tx, "list_pages_measured_"+strconv.Itoa(number), statement.SQL, typeNames, literals)
	read.genericNodes = explaintest.Nodes(t, generic)
	countReads(t, generic, read.generic)
}

func boundLiteral(t testing.TB, ctx context.Context, conn *pgconn.PgConn, oid uint32, value []byte, sql string, index int) (int16, string) {
	t.Helper()
	var failures []string
	for _, format := range []int16{0, 1} {
		result := conn.ExecParams(ctx, "select quote_nullable($1)", [][]byte{value}, []uint32{oid}, []int16{format}, []int16{0}).Read()
		if result.Err == nil && len(result.Rows) == 1 {
			return format, string(result.Rows[0][0])
		}
		failures = append(failures, fmt.Sprint(result.Err))
	}
	t.Fatalf("parameter $%d of a measured statement reads in neither format (%s)\n%s", index+1, strings.Join(failures, "; "), sql)
	return 0, ""
}

type recordedRig struct {
	handler  http.Handler
	database *store.Store
	sent     *storetest.SentStatements
}

func (r recordedRig) serve(t testing.TB, request *http.Request) (*httptest.ResponseRecorder, []storetest.SentStatement) {
	t.Helper()
	before := len(r.sent.Statements())
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, request)
	if blind := r.sent.Blind(); len(blind) > 0 {
		t.Fatalf("the statement recorder could not read what the server sent: %s", strings.Join(blind, "; "))
	}
	return response, r.sent.Statements()[before:]
}

func (r recordedRig) read(t testing.TB, target, login string) (*httptest.ResponseRecorder, requestReads) {
	t.Helper()
	response, statements := r.serve(t, newDispatchRequest(t, http.MethodGet, target, nil, login))
	return response, measureRequest(t, r.database, statements)
}

func requireHeapAtMost(t testing.TB, reads requestReads, what, relation string, limit int) {
	t.Helper()
	for _, plan := range reads.plans() {
		if read := plan.reads.heap(relation); read > limit {
			t.Errorf("%s read %d heap rows of %s on its %s, more than its page of %d", what, read, relation, plan.name, limit)
		}
	}
}

func heapFigures(reads requestReads, relations ...string) string {
	var plans []string
	for _, plan := range reads.plans() {
		var figures []string
		for _, relation := range relations {
			figures = append(figures, fmt.Sprintf("%d of %s", plan.reads.heap(relation), relation))
		}
		plans = append(plans, plan.name+": "+strings.Join(figures, ", "))
	}
	return "heap rows read, " + strings.Join(plans, "; ")
}

// TestTheRowsReadMeasureCountsRowsAFilterDiscarded holds the measure to the rows a scan read, not
// the rows it answered, on two plans whose answer and reads differ: a lookup of an issue mark no
// row matches, written so its scan reads person-0's 10,000 issue marks and its filter discards
// every one, read through the recorder and the measure as a page's statements are, which counts
// every row the scan read and so fails a page's bound; and a nested loop whose inner Index Only
// Scan runs 10 loops over rows written after the corpus's vacuum, each of which it fetches from
// the heap, whose fetches EXPLAIN prints as one total and the measure counts once, the 10 rows the
// loops answered, not times the loops.
func TestTheRowsReadMeasureCountsRowsAFilterDiscarded(t *testing.T) {
	t.Parallel()
	database, corpus := listPagesTemplate.open(t)
	ctx := context.Background()
	person := corpus.People[0]

	t.Run("a lookup whose filter discards every row it read", func(t *testing.T) {
		sent := &storetest.SentStatements{}
		recorded := storetest.SentStore(t, database, sent)
		const lookup = `select issue_key from user_issue_state where login = $1 and seq < $2`
		rows, err := recorded.Pool.Query(ctx, lookup, person.Login, int64(0))
		if err != nil {
			t.Fatalf("run the lookup: %v", err)
		}
		answered := 0
		for rows.Next() {
			answered++
		}
		rows.Close()
		if err := rows.Err(); err != nil || answered != 0 {
			t.Fatalf("the lookup answered %d rows (%v), want none: it names a mark no row has", answered, err)
		}
		var statements []storetest.SentStatement
		for _, statement := range sent.Statements() {
			if statement.SQL == lookup {
				statements = append(statements, statement)
			}
		}
		if len(statements) != 1 {
			t.Fatalf("the recorder holds %d runs of the lookup, want 1", len(statements))
		}
		reads := measureRequest(t, database, statements)
		reads.log(t, "the lookup of a mark no row has")
		var tableRows int
		if err := database.Pool.QueryRow(ctx, `select count(*) from user_issue_state`).Scan(&tableRows); err != nil {
			t.Fatalf("count the issue marks: %v", err)
		}
		for _, plan := range reads.plans() {
			read := plan.reads["user_issue_state"]
			if read == nil {
				t.Fatalf("the %s read no row of user_issue_state (%s)", plan.name, reads)
			}
			want := len(person.IssueMarks)
			if read.seqScan {
				want = tableRows
			}
			if got := plan.reads.heap("user_issue_state"); got != want {
				t.Errorf("the %s counts %d heap rows of user_issue_state, want the %d its scan read and discarded (%s)", plan.name, got, want, reads)
			}
		}
		explaintest.RequireControlFails(t, "the lookup of a mark no row has", "the control",
			"a scan that read person-0's 10,000 marks from one that read none", json.RawMessage(`{}`), func(tb testing.TB) {
				requireHeapAtMost(tb, reads, "the lookup", "user_issue_state", 50)
			})
	})

	t.Run("an index-only scan's heap fetches over ten loops", func(t *testing.T) {
		const reader = "control-reader"
		sessions := []string{}
		for _, session := range corpus.Sessions[:10] {
			sessions = append(sessions, session.SessionID)
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into user_agent_pin (login, session_id, pinned_at)
			select $1::text, session, now() from unnest($2::text[]) session
		`, reader, sessions); err != nil {
			t.Fatalf("write ten pins after the corpus's vacuum: %v", err)
		}
		plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, `
			select p.session_id from unnest($1::text[]) s(id)
			cross join lateral (
				select session_id from user_agent_pin where login = $2 and session_id = s.id limit 1
			) p
		`, []string{
			"set local enable_hashjoin = off", "set local enable_mergejoin = off", "set local enable_seqscan = off",
			"set local enable_bitmapscan = off", "set local enable_indexscan = off",
		}, sessions, reader)
		t.Logf("the nested loop's plan:\n%s", explaintest.Outline(t, plan))
		var inner *explaintest.Node
		for _, node := range explaintest.Nodes(t, plan) {
			if node.Type == "Index Only Scan" && node.Relation == "user_agent_pin" {
				inner = &node
			}
		}
		if inner == nil || inner.Loops != 10 || inner.HeapFetches == 0 {
			t.Fatalf("the plan holds no Index Only Scan of user_agent_pin run 10 times with heap fetches (%+v):\n%s", inner, explaintest.Outline(t, plan))
		}
		reads := planReads{}
		countReads(t, plan, reads)
		returned := int(math.Round(inner.Rows * inner.Loops))
		got := reads.heap("user_agent_pin")
		t.Logf("the inner scan ran %v loops, answered %d rows and fetched %v from the heap: the measure counts %d heap rows", inner.Loops, returned, inner.HeapFetches, got)
		if got != returned || got != int(inner.HeapFetches) || returned != len(sessions) {
			t.Fatalf("the measure counts %d heap rows of user_agent_pin, want the %v heap fetches EXPLAIN printed, once: the %d rows the 10 loops answered", got, inner.HeapFetches, returned)
		}
		if timesLoops := int(inner.HeapFetches * inner.Loops); timesLoops == got {
			t.Fatalf("the heap fetches times the loops (%d) is the count itself, so the control cannot tell the two apart", timesLoops)
		}
	})
}
