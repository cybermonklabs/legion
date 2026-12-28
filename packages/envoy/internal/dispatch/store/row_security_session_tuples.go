package store

import (
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
)

const sessionTupleMarksDDL = `-- 20261227043000_session_tuple_marks.up.sql — marks for sessions named by more than 200 graph tuples.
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
revoke all on public.session_tuple_marks from public, dispatch_app;
alter table public.session_tuple_marks enable row level security;
create policy dispatch_row_security on public.session_tuple_marks to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.session_tuple_marks using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
`

// sessionGuardedTables are the tables whose stamp guards a row that names a session which has no row of its own.
func sessionGuardedTables(classes RowSecurityList) []string {
	var names []string
	for name, table := range classes {
		if table.installed() && slices.ContainsFunc(table.Targets, func(edge RowSecurityParent) bool {
			return edge.Table == "agent_sessions" && !edge.Second && !edge.Copy
		}) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// RowSecuritySessionTuplesSQL creates server-only marks. Where graph tuples are installed, it also reinstalls the functions
// that pass a session's keys on, since those read the marks, and the stamps of sessionGuardedTables, since the graph and
// live stages render them by beforeSessionTuples, which leaves the guard out.
func RowSecuritySessionTuplesSQL(classes RowSecurityList) (string, error) {
	var sql strings.Builder
	sql.WriteString(sessionTupleMarksDDL)
	if !classes["graph_tuples"].installed() {
		return sql.String(), nil
	}
	for _, name := range sessionGuardedTables(classes) {
		stamp, err := classes.stampSQL(name)
		if err != nil {
			return "", err
		}
		function, _, _ := strings.Cut(stamp, "\ncreate or replace trigger ")
		sql.WriteString(function + "\n")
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

// beforeSessionTuples copies classes for a stage that runs before session_tuple_marks exists: a function of such a stage
// that named the table would refuse every new session until the stage that creates it.
func beforeSessionTuples(classes RowSecurityList) RowSecurityList {
	stage := cloneRowSecurityClasses(classes)
	for name, table := range stage {
		table.sessionTuplesBefore = true
		stage[name] = table
	}
	return stage
}

func rowSecuritySessionTuplesDownSQL(files fs.FS) (string, error) {
	var functions []string
	if RowSecurityClasses["graph_tuples"].installed() {
		for _, name := range sessionGuardedTables(RowSecurityClasses) {
			functions = append(functions, name+"_row_security_stamp")
		}
		for _, name := range []string{"agent_sessions", "graph_nodes"} {
			if RowSecurityClasses[name].passesKeys() {
				functions = append(functions, name+"_row_security_propagate")
			}
		}
	}
	entries, err := fs.ReadDir(files, "migrations")
	if err != nil {
		return "", err
	}
	definitions := map[string]string{}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".up.sql") || entry.Name() >= "20261227043000_" {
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
