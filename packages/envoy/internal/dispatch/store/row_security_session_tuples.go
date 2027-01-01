//go:build testhooks

package store

import (
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
)

const sessionTupleMarksDDL = `-- 20261229080234_session_tuple_marks.up.sql — marks for sessions named by more than 200 graph tuples.
set local lock_timeout = '500ms';
create table public.session_tuple_marks (
  session_id text primary key,
  place text not null default 'to',
  after_kind text,
  after_at timestamptz,
  after_seq bigint,
  done bigint not null default 0,
  made_at timestamptz not null default now()
);
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (session_id, place, after_kind, after_at, after_seq, done, made_at) on public.session_tuple_marks to dispatch_reader;
  end if;
end
$$;
revoke all on public.session_tuple_marks from public, dispatch_app;
alter table public.session_tuple_marks enable row level security;
create policy dispatch_row_security on public.session_tuple_marks to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.session_tuple_marks using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
`

func beforeSessionTuples(source RowSecurityList) RowSecurityList {
	classes := cloneRowSecurityClasses(source)
	for name, table := range classes {
		table.sessionTuplesBefore = true
		classes[name] = table
	}
	return classes
}

// RowSecuritySessionTuplesSQL creates server-only marks. Where graph tuples are installed, it also reinstalls the functions
// that pass a session's keys on, since those read the marks.
//
// sessionTuplesPrepareSQL is how a session change counts up to 201 naming tuples under its row lock, then makes or resets
// its mark before it touches other tables, including its node. A mark keeps made_at, the earliest start of the
// transactions that made or reset it, across a repeated session change and every committed step. Up to 200 tuples are stamped in that commit
// when no mark exists (sessionTuplesFinishSQL); a session's node leaves those tuples to the session once the session has
// a row. Before the tuple fill starts, an existing unfilled session's first keys may pass over tuples, but a session-row
// insert never does.
func RowSecuritySessionTuplesSQL(classes RowSecurityList) (string, error) {
	var sql strings.Builder
	sql.WriteString(sessionTupleMarksDDL)
	if !classes["graph_tuples"].installed() {
		return sql.String(), nil
	}
	var installed []string
	for _, name := range slices.Sorted(maps.Keys(classes)) {
		if classes[name].installed() && len(classes[name].CustomKeyColumns) == 0 {
			installed = append(installed, name)
		}
	}
	for _, parent := range []string{"agent_sessions", "graph_nodes"} {
		propagation, err := classes.propagateSQL(parent, installed)
		if err != nil {
			return "", err
		}
		if propagation == "" {
			continue
		}
		function, _, _ := strings.Cut(propagation, "\ncreate or replace trigger ")
		sql.WriteString(function + "\n")
	}
	return sql.String(), nil
}

// RowSecuritySessionTuplesDownSQL restores exact preceding function definitions before dropping the marks.
func RowSecuritySessionTuplesDownSQL() (string, error) {
	return rowSecuritySessionTuplesDownSQL(migrationFiles)
}

func rowSecuritySessionTuplesDownSQL(files fs.FS) (string, error) {
	classes := contentFinalRegistry()
	var functions []string
	for _, name := range []string{"agent_sessions", "graph_nodes"} {
		if classes["graph_tuples"].installed() && classes[name].passesKeys() {
			functions = append(functions, name+"_row_security_propagate")
		}
	}
	entries, err := fs.ReadDir(files, "migrations")
	if err != nil {
		return "", err
	}
	definitions := map[string]string{}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".up.sql") || entry.Name() >= "20261229080234_" {
			continue
		}
		content, err := fs.ReadFile(files, "migrations/"+entry.Name())
		if err != nil {
			return "", err
		}
		text := string(content)
		for _, function := range functions {
			start := strings.Index(text, "create or replace function public."+function+"() returns trigger")
			if start < 0 {
				continue
			}
			end := strings.Index(text[start:], "revoke all on function public."+function+"() from public;")
			if end < 0 {
				return "", fmt.Errorf("session tuples: %s has no revoke boundary in %s", function, entry.Name())
			}
			end += start + len("revoke all on function public."+function+"() from public;")
			definitions[function] = text[start:end] + "\n"
		}
	}
	var sql strings.Builder
	sql.WriteString("set local lock_timeout = '500ms';\n")
	for _, function := range functions {
		if definitions[function] == "" {
			return "", fmt.Errorf("session tuples: no preceding definition of %s", function)
		}
		sql.WriteString(definitions[function])
	}
	sql.WriteString("drop table public.session_tuple_marks;\n")
	return sql.String(), nil
}
