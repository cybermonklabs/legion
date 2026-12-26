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
	pganalyze "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type infra7302Trace struct {
	mu     sync.Mutex
	label  string
	conns  map[*pgx.Conn]int
	events []*infra7302Event
}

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

func (tr *infra7302Trace) tracerOver(database *store.Store) pgx.QueryTracer {
	if own := database.Pool.Config().ConnConfig.Tracer; own != nil {
		return multitracer.New(tr, own)
	}
	return tr
}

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

var infra7302ItemHead = regexp.MustCompile(`^/\* meaning ([a-z]+) ([a-z_]+)(?: cut)? \*/`)

type infra7302Statement struct {
	sql    string
	offset int
	tokens []*pganalyze.ScanToken
}

func infra7302Statements(sql string) ([]infra7302Statement, error) {
	scan, err := pgquery.Scan(sql)
	if err != nil {
		return nil, err
	}
	tokens := scan.GetTokens()[:0]
	for _, token := range scan.GetTokens() {
		if token.GetToken() != pganalyze.Token_SQL_COMMENT && token.GetToken() != pganalyze.Token_C_COMMENT {
			tokens = append(tokens, token)
		}
	}
	var statements []infra7302Statement
	from, first := 0, 0
	for i, token := range tokens {
		if token.GetToken() == pganalyze.Token_ASCII_59 {
			if i > first {
				statements = append(statements, infra7302Statement{sql[from:token.GetStart()], from, tokens[first:i]})
			}
			from, first = int(token.GetEnd()), i+1
		}
	}
	if first < len(tokens) {
		statements = append(statements, infra7302Statement{sql[from:], from, tokens[first:]})
	}
	return statements, nil
}

func (statement infra7302Statement) boundary() bool {
	switch statement.tokens[0].GetToken() {
	case pganalyze.Token_BEGIN_P, pganalyze.Token_COMMIT, pganalyze.Token_END_P, pganalyze.Token_ABORT_P:
		return true
	case pganalyze.Token_START:
		return len(statement.tokens) > 1 && statement.tokens[1].GetToken() == pganalyze.Token_TRANSACTION
	case pganalyze.Token_ROLLBACK:
		i := 1
		if len(statement.tokens) > i && (statement.tokens[i].GetToken() == pganalyze.Token_WORK || statement.tokens[i].GetToken() == pganalyze.Token_TRANSACTION) {
			i++
		}
		return len(statement.tokens) <= i || statement.tokens[i].GetToken() != pganalyze.Token_TO
	}
	return false
}

func (statement infra7302Statement) savepoint() bool {
	switch statement.tokens[0].GetToken() {
	case pganalyze.Token_SAVEPOINT, pganalyze.Token_RELEASE:
		return true
	case pganalyze.Token_ROLLBACK:
		return !statement.boundary()
	}
	return false
}

func (statement infra7302Statement) setting() bool {
	if statement.tokens[0].GetToken() == pganalyze.Token_SET {
		i := 1
		if len(statement.tokens) > i && (statement.tokens[i].GetToken() == pganalyze.Token_LOCAL || statement.tokens[i].GetToken() == pganalyze.Token_SESSION) {
			i++
		}
		return len(statement.tokens) > i && statement.tokens[i].GetToken() != pganalyze.Token_TRANSACTION && statement.tokens[i].GetToken() != pganalyze.Token_CHARACTERISTICS
	}
	for i, token := range statement.tokens[:len(statement.tokens)-1] {
		if token.GetToken() == pganalyze.Token_IDENT && statement.tokens[i+1].GetToken() == pganalyze.Token_ASCII_40 {
			name := statement.sql[int(token.GetStart())-statement.offset : int(token.GetEnd())-statement.offset]
			if strings.EqualFold(name, "set_config") || name == `"set_config"` {
				return true
			}
		}
	}
	return false
}

func (statement infra7302Statement) replay(event *infra7302Event) (*infra7302Event, error) {
	replay := *event
	replay.SQL = statement.sql
	if len(event.Args) == 0 {
		return &replay, nil
	}
	options := 0
arguments:
	for options < len(event.Args) {
		switch event.Args[options].(type) {
		case pgx.QueryExecMode, pgx.QueryResultFormats, pgx.QueryResultFormatsByOID:
			options++
		case pgx.QueryRewriter:
			return nil, fmt.Errorf("cannot split a traced query rewriter")
		default:
			break arguments
		}
	}
	replay.Args = slices.Clone(event.Args[:options])
	parameters := map[int]int{}
	var sql strings.Builder
	from := 0
	for _, token := range statement.tokens {
		if token.GetToken() != pganalyze.Token_PARAM {
			continue
		}
		start, end := int(token.GetStart())-statement.offset, int(token.GetEnd())-statement.offset
		n, err := strconv.Atoi(statement.sql[start+1 : end])
		if err != nil || n < 1 || n > len(event.Args)-options {
			return nil, fmt.Errorf("invalid traced parameter %q", statement.sql[start:end])
		}
		parameter, seen := parameters[n]
		if !seen {
			parameter = len(parameters) + 1
			parameters[n] = parameter
			replay.Args = append(replay.Args, event.Args[options+n-1])
		}
		sql.WriteString(statement.sql[from:start])
		fmt.Fprintf(&sql, "$%d", parameter)
		from = end
	}
	if from != 0 {
		sql.WriteString(statement.sql[from:])
		replay.SQL = sql.String()
	}
	return &replay, nil
}

