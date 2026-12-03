package refs

import (
	"slices"
	"strings"
)

// The issue's backlink count is kept in the background: each statement that writes a relation the
// count reads (backlinkCountSQL for an issue) leaves a mark in its own transaction, and a worker
// counts again each issue a mark names, after the write has committed. Migration
// 20261201201940_backlink_counts makes the marks: on each relation of backlinkMarkedRelations, one
// statement trigger after each of insert, update and delete, which reads the statement's own
// transition rows alone and inserts at most one backlink_marks row naming what those rows name,
// and one before truncate, which names every issue. A write so takes no lock a worker takes and
// waits for no count.
//
// A mark names the issues a changed row names itself, before and after the change, and the nodes
// it names that are no issue: a block that cites, a node whose visibility changed. The worker
// turns a node into the issues that cite it in its own snapshot, after the write committed, so a
// link another transaction adds at the same moment is never missed, as a lookup inside the
// writer's transaction could miss it.

// backlinkMarkedRelation is one relation the issue's count reads, as its triggers mark it: its
// name, the columns the count reads of it, sorted (counted), the other columns its names read
// (named), and what a changed row of it names. Each name is SQL over the changed row, aliased r:
// an issue key, or a node pair of a kind and an id, either one null where the row names none. A
// pair stays a pair in the mark, so the worker reads which node it is.
//
// An update marks only the rows whose counted columns changed: a row whose old and new values of
// every counted column are the same names nothing, so an update of an issue's title or of a
// node's made_at leaves no mark, while a change of any counted column marks what both the old
// and the new row name.
type backlinkMarkedRelation struct {
	name    string
	counted []string
	named   []string
	issues  []backlinkMarkedName
	nodes   []backlinkMarkedName
}

// backlinkMarkedName is one name a changed row gives: id, the issue key or the node id, and for a
// node, kind, its kind; each SQL over the row r. when, where it is set, is the test the row must
// pass to give the name.
type backlinkMarkedName struct {
	kind, id, when string
}

// backlinkMarkedRelations is every relation the issue's count reads, by name: the tables of its
// nine arms and of the three SQL functions it calls (block_ref_listed, block_pointer_targets and
// user_threads_login, which reads none). TestTriggerInventoryFromIssueStatement holds it to what
// the statement reads, as Postgres's own pg_depend rows of the statement name it, and holds each
// relation's installed trigger function to the text backlinkMarkFunction renders from it.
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
var backlinkMarkedRelations = backlinkMarkedRelationsOf([]backlinkMarkedRelation{
	{name: "artifacts", counted: []string{"id", "issue_key", "ref_key"},
		issues: []backlinkMarkedName{{id: `r.issue_key`}},
		nodes:  []backlinkMarkedName{{kind: `'artifact'`, id: `r.ref_key`}, {kind: `'artifact-id'`, id: `r.id::text`}}},
	{name: "block_refs", counted: []string{"artifact_id", "from_node", "kind", "node_address", "node_kind", "to_id", "to_kind", "to_types"},
		issues: []backlinkMarkedName{{id: `r.to_id`, when: `r.to_kind = 'issue'`}},
		nodes:  []backlinkMarkedName{{kind: `'block'`, id: `r.from_node`, when: `r.to_kind <> 'issue'`}}},
	{name: "document_blocks", counted: []string{"node_id", "type"},
		nodes: []backlinkMarkedName{{kind: `'block'`, id: `r.node_id`}}},
	{name: "graph_nodes", counted: []string{"attributes", "id", "kind", "made_by", "state", "visibility"},
		issues: []backlinkMarkedName{{id: `r.id`, when: `r.kind = 'issue'`}},
		nodes:  []backlinkMarkedName{{kind: `r.kind`, id: `r.id`}}},
	{name: "graph_tuples", counted: []string{"asserted", "from_id", "from_kind", "kind", "seq", "to_id", "to_kind"},
		issues: []backlinkMarkedName{{id: `r.to_id`, when: `r.to_kind = 'issue'`}},
		nodes:  []backlinkMarkedName{{kind: `r.from_kind`, id: `r.from_id`, when: `r.to_kind <> 'issue'`}}},
	{name: "issue_links", counted: []string{"issue_key", "kind", "target_key"},
		issues: []backlinkMarkedName{{id: `r.target_key`, when: `r.kind = 'blocked_by'`}},
		nodes:  []backlinkMarkedName{{kind: `'issue'`, id: `r.issue_key`}}},
	{name: "issues", counted: []string{"key", "parent_key"},
		issues: []backlinkMarkedName{{id: `r.key`}, {id: `r.parent_key`}},
		nodes:  []backlinkMarkedName{{kind: `'issue'`, id: `r.key`}}},
	{name: "refs", counted: []string{"from_id", "from_kind", "kind", "to_id", "to_kind"},
		issues: []backlinkMarkedName{{id: `r.to_id`, when: `r.to_kind = 'issue'`}},
		nodes:  []backlinkMarkedName{{kind: `r.from_kind`, id: `r.from_id`, when: `r.to_kind <> 'issue'`}}},
})

