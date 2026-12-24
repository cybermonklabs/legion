package refs

import (
	"maps"
	"slices"
	"strings"
)

type backlinkMarkedRelation struct {
	backlinkCountedRelation
	named  []string
	issues []backlinkMarkedName
	nodes  []backlinkMarkedName
}

type backlinkMarkedName struct {
	kind, id, when string
}

var backlinkMarkedRelations = backlinkMarkedRelationsOf(backlinkCountedRelations, backlinkMarkNamesByRelation())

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

type backlinkMarkNames struct {
	named  []string
	issues []backlinkMarkedName
	nodes  []backlinkMarkedName
}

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

func qualified(alias string, columns []string) string {
	read := make([]string, len(columns))
	for i, column := range columns {
		read[i] = alias + "." + column
	}
	return strings.Join(read, ", ")
}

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

func guarded(name backlinkMarkedName) string {
	if name.when == "" {
		return name.id
	}
	return "case when " + name.when + " then " + name.id + " end"
}

const backlinkMarkTruncateSource = `
begin
  insert into public.issue_backlink_marks (relation, op, issues, nodes)
  values (tg_table_name, 'truncate', array(select i.key collate "C" from public.issues i order by 1), '[]');
  perform pg_catalog.pg_notify('dispatch_issue_backlink_marks', '');
  return null;
end `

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
