package storetest

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// CombineTracers composes query and batch tracers on one Traced pool. Callbacks run in
// argument order, so put a recorder before a tracer that pauses at statement end.
func CombineTracers(tracers ...pgx.QueryTracer) pgx.QueryTracer {
	return multitracer.New(tracers...)
}

type statementRequest struct{}

// MarkStatements tags a request's context for StatementTrace and StatementPause. Use a
// distinct nonempty name for each request sharing a traced pool. Unmarked work is ignored.
func MarkStatements(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, statementRequest{}, name)
}

// TracedStatement is one query or batch entry, with the request and backend that sent it.
// Err is set when pgx reports the statement's result. Bind arguments keep their Go types.
type TracedStatement struct {
	Request string
	PID     uint32
	SQL     string
	Args    []any
	Err     error
}

func tracedStatement(ctx context.Context, conn *pgx.Conn, sql string, args []any) TracedStatement {
	name, _ := ctx.Value(statementRequest{}).(string)
	return TracedStatement{Request: name, PID: conn.PgConn().PID(), SQL: sql, Args: args}
}

// StatementTrace records marked queries and batches in send order. In particular, a
// ledger's commit batch is recorded where it is sent, not when the ledger queues it.
// An error can stop Postgres executing later entries of a batch already sent to it.
type StatementTrace struct {
	mu         sync.Mutex
	statements []TracedStatement
}

type tracedIndex struct{}
type tracedBatch struct{ next, end int }

func (r *StatementTrace) append(statement TracedStatement) {
	statement.Args = slices.Clone(statement.Args)
	r.statements = append(r.statements, statement)
}

func (r *StatementTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s := tracedStatement(ctx, conn, data.SQL, data.Args)
	if s.Request == "" {
		return ctx
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	index := len(r.statements)
	r.append(s)
	return context.WithValue(ctx, tracedIndex{}, index)
}

func (r *StatementTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if index, ok := ctx.Value(tracedIndex{}).(int); ok && data.Err != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.statements[index].Err = data.Err
	}
}

func (r *StatementTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	name, _ := ctx.Value(statementRequest{}).(string)
	if name == "" {
		return ctx
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	first := len(r.statements)
	for _, query := range data.Batch.QueuedQueries {
		r.append(tracedStatement(ctx, conn, query.SQL, query.Arguments))
	}
	return context.WithValue(ctx, tracedBatch{}, &tracedBatch{next: first, end: len(r.statements)})
}

func (r *StatementTrace) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if batch, ok := ctx.Value(tracedBatch{}).(*tracedBatch); ok && batch.next < batch.end {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.statements[batch.next].Err = data.Err
		batch.next++
	}
}

func (r *StatementTrace) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchEndData) {
	if batch, ok := ctx.Value(tracedBatch{}).(*tracedBatch); ok && batch.next < batch.end && data.Err != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.statements[batch.next].Err = data.Err
	}
}

// Statements snapshots all statements for name, including any outside its transactions.
func (r *StatementTrace) Statements(name string) []TracedStatement {
	r.mu.Lock()
	defer r.mu.Unlock()
	var statements []TracedStatement
	for _, s := range r.statements {
		if s.Request == name {
			statements = append(statements, s)
		}
	}
	return statements
}

// Transactions splits the request's statements by BEGIN and the corresponding COMMIT or
// ROLLBACK on each backend. It includes an in-flight transaction if the request has not
// answered. Queries made outside the transaction do not enter its lock order.
func (r *StatementTrace) Transactions(name string) [][]TracedStatement {
	var transactions [][]TracedStatement
	active := map[uint32]int{}
	for _, s := range r.Statements(name) {
		sql := normalizedSQL(s.SQL)
		if sql == "begin" || strings.HasPrefix(sql, "begin ") {
			active[s.PID] = len(transactions)
			transactions = append(transactions, nil)
		}
		if index, ok := active[s.PID]; ok {
			transactions[index] = append(transactions[index], s)
			if sql == "commit" || sql == "rollback" {
				delete(active, s.PID)
			}
		}
	}
	return transactions
}

