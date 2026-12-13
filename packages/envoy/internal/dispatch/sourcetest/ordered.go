package sourcetest

import (
	"encoding/json"
	"iter"
	"regexp"
	"slices"
	"strings"
	"testing"

	pg "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// LookupPrefix names P2's lookups, the functions whose pg_depend says which columns a copy
// follows.
const LookupPrefix = "dispatch_rule_project_of_"

// CascadeSource is one row of plan section 5's table "The sources at the base": the tables a
// delete of the source sets, and the columns whose update starts a cascade, with the tables that
// cascade sets. An insert's cascade only fills empty copies and skips a locked row (section 5,
// "A common lock order for several rows"), so it needs no order and has no field here.
type CascadeSource struct {
	Deleted, Followed, Updated []string
}

// throughADocument stands for group D in PlanCascadeSources; cascadeSources reads its tables
// from the base's viewer policies that call dispatch_artifact_visible.
const throughADocument = "<group D>"

// PlanCascadeSources is plan section 5's source table. CascadeTables reads it only while the
// head holds no lookup, so before T2 builds them the inventory still knows the cascades a
// production write starts; once the lookups exist, their pg_depend replaces it. workflow_nodes'
// rule_project is followed because workflow_tuples' lookup reads it (section 6, "Order").
var PlanCascadeSources = map[string]CascadeSource{
	"issues": {
		Deleted:  []string{"refs", "priority_tuples", "workflow_nodes", "search_term_queue", "comment_watermarks", "embedding_issue_sources", "search_coverage_issues", "pull_request_attribution_moves"},
		Followed: []string{"key", "project_key"},
		Updated:  []string{"artifacts"},
	},
	"artifacts": {
		Deleted:  []string{"refs", "search_term_queue", "comment_watermarks", "document_search", "embedding_window_states", throughADocument},
		Followed: []string{"issue_key", "project_key", "session_id", "slug", "ref_key", "rule_project"},
		Updated:  []string{"refs", "search_term_queue", "comment_watermarks", "document_search", "embedding_window_states", throughADocument},
	},
	"document_blocks": {Deleted: []string{"refs"}},
	"comments":        {Deleted: []string{"refs", "comment_fallback_copies", "embedding_window_states"}},
	"asks":            {Deleted: []string{"refs", "embedding_window_states"}},
	"messages":        {Deleted: []string{"refs", "user_agent_thread_dismissed", "search_term_queue", "embedding_window_states"}},
	"events":          {Deleted: []string{"outbox_role_copy_expiries", "outbox_role_undelivered_notes"}},
	"projects":        {Deleted: []string{"going_requests", "going_events", "going_request_posts"}},
	"pull_request_heads": {
		Deleted:  []string{"pull_request_reads_owed", "pull_request_texts"},
		Followed: []string{"repo", "number", "issue_key"},
		Updated:  []string{"pull_request_reads_owed", "pull_request_texts"},
	},
	"workflow_nodes": {
		Deleted:  []string{"workflow_tuples"},
		Followed: []string{"attributes", "rule_project"},
		Updated:  []string{"workflow_tuples"},
	},
}

// catalogPairs reads a query of two text columns.
func catalogPairs(t testing.TB, q catalogQueryer, sql string, args ...any) [][2]string {
	t.Helper()
	rows, err := q.Query(t.Context(), sql, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out [][2]string
	for rows.Next() {
		var pair [2]string
		if err := rows.Scan(&pair[0], &pair[1]); err != nil {
			t.Fatal(err)
		}
		out = append(out, pair)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func addPair(to map[string]map[string]bool, key, value string) {
	if to[key] == nil {
		to[key] = map[string]bool{}
	}
	to[key][value] = true
}

var lookupCall = regexp.MustCompile(`\b` + LookupPrefix + `[a-z0-9_]+`)

// LookupChildren reads, from the lookups' pg_depend, each source table's children (the tables
// whose P4 trigger, a row BEFORE INSERT trigger, calls a lookup that reads the source, itself or
// through the lookups it calls) and each column a lookup reads. Both are empty before T2.
func LookupChildren(t testing.TB, q catalogQueryer) (children, columns map[string]map[string]bool) {
	t.Helper()
	children, columns = map[string]map[string]bool{}, map[string]map[string]bool{}
	reads := map[string][]string{}
	for _, read := range catalogPairs(t, q, `
		select distinct f.proname::text, c.relname::text || '.' || a.attname::text
		from pg_depend d join pg_proc f on f.oid = d.objid join pg_class c on c.oid = d.refobjid
		join pg_attribute a on a.attrelid = d.refobjid and a.attnum = d.refobjsubid
		where d.classid = 'pg_proc'::regclass and d.refclassid = 'pg_class'::regclass and d.refobjsubid > 0
			and f.pronamespace = 'public'::regnamespace and starts_with(f.proname::text, $1)
			and c.relnamespace = 'public'::regnamespace
		order by 1, 2`, LookupPrefix) {
		reads[read[0]] = append(reads[read[0]], read[1])
		table, column, _ := strings.Cut(read[1], ".")
		addPair(columns, table, column)
	}
	calls := map[string][]string{}
	for _, call := range catalogPairs(t, q, `
		select distinct f.proname::text, g.proname::text
		from pg_depend d join pg_proc f on f.oid = d.objid join pg_proc g on g.oid = d.refobjid
		where d.classid = 'pg_proc'::regclass and d.refclassid = 'pg_proc'::regclass
			and starts_with(f.proname::text, $1) and starts_with(g.proname::text, $1) and f.oid <> g.oid
		order by 1, 2`, LookupPrefix) {
		calls[call[0]] = append(calls[call[0]], call[1])
	}
	var collect func(string, map[string]bool)
	collect = func(lookup string, tables map[string]bool) {
		if tables["@"+lookup] {
			return
		}
		tables["@"+lookup] = true
		for _, read := range reads[lookup] {
			table, _, _ := strings.Cut(read, ".")
			tables[table] = true
		}
		for _, call := range calls[lookup] {
			collect(call, tables)
		}
	}
	for _, trigger := range catalogPairs(t, q, `
		select c.relname::text, p.prosrc
		from pg_trigger g join pg_class c on c.oid = g.tgrelid join pg_proc p on p.oid = g.tgfoid
		where not g.tgisinternal and c.relnamespace = 'public'::regnamespace and (g.tgtype & 7) = 7
		order by 1, 2`) {
		for _, lookup := range lookupCall.FindAllString(trigger[1], -1) {
			tables := map[string]bool{}
			collect(lookup, tables)
			for source := range tables {
				if source != trigger[0] && !strings.HasPrefix(source, "@") {
					addPair(children, source, trigger[0])
				}
			}
		}
	}
	return children, columns
}

type cascadeEdge struct {
	Table, Predicate string
}

func directCascadeSources(children map[string]map[string]bool, edges map[string][]cascadeEdge, sources map[string]bool) (map[string][]string, map[string]map[string][]string, []string) {
	direct := map[string][]string{}
	predicates := map[string]map[string][]string{}
	var problems []string
	for source, rows := range edges {
		for _, edge := range rows {
			if !children[source][edge.Table] {
				problems = append(problems, source+" -> "+edge.Table+": declared cascade edge has no canonical lookup dependency")
			}
			if _, err := ParseSQL("select 1 where " + edge.Predicate); err != nil {
				problems = append(problems, source+" -> "+edge.Table+": cannot read cascade predicate: "+err.Error())
			}
			direct[source] = append(direct[source], edge.Table)
			if predicates[source] == nil {
				predicates[source] = map[string][]string{}
			}
			predicates[source][edge.Table] = append(predicates[source][edge.Table], edge.Predicate)
		}
		slices.Sort(direct[source])
		direct[source] = slices.Compact(direct[source])
	}
	for source := range sources {
		reached := map[string]bool{}
		var follow func(string)
		follow = func(table string) {
			for _, child := range direct[table] {
				if !reached[child] {
					reached[child] = true
					follow(child)
				}
			}
		}
		follow(source)
		for child := range children[source] {
			if !reached[child] {
				problems = append(problems, source+" -> "+child+": canonical lookup dependent has no declared cascade path")
			}
		}
	}
	// A table no source trigger repairs, such as graph_nodes, has its dependents repaired by
	// the writer's own code (graphstore's owner repair), so the runtime edge list omits it and
	// only the lookups' provenance names those dependents. No predicate proves an FK branch for
	// such an edge, so none of its dependents goes with the delete.
	for source, tables := range children {
		if sources[source] {
			continue
		}
		for table := range tables {
			direct[source] = append(direct[source], table)
		}
		slices.Sort(direct[source])
		direct[source] = slices.Compact(direct[source])
	}
	return direct, predicates, problems
}

// foreignKeyProtects reports whether key makes a delete of parent set no row of child: before
// the lookups exist the plan's table holds no predicate and the FK alone decides, as section 5
// reads it; once they do, key must constrain every ownership branch of every runtime edge from
// parent to child, and an edge only lookup provenance names has no branch it can prove.
func foreignKeyProtects(key cascadeForeignKey, predicates map[string]map[string][]string, parent, child string) bool {
	if predicates == nil {
		return true
	}
	branches := predicates[parent][child]
	return len(branches) > 0 && !slices.ContainsFunc(branches, func(predicate string) bool { return !key.protects(predicate) })
}

type cascadeForeignKey struct {
	Child, Parent []string
}

func sourceRowColumn(node *pg.Node) string {
	for node.GetTypeCast() != nil {
		node = node.GetTypeCast().GetArg()
	}
	expression := node.GetAExpr()
	if expression == nil || len(expression.GetName()) != 1 || expression.GetName()[0].GetString_().GetSval() != "->>" ||
		expression.GetLexpr().GetParamRef().GetNumber() != 1 {
		return ""
	}
	return expression.GetRexpr().GetAConst().GetSval().GetSval()
}

func (key cascadeForeignKey) protects(predicate string) bool {
	tree, err := ParseSQL("select 1 where " + predicate)
	if err != nil || len(tree.GetStmts()) != 1 || len(key.Child) == 0 || len(key.Child) != len(key.Parent) {
		return false
	}
	where := tree.GetStmts()[0].GetStmt().GetSelectStmt().GetWhereClause()
	for index, child := range key.Child {
		var proves func(*pg.Node) bool
		proves = func(node *pg.Node) bool {
			if boolean := node.GetBoolExpr(); boolean != nil {
				switch boolean.GetBoolop() {
				case pg.BoolExprType_AND_EXPR:
					return slices.ContainsFunc(boolean.GetArgs(), proves)
				case pg.BoolExprType_OR_EXPR:
					return len(boolean.GetArgs()) > 0 && !slices.ContainsFunc(boolean.GetArgs(), func(argument *pg.Node) bool { return !proves(argument) })
				}
			}
			expression := node.GetAExpr()
			if expression == nil || expression.GetKind() != pg.A_Expr_Kind_AEXPR_OP || len(expression.GetName()) != 1 ||
				expression.GetName()[0].GetString_().GetSval() != "=" {
				return false
			}
			for _, sides := range [][2]*pg.Node{{expression.GetLexpr(), expression.GetRexpr()}, {expression.GetRexpr(), expression.GetLexpr()}} {
				if columnOf(sides[0], "l") == child && sourceRowColumn(sides[1]) == key.Parent[index] {
					return true
				}
			}
			return false
		}
		if !proves(where) {
			return false
		}
	}
	return true
}

// A delete reaches direct readers before FK protection is applied. Transitive lookup reads
// would jump over a protected intermediate row; the runtime edge predicates also retain
// ownership branches, such as an event's JSON document, that no FK protects.
func cascadeSources(t testing.TB, q catalogQueryer) (deleted, updated map[string][]string, followed map[string]map[string]bool, predicates map[string]map[string][]string, derivation string) {
	t.Helper()
	deleted, updated = map[string][]string{}, map[string][]string{}
	children, columns := LookupChildren(t, q)
	if len(columns) > 0 {
		edges := map[string][]cascadeEdge{}
		for _, row := range catalogPairs(t, q, `
			select source_table, jsonb_build_object('Table', table_name, 'Predicate', predicate)::text
			from public.dispatch_rule_project_edges() order by source_table, table_name, predicate`) {
			var edge cascadeEdge
			if err := json.Unmarshal([]byte(row[1]), &edge); err != nil {
				t.Fatal(err)
			}
			edges[row[0]] = append(edges[row[0]], edge)
		}
		sources := map[string]bool{}
		for _, row := range catalogPairs(t, q, `
			select distinct c.relname::text, p.proname::text
			from pg_trigger g join pg_class c on c.oid=g.tgrelid join pg_proc p on p.oid=g.tgfoid
			where not g.tgisinternal and c.relnamespace='public'::regnamespace
				and p.pronamespace='public'::regnamespace and p.proname='dispatch_rule_project_source'
			order by 1, 2`) {
			sources[row[0]] = true
		}
		var problems []string
		deleted, predicates, problems = directCascadeSources(children, edges, sources)
		for _, problem := range problems {
			t.Error(problem)
		}
		for source, tables := range deleted {
			updated[source] = tables
		}
		return deleted, updated, columns, predicates, "the direct dispatch_rule_project_edges() paths, validated against the lookups' pg_depend and P4 callers, and the lookups' dependents of each table no source trigger repairs"
	}
	var groupD []string
	for _, policy := range catalogPairs(t, q, `
		select distinct tablename::text, policyname::text from pg_policies
		where schemaname = 'public' and policyname = 'viewer' and qual ~ '\mdispatch_artifact_visible\('
		order by 1`) {
		groupD = append(groupD, policy[0])
	}
	if len(groupD) == 0 {
		t.Error("no viewer policy calls dispatch_artifact_visible, so group D of plan section 5's source table is unknown")
	}
	expand := func(tables []string) []string {
		var out []string
		for _, table := range tables {
			if table == throughADocument {
				out = append(out, groupD...)
			} else {
				out = append(out, table)
			}
		}
		return out
	}
	followed = map[string]map[string]bool{}
	for source, row := range PlanCascadeSources {
		deleted[source], updated[source] = expand(row.Deleted), expand(row.Updated)
		for _, column := range row.Followed {
			addPair(followed, source, column)
		}
	}
	return deleted, updated, followed, nil, "plan section 5's source table, since the head holds no lookup whose pg_depend could be read (before T2); group D from the viewer policies that call dispatch_artifact_visible: " + strings.Join(groupD, ", ")
}

// CascadeTables is each table a production cascade sets, with the write that starts it: a
// statement that deletes a source, or updates a column of one that a copy follows, sets the
// source's dependents, and a dependent whose copy changes sets its own. A dependent row whose
// foreign key references the deleted source either goes with it (ON DELETE CASCADE) or forbids
// the delete (RESTRICT, NO ACTION), so a delete of that source sets no row of that table. The
// seed tool's statements fill an empty database no server serves yet (cmd/dispatch-seed's
// header), so they start no cascade a server statement can meet.
func CascadeTables(t testing.TB, q catalogQueryer, statements iter.Seq[Statement]) (cascade map[string]string, derivation string) {
	t.Helper()
	deleted, updated, followed, predicates, derivation := cascadeSources(t, q)
	goesWith := map[string]map[string]bool{}
	for _, pair := range catalogPairs(t, q, `
		select ch.relname::text || '.' || pa.relname::text,
			jsonb_build_object('Child', array_agg(ca.attname::text order by key.ordinality),
				'Parent', array_agg(pa_col.attname::text order by key.ordinality))::text
		from pg_constraint k join pg_class ch on ch.oid = k.conrelid join pg_class pa on pa.oid = k.confrelid
		cross join lateral unnest(k.conkey, k.confkey) with ordinality key(child, parent, ordinality)
		join pg_attribute ca on ca.attrelid=k.conrelid and ca.attnum=key.child
		join pg_attribute pa_col on pa_col.attrelid=k.confrelid and pa_col.attnum=key.parent
		where k.contype = 'f' and k.confdeltype in ('c', 'r', 'a') and ch.relnamespace = 'public'::regnamespace
		group by k.oid, ch.relname, pa.relname order by 1, 2`) {
		child, parent, _ := strings.Cut(pair[0], ".")
		var key cascadeForeignKey
		if err := json.Unmarshal([]byte(pair[1]), &key); err != nil {
			t.Fatal(err)
		}
		if foreignKeyProtects(key, predicates, parent, child) {
			addPair(goesWith, child, parent)
		}
	}
	cascade = map[string]string{}
	var add func(table, why string)
	add = func(table, why string) {
		if _, held := cascade[table]; held {
			return
		}
		cascade[table] = why
		for column := range followed[table] {
			if CopyColumns[column] {
				for _, next := range updated[table] {
					add(next, why)
				}
				return
			}
		}
	}
	var server []Statement
	for s := range statements {
		if !seedTool(s) {
			server = append(server, s)
		}
	}
	cleared := map[string]map[string]bool{}
	for _, s := range server {
		for deleter, clears := range clearedBeforeTheirSource {
			if !slices.Contains(clears, s.Site()) {
				continue
			}
			writes, _ := MutationTargets(s.SQL)
			for _, w := range writes {
				if w.Kind == "delete" {
					addPair(cleared, deleter, w.Table)
				}
			}
		}
	}
	for _, s := range server {
		writes, err := MutationTargets(s.SQL)
		if err != nil {
			continue
		}
		for _, w := range writes {
			switch w.Kind {
			case "delete":
				for _, target := range deleted[w.Table] {
					if !goesWith[target][w.Table] && !cleared[s.Site()][target] {
						add(target, s.Site()+" deletes "+w.Table)
					}
				}
			case "update":
				if slices.ContainsFunc(w.Columns, func(column string) bool { return followed[w.Table][column] }) {
					for _, target := range updated[w.Table] {
						add(target, s.Site()+" updates "+w.Table+" ("+strings.Join(w.Columns, ", ")+")")
					}
				}
			}
		}
	}
	return cascade, derivation
}

// clearedBeforeTheirSource names each delete of a source whose transaction first deletes that
// source's rows of some dependents, with the sites of those clears: the cascade of the source's
// delete finds none of the rows they deleted. The document removal clears the document's tables
// (artifactRemovalClears) and its own links (refs.ForgetDocument, plan section 5: "A document's
// removal sets no link") before it deletes the artifact row. The tables come from the clears'
// own statements, so a table the removal stops clearing is a cascade table again.
var clearedBeforeTheirSource = map[string][]string{
	"internal/dispatch/api/artifact_removal.go removeArtifact": {
		"internal/dispatch/api/artifact_removal.go artifactRemovalClears",
		"internal/dispatch/refs/documents.go ForgetDocument",
	},
}

// writesCascadeTable reports, by PostgreSQL's lexer, a DELETE FROM or an UPDATE (not an upsert's
// DO UPDATE, which writes the row its insert conflicts with) of a cascade table. Text the lexer
// refuses, such as prose, writes nothing.
func writesCascadeTable(sql string, cascade map[string]bool) bool {
	lower := strings.ToLower(sql)
	if !strings.Contains(lower, "delete") && !strings.Contains(lower, "update") {
		return false
	}
	words, _, err := sqlWords(sql)
	if err != nil {
		return false
	}
	for index, word := range words {
		next := index + 1
		switch {
		case word == "delete" && next < len(words) && words[next] == "from":
			next++
		case word == "update" && (index == 0 || words[index-1] != "do"):
		default:
			continue
		}
		if table, _ := relationWord(words, next); cascade[table] {
			return true
		}
	}
	return false
}

// seedTool reports a statement of cmd/dispatch-seed, which writes a database before any server
// serves it, so none of its writes meets a cascade.
func seedTool(s Statement) bool { return strings.HasPrefix(s.Path, "cmd/dispatch-seed/") }

// PrimaryKeys is each table's primary-key columns, in the key's order.
func PrimaryKeys(t testing.TB, q catalogQueryer) map[string][]string {
	t.Helper()
	keys := map[string][]string{}
	for _, column := range catalogPairs(t, q, `
		select c.relname::text, a.attname::text
		from pg_index x join pg_class c on c.oid = x.indrelid
		cross join lateral unnest(x.indkey) with ordinality k(attnum, place)
		join pg_attribute a on a.attrelid = c.oid and a.attnum = k.attnum
		where x.indisprimary and c.relnamespace = 'public'::regnamespace
		order by c.relname, k.place`) {
		keys[column[0]] = append(keys[column[0]], column[1])
	}
	return keys
}

// orderedWrite is one delete or update of a cascade table, as OrderedWriteProblems reads it.
type orderedWrite struct {
	node     *pg.Node
	relation *pg.RangeVar
	where    *pg.Node
	from     []*pg.Node
	strength pg.LockClauseStrength
}

func relationAlias(r *pg.RangeVar) string {
	if r.GetAlias() != nil {
		return r.GetAlias().GetAliasname()
	}
	return r.GetRelname()
}

// conjuncts splits an AND into its terms.
func conjuncts(node *pg.Node) []*pg.Node {
	if node == nil {
		return nil
	}
	if b := node.GetBoolExpr(); b != nil && b.GetBoolop() == pg.BoolExprType_AND_EXPR {
		var out []*pg.Node
		for _, arg := range b.GetArgs() {
			out = append(out, conjuncts(arg)...)
		}
		return out
	}
	return []*pg.Node{node}
}

// flattenFrom is a FROM list with its inner joins taken apart, their conditions added to quals.
func flattenFrom(items []*pg.Node, quals *[]*pg.Node) []*pg.Node {
	var out []*pg.Node
	for _, item := range items {
		if j := item.GetJoinExpr(); j != nil && j.GetJointype() == pg.JoinType_JOIN_INNER && j.GetAlias() == nil && len(j.GetUsingClause()) == 0 && !j.GetIsNatural() {
			out = append(out, flattenFrom([]*pg.Node{j.GetLarg(), j.GetRarg()}, quals)...)
			*quals = append(*quals, conjuncts(j.GetQuals())...)
			continue
		}
		out = append(out, item)
	}
	return out
}

// columnOf is the column a reference names, where it is unqualified or qualified by alias.
func columnOf(node *pg.Node, alias string) string {
	fields := node.GetColumnRef().GetFields()
	switch {
	case len(fields) == 1:
		return fields[0].GetString_().GetSval()
	case len(fields) == 2 && fields[0].GetString_().GetSval() == alias:
		return fields[1].GetString_().GetSval()
	}
	return ""
}

// A scalar SELECT with no row source or column reference is uncorrelated: PostgreSQL evaluates
// it once as an InitPlan, even when its target calls a volatile function such as currval.
func rowFree(node *pg.Node) bool {
	var visit func(protoreflect.Message, bool) bool
	visit = func(m protoreflect.Message, scalar bool) bool {
		if !m.IsValid() {
			return true
		}
		switch v := m.Interface().(type) {
		case *pg.ColumnRef:
			return false
		case *pg.FuncCall:
			// Outside an InitPlan the raw parse tree cannot prove a call's volatility.
			if !scalar {
				return false
			}
		case *pg.SubLink:
			s := v.GetSubselect().GetSelectStmt()
			if v.GetSubLinkType() != pg.SubLinkType_EXPR_SUBLINK || s == nil ||
				len(s.GetTargetList()) != 1 || len(s.GetFromClause()) != 0 ||
				s.GetWithClause() != nil || s.GetOp() != pg.SetOperation_SETOP_NONE ||
				len(s.GetValuesLists()) != 0 || len(s.GetGroupClause()) != 0 {
				return false
			}
			return visit(s.ProtoReflect(), true)
		}
		free := true
		m.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
			if field.Kind() != protoreflect.MessageKind {
				return true
			}
			if field.IsList() {
				for index := range value.List().Len() {
					if !visit(value.List().Get(index).Message(), scalar) {
						free = false
						return false
					}
				}
			} else {
				free = visit(value.Message(), scalar)
			}
			return free
		})
		return free
	}
	return visit(node.ProtoReflect(), false)
}

// pinsKey reports a write whose where sets every key column equal to a value that reads no
// row, so it changes one row at most.
func (w orderedWrite) pinsKey(key []string) bool {
	pinned := map[string]bool{}
	for _, c := range conjuncts(w.where) {
		e := c.GetAExpr()
		if e == nil || e.GetKind() != pg.A_Expr_Kind_AEXPR_OP || len(e.GetName()) != 1 || e.GetName()[0].GetString_().GetSval() != "=" {
			continue
		}
		for _, sides := range [][2]*pg.Node{{e.GetLexpr(), e.GetRexpr()}, {e.GetRexpr(), e.GetLexpr()}} {
			if column := columnOf(sides[0], relationAlias(w.relation)); column != "" && rowFree(sides[1]) {
				pinned[column] = true
			}
		}
	}
	for _, column := range key {
		if !pinned[column] {
			return false
		}
	}
	return true
}

func writingGate(node *pg.Node) bool {
	call := node.GetFuncCall()
	names := call.GetFuncname()
	return call != nil && len(call.GetArgs()) == 0 && len(names) > 0 && names[len(names)-1].GetString_().GetSval() == "dispatch_rule_project_writing"
}

// readsRows reports whether node reads the lock select: the select itself, or the CTE it is.
func readsRows(node protoreflect.ProtoMessage, lock *pg.SelectStmt, cte string) bool {
	found := false
	WalkSQL(node.ProtoReflect(), func(m protoreflect.Message) {
		switch v := m.Interface().(type) {
		case *pg.SelectStmt:
			found = found || v == lock
		case *pg.RangeVar:
			found = found || (cte != "" && v.GetSchemaname() == "" && v.GetRelname() == cte)
		}
	})
	return found
}

var aggregates = map[string]bool{"count": true, "array_agg": true, "bool_and": true, "bool_or": true, "every": true, "min": true, "max": true, "sum": true, "string_agg": true, "json_agg": true, "jsonb_agg": true}

func aggregating(s *pg.SelectStmt) bool {
	for _, target := range s.GetTargetList() {
		found := false
		WalkSQL(target.ProtoReflect(), func(m protoreflect.Message) {
			if call, ok := m.Interface().(*pg.FuncCall); ok {
				names := call.GetFuncname()
				found = found || call.GetAggStar() || (len(names) > 0 && aggregates[names[len(names)-1].GetString_().GetSval()])
			}
		})
		if found {
			return true
		}
	}
	return false
}

// readsWhole reports whether the write itself, not its WITH list, reads every row of the lock
// select before it writes: array(...) of the select, or an aggregate over it (or over its CTE),
// with no LIMIT. A SELECT in WITH that nothing reads is never run, and one read by EXISTS or a
// LIMIT stops at its first rows, so neither takes the locks.
func (w orderedWrite) readsWhole(lock *pg.SelectStmt, cte string) bool {
	whole := false
	var visit func(protoreflect.Message)
	visit = func(m protoreflect.Message) {
		m.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
			if field.Name() == "with_clause" {
				return true
			}
			visitOne := func(child protoreflect.Message) {
				if link, ok := child.Interface().(*pg.SubLink); ok {
					sub := link.GetSubselect().GetSelectStmt()
					switch {
					case sub == nil || sub.GetLimitCount() != nil:
					case link.GetSubLinkType() == pg.SubLinkType_ARRAY_SUBLINK && sub == lock:
						whole = true
					case (link.GetSubLinkType() == pg.SubLinkType_EXPR_SUBLINK || link.GetSubLinkType() == pg.SubLinkType_ARRAY_SUBLINK) && aggregating(sub):
						for _, item := range sub.GetFromClause() {
							if ranged := item.GetRangeSubselect(); ranged != nil && ranged.GetSubquery().GetSelectStmt() == lock {
								whole = true
							}
							if r := item.GetRangeVar(); r != nil && cte != "" && r.GetSchemaname() == "" && r.GetRelname() == cte {
								whole = true
							}
						}
					}
				}
				visit(child)
			}
			if field.Kind() != protoreflect.MessageKind {
				return true
			}
			if field.IsList() {
				for index := range value.List().Len() {
					visitOne(value.List().Get(index).Message())
				}
			} else {
				visitOne(value.Message())
			}
			return true
		})
	}
	visit(w.node.ProtoReflect())
	return whole
}

