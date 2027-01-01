//go:build testhooks

package store

import "strings"

const leftToFillSetting = "dispatch.left_to_fill_"

const leftToFillHeader = `-- A row of document_blocks or document_block_texts from before the key columns has no keys until the key fill reaches it,
-- and zz_row_security_stamp_unfilled stamps such a row at each update. One write changes many rows of these tables: an
-- edit moves every block behind its place, while it holds the lock of its issue. It would run a stamp for each of them.
--
-- Until the fill of the table begins, an update leaves such a row to it. zz_row_security_stamp still stamps a row whose
-- document or version changes. Once the fill has begun, each update stamps the row, because it can bring the row to a page
-- that the fill has passed.
set local lock_timeout = '500ms';
`

const leftToFillDownHeader = `-- Each update of a block or of a block's text without keys stamps the row again, also before the key fill begins. Every
-- build can serve meanwhile. A refused lock changes nothing: run the file again.
`

const leftToFillFunctionSQL = `create or replace function public.row_security_left_to_fill() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform pg_current_xact_id();
  perform set_config('` + leftToFillSetting + `' || tg_table_name,
    (not exists (select from public.key_fills fill where fill.table_name = tg_table_name and fill.started_at is not null))::text, true);
  return null;
end
$$;
revoke all on function public.row_security_left_to_fill() from public;
`

var leftToFillTables = []string{"document_block_texts", "document_blocks"}

func (l RowSecurityList) unfilledTriggerSQL(name string) string {
	return l.unfilledTriggerIn(name, stampForm{})
}

func (l RowSecurityList) unfilledTriggerIn(name string, form stampForm) string {
	on := " before update on public." + name + " "
	unfilled := "(" + l.unfilledRow(name, "old") + ") and (" + l.unfilledRow(name, "new") + ")"
	asks := ""
	if l[name].UpdatesLeaveUnfilled {
		asks = "create or replace trigger zz_row_security_left_to_fill" + on + "for each statement execute function public.row_security_left_to_fill();\n"
		unfilled = "current_setting('" + leftToFillSetting + name + "', true) is distinct from 'true' and " + unfilled
	}
	return asks + "create or replace trigger zz_row_security_stamp_unfilled" + form.suffix() + on + form.rows(unfilled) + " execute function public." + name + form.suffix() + "_row_security_stamp();\n"
}

func beforeLeftToFill(classes RowSecurityList) RowSecurityList {
	for _, name := range leftToFillTables {
		table := classes[name]
		table.UpdatesLeaveUnfilled = false
		classes[name] = table
	}
	return classes
}

// RowSecurityLeftToFillSQL renders the triggers that leave the old rows of two tables to a key fill that has not begun.
func RowSecurityLeftToFillSQL() (string, error) {
	var triggers strings.Builder
	for _, name := range leftToFillTables {
		triggers.WriteString(RowSecurityClasses.unfilledTriggerSQL(name))
	}
	return triggersAtOnce(leftToFillHeader + leftToFillFunctionSQL + triggers.String()), nil
}

// RowSecurityLeftToFillDownSQL puts back the triggers that stamp such a row at each update.
func RowSecurityLeftToFillDownSQL() (string, error) {
	var triggers strings.Builder
	for _, name := range leftToFillTables {
		triggers.WriteString("drop trigger zz_row_security_left_to_fill on public." + name + ";\n" + contentFinalRegistry().unfilledTriggerSQL(name))
	}
	return leftToFillDownHeader + lockAtOnce("access exclusive", leftToFillTables) + triggers.String() +
		"drop function public.row_security_left_to_fill();\n", nil
}