// StatementPause stops a marked request at the end of its first matching successful
// standalone query. Other requests can keep using the pool. For a schedule with more
// than one pause, compose pauses with disjoint match predicates (CombineTracers).
// It deliberately does not pause batch entries: a later entry may already be executing.
type StatementPause struct {
	match    func(TracedStatement) bool
	arrived  chan TracedStatement
	released chan struct{}
	claimed  bool
	mu       sync.Mutex
	release  sync.Once
}

type pauseQuery struct{ pause *StatementPause }

// NewStatementPause matches the first successful standalone statement selected by match.
// The caller must defer Release and should use a bounded context for the marked request.
func NewStatementPause(match func(TracedStatement) bool) *StatementPause {
	return &StatementPause{match: match, arrived: make(chan TracedStatement, 1), released: make(chan struct{})}
}

// Arrived delivers the paused statement once it has completed on Postgres.
func (p *StatementPause) Arrived() <-chan TracedStatement { return p.arrived }

// Release lets the paused request proceed. It is safe to call more than once.
func (p *StatementPause) Release() { p.release.Do(func() { close(p.released) }) }

func (p *StatementPause) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s := tracedStatement(ctx, conn, data.SQL, data.Args)
	if s.Request == "" || !p.match(s) {
		return ctx
	}
	return context.WithValue(ctx, pauseQuery{p}, s)
}

func (p *StatementPause) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	s, ok := ctx.Value(pauseQuery{p}).(TracedStatement)
	if !ok || data.Err != nil {
		return
	}
	p.mu.Lock()
	if p.claimed {
		p.mu.Unlock()
		return
	}
	p.claimed = true
	p.mu.Unlock()
	p.arrived <- s
	select {
	case <-p.released:
	case <-ctx.Done():
	}
}

// StatementClass names the SQL effect a lock-order test checks. A statement can name
// several advisory keys or write tables (for example, in a writable CTE).
type StatementClass string

const (
	PlainRead      StatementClass = "read"
	TransactionSQL StatementClass = "transaction"
	DependencyLock StatementClass = "dependency lock"
	RankLock       StatementClass = "rank lock"
	ProjectLock    StatementClass = "project owner lock"
	IssueLock      StatementClass = "issue owner lock"
	AdvisoryLock   StatementClass = "other advisory lock"
	RowLock        StatementClass = "row lock"
	RowWrite       StatementClass = "write"
)

// StatementEffect is the classification of a TracedStatement. Keys are namespaced so
// a one-key advisory lock never compares equal to a two-key one. Owners holds the
// unhashed names (e.g. issue:CORE-2); Tables holds the targets of SQL writes. The
// statement's arguments hold the bind values, including the rows named by those writes.
type StatementEffect struct {
	Class  StatementClass
	Keys   []string
	Owners []string
	Tables []string
}

var (
	sqlComments = regexp.MustCompile(`(?s)/\*.*?\*/|--[^\n]*`)
	sqlStrings  = regexp.MustCompile(`'(?:[^']|'')*'`)
	writeTable  = regexp.MustCompile(`\b(?:insert into|update|delete from) (?:only )?([a-z_][a-z_0-9.]*)`)
	rowLockSQL  = regexp.MustCompile(`\bfor (?:no key update|key share|update|share)\b`)

	boardRankLock = normalizedSQL(advisorystore.IssueRank.Statements[0].SQL)
	// The issue-rank row's second statement takes the rank locks of several projects at once.
	boardRanksLock           = normalizedSQL(advisorystore.IssueRank.Statements[1].SQL)
	priorityRankLock         = normalizedSQL(advisorystore.PriorityRank.Statements[0].SQL)
	projectDependencyLock    = normalizedSQL(advisorystore.ProjectIssueDependencies.Statements[0].SQL)
	deploymentDependencyLock = normalizedSQL(advisorystore.DeploymentIssueDependencies.Statements[0].SQL)
	specTermsLock            = normalizedSQL(advisorystore.SpecTerms.Statements[0].SQL)
	documentRoomLock, _      = advisorystore.LockDocumentRoom("", advisorystore.Exclusive, advisorystore.Transaction).SQL()
)

func normalizedSQL(sql string) string {
	return strings.Join(strings.Fields(strings.ToLower(sqlComments.ReplaceAllString(sql, " "))), " ")
}

