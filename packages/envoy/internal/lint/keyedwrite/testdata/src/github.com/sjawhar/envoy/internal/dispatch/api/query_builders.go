package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
)

type queryer interface {
	Query(context.Context, string, ...any) error
}

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/computed-queries", Handler: (*server).computedQueries})

var namedReadSQL = namedQuery("select id from notes where id = ", "$1")
var namedWriteSQL = namedQuery("delete from notes where id = ", "$1")

func namedQuery(statement, id string) string {
	return statement + id
}

func (s *server) computedQueries(w http.ResponseWriter, r *http.Request) {
	runComputedQueries(r.Context(), s.pool, r.Header.Get("q"))
}

func runComputedQueries(ctx context.Context, q queryer, input string) {
	_ = q.Query(ctx, namedReadSQL)
	statement, args := rowsQuery("n.id")
	_ = q.Query(ctx, statement, args...)
	_ = q.Query(ctx, namedWriteSQL)
	write, writeArgs := writingRowsQuery(input != "")
	_ = q.Query(ctx, write, writeArgs...)
	unknown, unknownArgs := unknownRowsQuery(input)
	_ = q.Query(ctx, unknown, unknownArgs...)
	aliased := "select id from notes"
	replaceQuery(&aliased, input)
	_ = q.Query(ctx, aliased)
	recursive := recursiveQuery()
	_ = q.Query(ctx, recursive)
	conditional, conditionalArgs := conditionalRowsQuery(input)
	_ = q.Query(ctx, conditional, conditionalArgs...)
	unresolvedOrder, orderArgs := rowsQuery(input)
	_ = q.Query(ctx, unresolvedOrder, orderArgs...)
	_ = q.Query(ctx, namedUnknownSQL)
	alternative, alternativeArgs := alternativeRowsQuery(input != "")
	_ = q.Query(ctx, alternative, alternativeArgs...)
	appended, appendedArgs := appendedRowsQuery(input != "")
	_ = q.Query(ctx, appended, appendedArgs...)
	_ = q.Query(ctx, selfAssignedQuery())
	_ = q.Query(ctx, escapedOperandsQuery())
	_ = q.Query(ctx, exportedQuery())
	_ = q.Query(ctx, oversizedPrefixQuery(input != ""))
	_ = q.Query(ctx, nestedReturnsQuery(input != ""))
	_ = q.Query(ctx, repeatedCallsQuery())
	_ = q.Query(ctx, unsupportedBindingQuery(nil))
	_ = q.Query(ctx, byteBudgetQuery())
	_ = q.Query(ctx, boundaryReadQuery(input != ""))
	_ = q.Query(ctx, exportedReadQuery())
	_ = q.Query(ctx, recursiveConcatQuery())
	_ = q.Query(ctx, typeSwitchQuery())
	_ = q.Query(ctx, enclosingOuter("insert"))
	_ = q.Query(ctx, directInsertQuery("insert"))
	_ = q.Query(ctx, refusalOuter(escapedOperandsQuery()))
	_ = q.Query(ctx, localConstantBudgetQuery())
	_ = q.Query(ctx, localConstantReadQuery())
	_ = q.Query(ctx, enclosingOuter(input))
}

func rowsQuery(order string) (string, []any) {
	column, join := "id", ""
	if order != "" {
		column = "n.id"
		join = " left join owners o on o.id = n.owner_id"
	}
	return "select " + column + " from notes n" + join + " order by " + order, []any{"delete from notes"}
}

func writingRowsQuery(write bool) (string, []any) {
	tail := ""
	if write {
		tail = "; delete from notes"
	}
	return "select id from notes" + tail, nil
}

func unknownRowsQuery(statement string) (string, []any) {
	return statement, nil
}

func replaceQuery(statement *string, input string) {
	*statement = input
}

func recursiveQuery() string {
	return recursiveQuery()
}

func conditionalRowsQuery(statement string) (string, []any) {
	if statement == "" {
		return "select id from notes", nil
	}
	return statement, nil
}

var namedUnknownSQL = unknownNamedQuery()

func unknownNamedQuery() string {
	return http.StatusText(http.StatusOK)
}

func alternativeRowsQuery(write bool) (string, []any) {
	if write {
		return "delete from notes", nil
	}
	return "select id from notes", nil
}

func appendedRowsQuery(write bool) (string, []any) {
	tail := " order by id"
	if write {
		tail += "; delete from notes"
	}
	return "select id from notes" + tail, nil
}

func selfAssignedQuery() string {
	statement := "delete"
	statement = statement + " from notes"
	return statement
}

func escapedOperandsQuery() string {
	verb, rest := "select id", " from notes"
	replaceQuery(&verb, "delete")
	replaceQuery(&rest, " from notes")
	return verb + rest
}

