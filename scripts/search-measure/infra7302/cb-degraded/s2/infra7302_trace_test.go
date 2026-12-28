package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The statement trace of INFRA-7302's plan readings (cb-degraded's S2 and cb-hidden-rows' plans):
// a pgx tracer on the server's own pool records each statement the head's server sends, with its
// arguments, in the order each connection sends it; the reading then explains each statement it
// reads, as traced, on the same database, after the settings its connection set in the same
// transaction before it. No statement text here is written by hand: each comes from the trace.

// infra7302Trace records the statements of the pools it is the tracer of, each under the label the
// reading set before the request that sent it.
type infra7302Trace struct {
	mu     sync.Mutex
	label  string
	conns  map[*pgx.Conn]int
	events []*infra7302Event
}

// infra7302Event is one statement as a connection sent it: in a batch or alone, with its
// arguments and the error it ended with, if any.
type infra7302Event struct {
	Label string
	Conn  int
	SQL   string
	Args  []any
	Batch bool
	Err   string
}

type infra7302EventKey struct{}

func newInfra7302Trace() *infra7302Trace {
	return &infra7302Trace{conns: map[*pgx.Conn]int{}}
}

// tracerOver is the tracer a test server's pool takes (testServerOptions.tracer): this trace
// beside the tracers database's pool already has, so the server's pool behaves as without it.
func (tr *infra7302Trace) tracerOver(database *store.Store) pgx.QueryTracer {
	if own := database.Pool.Config().ConnConfig.Tracer; own != nil {
		return multitracer.New(tr, own)
	}
	return tr
}

// setLabel names the statements sent from now on.
func (tr *infra7302Trace) setLabel(label string) {
	tr.mu.Lock()
	tr.label = label
	tr.mu.Unlock()
}

func (tr *infra7302Trace) record(conn *pgx.Conn, sql string, args []any, batch bool, err error) *infra7302Event {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	n, seen := tr.conns[conn]
	if !seen {
		n = len(tr.conns) + 1
		tr.conns[conn] = n
	}
	event := &infra7302Event{Label: tr.label, Conn: n, SQL: sql, Args: slices.Clone(args), Batch: batch}
	if err != nil {
		event.Err = err.Error()
	}
	tr.events = append(tr.events, event)
	return event
}

func (tr *infra7302Trace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, infra7302EventKey{}, tr.record(conn, data.SQL, data.Args, false, nil))
}

func (tr *infra7302Trace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if event, ok := ctx.Value(infra7302EventKey{}).(*infra7302Event); ok && data.Err != nil {
		tr.mu.Lock()
		event.Err = data.Err.Error()
		tr.mu.Unlock()
	}
}

