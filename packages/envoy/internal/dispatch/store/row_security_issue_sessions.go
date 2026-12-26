package store

import (
	"fmt"
	"maps"
	"strings"
)

const issueSessionsParentHeader = "-- Deferred event maintenance cannot create a pair after its live issue has disappeared.\n"

const issueSessionsParentFunctionsSQL = `create or replace function public.recompute_issue_session(p_issue_key text, p_session_id text) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  earliest timestamptz;
begin
  if p_issue_key is null or p_session_id is null then
    raise exception 'an issue session needs an issue and a session' using errcode = 'not_null_violation';
  end if;

  insert into public.issue_sessions (issue_key, session_id, first_at)
  select issue.key, p_session_id, 'infinity'::timestamptz
    from public.issues issue
   where issue.key = p_issue_key
     for key share of issue
  on conflict (issue_key, session_id) do update
     set first_at = public.issue_sessions.first_at;

  select min(e.created_at)
    into earliest
    from public.events e
   where e.issue_key = p_issue_key
     and e.actor->>'kind' = 'session'
     and e.actor->>'id' = p_session_id;

  if earliest is null then
    delete from public.issue_sessions s
     where s.issue_key = p_issue_key
       and s.session_id = p_session_id;
  else
    update public.issue_sessions s
       set first_at = earliest
     where s.issue_key = p_issue_key
       and s.session_id = p_session_id;
  end if;
end;
$$;
revoke all on function public.recompute_issue_session(text, text) from public;
create or replace function public.events_issue_sessions_inserted() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  insert into public.issue_sessions (issue_key, session_id, first_at)
  select new.issue_key, new.actor->>'id', new.created_at
    from public.issues issue
   where issue.key = new.issue_key
     and exists (select from public.events event where event.id = new.id)
     for key share of issue
  on conflict (issue_key, session_id) do update
     set first_at = excluded.first_at
   where excluded.first_at < public.issue_sessions.first_at;
  return null;
end;
$$;
revoke all on function public.events_issue_sessions_inserted() from public;
`

// RowSecurityIssueSessionsSQL renders parent-safe maintenance before enabling the required live-issue stamp.
func RowSecurityIssueSessionsSQL(classes RowSecurityList) (string, error) {
	classes = maps.Clone(classes)
	table, found := classes["issue_sessions"]
	if !found {
		return "", fmt.Errorf("issue sessions: canonical class is absent")
	}
	table.ParentGuard = true
	classes["issue_sessions"] = table
	stamp, err := classes.stampSQL("issue_sessions")
	if err != nil {
		return "", err
	}
	return issueSessionsParentHeader + issueSessionsParentFunctionsSQL + stamp, nil
}

// RowSecurityIssueSessionsDownSQL restores the preceding owner-run functions and unguarded stamper.
func RowSecurityIssueSessionsDownSQL() (string, error) {
	stamp, err := contentSQLRegistry().stampSQL("issue_sessions")
	if err != nil {
		return "", err
	}
	source, err := migrationFiles.ReadFile("migrations/20261204124951_events_issue_sessions.up.sql")
	if err != nil {
		return "", err
	}
	var sql strings.Builder
	sql.WriteString(stamp)
	for _, function := range []struct{ name, arguments string }{
		{"recompute_issue_session", "text, text"},
		{"events_issue_sessions_inserted", ""},
	} {
		declaration := "create function " + function.name + "("
		start := strings.Index(string(source), declaration)
		if start < 0 {
			return "", fmt.Errorf("issue sessions: original function %s is absent", function.name)
		}
		body := string(source[start:])
		end := strings.Index(body, "\n$$;")
		if end < 0 {
			return "", fmt.Errorf("issue sessions: original function %s is unterminated", function.name)
		}
		sql.WriteString(restoredFunctionSQL(strings.Replace(body[:end+len("\n$$;")], "create function ", "create or replace function public.", 1)))
		signature := "public." + function.name + "(" + function.arguments + ")"
		fmt.Fprintf(&sql, "alter function %s security definer;\nalter function %s set search_path = pg_catalog, public, pg_temp;\nrevoke all on function %s from public;\n", signature, signature, signature)
	}
	return sql.String(), nil
}