// ClassifyStatement recognises Dispatch's advisory-lock SQL and SQL row effects.
func ClassifyStatement(s TracedStatement) StatementEffect {
	sql := normalizedSQL(s.SQL)
	switch sql {
	case advisorystore.OwnerLockStatement, advisorystore.OwnersLockShared, advisorystore.OwnersTryLock:
		if len(s.Args) > 1 {
			keys, _ := s.Args[1].([]string)
			return ownerEffect(keys)
		}
	case advisorystore.OwnerWriteLock:
		return ownerEffect([]string{statementArg(s.Args, 1)})
	case projectDependencyLock:
		return StatementEffect{Class: DependencyLock, Keys: []string{"dependency:" + statementArg(s.Args, 0)}}
	case deploymentDependencyLock:
		return StatementEffect{Class: DependencyLock, Keys: []string{"dependency:deployment"}}
	case boardRankLock:
		return StatementEffect{Class: RankLock, Keys: []string{"hashtext:" + advisorystore.IssueRank.Key.First.Text + statementArg(s.Args, 0)}}
	case boardRanksLock:
		// One key per bound project. PostgreSQL tries numeric keys in the order its plan proves.
		var projects []string
		if len(s.Args) > 0 {
			projects, _ = s.Args[0].([]string)
		}
		effect := StatementEffect{Class: RankLock}
		for _, project := range projects {
			effect.Keys = append(effect.Keys, "hashtext:"+advisorystore.IssueRank.Key.First.Text+project)
		}
		return effect
	case priorityRankLock:
		return StatementEffect{Class: RankLock, Keys: []string{"hashtext:" + advisorystore.PriorityRank.Key.First.Text}}
	case specTermsLock:
		return StatementEffect{Class: AdvisoryLock, Keys: []string{"hashtext:spec-terms:" + statementArg(s.Args, 0)}}
	case documentRoomLock:
		return StatementEffect{Class: AdvisoryLock, Keys: []string{"hashtext:" + statementArg(s.Args, 0)}}
	}

	// Find writes inside WITH as well as at the statement head, but do not count
	// FOR UPDATE or ON CONFLICT DO UPDATE as a second write target.
	words := sqlStrings.ReplaceAllString(sql, "?")
	writes := rowLockSQL.ReplaceAllString(strings.ReplaceAll(words, "do update ", ""), " ")
	var tables []string
	for _, match := range writeTable.FindAllStringSubmatch(writes, -1) {
		tables = append(tables, match[1])
	}
	switch {
	case len(tables) != 0:
		return StatementEffect{Class: RowWrite, Tables: tables}
	case rowLockSQL.MatchString(words):
		return StatementEffect{Class: RowLock}
	case advisorystore.HasAdvisoryBuiltin(words):
		return StatementEffect{Class: AdvisoryLock, Keys: []string{fmt.Sprintf("advisory:%s:%v", sql, s.Args)}}
	case sql == "begin" || sql == "commit" || sql == "rollback" || strings.HasPrefix(sql, "begin "):
		return StatementEffect{Class: TransactionSQL}
	default:
		return StatementEffect{Class: PlainRead}
	}
}

// RankTrySQL is the registered equal-path statement: the issue-rank row's tried take.
func RankTrySQL() string {
	for _, statement := range advisorystore.IssueRank.Statements {
		if statement.Mode == advisorystore.Tried {
			return statement.SQL
		}
	}
	return ""
}

// RequireRankTryKeyOrder inspects PostgreSQL's plan of the registered equal-path statement.
// The volatile try call must consume numeric keys after sorting and deduplication.
func RequireRankTryKeyOrder(t testing.TB, ctx context.Context, q advisorystore.RowQuerier, projects []string) {
	t.Helper()
	if !CheckRankTryKeyOrder(t, ctx, q, RankTrySQL(), projects) {
		t.FailNow()
	}
}

