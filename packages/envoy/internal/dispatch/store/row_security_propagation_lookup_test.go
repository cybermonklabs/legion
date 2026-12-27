package store

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/explaintest"
)

var graphRowSecurityTables = []string{
	"ask_block_refs", "block_refs", "comment_block_refs", "graph_nodes", "graph_tuples", "message_block_refs",
	"priority_nodes", "priority_tuples", "refs", "workflow_nodes", "workflow_tuples",
}

const graphTuplesBlockOwnerIndex = `create index if not exists graph_tuples_block_owner on public.graph_tuples (split_part(to_id, '#', 1) collate "C")
	where to_kind in ('block', 'comment_block', 'ask_block', 'message_block')`

const graphBlockOwnerIndexes = graphTuplesBlockOwnerIndex + `;
create index if not exists graph_nodes_block_owner on public.graph_nodes (split_part(id, '#', 1) collate "C")
	where kind in ('block', 'comment_block', 'ask_block', 'message_block');
create index if not exists refs_from_block_owner on public.refs (split_part(from_id, '#', 1) collate "C")
	where from_kind in ('block', 'comment_block', 'ask_block', 'message_block');
create index if not exists workflow_tuples_block_owner on public.workflow_tuples (split_part(to_id, '#', 1) collate "C")
	where to_kind in ('block', 'comment_block', 'ask_block', 'message_block')`

func graphPropagationClasses() RowSecurityList {
	classes := contentSQLRegistry()
	for _, name := range graphRowSecurityTables {
		table := classes[name]
		table.Unkeyed, table.Activated = false, true
		classes[name] = table
	}
	return classes
}

func installPropagation(t *testing.T, database *Store, classes RowSecurityList, tables ...string) {
	t.Helper()
	statements, err := rowSecuritySQL(classes, tables)
	if err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `alter table key_fills add column if not exists started_at timestamptz;
do $$
declare held record;
begin
  for held in
    select g.tgname, g.tgrelid::regclass as relation, p.oid::regprocedure as function
    from pg_trigger g join pg_class c on c.oid = g.tgrelid join pg_proc p on p.oid = g.tgfoid
    where not g.tgisinternal and c.relnamespace = 'public'::regnamespace and p.proname like '%\_row\_security\_propagate'
  loop
    execute format('drop trigger %I on %s', held.tgname, held.relation);
    execute format('drop function %s', held.function);
  end loop;
end $$`)
	for _, name := range tables {
		changeRow(t, database, statements.Columns[name])
	}
	changeRow(t, database, statements.Stamps)
}

type propagationLookup struct {
	source, child, alias, row, sql string
	// upper is the table whose rows the statement takes before any update, through the rows of child that name them.
	upper          string
	insert, update bool
}

var (
	propagationLookupText  = regexp.MustCompile(`(?s)\b(?:update|perform)\b[^;]*\(select \((?:new|old)\)\.\*\)[^;]*;`)
	propagationLookupChild = regexp.MustCompile(`\bpublic\.([a-z_]+) ([a-z_]+)\b`)
	propagationRow         = regexp.MustCompile(`\((new|old)\)\.\*`)
	propagationUpper       = regexp.MustCompile(`\) t, public\.([a-z_]+) p where [^;]* for no key update of p;`)
	changedRowColumn       = regexp.MustCompile(`\(\$1\)\."?([a-z_]+)"?`)
	childRowColumn         = regexp.MustCompile(`\bt(?:_[0-9]+)?\."?([a-z_]+)"?`)
)

func (lookup propagationLookup) String() string {
	return fmt.Sprintf("%s to %s: %s", lookup.source, lookup.child, lookup.sql)
}

func propagationLookupsIn(source, body string) ([]propagationLookup, error) {
	var lookups []propagationLookup
	inserted, rest, branched := strings.Cut(body, "\nelse\n")
	branches := []string{inserted, rest}
	if !branched {
		branches = []string{"", body}
	}
	for index, branch := range branches {
		for _, found := range propagationLookupText.FindAllString(branch, -1) {
			child := propagationLookupChild.FindStringSubmatch(found)
			if child == nil {
				return nil, fmt.Errorf("the propagation of %s holds a lookup of no table: %s", source, found)
			}
			lookup := propagationLookup{source: source, child: child[1], alias: child[2],
				row: propagationRow.FindStringSubmatch(found)[1], sql: strings.TrimSuffix(found, ";"),
				insert: index == 0, update: strings.HasPrefix(found, "update")}
			if upper := propagationUpper.FindStringSubmatch(found); upper != nil {
				lookup.upper = upper[1]
			}
			lookups = append(lookups, lookup)
		}
	}
	if rows := len(propagationRow.FindAllString(body, -1)); rows != len(lookups) {
		return nil, fmt.Errorf("the propagation of %s reads the changed row %d times, in %d lookups that this test reads", source, rows, len(lookups))
	}
	return lookups, nil
}

