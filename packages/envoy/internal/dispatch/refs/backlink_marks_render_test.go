package refs

import (
	"maps"
	"slices"
	"strings"
)

// backlinkMarkedRelation is one relation the issue's count reads, as its triggers mark it: the
// relation itself (backlinkCountedRelation: its name, and the columns the count reads of it,
// sorted), the other columns its names read (named), and what a changed row of it names. Each name
// is SQL over the changed row, aliased r: an issue key, or a node pair of a kind and an id, either
// one null where the row names none. A pair stays a pair in the mark, so the worker reads which
// node it is.
type backlinkMarkedRelation struct {
	backlinkCountedRelation
	named  []string
	issues []backlinkMarkedName
	nodes  []backlinkMarkedName
}

// backlinkMarkedName is one name a changed row gives: id, the issue key or the node id, and for a
// node, kind, its kind; each SQL over the row r. when, where it is set, is the test the row must
// pass to give the name.
type backlinkMarkedName struct {
	kind, id, when string
}

// backlinkMarkedRelations is backlinkCountedRelations with what each one's triggers name. The
// triggers are rendered from it by backlinkMarkFunction and backlinkMarkTriggers, and
// TestTriggerInventoryFromIssueStatement holds each relation's installed trigger function to the
// text backlinkMarkFunction renders from it.
var backlinkMarkedRelations = backlinkMarkedRelationsOf(backlinkCountedRelations, backlinkMarkNamesByRelation())

// backlinkMarkedRelationsOf is each of counted with the names marked of it, in counted's order. It
// panics where a relation of counted has no names, or names are of a relation counted does not
// hold: the marks and the count's own list of relations never differ.
func backlinkMarkedRelationsOf(counted []backlinkCountedRelation, names map[string]backlinkMarkNames) []backlinkMarkedRelation {
	left := maps.Clone(names)
	marked := make([]backlinkMarkedRelation, len(counted))
	for i, relation := range counted {
		given, ok := left[relation.name]
		if !ok {
			panic("backlinkCountedRelations holds " + relation.name + ", and backlinkMarkNamesByRelation names no mark of it")
		}
		delete(left, relation.name)
		marked[i] = backlinkMarkedRelation{backlinkCountedRelation: relation, named: given.named, issues: given.issues, nodes: given.nodes}
	}
	if len(left) > 0 {
		panic("backlinkMarkNamesByRelation names marks of " + strings.Join(slices.Sorted(maps.Keys(left)), ", ") + ", which backlinkCountedRelations does not hold")
	}
	return marked
}

// backlinkMarkNames is what a changed row of one relation names, and the other columns those names
// read: what backlinkMarkedRelation holds beside the relation.
type backlinkMarkNames struct {
	named  []string
	issues []backlinkMarkedName
	nodes  []backlinkMarkedName
}