// normalized is a node's text for comparison: no source positions, a reference to the
// written table unqualified, and one to another table by that table's name.
func normalized(node *pg.Node, qualifiers map[string]string) string {
	if r := node.GetRangeVar(); r != nil {
		return "relation " + r.GetRelname()
	}
	clone := proto.Clone(node).(*pg.Node)
	WalkSQL(clone.ProtoReflect(), func(m protoreflect.Message) {
		if field := m.Descriptor().Fields().ByName("location"); field != nil {
			m.Clear(field)
		}
		if ref, ok := m.Interface().(*pg.ColumnRef); ok && len(ref.GetFields()) == 2 {
			if name, held := qualifiers[ref.GetFields()[0].GetString_().GetSval()]; held {
				if name == "" {
					ref.Fields = ref.Fields[1:]
				} else {
					ref.Fields[0] = pg.MakeStrNode(name)
				}
			}
		}
	})
	text, err := proto.MarshalOptions{Deterministic: true}.Marshal(clone)
	if err != nil {
		return "unreadable " + err.Error()
	}
	return string(text)
}

// sameNodes compares two lists as multisets of normalized nodes.
func sameNodes(left []*pg.Node, leftQualifiers map[string]string, right []*pg.Node, rightQualifiers map[string]string) bool {
	texts := func(nodes []*pg.Node, qualifiers map[string]string) []string {
		var out []string
		for _, node := range nodes {
			out = append(out, normalized(node, qualifiers))
		}
		slices.Sort(out)
		return out
	}
	return slices.Equal(texts(left, leftQualifiers), texts(right, rightQualifiers))
}