// backlinkMarkedRelationsOf is relations with the blocks table and the block refs table of each
// item kind (itemKinds), sorted by name: an item's blocks are read by the item's id, the block's
// id and its position, its block refs by the item's id, the block's id, the citing block's node
// and the far end.
func backlinkMarkedRelationsOf(relations []backlinkMarkedRelation) []backlinkMarkedRelation {
	for _, kind := range itemKinds {
		tables, _ := kind.tables()
		relations = append(relations,
			backlinkMarkedRelation{name: tables.blocks, counted: sortedColumns(tables.item, "block_id", "position"), named: []string{"node_id"},
				nodes: []backlinkMarkedName{
					{kind: `'` + kind.BlockKind() + `'`, id: `r.node_id`},
					{kind: `'` + kind.BlockKind() + `_key'`, id: `r.` + tables.item + `::text || '/' || r.block_id`},
				}},
			backlinkMarkedRelation{name: tables.refs, counted: sortedColumns(tables.item, "block_id", "from_node", "to_id", "to_kind"),
				issues: []backlinkMarkedName{{id: `r.to_id`, when: `r.to_kind = 'issue'`}},
				nodes:  []backlinkMarkedName{{kind: `'` + kind.BlockKind() + `'`, id: `r.from_node`, when: `r.to_kind <> 'issue'`}}},
		)
	}
	slices.SortFunc(relations, func(a, b backlinkMarkedRelation) int { return strings.Compare(a.name, b.name) })
	return relations
}

// sortedColumns is columns sorted, as backlinkMarkedRelation holds its counted columns.
func sortedColumns(columns ...string) []string {
	slices.Sort(columns)
	return columns
}

// backlinkMarkFunction is the source of backlink_mark_<relation>(), the function the relation's
// insert, update and delete triggers run, as pg_proc.prosrc holds it: the text between the
// migration's dollar quotes. It reads the statement's transition rows alone, new_rows for an
// insert, old_rows for a delete and both for an update, and inserts at most one backlink_marks
// row: the issues and the node pairs the rows name, each sorted in byte order and given once,
// none when the rows name nothing. It notifies dispatch_backlink_marks only when it inserted one.
// The migration's definition of each such function also carries
// `set plan_cache_mode = force_generic_plan`, which pg_proc.proconfig holds and prosrc does not.
// That setting lets each parameterized insert use a generic plan from its first execution and
// reuse it until Postgres invalidates it, as after a schema or statistics change.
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
	var b strings.Builder
	b.WriteString("\nbegin\n")
	b.WriteString("  if tg_op = 'INSERT' then\n")
	b.WriteString(backlinkMarkStatement(relation, "new_rows", "insert"))
	b.WriteString("  elsif tg_op = 'UPDATE' then\n")
	b.WriteString(moved + backlinkMarkStatement(relation, "moved", "update"))
	b.WriteString("  else\n")
	b.WriteString(backlinkMarkStatement(relation, "old_rows", "delete"))
	b.WriteString("  end if;\n")
	b.WriteString("  if found then\n")
	b.WriteString("    perform pg_catalog.pg_notify('dispatch_backlink_marks', '');\n")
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
	return "    insert into public.backlink_marks (relation, op, issues, nodes)\n" +
		"    select tg_table_name, '" + op + "', m.issues, m.nodes\n" +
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

// backlinkMarkTruncateSource is the source of backlink_mark_truncate(), the function every marked
// relation's truncate trigger runs, before the relation is emptied: one mark naming every issue,
// read before a truncate of issues itself empties it, since a truncate leaves no rows to name what
// it removed. The worker counts each of them again, so a truncate of any one relation needs no
// sweep.
const backlinkMarkTruncateSource = `
begin
  insert into public.backlink_marks (relation, op, issues, nodes)
  values (tg_table_name, 'truncate', array(select i.key collate "C" from public.issues i order by 1), '[]');
  perform pg_catalog.pg_notify('dispatch_backlink_marks', '');
  return null;
end `

// backlinkMarkTriggers is the four triggers that mark relation, created on table, a statement
// each, as the migration creates them on the relation itself and a partitioned relation would on
// itself and on each of its partitions: Postgres fires a statement trigger only on the table a
// statement names, so a write into a partition marks through the partition's own triggers and a
// write through the parent through the parent's. Postgres takes transition tables only on a
// trigger of one event, so insert, update and delete are three triggers running one function.
func backlinkMarkTriggers(relation backlinkMarkedRelation, table string) string {
	function := "public.backlink_mark_" + relation.name + "()"
	name := "backlink_mark_" + relation.name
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
		"  for each statement execute function public.backlink_mark_truncate();\n"
}
