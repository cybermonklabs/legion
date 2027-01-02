//go:build testhooks

package store

const closedRowsHead = `-- 20270101160000_going_rows_closed.up.sql: nobody can say what some rows of the command bar were made from: an answer about an
-- issue that an agent held and that no source names, and what a run stored before runs noted their sources. Such a row had no
-- second projects, and every full member reads a row without them once the row policies judge. It takes the mark '!' instead,
-- which no reader has among their projects. While no project is private, and while row security is off, everybody reads it as
-- before.
-- Replacing a function locks no table. The key fill marks the stored rows, and waits before each step for the writes that
-- still ran an earlier stamp. A step that has started walked past rows under that stamp, so it begins again.
-- The key fill then waits until somebody lets it go on: the server of the release before, which runs until this one has taken its
-- place, could otherwise walk such a step under the stamp that it knows and end it, and nobody would begin it again.
set local lock_timeout = '500ms';
`

const judgedAsStored = `if tg_op = 'UPDATE' then
  t.target_project_keys := old.target_project_keys;
  t.copied_project_keys := case when not copy_replacing then old.copied_project_keys end;
elsif new.target_project_keys is null then
  t.copied_project_keys := null;
end if;
`

// goingTablesThen are goingTables as they stood when their rows were closed.
var goingTablesThen = append([]string{"going_events"}, goingTables...)

func beforeClosedRows(source RowSecurityList) RowSecurityList {
	classes := beforeReplyPreviews(source)
	for _, name := range goingTablesThen {
		table := classes[name]
		table.ClosedUnplaced, table.NobodyWhen = false, ""
		classes[name] = table
	}
	return classes
}

func contentBeforeClosedRows() RowSecurityList {
	return beforeAgreements(contentOnlyRegistry(withDeclaredSurfaces(beforeJoinedStage(beforeClosedRows(RowSecurityClasses)))))
}

// RowSecurityClosedRowsSQL renders the stamps that close a row of the command bar which nobody can place, and begins each
// step of the key fill over those tables again.
func RowSecurityClosedRowsSQL() (string, error) {
	changed, err := changedStatements(contentBeforeClosedRows(), contentBeforeReplyPreviews())
	if err != nil {
		return "", err
	}
	return closedRowsHead + changed + `
do $$
begin
  update key_fills set next_block = 0, stale = 0, done_at = null
  where started_at is not null and table_name in (` + QuoteLiterals(goingTablesThen) + `);
  if found then
    update key_fill_control set paused = true;
  end if;
end
$$;
`, nil
}