// backlinkMarkNamesByRelation is what the rows of each relation of backlinkCountedRelations name,
// by relation name: the tables the count's arms read, and the blocks table and the block refs
// table of each item kind (itemKinds).
//
//   - A link row (refs, graph_tuples, block_refs and the three item block refs) names the issue
//     it points at, and otherwise its source: the node the worker reads the issues of, which a
//     link to a block or a document reaches through.
//   - An item's block row names its node and its join key, `<item_id>/<block_id>`, which the
//     count joins the block's refs on (refs/graph.go), so a block moved from one key to another
//     marks the issues the references at both keys cite.
//   - A node of the store names itself, and the issue it is where it is an issue's node.
//   - An artifact names the issue it is attached to, its ref_key, the address a link to it
//     carries, and its id, which the refs rows a document writes name it by.
//   - An issue names itself and its parent; an issue link names, as a node, the issue it comes
//     from, and, where it is a blocked_by link, the issue it points at.
//   - A document block names its node.
func backlinkMarkNamesByRelation() map[string]backlinkMarkNames {
	names := map[string]backlinkMarkNames{
		"artifacts": {
			issues: []backlinkMarkedName{{id: `r.issue_key`}},
			nodes:  []backlinkMarkedName{{kind: `'artifact'`, id: `r.ref_key`}, {kind: `'artifact-id'`, id: `r.id::text`}}},
		"block_refs": {
			issues: []backlinkMarkedName{{id: `r.to_id`, when: `r.to_kind = 'issue'`}},
			nodes:  []backlinkMarkedName{{kind: `'block'`, id: `r.from_node`, when: `r.to_kind <> 'issue'`}}},
		"document_blocks": {
			nodes: []backlinkMarkedName{{kind: `'block'`, id: `r.node_id`}}},
		"graph_nodes": {
			issues: []backlinkMarkedName{{id: `r.id`, when: `r.kind = 'issue'`}},
			nodes:  []backlinkMarkedName{{kind: `r.kind`, id: `r.id`}}},
		"graph_tuples": {
			issues: []backlinkMarkedName{{id: `r.to_id`, when: `r.to_kind = 'issue'`}},
			nodes:  []backlinkMarkedName{{kind: `r.from_kind`, id: `r.from_id`, when: `r.to_kind <> 'issue'`}}},
		"issue_links": {
			issues: []backlinkMarkedName{{id: `r.target_key`, when: `r.kind = 'blocked_by'`}},
			nodes:  []backlinkMarkedName{{kind: `'issue'`, id: `r.issue_key`}}},
		"issues": {
			issues: []backlinkMarkedName{{id: `r.key`}, {id: `r.parent_key`}},
			nodes:  []backlinkMarkedName{{kind: `'issue'`, id: `r.key`}}},
		"refs": {
			issues: []backlinkMarkedName{{id: `r.to_id`, when: `r.to_kind = 'issue'`}},
			nodes:  []backlinkMarkedName{{kind: `r.from_kind`, id: `r.from_id`, when: `r.to_kind <> 'issue'`}}},
	}
	for _, kind := range itemKinds {
		tables, _ := kind.tables()
		names[tables.blocks] = backlinkMarkNames{
			named: []string{"node_id"},
			nodes: []backlinkMarkedName{
				{kind: `'` + kind.BlockKind() + `'`, id: `r.node_id`},
				{kind: `'` + kind.BlockKind() + `_key'`, id: `r.` + tables.item + `::text || '/' || r.block_id`},
			}}
		names[tables.refs] = backlinkMarkNames{
			issues: []backlinkMarkedName{{id: `r.to_id`, when: `r.to_kind = 'issue'`}},
			nodes:  []backlinkMarkedName{{kind: `'` + kind.BlockKind() + `'`, id: `r.from_node`, when: `r.to_kind <> 'issue'`}}}
	}
	return names
}