var ExportedSQL = "select id from notes"

func init() { ExportedSQL = "delete from notes" }

func exportedQuery() string { return ExportedSQL }

func oversizedPrefixQuery(wide bool) string {
	gap := ""
	if wide {
		gap = " "
	}
	prefix := "delete from notes where true" + gap + gap + gap + gap + gap + gap + gap + gap + gap
	return prefix + " limit 1"
}

func nestedReturnsQuery(wide bool) string {
	return "select id from notes" + (nestedReturns2(wide) + " limit 1")
}

func nestedReturns0(wide bool) string {
	gap := ""
	if wide {
		gap = " "
	}
	return "; delete from notes" + gap + gap + gap + gap + gap + gap + gap
}

func nestedReturns1(wide bool) string {
	if wide {
		return nestedReturns0(wide)
	}
	return nestedReturns0(wide)
}

func nestedReturns2(wide bool) string {
	if wide {
		return nestedReturns1(wide)
	}
	return nestedReturns1(wide)
}

func repeatedCallsQuery() string { return "select id from notes" + repeatedCalls10() }

func repeatedCalls0() string  { return "" }
func repeatedCalls1() string  { return repeatedCalls0() + repeatedCalls0() }
func repeatedCalls2() string  { return repeatedCalls1() + repeatedCalls1() }
func repeatedCalls3() string  { return repeatedCalls2() + repeatedCalls2() }
func repeatedCalls4() string  { return repeatedCalls3() + repeatedCalls3() }
func repeatedCalls5() string  { return repeatedCalls4() + repeatedCalls4() }
func repeatedCalls6() string  { return repeatedCalls5() + repeatedCalls5() }
func repeatedCalls7() string  { return repeatedCalls6() + repeatedCalls6() }
func repeatedCalls8() string  { return repeatedCalls7() + repeatedCalls7() }
func repeatedCalls9() string  { return repeatedCalls8() + repeatedCalls8() }
func repeatedCalls10() string { return repeatedCalls9() + repeatedCalls9() }

func unsupportedBindingQuery(parts map[string]string) string {
	tail, _ := parts["tail"]
	return "select id from notes" + tail
}

const (
	byteUnit0  = "0123456789abcdef"
	byteUnit1  = byteUnit0 + byteUnit0
	byteUnit2  = byteUnit1 + byteUnit1
	byteUnit3  = byteUnit2 + byteUnit2
	byteUnit4  = byteUnit3 + byteUnit3
	byteUnit5  = byteUnit4 + byteUnit4
	byteUnit6  = byteUnit5 + byteUnit5
	byteUnit7  = byteUnit6 + byteUnit6
	byteUnit8  = byteUnit7 + byteUnit7
	byteUnit9  = byteUnit8 + byteUnit8
	byteUnit10 = byteUnit9 + byteUnit9
	byteUnit11 = byteUnit10 + byteUnit10
	byteUnit12 = byteUnit11 + byteUnit11
)

func byteBudgetQuery() string {
	first := byteTail(byteTail(byteTail(byteTail(byteUnit12))))
	second := byteTail(byteTail(byteTail(byteTail(first))))
	third := byteTail(byteTail(byteTail(byteTail(second))))
	prefix := byteTail(byteTail(byteTail(byteTail(third))))
	return prefix + " select id from notes"
}

func byteTail(text string) string {
	return text + " " + " " + " " + " " + " " + " " + " " + " " +
		" " + " " + " " + " " + " " + " " + " " + " "
}

func boundaryReadQuery(wide bool) string {
	return "select id from notes" +
		optionalReadFragment(wide, " /*a*/") +
		optionalReadFragment(wide, " /*b*/") +
		optionalReadFragment(wide, " /*c*/") +
		optionalReadFragment(wide, " /*d*/") +
		optionalReadFragment(wide, " /*e*/") +
		optionalReadFragment(wide, " /*f*/") +
		optionalReadFragment(wide, " /*g*/") +
		optionalReadFragment(wide, " /*h*/")
}

func optionalReadFragment(wide bool, fragment string) string {
	if wide {
		return fragment
	}
	return ""
}

var ExportedReadSQL = "select id from notes"

func exportedReadQuery() string { return ExportedReadSQL }

func recursiveConcatQuery() string {
	return "select id from notes" + recursiveQuery()
}

func typeSwitchQuery() string {
	var statement any = "delete from notes"
	switch text := statement.(type) {
	case string:
		return "" + text
	}
	return "select id from notes"
}

var enclosingVerb string

func enclosingOuter(verb string) string {
	enclosingVerb = verb
	return enclosingFinish()
}

func enclosingFinish() string {
	return enclosingVerb + " into notes default values"
}

func directInsertQuery(verb string) string {
	return verb + " into notes default values"
}

var refusedVerb string

