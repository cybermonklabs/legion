package refs

import (
	"strconv"
	"strings"
)

func keptStoredCountChecks() []string {
	return []string{
		`c.target_kind = 'ask'`,
		`c.target_id = any($1::text[])`,
		`(not (select public.dispatch_request_role()) or ((select public.dispatch_viewer_sees_every_project()) and not c.source_restricted))`,
		`c.definition = $2::text`,
		`c.storage = ` + keptCountStorage,
		`not exists (select 1 from backlink_marks m where m.target_kind = 'ask' and m.target_id = c.target_id)`,
		`(select count(*) from pending_rows) <= ` + strconv.Itoa(keptPendingReadLimit),
		`not exists (select 1 from pending_rows p where p.kind = 'everything')`,
		`not exists (select 1 from pending_reached r where r.ask = c.target_id)`,
	}
}

func keptStoredCountBody(checks []string) string {
	return `with ` + keptPendingRead + `
	select c.target_id, (` + keptReaderCount("c") + `)::integer
	from backlink_counts c
	where ` + strings.Join(checks, "\n\t\tand ")
}

func keptStoredCountFunction(name, body string) string {
	return `create or replace function ` + name + `(text[], text, jsonb)
returns table (ask_id text, kept_count integer)
language sql stable security definer
set search_path = pg_catalog, public, pg_temp
as $kept$
` + body + `
$kept$;
revoke all on function ` + name + `(text[], text, jsonb) from public, dispatch_row_limited;
grant execute on function ` + name + `(text[], text, jsonb) to dispatch_app;
`
}

// KeptCountRequestReaderSQL renders the versioned stored-count reader and its owner-run invalidation path.
func KeptCountRequestReaderSQL() string {
	var sql strings.Builder
	sql.WriteString("-- Stored ask counts stay private; request reads receive only usable adjusted counts.\n\n")
	functions := []string{
		"backlink_mark_links(text[], text[])", "backlink_mark_pending(text, text[])", "backlink_mark_truncate()",
	}
	for _, table := range keptCountedRelations {
		functions = append(functions, "backlink_mark_"+table+"()")
	}
	for _, signature := range functions {
		sql.WriteString("alter function public." + signature + " security definer;\n")
		sql.WriteString("alter function public." + signature + " set search_path = pg_catalog, public, pg_temp;\n")
		sql.WriteString("revoke all on function public." + signature + " from public, dispatch_app, dispatch_row_limited;\n")
	}
	sql.WriteByte('\n')
	sql.WriteString(keptSourceInvalidationSQL())
	sql.WriteByte('\n')
	sql.WriteString(keptStoredCountFunction("public.dispatch_kept_ask_counts_v1", keptStoredCountBody(keptStoredCountChecks())))
	sql.WriteString("\ninsert into public.backlink_pending (kind, key) values ('everything', '');\n")
	return sql.String()
}