func qualifiersOf(target string, items []*pg.Node) map[string]string {
	qualifiers := map[string]string{target: ""}
	for _, item := range items {
		if r := item.GetRangeVar(); r != nil {
			qualifiers[relationAlias(r)] = r.GetRelname()
		}
	}
	return qualifiers
}

func strengthName(strength pg.LockClauseStrength) string {
	if strength == pg.LockClauseStrength_LCS_FORUPDATE {
		return "FOR UPDATE"
	}
	return "FOR NO KEY UPDATE"
}

// lockReasons is what a locking select lacks to put the write in the common lock order.
func (w orderedWrite) lockReasons(lock *pg.SelectStmt, cte string, key []string) []string {
	table := w.relation.GetRelname()
	var lockQuals, writeQuals []*pg.Node
	alias := ""
	var others []*pg.Node
	for _, item := range flattenFrom(lock.GetFromClause(), &lockQuals) {
		if r := item.GetRangeVar(); r != nil && r.GetRelname() == table && alias == "" {
			alias = relationAlias(r)
			continue
		}
		others = append(others, item)
	}
	var problems []string
	sorts := lock.GetSortClause()
	ordered := len(sorts) == len(key)
	for index, item := range sorts {
		by := item.GetSortBy()
		if !ordered || (by.GetSortbyDir() != pg.SortByDir_SORTBY_DEFAULT && by.GetSortbyDir() != pg.SortByDir_SORTBY_ASC) || by.GetSortbyNulls() != pg.SortByNulls_SORTBY_NULLS_DEFAULT || columnOf(by.GetNode(), alias) != key[index] {
			ordered = false
		}
	}
	if !ordered {
		problems = append(problems, "its ORDER BY is not the primary key ("+strings.Join(key, ", ")+") ascending")
	}
	locked := false
	for _, clause := range lock.GetLockingClause() {
		l := clause.GetLockingClause()
		if l.GetStrength() != w.strength || l.GetWaitPolicy() != pg.LockWaitPolicy_LockWaitBlock {
			continue
		}
		if len(l.GetLockedRels()) == 0 {
			locked = true
		}
		for _, rel := range l.GetLockedRels() {
			locked = locked || rel.GetRangeVar().GetRelname() == alias
		}
	}
	if !locked {
		problems = append(problems, "it does not take "+strengthName(w.strength)+" on "+table+" and wait (no NOWAIT, no SKIP LOCKED)")
	}
	gated := false
	var lockRest []*pg.Node
	for _, c := range append(conjuncts(lock.GetWhereClause()), lockQuals...) {
		if writingGate(c) {
			gated = true
		} else {
			lockRest = append(lockRest, c)
		}
	}
	if !gated {
		problems = append(problems, "its WHERE does not hold dispatch_rule_project_writing() as a conjunct")
	}
	writeFrom := flattenFrom(w.from, &writeQuals)
	var writeRest []*pg.Node
	for _, c := range append(conjuncts(w.where), writeQuals...) {
		if !readsRows(c, lock, cte) {
			writeRest = append(writeRest, c)
		}
	}
	if !sameNodes(others, qualifiersOf(alias, others), writeFrom, qualifiersOf(relationAlias(w.relation), writeFrom)) ||
		!sameNodes(lockRest, qualifiersOf(alias, others), writeRest, qualifiersOf(relationAlias(w.relation), writeFrom)) {
		problems = append(problems, "it does not select the write's rows: its FROM and WHERE, less dispatch_rule_project_writing(), differ from the write's")
	}
	if !w.readsWhole(lock, cte) {
		problems = append(problems, "the write does not read all its rows before writing (an aggregate over it, or array(...) of it, in the write itself)")
	}
	return problems
}

