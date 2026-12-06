package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	pg "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/sjawhar/envoy/internal/dispatch/sourcetest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// fillBatchLockReader is TestACopiedProjectNeverOutlivesItsSource/every_fill_batch_locks_its_tables_first's
// reading of a batch of the fill of INFRA-7591's copied projects (plan section 6, "Order"; section
// 12 reads it "by the SQL of each table's batch"): from the SQL of each statement the batch sends,
// by PostgreSQL's own parser, and from the body of each function of schema public those statements
// call, following every call down, SQL-standard, SQL-string and PL/pgSQL bodies alike, it reads
// each table a statement locks and the mode it needs: row exclusive for the table an update, an
// insert or a delete writes, row share for each table whose rows a locking clause locks, access
// share for each other table it reads. Each must be named, in that mode or a stronger one, by the
// batch's own `lock table … nowait` statements, which come before any row lock; each lock clause
// must carry nowait or skip locked, and each lock statement nowait. A body it cannot read, a
// PL/pgSQL EXECUTE of a string built at run time among them, is a problem, not a body left out.
// The triggers the batch's update fires are not read: what section 7 keeps running on a copy-only
// update is the guards' (T2), and the fill names their reads in ruleProjectCatalogReads.
type fillBatchLockReader struct {
	t        *testing.T
	database *store.Store
	bodies   map[string][]*pg.ParseResult
	unread   map[string][]string
}

func newFillBatchLockReader(t *testing.T, database *store.Store) *fillBatchLockReader {
	return &fillBatchLockReader{t: t, database: database, bodies: map[string][]*pg.ParseResult{}, unread: map[string][]string{}}
}

// The lock modes the reader compares, as LockStmt.mode numbers them (PostgreSQL's LOCKMODE).
const (
	fillAccessShare  = 1
	fillRowShare     = 2
	fillRowExclusive = 3
)

var fillLockModeNames = map[int]string{fillAccessShare: "access share", fillRowShare: "row share", fillRowExclusive: "row exclusive"}

// problems is each table the batch's statements lock that its lock statements do not name in the
// mode it needs, each lock clause that may wait, and each statement the parser refuses.
func (r *fillBatchLockReader) problems(table store.RuleProjectFillTablePlan) []string {
	named, need := map[string]int{}, map[string]int{}
	var problems []string
	followed := map[string]bool{}
	for _, statement := range table.Statements {
		tree, err := sourcetest.ParseSQL(statement.SQL)
		if err != nil {
			problems = append(problems, fmt.Sprintf("the parser refuses %q: %v", statement.SQL, err))
			continue
		}
		for _, raw := range tree.Stmts {
			if lock := raw.Stmt.GetLockStmt(); lock != nil {
				if !lock.Nowait {
					problems = append(problems, fmt.Sprintf("%q waits for its table lock: it carries no nowait", statement.SQL))
				}
				for _, relation := range lock.Relations {
					name := qualifiedRelation(relation.GetRangeVar())
					named[name] = max(named[name], int(lock.Mode))
				}
				continue
			}
			problems = append(problems, r.collect(raw.Stmt.ProtoReflect(), need, followed)...)
		}
	}
	for _, relation := range slices.Sorted(maps.Keys(need)) {
		if named[relation] < need[relation] {
			held := "no mode"
			if named[relation] > 0 {
				held = fillLockModeNames[named[relation]]
			}
			problems = append(problems, fmt.Sprintf("its statements lock %s in %s mode and its lock statements name it in %s", relation, fillLockModeNames[need[relation]], held))
		}
	}
	return problems
}

// collect reads each table node locks into need, follows each function of schema public it calls
// once, and answers each lock clause of it that may wait.
func (r *fillBatchLockReader) collect(node protoreflect.Message, need map[string]int, followed map[string]bool) []string {
	var problems []string
	ctes := map[string]bool{}
	lockAliases := map[*pg.RangeVar]bool{}
	sourcetest.WalkSQL(node, func(m protoreflect.Message) {
		switch n := m.Interface().(type) {
		case *pg.CommonTableExpr:
			ctes[n.Ctename] = true
		case *pg.LockingClause:
			// LockedRels names aliases in an OF clause, not tables read by FROM.
			for _, locked := range n.LockedRels {
				lockAliases[locked.GetRangeVar()] = true
			}
		}
	})
	sourcetest.WalkSQL(node, func(m protoreflect.Message) {
		switch n := m.Interface().(type) {
		case *pg.SelectStmt:
			if len(n.LockingClause) == 0 {
				return
			}
			aliases := map[string]string{}
			for _, item := range n.FromClause {
				sourcetest.WalkSQL(item.ProtoReflect(), func(m protoreflect.Message) {
					switch from := m.Interface().(type) {
					case *pg.RangeSubselect:
						// Not a relation of this select's own FROM; its own select is read apart.
					case *pg.RangeVar:
						alias := from.Relname
						if from.Alias != nil && from.Alias.Aliasname != "" {
							alias = from.Alias.Aliasname
						}
						aliases[alias] = qualifiedRelation(from)
					}
				})
			}
			for _, item := range n.LockingClause {
				clause := item.GetLockingClause()
				if clause.WaitPolicy != pg.LockWaitPolicy_LockWaitError && clause.WaitPolicy != pg.LockWaitPolicy_LockWaitSkip {
					problems = append(problems, fmt.Sprintf("a lock clause of %v waits: it carries neither nowait nor skip locked", clause.LockedRels))
				}
				if len(clause.LockedRels) == 0 {
					for _, relation := range aliases {
						need[relation] = max(need[relation], fillRowShare)
					}
					continue
				}
				for _, locked := range clause.LockedRels {
					if relation, ok := aliases[locked.GetRangeVar().GetRelname()]; ok {
						need[relation] = max(need[relation], fillRowShare)
					}
				}
			}
		case *pg.UpdateStmt:
			relation := qualifiedRelation(n.Relation)
			need[relation] = max(need[relation], fillRowExclusive)
		case *pg.DeleteStmt:
			relation := qualifiedRelation(n.Relation)
			need[relation] = max(need[relation], fillRowExclusive)
		case *pg.InsertStmt:
			relation := qualifiedRelation(n.Relation)
			need[relation] = max(need[relation], fillRowExclusive)
		case *pg.RangeVar:
			if lockAliases[n] {
				return
			}
			if n.Schemaname == "" && ctes[n.Relname] {
				return
			}
			relation := qualifiedRelation(n)
			need[relation] = max(need[relation], fillAccessShare)
		case *pg.FuncCall:
			var parts []string
			for _, name := range n.Funcname {
				parts = append(parts, name.GetString_().GetSval())
			}
			if len(parts) == 0 || (len(parts) == 2 && parts[0] != "public") {
				return
			}
			function := parts[len(parts)-1]
			if followed[function] {
				return
			}
			followed[function] = true
			bodies, unread := r.body(function)
			problems = append(problems, unread...)
			for _, body := range bodies {
				for _, raw := range body.Stmts {
					problems = append(problems, r.collect(raw.Stmt.ProtoReflect(), need, followed)...)
				}
			}
		}
	})
	return problems
}