// backlinkMarkFunction is the source of issue_backlink_mark_<relation>(), the function the
// relation's insert, update and delete triggers run, as pg_proc.prosrc holds it: the text between
// the migration's dollar quotes. It reads the statement's transition rows alone, new_rows for an
// insert, old_rows for a delete and both for an update, and inserts at most one
// issue_backlink_marks row: the issues and the node pairs the rows name, each sorted in byte order
// and given once, none when the rows name nothing. It notifies dispatch_issue_backlink_marks only
// when it inserted one.
//
// A statement trigger fires for a statement that changed no row, and an upsert fires both the
// insert and the update trigger, so most runs of the function have nothing to mark. Each branch
// returns before its insert where the statement changed nothing the count reads: an insert or a
// delete with no transition row, or an update whose old rows, over the counted columns, leave
// nothing once its new rows are taken away (`except all`). That one direction is enough: an
// update hands its trigger one old row and one new row for each row it changed, so the two sides
// are the same size, and a multiset that leaves nothing once another of its size is taken away is
// that other one, which is exactly when moved, below, is empty.
//
// The insert writes the relation's name as a literal, so neither the insert nor the test before it
// reads a plpgsql variable, and plpgsql passes them no parameter. Postgres plans a statement with
// no parameter as a generic plan on its first execution on a connection and reuses that plan
// until it invalidates it, as after a schema or statistics change.
//
// An update's marked rows are the old and the new rows of each value of the counted columns whose
// number of rows the update changed: the multiset difference, both ways, over those columns. A
// relation whose names read only counted columns finds them as `except all` both ways, which is
// null-safe and hashes the two sides with no join of them, whose comparison would have to be
// `is not distinct from` and so could not be hashed. A relation whose names also read another
// column (named) finds them by a window over the two sides, partitioned by the counted columns,
// one sort of the statement's rows, so a change of that other column alone still names nothing.
// Over the 1,000 block_refs rows a document version updates with no counted column changed, the
// `except all` took 2.9 to 3.4 ms in the trigger where the window took 6.4 to 7.1 ms (EXPLAIN
// ANALYZE's trigger time, each update in a transaction of its own, each plan cached). The update
// reads them once, as the CTE moved, which both of the mark's lists read.
func backlinkMarkFunction(relation backlinkMarkedRelation) string {
	columns := slices.Concat(relation.counted, relation.named)
	var moved string
	if len(relation.named) == 0 {
		moved = "    with moved as ((select " + qualified("o", columns) + " from old_rows o\n" +
			"        except all select " + qualified("n", columns) + " from new_rows n)\n" +
			"      union all (select " + qualified("n", columns) + " from new_rows n\n" +
			"        except all select " + qualified("o", columns) + " from old_rows o))\n"
	} else {
		moved = "    with moved as (select " + qualified("s", columns) + "\n" +
			"        from (select w.*, pg_catalog.sum(w.side) over (partition by " + qualified("w", relation.counted) + ") as moved\n" +
			"              from (select 1 as side, " + qualified("o", columns) + " from old_rows o\n" +
			"                    union all select -1 as side, " + qualified("n", columns) + " from new_rows n) w) s\n" +
			"        where s.moved <> 0)\n"
	}
	exit := func(none string) string {
		return "    if not exists (" + none + ") then\n" +
			"      return null;\n" +
			"    end if;\n"
	}
	var b strings.Builder
	b.WriteString("\nbegin\n")
	b.WriteString("  if tg_op = 'INSERT' then\n")
	b.WriteString(exit("select from new_rows"))
	b.WriteString(backlinkMarkStatement(relation, "new_rows", "insert"))
	b.WriteString("  elsif tg_op = 'UPDATE' then\n")
	b.WriteString(exit("select " + qualified("o", relation.counted) + " from old_rows o\n" +
		"        except all select " + qualified("n", relation.counted) + " from new_rows n"))
	b.WriteString(moved + backlinkMarkStatement(relation, "moved", "update"))
	b.WriteString("  else\n")
	b.WriteString(exit("select from old_rows"))
	b.WriteString(backlinkMarkStatement(relation, "old_rows", "delete"))
	b.WriteString("  end if;\n")
	b.WriteString("  if found then\n")
	b.WriteString("    perform pg_catalog.pg_notify('dispatch_issue_backlink_marks', '');\n")
	b.WriteString("  end if;\n")
	b.WriteString("  return null;\n")
	b.WriteString("end ")
	return b.String()
}

// qualified is columns, each read off alias, as the comma-separated list a select or a partition
// names.
func qualified(alias string, columns []string) string {
	read := make([]string, len(columns))
	for i, column := range columns {
		read[i] = alias + "." + column
	}
	return strings.Join(read, ", ")
}