func (tr *infra7302Trace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (tr *infra7302Trace) TraceBatchQuery(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	tr.record(conn, data.SQL, data.Args, true, data.Err)
}

func (tr *infra7302Trace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// labelled is every statement sent under label, in the order the trace took them.
func (tr *infra7302Trace) labelled(label string) []*infra7302Event {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	var out []*infra7302Event
	for _, event := range tr.events {
		if event.Label == label {
			out = append(out, event)
		}
	}
	return out
}

// The statements that open or end a transaction, and those that set a setting, as the reading
// tells them apart: a setting statement is a SET other than SET TRANSACTION (whose snapshot the
// reading cannot import again), or a call of set_config.
var (
	infra7302Bounds   = regexp.MustCompile(`(?is)^\s*(begin|start\s+transaction|commit|end|rollback\s*$|rollback\s+and\b)`)
	infra7302SetLine  = regexp.MustCompile(`(?is)^\s*set\s+(?:local\s+|session\s+)?(?:transaction|session\s+characteristics)\b`)
	infra7302Set      = regexp.MustCompile(`(?is)^\s*set\s`)
	infra7302SetCall  = regexp.MustCompile(`(?i)\bset_config\s*\(`)
	infra7302ItemHead = regexp.MustCompile(`^/\* meaning ([a-z]+) ([a-z_]+)(?: cut)? \*/`)
)

func infra7302Sets(sql string) bool {
	return (infra7302Set.MatchString(sql) && !infra7302SetLine.MatchString(sql)) || infra7302SetCall.MatchString(sql)
}

// infra7302ItemProject finds the project parameter of a meaning queue item of one slice (a walk or
// a code read) in its own text, and infra7302ItemProjects the projects of an exact or short read.
var (
	infra7302ItemProject  = regexp.MustCompile(`v\.project_key = \$(\d+) and v\.kind = '`)
	infra7302ItemProjects = regexp.MustCompile(`v\.project_key = any\(\$(\d+)::text\[\]\) and v\.kind = '`)
)

func infra7302Strings(value any) []string {
	switch v := value.(type) {
	case []string:
		return slices.Clone(v)
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			out = append(out, fmt.Sprint(item))
		}
		return out
	}
	return nil
}

// infra7302Arg is the traced argument of the parameter pattern's first group names in sql. A
// trace holds the arguments as the caller passed them, so the options pgx reads ahead of the
// parameters (a query exec mode, result formats or a rewriter) come first and are skipped.
func infra7302Arg(sql string, pattern *regexp.Regexp, args []any) (any, bool) {
	m := pattern.FindStringSubmatch(sql)
	if m == nil {
		return nil, false
	}
options:
	for len(args) > 0 {
		switch args[0].(type) {
		case pgx.QueryExecMode, pgx.QueryResultFormats, pgx.QueryResultFormatsByOID, pgx.QueryRewriter:
			args = args[1:]
		default:
			break options
		}
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n < 1 || n > len(args) {
		return nil, false
	}
	return args[n-1], true
}

// settingsBefore is each setting statement target's connection ran in target's transaction before
// it, without an error, in order: what the reading replays before target.
func (tr *infra7302Trace) settingsBefore(target *infra7302Event) []*infra7302Event {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	at := slices.Index(tr.events, target)
	var settings []*infra7302Event
	for i := at - 1; i >= 0; i-- {
		event := tr.events[i]
		if event.Conn != target.Conn {
			continue
		}
		if infra7302Bounds.MatchString(event.SQL) {
			break
		}
		if event.Err == "" && infra7302Sets(event.SQL) {
			settings = append(settings, event)
		}
	}
	slices.Reverse(settings)
	return settings
}

// infra7302Item is the item kind and graph kind a meaning queue statement names in the comment
// that opens it (meaningItemMarker), or "" for any other statement.
func infra7302Item(sql string) (kind, graph string) {
	if m := infra7302ItemHead.FindStringSubmatch(sql); m != nil {
		return m[1], m[2]
	}
	return "", ""
}

// infra7302Reading is one traced statement read again: the settings replayed before it, its plan
// by EXPLAIN (ANALYZE, BUFFERS, SETTINGS, FORMAT JSON), and where asked its own rows. The rules
// read node types, relation and index names, row counts and condition texts, which need no
// VERBOSE; VERBOSE's output columns repeat at each level of the keyword arms' nested laterals.
type infra7302Reading struct {
	Settings []infra7302Shown `json:"settings"`
	Plan     json.RawMessage  `json:"plan,omitempty"`
	Rows     [][]string       `json:"rows,omitempty"`
	Error    string           `json:"error,omitempty"`
}

// infra7302Shown is a statement as a post shows it: its text and each argument as JSON.
type infra7302Shown struct {
	SQL  string            `json:"sql"`
	Args []json.RawMessage `json:"args"`
}

func infra7302Show(sql string, args []any) infra7302Shown {
	shown := infra7302Shown{SQL: sql}
	for _, arg := range args {
		encoded, err := json.Marshal(arg)
		if err != nil {
			encoded, _ = json.Marshal(fmt.Sprintf("%T %v", arg, arg))
		}
		shown.Args = append(shown.Args, encoded)
	}
	return shown
}

// infra7302StatementTimeout is the one setting the reading changes after the replay: the item's
// own statement_timeout, which its share of the search's time set, would cut the instrumented run
// short; no plan reads it.
const infra7302StatementTimeout = "set local statement_timeout = 0"

// explain reads target's plan on pool: in a REPEATABLE READ, READ ONLY transaction, as a search's
// own is (presentSearchTx), rolled back at the end, it replays the settings target's connection set
// before it, lifts statement_timeout, explains target with its traced arguments, and where rows is
// set runs target once more and keeps its rows as text.
func (tr *infra7302Trace) explain(ctx context.Context, pool *store.Pool, target *infra7302Event, rows bool) infra7302Reading {
	var reading infra7302Reading
	settings := tr.settingsBefore(target)
	for _, setting := range settings {
		reading.Settings = append(reading.Settings, infra7302Show(setting.SQL, setting.Args))
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		reading.Error = "begin: " + err.Error()
		return reading
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting.SQL, setting.Args...); err != nil {
			reading.Error = fmt.Sprintf("replay %q: %v", setting.SQL, err)
			return reading
		}
	}
	if _, err := tx.Exec(ctx, infra7302StatementTimeout); err != nil {
		reading.Error = "lift statement_timeout: " + err.Error()
		return reading
	}
	var plan []byte
	if err := tx.QueryRow(ctx, "explain (analyze, buffers, settings, format json) "+target.SQL, target.Args...).Scan(&plan); err != nil {
		reading.Error = "explain: " + err.Error()
		return reading
	}
	reading.Plan = plan
	if !rows {
		return reading
	}
	result, err := tx.Query(ctx, target.SQL, target.Args...)
	if err != nil {
		reading.Error = "run: " + err.Error()
		return reading
	}
	defer result.Close()
	for result.Next() {
		values, err := result.Values()
		if err != nil {
			reading.Error = "read a row: " + err.Error()
			return reading
		}
		row := make([]string, len(values))
		for i, value := range values {
			row[i] = fmt.Sprint(value)
		}
		reading.Rows = append(reading.Rows, row)
	}
	if err := result.Err(); err != nil {
		reading.Error = "run: " + err.Error()
	}
	return reading
}

// infra7302PlanNode is the part of a JSON plan node the readings test.
type infra7302PlanNode struct {
	NodeType     string              `json:"Node Type"`
	Relation     string              `json:"Relation Name"`
	Index        string              `json:"Index Name"`
	IndexCond    string              `json:"Index Cond"`
	RecheckCond  string              `json:"Recheck Cond"`
	Filter       string              `json:"Filter"`
	Removed      float64             `json:"Rows Removed by Filter"`
	Hit          int64               `json:"Shared Hit Blocks"`
	Read         int64               `json:"Shared Read Blocks"`
	Subplan      string              `json:"Subplan Name"`
	ActualRows   float64             `json:"Actual Rows"`
	ActualLoops  float64             `json:"Actual Loops"`
	SubplansGone *int                `json:"Subplans Removed"`
	Plans        []infra7302PlanNode `json:"Plans"`
}

// infra7302Nodes is every node of plan, a document of EXPLAIN (FORMAT JSON), depth first, each
// with the CTE it sits in ("CTE <name>", "" outside every CTE): an InitPlan or SubPlan inside a CTE
// stays in it.
func infra7302Nodes(plan json.RawMessage) ([]infra7302PlacedNode, error) {
	var documents []struct {
		Plan infra7302PlanNode `json:"Plan"`
	}
	if err := json.Unmarshal(plan, &documents); err != nil {
		return nil, err
	}
	var out []infra7302PlacedNode
	var walk func(node infra7302PlanNode, under string)
	walk = func(node infra7302PlanNode, under string) {
		if strings.HasPrefix(node.Subplan, "CTE ") {
			under = node.Subplan
		}
		out = append(out, infra7302PlacedNode{node: node, under: under})
		for _, child := range node.Plans {
			walk(child, under)
		}
	}
	for _, document := range documents {
		walk(document.Plan, "")
	}
	return out, nil
}

type infra7302PlacedNode struct {
	node  infra7302PlanNode
	under string
}

// executed reports whether the node ran: EXPLAIN ANALYZE gives a node that never ran no loop.
func (n infra7302PlacedNode) executed() bool { return n.node.ActualLoops > 0 }

// infra7302Out is the directory a reading writes its records to (INFRA7302_OUT), made where
// missing.
func infra7302Out(t *testing.T, part string) string {
	t.Helper()
	root := os.Getenv("INFRA7302_OUT")
	if root == "" {
		root = t.TempDir()
	}
	dir := filepath.Join(root, part)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("make %s: %v", dir, err)
	}
	return dir
}