var infra7302ItemProject = regexp.MustCompile(`v\.project_key = \$(\d+) and v\.kind = '`)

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

func (tr *infra7302Trace) settingsBefore(target *infra7302Event) ([]*infra7302Event, error) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	at := slices.Index(tr.events, target)
	var settings []*infra7302Event
	for i := at - 1; i >= 0; i-- {
		event := tr.events[i]
		if event.Conn != target.Conn {
			continue
		}
		statements, err := infra7302Statements(event.SQL)
		if err != nil {
			if event.Err != "" {
				continue
			}
			return nil, fmt.Errorf("scan traced SQL %q: %w", event.SQL, err)
		}
		if event.Err != "" {
			if len(statements) > 1 {
				return nil, fmt.Errorf("ambiguous failed traced event %q: %s", event.SQL, event.Err)
			}
			continue
		}
		for j := len(statements) - 1; j >= 0; j-- {
			statement := statements[j]
			if statement.boundary() {
				slices.Reverse(settings)
				return settings, nil
			}
			if !statement.savepoint() && !statement.setting() {
				continue
			}
			setting := event
			if len(statements) > 1 {
				setting, err = statement.replay(event)
				if err != nil {
					return nil, err
				}
			}
			settings = append(settings, setting)
		}
	}
	slices.Reverse(settings)
	return settings, nil
}

func infra7302Item(sql string) (kind, graph string) {
	if m := infra7302ItemHead.FindStringSubmatch(sql); m != nil {
		return m[1], m[2]
	}
	return "", ""
}

type infra7302Reading struct {
	Settings []infra7302Shown `json:"settings"`
	Plan     json.RawMessage  `json:"plan,omitempty"`
	Rows     [][]string       `json:"rows,omitempty"`
	Error    string           `json:"error,omitempty"`
}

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

const infra7302StatementTimeout = "set local statement_timeout = 0"

func (tr *infra7302Trace) explain(ctx context.Context, pool *store.Pool, target *infra7302Event, rows bool) infra7302Reading {
	var reading infra7302Reading
	settings, err := tr.settingsBefore(target)
	if err != nil {
		reading.Error = "trace settings: " + err.Error()
		return reading
	}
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
	options := "analyze, buffers, settings, format json"
	if item, _ := infra7302Item(target.SQL); item == "pass" {
		options += ", verbose"
	}
	if err := tx.QueryRow(ctx, "explain ("+options+") "+target.SQL, target.Args...).Scan(&plan); err != nil {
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

type infra7302PlanNode struct {
	NodeType     string              `json:"Node Type"`
	Relation     string              `json:"Relation Name"`
	Alias        string              `json:"Alias"`
	CTE          string              `json:"CTE Name"`
	FunctionName string              `json:"Function Name"`
	FunctionCall string              `json:"Function Call"`
	Index        string              `json:"Index Name"`
	IndexCond    string              `json:"Index Cond"`
	RecheckCond  string              `json:"Recheck Cond"`
	Filter       string              `json:"Filter"`
	Subplan      string              `json:"Subplan Name"`
	SortKeys     []string            `json:"Sort Key"`
	ActualRows   float64             `json:"Actual Rows"`
	ActualLoops  float64             `json:"Actual Loops"`
	SubplansGone *int                `json:"Subplans Removed"`
	Plans        []infra7302PlanNode `json:"Plans"`
}

func infra7302Nodes(plan json.RawMessage) ([]infra7302PlacedNode, error) {
	var documents []struct {
		Plan infra7302PlanNode `json:"Plan"`
	}
	if err := json.Unmarshal(plan, &documents); err != nil {
		return nil, err
	}
	var out []infra7302PlacedNode
	var walk func(node infra7302PlanNode, under, relation string)
	walk = func(node infra7302PlanNode, under, relation string) {
		if strings.HasPrefix(node.Subplan, "CTE ") {
			under = node.Subplan
		}
		if node.Relation != "" {
			relation = node.Relation
		}
		out = append(out, infra7302PlacedNode{node: node, under: under, relation: relation})
		for _, child := range node.Plans {
			walk(child, under, relation)
		}
	}
	for _, document := range documents {
		walk(document.Plan, "", "")
	}
	return out, nil
}

type infra7302PlacedNode struct {
	node     infra7302PlanNode
	under    string
	relation string
}

func (n infra7302PlacedNode) executed() bool { return n.node.ActualLoops > 0 }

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

func infra7302Verdict(problems []string) string {
	if len(problems) == 0 {
		return "pass"
	}
	return "FAIL: " + strings.Join(problems, "; ")
}

func infra7302Hash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func infra7302Post(t *testing.T, marker string, value any) {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode a %s line: %v", marker, err)
	}
	fmt.Printf("%s %s\n", marker, encoded)
}

func infra7302Contains(text string, names ...string) bool {
	return slices.ContainsFunc(names, func(name string) bool { return strings.Contains(text, name) })
}