// backlinkMarkStatement is the insert of one mark of op over rows, the statement's changed rows of
// relation aliased r, inserted only where it holds a name: the issues, the issue names of every
// row, and the node pairs, the node names of every row, each list read in a pass of its own over
// rows. A pass reads only the names of its own list, so no row of names is materialized for the
// other list to filter out again: over the 1,000 block_refs rows a document version of 1,000
// links deletes, the trigger took 0.8 to 1.0 ms with a pass per list, where one CTE of every
// name, which both lists read, took 2.5 to 2.6 ms (EXPLAIN ANALYZE's trigger time, each delete
// in a transaction of its own, each plan cached).
func backlinkMarkStatement(relation backlinkMarkedRelation, rows, op string) string {
	issues := "'{}'::text[]"
	if len(relation.issues) > 0 {
		values := make([]string, len(relation.issues))
		for i, issue := range relation.issues {
			values[i] = "(" + guarded(issue) + ")"
		}
		issues = "array(select distinct n.issue collate \"C\"\n" +
			"                   from " + rows + " r cross join lateral (values " + strings.Join(values, ", ") + ") n (issue)\n" +
			"                   where n.issue is not null order by 1)"
	}
	nodes := "'[]'::jsonb"
	if len(relation.nodes) > 0 {
		values := make([]string, len(relation.nodes))
		for i, node := range relation.nodes {
			values[i] = "(" + node.kind + ", " + guarded(node) + ")"
		}
		nodes = "(select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')\n" +
			"                  from (select distinct n.kind collate \"C\" as kind, n.id collate \"C\" as id\n" +
			"                        from " + rows + " r cross join lateral (values " + strings.Join(values, ", ") + ") n (kind, id)\n" +
			"                        where n.id is not null) p)"
	}
	return "    insert into public.issue_backlink_marks (relation, op, issues, nodes)\n" +
		"    select '" + relation.name + "', '" + op + "', m.issues, m.nodes\n" +
		"    from (select " + issues + " as issues,\n" +
		"                 " + nodes + " as nodes) m\n" +
		"    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;\n"
}

// guarded is name's id, null where the row does not pass its test.
func guarded(name backlinkMarkedName) string {
	if name.when == "" {
		return name.id
	}
	return "case when " + name.when + " then " + name.id + " end"
}

// backlinkMarkTruncateSource is the source of issue_backlink_mark_truncate(), the function every
// marked relation's truncate trigger runs, before the relation is emptied: one mark naming every
// issue, read before a truncate of issues itself empties it, since a truncate leaves no rows to
// name what it removed. The worker counts each of them again, so a truncate of any one relation
// needs no sweep.
const backlinkMarkTruncateSource = `
begin
  insert into public.issue_backlink_marks (relation, op, issues, nodes)
  values (tg_table_name, 'truncate', array(select i.key collate "C" from public.issues i order by 1), '[]');
  perform pg_catalog.pg_notify('dispatch_issue_backlink_marks', '');
  return null;
end `

// backlinkMarkTriggers is the four triggers that mark relation, created on table, a statement
// each, as the migration creates them on the relation itself and a partitioned relation would on
// itself and on each of its partitions: Postgres fires a statement trigger only on the table a
// statement names, so a write into a partition marks through the partition's own triggers and a
// write through the parent through the parent's. Postgres takes transition tables only on a
// trigger of one event, so insert, update and delete are three triggers running one function.
func backlinkMarkTriggers(relation backlinkMarkedRelation, table string) string {
	function := "public.issue_backlink_mark_" + relation.name + "()"
	name := "issue_backlink_mark_" + relation.name
	return "create trigger " + name + "_insert after insert on public." + table + "\n" +
		"  referencing new table as new_rows\n" +
		"  for each statement execute function " + function + ";\n" +
		"create trigger " + name + "_update after update on public." + table + "\n" +
		"  referencing old table as old_rows new table as new_rows\n" +
		"  for each statement execute function " + function + ";\n" +
		"create trigger " + name + "_delete after delete on public." + table + "\n" +
		"  referencing old table as old_rows\n" +
		"  for each statement execute function " + function + ";\n" +
		"create trigger " + name + "_truncate before truncate on public." + table + "\n" +
		"  for each statement execute function public.issue_backlink_mark_truncate();\n"
}