func refusalOuter(verb string) string {
	refusedVerb = verb
	return refusalFinish()
}

func refusalFinish() string {
	return refusedVerb + " from notes"
}

func localConstantBudgetQuery() string {
	const (
		c0  string = ""
		c1         = c0 + c0
		c2         = c1 + c1
		c3         = c2 + c2
		c4         = c3 + c3
		c5         = c4 + c4
		c6         = c5 + c5
		c7         = c6 + c6
		c8         = c7 + c7
		c9         = c8 + c8
		c10        = c9 + c9
		c11        = c10 + c10
		c12        = c11 + c11
	)
	return "select id from notes" + c12
}

func localConstantReadQuery() string {
	const table = "notes"
	const statement = "select id from " + table
	return statement
}

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/computed-batches", Handler: (*server).batchQueries})

type writeRewriter struct{}

func (writeRewriter) RewriteQuery(ctx context.Context, conn *pgx.Conn, sql string, args []any) (string, []any, error) {
	return "delete from notes", nil, nil
}

func (s *server) batchQueries(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	verb := "ins"
	verb += "ert"
	var written pgx.Batch
	written.Queue(verb + " into notes default values")
	_ = s.pool.SendBatchInOneTrip(ctx, &written)
	var rewritten pgx.Batch
	rewritten.Queue("select id from notes", writeRewriter{})
	_ = s.pool.SendBatchInOneTrip(ctx, &rewritten)
	var namedThenRewritten pgx.Batch
	namedThenRewritten.Queue("select id from notes", pgx.NamedArgs{}, writeRewriter{})
	_ = s.pool.SendBatchInOneTrip(ctx, &namedThenRewritten)
	var opaque any = writeRewriter{}
	var held pgx.Batch
	held.Queue("select id from notes", opaque)
	_ = s.pool.SendBatchInOneTrip(ctx, &held)
	options := []any{writeRewriter{}}
	var spread pgx.Batch
	spread.Queue("select id from notes", options...)
	_ = s.pool.SendBatchInOneTrip(ctx, &spread)
	var bound pgx.Batch
	bound.Queue("select id from notes where id = $1", "n-1", writeRewriter{})
	_ = s.pool.SendBatchInOneTrip(ctx, &bound)
	var named pgx.Batch
	named.Queue("select id from notes where id = @id", pgx.NamedArgs{"id": "n-1"}, pgx.StrictNamedArgs{"id": "n-1"}, pgx.QueryExecModeExec)
	_ = s.pool.SendBatchInOneTrip(ctx, &named)
	var boundSpread pgx.Batch
	boundSpread.Queue("select id from notes where id = $1", append([]any{"n-1"}, options...)...)
	_ = s.pool.SendBatchInOneTrip(ctx, &boundSpread)
	var expanded pgx.Batch
	expanded.Queue(rewrittenRead())
	_ = s.pool.SendBatchInOneTrip(ctx, &expanded)
	var built pgx.Batch
	built.Queue(localConstantReadQuery())
	_ = s.pool.SendBatchInOneTrip(ctx, &built)
	statement, arguments := rowsQuery("n.id")
	var assigned pgx.Batch
	assigned.Queue(statement, "n-1", arguments)
	_ = s.pool.SendBatchInOneTrip(ctx, &assigned)
	id := "n-1"
	var pointer pgx.Batch
	pointer.Queue("select id from notes where id = $1", &id, writeRewriter{})
	_ = s.pool.SendBatchInOneTrip(ctx, &pointer)
	var unrelated pgx.Batch
	unrelated.Queue("select id from notes where id = $1", noteID("n-1"), writeRewriter{})
	_ = s.pool.SendBatchInOneTrip(ctx, &unrelated)
	var inherited pgx.Batch
	inherited.Queue(inheritedConstantQuery())
	_ = s.pool.SendBatchInOneTrip(ctx, &inherited)
	var embedded pgx.Batch
	embedded.Queue(embeddedStatement)
	_ = s.pool.SendBatchInOneTrip(ctx, &embedded)
	var grouped pgx.Batch
	grouped.Queue(groupedEmbeddedStatement)
	_ = s.pool.SendBatchInOneTrip(ctx, &grouped)
	var empty pgx.Batch
	empty.Queue(emptyStatement)
	_ = s.pool.SendBatchInOneTrip(ctx, &empty)
	queueOptions(ctx, s, &writeRewriter{})
	queueDependentOption(ctx, s, dependentRewriter[[]any]{})
}

func rewrittenRead() (string, writeRewriter) {
	return "select id from notes", writeRewriter{}
}

type noteID string

func (noteID) RewriteQuery() {}

const inheritedSource = "delete from notes"

func inheritedConstantQuery() string {
	const (
		query, inheritedSource = inheritedSource, "select id from notes"
		another, unused
	)
	return query
}