// OrderedWriteProblems holds each delete or update of a cascade table that can change several
// rows to section 5's common lock order: in the same statement, a locking select of the same
// rows (its FROM and WHERE the write's, with dispatch_rule_project_writing() as one more
// conjunct, so that while an earlier build serves it locks nothing), ordered by the table's
// primary key, FOR UPDATE before a delete and FOR NO KEY UPDATE before an update, waiting, whose
// rows the write reads whole first. A write whose WHERE pins every key column changes one row
// and needs none.
func OrderedWriteProblems(s Statement, cascade map[string]bool, keys map[string][]string) []string {
	if seedTool(s) {
		return nil
	}
	if !writesCascadeTable(s.SQL, cascade) {
		return nil
	}
	tree, err := ParseSQL(s.SQL)
	if err != nil {
		if s.Function == "" {
			// A package-level fragment is read whole where a constant or a function assembles
			// it, and that assembled statement is held here at its own site.
			return nil
		}
		return []string{s.Site() + ": cannot read a write of a cascade table, so its lock order is unproven: " + err.Error()}
	}
	var problems []string
	for _, raw := range tree.GetStmts() {
		statement := raw.GetStmt()
		ctes := map[*pg.SelectStmt]string{}
		var locks []*pg.SelectStmt
		WalkSQL(statement.ProtoReflect(), func(m protoreflect.Message) {
			switch v := m.Interface().(type) {
			case *pg.CommonTableExpr:
				if sel := v.GetCtequery().GetSelectStmt(); sel != nil {
					ctes[sel] = v.GetCtename()
				}
			case *pg.SelectStmt:
				if len(v.GetLockingClause()) > 0 {
					locks = append(locks, v)
				}
			}
		})
		WalkSQL(statement.ProtoReflect(), func(m protoreflect.Message) {
			n, ok := m.Interface().(*pg.Node)
			if !ok {
				return
			}
			w := orderedWrite{node: n}
			kind := ""
			switch {
			case n.GetDeleteStmt() != nil:
				d := n.GetDeleteStmt()
				w.relation, w.where, w.from, w.strength, kind = d.GetRelation(), d.GetWhereClause(), d.GetUsingClause(), pg.LockClauseStrength_LCS_FORUPDATE, "delete"
			case n.GetUpdateStmt() != nil:
				u := n.GetUpdateStmt()
				w.relation, w.where, w.from, w.strength, kind = u.GetRelation(), u.GetWhereClause(), u.GetFromClause(), pg.LockClauseStrength_LCS_FORNOKEYUPDATE, "update"
			default:
				return
			}
			table := w.relation.GetRelname()
			if !cascade[table] {
				return
			}
			key := keys[table]
			if len(key) == 0 {
				problems = append(problems, s.Site()+": "+kind+" of cascade table "+table+", which has no primary key to order its rows by: "+s.SQL)
				return
			}
			if w.pinsKey(key) {
				return
			}
			var best []string
			for _, lock := range locks {
				var ignored []*pg.Node
				reads := false
				for _, item := range flattenFrom(lock.GetFromClause(), &ignored) {
					reads = reads || item.GetRangeVar().GetRelname() == table
				}
				if !reads {
					continue
				}
				reasons := w.lockReasons(lock, ctes[lock], key)
				if len(reasons) == 0 {
					return
				}
				if best == nil || len(reasons) < len(best) {
					best = reasons
				}
			}
			if best == nil {
				best = []string{"no locking select of " + table + " in the statement"}
			}
			problems = append(problems, s.Site()+": multi-row "+kind+" of cascade table "+table+" is not in section 5's common lock order: "+strings.Join(best, "; ")+": "+s.SQL)
		})
	}
	return problems
}