// infra7302Write writes value as JSON to name under dir, and answers the file's SHA-256.
func infra7302Write(t *testing.T, dir, name string, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %s: %v", name, err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), encoded, 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// infra7302Report writes report.md under dir: a title, the lines before the table, and one table
// row of cells for each row.
func infra7302Report(t *testing.T, dir, title string, before, header []string, rows [][]string) {
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", title)
	for _, line := range before {
		b.WriteString(line + "\n")
	}
	b.WriteString("\n| " + strings.Join(header, " | ") + " |\n|" + strings.Repeat(" --- |", len(header)) + "\n")
	cell := strings.NewReplacer("|", `\|`, "\n", " ")
	for _, row := range rows {
		cells := make([]string, len(row))
		for i, value := range row {
			cells[i] = cell.Replace(value)
		}
		b.WriteString("| " + strings.Join(cells, " | ") + " |\n")
	}
	if err := os.WriteFile(filepath.Join(dir, "report.md"), []byte(b.String()), 0o644); err != nil {
		t.Fatalf("write the report: %v", err)
	}
}

// infra7302Verdict is a row's verdict cell: pass, or its problems.
func infra7302Verdict(problems []string) string {
	if len(problems) == 0 {
		return "pass"
	}
	return "FAIL: " + strings.Join(problems, "; ")
}

// infra7302Hash is the SHA-256 of text, as a post names a statement's text.
func infra7302Hash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// infra7302Post prints one line a job script reads: marker, then value as JSON.
func infra7302Post(t *testing.T, marker string, value any) {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode a %s line: %v", marker, err)
	}
	fmt.Printf("%s %s\n", marker, encoded)
}

// infra7302Contains reports whether any of names appears in text.
func infra7302Contains(text string, names ...string) bool {
	return slices.ContainsFunc(names, func(name string) bool { return strings.Contains(text, name) })
}