func repeatedPropagationUpdates(lookups []propagationLookup) []string {
	type place struct {
		source, child, row string
		insert             bool
	}
	counts := map[place]int{}
	var repeated []string
	for _, lookup := range lookups {
		if !lookup.update {
			continue
		}
		at := place{lookup.source, lookup.child, lookup.row, lookup.insert}
		if counts[at]++; counts[at] == 2 {
			repeated = append(repeated, fmt.Sprintf("%s updates %s more than once from its %s row", lookup.source, lookup.child, lookup.row))
		}
	}
	return repeated
}

func installedPropagationLookups(t *testing.T, database *Store) []propagationLookup {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select replace(proname::text, '_row_security_propagate', ''), prosrc from pg_proc
		where pronamespace = 'public'::regnamespace and proname like '%\_row\_security\_propagate' order by proname`)
	if err != nil {
		t.Fatal(err)
	}
	var lookups []propagationLookup
	var source, body string
	if _, err := pgx.ForEachRow(rows, []any{&source, &body}, func() error {
		found, err := propagationLookupsIn(source, body)
		lookups = append(lookups, found...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(lookups) == 0 {
		t.Fatal("the database holds no propagation lookup")
	}
	return lookups
}

type propagationPlanner struct {
	session *pgx.Conn
	keys    *explaintest.IndexKeys
}

func newPropagationPlanner(t *testing.T, database *Store) propagationPlanner {
	t.Helper()
	connection, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(connection.Release)
	return propagationPlanner{session: connection.Conn(), keys: explaintest.NewIndexKeys(database.Pool)}
}

func (p propagationPlanner) problems(t *testing.T, lookup propagationLookup) []string {
	t.Helper()
	statement := propagationRow.ReplaceAllString(lookup.sql, "($$1).*")
	if !lookup.update {
		statement = "select" + strings.TrimPrefix(statement, "perform")
	}
	plan := explaintest.GenericPlan(t, t.Context(), p.session, "propagation_lookup", statement,
		[]string{"public." + lookup.source}, []string{"null"}, "set local enable_seqscan = off")
	problems := p.unsearched(t, plan, lookup.alias, changedRowColumn)
	if lookup.upper != "" {
		problems = append(problems, p.unsearched(t, plan, "p", childRowColumn)...)
	}
	return problems
}

func (p propagationPlanner) unsearched(t *testing.T, plan json.RawMessage, alias string, by *regexp.Regexp) []string {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	children := explaintest.Children(nodes)
	searched := func(at int) bool {
		node := nodes[at]
		return node.IndexCond != "" && explaintest.CondNamesFirstKey(node.IndexCond, p.keys.FirstKey(t, node.Index)) &&
			slices.ContainsFunc(by.FindAllStringSubmatch(node.IndexCond, -1), func(column []string) bool { return column[1] != "kind" })
	}
	var bitmap func(at int) bool
	bitmap = func(at int) bool {
		switch nodes[at].Type {
		case "BitmapOr":
			return !slices.ContainsFunc(children[at], func(child int) bool { return !bitmap(child) })
		case "BitmapAnd":
			return slices.ContainsFunc(children[at], bitmap)
		default:
			return searched(at)
		}
	}
	var problems []string
	read := false
	for at, node := range nodes {
		if node.Type == "ModifyTable" || node.Relation == "" || node.Alias != alias && !strings.HasPrefix(node.Alias, alias+"_") {
			continue
		}
		read = true
		found := false
		switch node.Type {
		case "Index Scan", "Index Only Scan":
			found = searched(at)
		case "Bitmap Heap Scan":
			below := slices.IndexFunc(children[at], func(child int) bool { return strings.HasPrefix(nodes[child].Type, "Bitmap") })
			found = below >= 0 && bitmap(children[at][below])
		}
		if !found {
			problems = append(problems, node.String()+"\n"+explaintest.Outline(t, plan)+"\nindex condition: "+node.IndexCond+"\nfilter: "+node.Filter)
		}
	}
	if !read {
		problems = append(problems, "the plan reads no row of the child:\n"+explaintest.Outline(t, plan))
	}
	return problems
}

func TestEveryPropagationLookupSearchesAnIndexWithTheChangedRow(t *testing.T) {
	t.Parallel()
	for _, registry := range []struct {
		name    string
		classes RowSecurityList
		tables  []string
	}{
		{name: "content", classes: contentSQLRegistry()},
		{name: "graph", classes: graphPropagationClasses(), tables: graphRowSecurityTables},
	} {
		t.Run(registry.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			installPropagation(t, database, registry.classes, registry.tables...)
			if registry.name == "graph" {
				changeRow(t, database, graphBlockOwnerIndexes)
			}
			// On a table with few rows, an index on the kind alone costs the planner no more than the index on the owner.
			changeRow(t, database, `insert into embeddings (kind, id, text_snapshot, content_hash)
				select kind, prefix || gen_random_uuid() || '#b', 'x', 'x' from generate_series(1, 500),
					(values ('document_block', ''), ('comment_block', 'comment/'), ('ask_part', 'ask/')) windows(kind, prefix);
				analyze embeddings`)
			planner := newPropagationPlanner(t, database)
			lookups := installedPropagationLookups(t, database)
			if registry.name == "graph" {
				lookups = slices.DeleteFunc(lookups, func(lookup propagationLookup) bool {
					return !slices.Contains(registry.tables, lookup.source) && !slices.Contains(registry.tables, lookup.child)
				})
			}
			for _, lookup := range lookups {
				if reason := registry.classes[lookup.source].FixedKeys; reason != "" && lookup.alias == "t" {
					t.Errorf("%s passes its keys on, although its keys are fixed: %s", lookup.source, reason)
				}
				for _, problem := range planner.problems(t, lookup) {
					t.Errorf("%s\ndoes not search an index with the changed row: %s", lookup, problem)
				}
			}
			t.Logf("planned %d lookups", len(lookups))
		})
	}
}

func TestAPropagationUpdatesEachChildTableOnce(t *testing.T) {
	t.Parallel()
	for _, registry := range []struct {
		name    string
		classes RowSecurityList
		tables  []string
	}{
		{name: "content", classes: contentSQLRegistry()},
		{name: "graph", classes: graphPropagationClasses(), tables: graphRowSecurityTables},
	} {
		t.Run(registry.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			installPropagation(t, database, registry.classes, registry.tables...)
			for _, repeated := range repeatedPropagationUpdates(installedPropagationLookups(t, database)) {
				t.Error(repeated)
			}
		})
	}
}

func TestARepeatedPropagationUpdateIsFound(t *testing.T) {
	t.Parallel()
	const byID = `update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.to_id;`
	const byName = `update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where p.ref_key = t.to_id;`
	for _, row := range []struct {
		name, body string
		repeated   int
	}{
		{"the same statement twice", "begin\n" + byID + "\n" + byID + "\nend", 1},
		{"two conditions", "begin\n" + byID + "\n" + byName + "\nend", 1},
		{"one for each branch", "begin\nif tg_op = 'INSERT' then\n" + byID + "\nelse\n" + byID + "\nend if;\nend", 0},
		{"the former row beside the new one", "begin\n" + byID + "\n" + strings.Replace(byID, "(new)", "(old)", 1) + "\nend", 0},
	} {
		lookups, err := propagationLookupsIn("artifacts", row.body)
		if err != nil {
			t.Fatal(err)
		}
		if repeated := repeatedPropagationUpdates(lookups); len(repeated) != row.repeated {
			t.Errorf("%s: %v, want %d repeats", row.name, repeated, row.repeated)
		}
	}
}

func TestTheLookupCheckRefusesAPlanThatDoesNotSearchForTheChangedRow(t *testing.T) {
	t.Parallel()
	const (
		sameKind    = `p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id`
		searchKind  = `t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end)`
		blocks      = `t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')`
		documentRow = blocks + ` and p.ref_key = split_part(t.to_id, '#', 1)`
		commentRow  = blocks + ` and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)`
	)
	database := openTestStore(t)
	changeRow(t, database, `drop index if exists public.graph_tuples_block_owner`)
	changeRow(t, database, `drop index public.user_ask_snooze_ask`)
	planner := newPropagationPlanner(t, database)
	for _, row := range []struct {
		name, source, child, on string
		indexed, searched       bool
	}{
		{name: "a kind that only the tuple's side computes", source: "graph_nodes", child: "graph_tuples", on: sameKind},
		{name: "the changed row's kind alone", source: "graph_nodes", child: "graph_tuples", on: searchKind},
		{name: "a fixed kind alone", source: "artifacts", child: "graph_tuples", on: documentRow},
		{name: "a later column of an index", source: "asks", child: "user_ask_snooze", on: "p.id = t.ask_id"},
		{name: "the changed row's kind and id", source: "graph_nodes", child: "graph_tuples", on: sameKind + " and " + searchKind, searched: true},
		{name: "the document of a block address in the database's order", source: "artifacts", child: "graph_tuples", on: documentRow, indexed: true},
		{name: "the document of a block address", source: "artifacts", child: "graph_tuples", indexed: true, searched: true,
			on: documentRow + ` and split_part(t.to_id, '#', 1) collate "C" = p.ref_key`},
		{name: "the comment of a block address without a range", source: "comments", child: "graph_tuples", on: commentRow, indexed: true},
		{name: "the comment of a block address", source: "comments", child: "graph_tuples", indexed: true, searched: true,
			on: commentRow + ` and split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0'`},
		{name: "the first column of an index", source: "asks", child: "ask_followers", on: "p.id = t.ask_id", searched: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.indexed {
				changeRow(t, database, graphTuplesBlockOwnerIndex)
			}
			column := "to_id"
			if row.child != "graph_tuples" {
				column = "ask_id"
			}
			lookup := propagationLookup{source: row.source, child: row.child, alias: "t", update: true,
				sql: "update public." + row.child + " t set " + column + " = t." + column + " from (select (new).*) p where " + row.on}
			problems := planner.problems(t, lookup)
			if searched := len(problems) == 0; searched != row.searched {
				t.Errorf("the check accepts the plan: %t, want %t\n%s", searched, row.searched, strings.Join(problems, "\n"))
			}
		})
	}
}