// CheckRankTryKeyOrder is RequireRankTryKeyOrder's check of sql, a statement of the registered
// one's shape, over projects. It answers whether the plan's volatile try call consumes numeric
// keys after sorting and deduplication, and reports a plan whose call does not through Errorf,
// which is what a control reads (explaintest.RequireControlFails).
func CheckRankTryKeyOrder(t testing.TB, ctx context.Context, q advisorystore.RowQuerier, sql string, projects []string) bool {
	t.Helper()
	var raw json.RawMessage
	if err := q.QueryRow(ctx, "explain (verbose, format json) "+sql, projects).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	type node struct {
		Type     string   `json:"Node Type"`
		Strategy string   `json:"Strategy"`
		Output   []string `json:"Output"`
		SortKey  []string `json:"Sort Key"`
		GroupKey []string `json:"Group Key"`
		Plans    []node   `json:"Plans"`
	}
	var plans []struct{ Plan node }
	if err := json.Unmarshal(raw, &plans); err != nil {
		t.Fatal(err)
	}
	valid := false
	if len(plans) == 1 && len(plans[0].Plan.Plans) == 1 {
		root := plans[0].Plan
		keys := root.Plans[0]
		numeric := func(terms []string) bool {
			return len(terms) == 1 && strings.Contains(terms[0], "hashtext(") &&
				strings.Contains(terms[0], advisorystore.IssueRank.Key.First.Text) && strings.Contains(terms[0], "::bigint")
		}
		if strings.Count(strings.Join(root.Output, " "), "pg_try_advisory_xact_lock") == 1 && len(keys.Plans) == 1 {
			child := keys.Plans[0]
			// PostgreSQL can group already sorted keys, or sort the result of hash grouping.
			valid = keys.Type == "Aggregate" && keys.Strategy == "Sorted" && numeric(keys.GroupKey) &&
				child.Type == "Sort" && slices.Equal(keys.GroupKey, child.SortKey) ||
				keys.Type == "Sort" && numeric(keys.SortKey) && child.Type == "Aggregate" && slices.Equal(keys.SortKey, child.GroupKey)
			valid = valid && !strings.Contains(strings.Join(keys.Output, " ")+strings.Join(child.Output, " "), "pg_try_advisory_xact_lock")
		}
	}
	if !valid {
		t.Errorf("try-lock call must consume sorted distinct bigint keys: %s", raw)
		return false
	}
	t.Logf("PostgreSQL equal-path try-lock plan: %s", raw)
	return true
}

func statementArg(args []any, index int) string {
	if len(args) <= index {
		return ""
	}
	s, _ := args[index].(string)
	return s
}

func ownerEffect(owners []string) StatementEffect {
	effect := StatementEffect{Class: AdvisoryLock, Owners: owners}
	for _, owner := range owners {
		effect.Keys = append(effect.Keys, fmt.Sprintf("%d:hashtext:%s", store.OwnerLockNamespace, owner))
		switch {
		case strings.HasPrefix(owner, "issue:"):
			effect.Class = IssueLock
		case strings.HasPrefix(owner, "project:") && effect.Class != IssueLock:
			effect.Class = ProjectLock
		}
	}
	return effect
}

// String gives the whitespace-normalized SQL and bind arguments for diagnostics.
func (s TracedStatement) String() string {
	return fmt.Sprintf("%s args=%v", normalizedSQL(s.SQL), s.Args)
}

// BackendWaitsFor reports whether waiter has an ungranted lock blocked by holder.
// Use a separate pool: a connection paused by StatementPause cannot query pg_locks.
func BackendWaitsFor(ctx context.Context, pool *store.Pool, waiter, holder uint32) (bool, error) {
	blockers, err := BackendLockBlockers(ctx, pool, []uint32{waiter})
	return slices.Contains(blockers[waiter], holder), err
}

// BackendLockBlockers reads the current blockers of the given backends in one
// query. Use a separate pool from the backends whose locks the test inspects.
func BackendLockBlockers(ctx context.Context, pool *store.Pool, pids []uint32) (map[uint32][]uint32, error) {
	rows, err := pool.Query(ctx, `
		select pid, pg_blocking_pids(pid)
		from (
			select distinct pid from pg_locks join pg_stat_activity using (pid)
			where not granted and datname = current_database() and pid = any($1)
		) as waiting
	`, pids)
	if err != nil {
		return nil, fmt.Errorf("inspect backend locks for %v: %w", pids, err)
	}
	defer rows.Close()
	blockers := make(map[uint32][]uint32)
	for rows.Next() {
		var pid uint32
		var heldBy []uint32
		if err := rows.Scan(&pid, &heldBy); err != nil {
			return nil, fmt.Errorf("scan backend lock blockers: %w", err)
		}
		blockers[pid] = heldBy
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read backend locks for %v: %w", pids, err)
	}
	return blockers, nil
}
