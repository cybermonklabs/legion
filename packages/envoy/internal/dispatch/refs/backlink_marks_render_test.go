package refs

type backlinkMarkedRelation struct {
	backlinkCountedRelation
	// named are the columns a mark names a row by that the count does not read.
	named []string
}

var backlinkMarkedRelations = backlinkMarkedRelationsOf(backlinkCountedRelations)

func backlinkMarkedRelationsOf(counted []backlinkCountedRelation) []backlinkMarkedRelation {
	named := map[string][]string{}
	for _, kind := range itemKinds {
		tables, _ := kind.tables()
		named[tables.blocks] = []string{"node_id"}
	}
	marked := make([]backlinkMarkedRelation, len(counted))
	for i, relation := range counted {
		marked[i] = backlinkMarkedRelation{backlinkCountedRelation: relation, named: named[relation.name]}
	}
	return marked
}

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
