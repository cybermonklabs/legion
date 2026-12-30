package store

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
)

func init() {
	for name, origins := range sessionOriginCatalogue() {
		table := RowSecurityClasses[name]
		table.SessionOrigins = origins
		RowSecurityClasses[name] = table
	}
}

func sessionUseSources(targets []RowSecurityParent) []RowSecurityParent {
	var sources []RowSecurityParent
	for _, edge := range targets {
		if !edge.Second {
			continue
		}
		at := slices.IndexFunc(sources, func(held RowSecurityParent) bool { return held.Table == edge.Table && held.On == edge.On })
		if at < 0 {
			sources = append(sources, edge)
			continue
		}
		sources[at].Copy = sources[at].Copy && edge.Copy
	}
	return sources
}

func (l RowSecurityList) undecidedSources(name string) []RowSecurityParent {
	return slices.DeleteFunc(sessionUseSources(l[name].Targets), func(source RowSecurityParent) bool { return !l[source.Table].Undecided })
}

func (l RowSecurityList) judgesSessionUse(name string) bool {
	return l[name].Undecided && (len(l[name].SessionOrigins) != 0 ||
		slices.ContainsFunc(l.undecidedSources(name), func(source RowSecurityParent) bool { return source.Copy }))
}

func (l RowSecurityList) copiesFollowedMarks(name string) bool {
	return !l.judgesSessionUse(name) && slices.ContainsFunc(l[name].Targets, func(edge RowSecurityParent) bool {
		return edge.Second && edge.Copy && l[edge.Table].Undecided
	})
}

func (t RowSecurityTable) originWriter(origin RowSecuritySessionOrigin) string {
	return cmp.Or(origin.Writer, "public.session_use_writer("+t.writerActor()+")")
}

func (t RowSecurityTable) ownOriginColumns() ([]string, error) {
	var read []string
	for _, origin := range t.SessionOrigins {
		read = append(read, origin.Session, origin.WrittenAt, origin.When, t.originWriter(origin))
	}
	return columnsRead(strings.Join(read, " "), "t")
}

// PostgreSQL would read the full text of a document along with a whole row, at each call.
func (l RowSecurityList) sessionOriginRowSQL(name, alias string) (string, error) {
	columns, err := l[name].ownOriginColumns()
	if err != nil {
		return "", err
	}
	read := make([]string, 0, len(l[name].Targets))
	for _, source := range l.undecidedSources(name) {
		read = append(read, source.On)
	}
	named, err := columnsRead(strings.Join(read, " "), "t")
	if err != nil {
		return "", err
	}
	columns = slices.Concat(sessionUseRowKeys(name), columns, named)
	slices.Sort(columns)
	return sessionUseKeySQL(slices.Compact(columns), alias), nil
}

func sessionUseEntrySQL(name, alias string) string {
	return "'" + name + ":' || " + sessionUseRowKeySQL(name, alias) + "::text"
}

var unseenByWriterColumns = map[string]string{"messages": "message_id", "definitions": "definition_id"}

func unseenByWriterSQL(name string, origin RowSecuritySessionOrigin) string {
	if origin.Kind != RowSecuritySessionRecipient {
		return "null::text[]"
	}
	return "(select held.project_keys from public.session_use_unseen held where held." + unseenByWriterColumns[name] + " = t.id and held.session_id = (" + origin.Session + ")::text)"
}

func (l RowSecurityList) sessionOriginsSQL(name string) (string, error) {
	class, found := l[name]
	if !found {
		return "", fmt.Errorf("session origins: unknown table %q", name)
	}
	var origins, again []string
	for _, origin := range class.SessionOrigins {
		origins = append(origins, fmt.Sprintf("select %s as entry, (%s)::text as session, (%s)::timestamptz as written_at, '%s'::text as kind, %s as writer, %s as unseen\n    from given_rows t where %s",
			sessionUseEntrySQL(name, "t"), origin.Session, cmp.Or(origin.WrittenAt, "null"), origin.Kind, class.originWriter(origin), unseenByWriterSQL(name, origin), cmp.Or(origin.When, "true")))
	}
	for _, source := range l.undecidedSources(name) {
		reached := "(" + source.On + ")"
		if !source.Copy {
			reached += " and (t.origin_depth <> 0 or cardinality(given_path) <> 0)"
		}
		if source.Table == name {
			again = append(again, "("+reached+")")
			continue
		}
		row, err := l.sessionOriginRowSQL(source.Table, "p")
		if err != nil {
			return "", err
		}
		origins = append(origins, fmt.Sprintf("select above.*\n    from given_rows t join public.%[1]s p on %[2]s\n    cross join lateral public.%[1]s_session_origins(%[3]s, given_path || (%[4]s)) above",
			source.Table, reached, row, sessionUseEntrySQL(name, "t")))
	}
	if len(origins) == 0 {
		origins = append(origins, "select null::text, null::text, null::timestamptz, null::text, null::text, null::text[] where false")
	}
	rows := "with given_rows as (\n    select 0 as origin_depth, t.* from jsonb_populate_record(null::public." + name + ", given_row) t where " + sessionUseEntrySQL(name, "t") + " <> all(given_path)\n"
	if len(again) != 0 {
		rows = strings.Replace(rows, "with ", "with recursive ", 1) + "    union all\n    select t.origin_depth + 1, p.* from given_rows t join public." + name + " p on " + strings.Join(again, " or ") +
			"\n    where " + sessionUseEntrySQL(name, "p") + " <> all(given_path)\n"
	}
	return fmt.Sprintf(`create or replace function public.%[1]s_session_origins(given_row jsonb, given_path text[])
returns table(entry text, session text, written_at timestamptz, kind text, writer text, unseen text[])
language plpgsql stable security definer set search_path = pg_catalog, public, pg_temp as $$
#variable_conflict use_column
begin
  return query %[2]s  )
  select origin.* from (
    %[3]s
  ) origin(entry, session, written_at, kind, writer, unseen) where origin.session is null or origin.session <> '';
end
$$;
revoke all on function public.%[1]s_session_origins(jsonb, text[]) from public;
`, name, rows, strings.Join(origins, "\n    union all\n    ")), nil
}

func (l RowSecurityList) sessionOriginFunctionsSQL() (string, error) {
	needed := map[string]bool{}
	var need func(string)
	need = func(name string) {
		if needed[name] {
			return
		}
		needed[name] = true
		for _, source := range l.undecidedSources(name) {
			need(source.Table)
		}
	}
	for name := range l {
		if l.judgesSessionUse(name) {
			need(name)
		}
	}
	var sql strings.Builder
	for _, name := range slices.Sorted(maps.Keys(needed)) {
		function, err := l.sessionOriginsSQL(name)
		if err != nil {
			return "", err
		}
		sql.WriteString(function)
	}
	return sql.String(), nil
}