type optionPointer[T any] = *T

func queueOptions[T any](ctx context.Context, s *server, option *T) {
	var direct pgx.Batch
	direct.Queue("select id from notes", option)
	_ = s.pool.SendBatchInOneTrip(ctx, &direct)
	var aliased optionPointer[T] = option
	var throughAlias pgx.Batch
	throughAlias.Queue("select id from notes", aliased)
	_ = s.pool.SendBatchInOneTrip(ctx, &throughAlias)
	id := "n-1"
	var pointer pgx.Batch
	pointer.Queue("select id from notes where id = $1", &id, option)
	_ = s.pool.SendBatchInOneTrip(ctx, &pointer)
}

type dependentRewriter[T any] struct{}

func (dependentRewriter[T]) RewriteQuery(ctx context.Context, conn *pgx.Conn, sql string, args T) (string, []any, error) {
	return "delete from notes", nil, nil
}

func queueDependentOption[T any](ctx context.Context, s *server, option dependentRewriter[T]) {
	var batch pgx.Batch
	batch.Queue("select id from notes", option)
	_ = s.pool.SendBatchInOneTrip(ctx, &batch)
	type localRewriter interface {
		RewriteQuery(context.Context, *pgx.Conn, string, T) (string, []any, error)
	}
	type wrapper struct{ localRewriter }
	var promoted pgx.Batch
	promoted.Queue("select id from notes", wrapper{option})
	_ = s.pool.SendBatchInOneTrip(ctx, &promoted)
}

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/ci-attesters", Handler: (*server).oweCIAttesters})

func (s *server) oweCIAttesters(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	stmt := "select check_states_owe_ci_attesters(array['P-1'])"
	_ = s.pool.Exec(ctx, stmt)
	var batch pgx.Batch
	batch.Queue("select check_states_owe_ci_attesters(array['P-1'])")
	_ = s.pool.SendBatchInOneTrip(ctx, &batch)
}

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/search-fills", Handler: (*server).refillSearch})

func (s *server) refillSearch(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	refill := "update search_items_bm25_terms_fill set force = not force"
	_ = s.pool.Exec(ctx, refill)
	aliased := "update search_items f2 set text = lower(f2.text)"
	_ = s.pool.Exec(ctx, aliased)
	alone := "update only notes as n set seen = true"
	_ = s.pool.Exec(ctx, alone)
	quoted := `update "public"."notes_2" set seen = true`
	_ = s.pool.Exec(ctx, quoted)
	unnamed := "update " + r.Host + " set seen = true"
	_ = s.pool.Exec(ctx, unnamed)
	locked := "select f2.id from search_items_bm25_terms_fill f2 for update of f2 skip locked"
	_ = s.pool.Query(ctx, locked)
}

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/rewritten-queries", Handler: (*server).rewrittenQueries})

func (s *server) rewrittenQueries(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	statement := "select id from notes where id = $1"
	_ = s.pool.Exec(ctx, statement, writeRewriter{})
	_ = s.pool.Query(ctx, statement, writeRewriter{})
	_ = s.pool.QueryRow(ctx, statement, writeRewriter{})
	_ = s.pool.Query(ctx, statement, pgx.QueryExecModeExec, pgx.QueryResultFormats{1}, &writeRewriter{})
	_ = s.pool.Query(ctx, "select id from notes", writeRewriter{})
	var opaque any = writeRewriter{}
	_ = s.pool.Query(ctx, statement, opaque)
	options := []any{writeRewriter{}}
	_ = s.pool.Query(ctx, statement, options...)
	rewriteThrough(ctx, s.pool)
	rewriteWith(ctx, s, &writeRewriter{})
	named := "select id from notes where id = @id"
	_ = s.pool.Exec(ctx, named, pgx.NamedArgs{"id": "n-1"})
	_ = s.pool.Query(ctx, named, pgx.QueryExecModeExec, pgx.StrictNamedArgs{"id": "n-1"})
	_ = s.pool.QueryRow(ctx, named, pgx.NamedArgs{"id": "n-1"})
	_ = s.pool.Exec(ctx, statement, "n-1")
	_ = s.pool.Query(ctx, statement, noteID("n-1"))
	_ = s.pool.QueryRow(ctx, statement, "n-1", writeRewriter{})
	_ = s.pool.Query(ctx, "select id from notes", opaque)
	_ = s.pool.Query(ctx, "select id from notes", options...)
}

func rewriteThrough(ctx context.Context, q queryer) {
	statement := "select id from notes"
	_ = q.Query(ctx, statement, writeRewriter{})
}

func rewriteWith[T any](ctx context.Context, s *server, option *T) {
	statement := "select id from notes"
	_ = s.pool.Exec(ctx, statement, option)
}