// body is the parse of each statement of each definition of the function of schema public named
// function, none for a function of no other schema, and a problem for each body it cannot read: a
// SQL-standard body as PostgreSQL's parser reads its definition, a SQL body written as a string as
// it reads that string, and a PL/pgSQL body by its own parser, each statement and expression of
// which is read as SQL. A PL/pgSQL EXECUTE of a string built at run time names no table this
// reading can see, so it is a problem rather than a statement left out.
func (r *fillBatchLockReader) body(function string) ([]*pg.ParseResult, []string) {
	r.t.Helper()
	if bodies, ok := r.bodies[function]; ok {
		return bodies, r.unread[function]
	}
	type definition struct{ text, language, source string }
	rows, err := r.database.Pool.Query(context.Background(), `
		select pg_get_functiondef(p.oid), l.lanname::text, case when p.prosqlbody is null then p.prosrc else '' end
		from pg_proc p join pg_language l on l.oid = p.prolang
		where p.pronamespace = 'public'::regnamespace and p.proname = $1 and p.prokind = 'f'`, function)
	if err != nil {
		r.t.Fatal(err)
	}
	var definitions []definition
	for rows.Next() {
		var d definition
		if err := rows.Scan(&d.text, &d.language, &d.source); err != nil {
			r.t.Fatal(err)
		}
		definitions = append(definitions, d)
	}
	rows.Close()
	var bodies []*pg.ParseResult
	var unread []string
	read := func(sql string) bool {
		tree, err := sourcetest.ParseSQL(sql)
		if err != nil {
			return false
		}
		bodies = append(bodies, tree)
		return true
	}
	for _, d := range definitions {
		switch {
		case d.language == "plpgsql":
			parsed, err := pgquery.ParsePlPgSqlToJSON(d.text)
			if err != nil {
				unread = append(unread, fmt.Sprintf("public.%s's PL/pgSQL body cannot be read: %v", function, err))
				continue
			}
			var tree any
			if err := json.Unmarshal([]byte(parsed), &tree); err != nil {
				r.t.Fatal(err)
			}
			for _, query := range plpgsqlQueries(tree, &unread, function) {
				// An assignment's query keeps its target ("v := expression"); its expression is
				// what reads.
				expression := query
				if _, value, ok := strings.Cut(query, ":="); ok {
					expression = value
				}
				if !read(query) && !read("select "+expression) {
					unread = append(unread, fmt.Sprintf("public.%s's PL/pgSQL statement %q cannot be read as SQL", function, query))
				}
			}
		case d.language == "sql" && d.source != "":
			if !read(d.source) {
				unread = append(unread, fmt.Sprintf("public.%s's SQL body cannot be read", function))
			}
		case d.language == "sql":
			if !read(d.text) {
				unread = append(unread, fmt.Sprintf("public.%s's definition cannot be read", function))
			}
		default:
			unread = append(unread, fmt.Sprintf("public.%s is written in %s, whose body this reading cannot follow", function, d.language))
		}
	}
	r.bodies[function], r.unread[function] = bodies, unread
	return bodies, unread
}

// plpgsqlQueries is each SQL text of a PL/pgSQL function's parse (ParsePlPgSqlToJSON): the query
// of each expression and statement, and a problem for each EXECUTE of a string built at run time.
func plpgsqlQueries(node any, unread *[]string, function string) []string {
	var queries []string
	switch n := node.(type) {
	case map[string]any:
		for key, value := range n {
			if key == "PLpgSQL_stmt_dynexecute" {
				*unread = append(*unread, fmt.Sprintf("public.%s runs EXECUTE of a string built at run time, whose tables this reading cannot see", function))
			}
			if query, ok := value.(string); ok && key == "query" {
				queries = append(queries, query)
				continue
			}
			queries = append(queries, plpgsqlQueries(value, unread, function)...)
		}
	case []any:
		for _, value := range n {
			queries = append(queries, plpgsqlQueries(value, unread, function)...)
		}
	}
	return queries
}

// qualifiedRelation names a relation by its schema, public where it names none.
func qualifiedRelation(relation *pg.RangeVar) string {
	schema := relation.GetSchemaname()
	if schema == "" {
		schema = "public"
	}
	return schema + "." + relation.GetRelname()
}
