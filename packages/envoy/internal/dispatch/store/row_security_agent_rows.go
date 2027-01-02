//go:build testhooks

package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// ownMarkSQL passes what the reader marked, and no other person's mark. The agent does not count: a person keeps their marks
// on an agent that they no longer see.
const ownMarkSQL = "login = (select public.dispatch_viewer_person())"

// agentSeenSQL passes a row about an agent to a request that dispatch_session_hidden does not hide that agent from. agent is
// the column that names it. A policy asks it of every row of a statement, so both sets are read once for the statement and
// each row is looked up in one of them; asked once for each row, dispatch_session_hidden takes seconds over a whole table.
//
// A full member is shown every agent but a few, so their set holds the hidden ones, by hash, because a request may call the
// function. Two names with one hash can only hide an agent. Any other reader is shown their person's agents alone, and that
// set holds names: a name can be made for a hash.
func agentSeenSQL(agent string) string {
	return requestRowViewer.AllPublic + " or " + agent + " = (select public.dispatch_viewer_session()) or case when " + requestRowViewer.Open +
		" then hashtextextended(" + agent + ", 0) not in (select hidden from public.dispatch_agents_hidden() hidden) else " +
		agent + " in (select own from public.dispatch_agents_own() own) end"
}

// requestRule is the SQL condition under which a request reads a row of the table. keys is the one that the row's stored keys
// decide, and it holds wherever AboutAgent and OwnMark say nothing.
func (t RowSecurityTable) requestRule(keys string) string {
	switch {
	case t.AboutAgent != "":
		return agentSeenSQL(t.AboutAgent)
	case t.OwnMark == everyRow:
		return ownMarkSQL
	case t.OwnMark != "":
		return "case when " + t.OwnMark + " then " + ownMarkSQL + " else " + keys + " end"
	}
	return keys
}

const agentRowFunctionsMigration = "20270102120006_agent_row_functions"

var agentRowsPolicies = tableStage{
	Step: "agent_rows_policy", First: "20270102120008", Other: "20270102120007", Wait: "500ms",
	About:      "A request reads a row of %s by the agent that it names, or by the person whose mark it is.",
	AboutOther: "A request reads a row of these tables by the agent that it names, or by the person whose mark it is.",
}

// agentsInUnseenSQL selects each agent that a project in unseen hides, in the form that answer gives its name.
func agentsInUnseenSQL(answer string) string {
	var ways []string
	for _, way := range []struct{ agent, from string }{
		{"placed.session_id", "public.session_projects placed where placed.project_key = any(unseen)"},
		{"reached.session_id", "public.session_reached_projects reached where reached.project_key = any(unseen)"},
		{"used.id", "public.agent_sessions used where used.project_key = any(unseen)"},
		{"used.id", "public.agent_sessions used where used.target_project_keys && unseen"},
	} {
		ways = append(ways, "select "+fmt.Sprintf(answer, way.agent)+" from "+way.from)
	}
	return strings.Join(ways, "\n    union all ")
}

const unseenProjectsSQL = `array(
    select p.key from public.projects p
    where p.visibility is distinct from 'public'
      and p.key <> all(coalesce(string_to_array(nullif(current_setting('dispatch.viewer_sees', true), ''), ','), '{}'::text[])))`

func agentSetSQL(name, returns, declared, body string) string {
	return fmt.Sprintf(`create function public.%[1]s() returns setof %[2]s
language plpgsql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
declare
  unseen text[] := %[3]s;%[4]s
begin
%[5]s
end
$$;
revoke all on function public.%[1]s() from public;
grant execute on function public.%[1]s() to dispatch_app;
`, name, returns, unseenProjectsSQL, declared, body)
}

// RowSecurityAgentRowFunctionsSQL renders the two sets that agentSeenSQL looks an agent up in.
func RowSecurityAgentRowFunctionsSQL() string {
	return `-- The agents that a request is not shown, and those of its person, each as one set for a statement. They follow
-- dispatch_session_hidden, and a test compares their answers with its.
--
-- dispatch_agents_hidden is for a full member: each agent that wrote in, reached, belongs to or used a login for a private
-- project that the reader does not see. It answers hashes, so no name leaves it, and nothing to any other reader, from whom
-- each agent of somebody else is hidden alike.
--
-- dispatch_agents_own is for every other reader: the agents of their person, without those that a private project hides
-- from them. While it is unknown in which projects agents wrote, it answers none once a project is private.
--
-- This file locks no table.
` + agentSetSQL("dispatch_agents_hidden", "bigint", "", `  if not public.dispatch_viewer_open() then
    return;
  end if;
  return query
    `+agentsInUnseenSQL("hashtextextended(%s, 0)")+";") +
		agentSetSQL("dispatch_agents_own", "text", "\n  me text := public.dispatch_viewer_person();", `  if coalesce(public.dispatch_privacy_active(), true) and not exists (select from public.session_projects_filled) then
    return;
  end if;
  return query
    with used as materialized (
      select held.id from public.agent_sessions held where held.person = me
    ), tied as materialized (
      select held.session_id as id, held.first_at from public.session_owners held where held.login = me
    ), own as materialized (
      select used.id from used
      union all
      select tied.id from tied
      where tied.id not in (select used.id from used)
        and not exists (
          select from public.session_owners newer
          where newer.session_id = tied.id and (newer.first_at > tied.first_at or newer.first_at = tied.first_at and newer.login <> me)
          offset 0)
    )
    select own.id from own where own.id not in (
    `+agentsInUnseenSQL("%s")+");")
}

// RowSecurityAgentRowMigrations renders the policies of each table that AboutAgent or OwnMark is set on.
func RowSecurityAgentRowMigrations() ([]RowSecurityMigration, error) {
	classes := contentNewestRegistry()
	parts := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(classes)) {
		if classes[name].AboutAgent == "" && classes[name].OwnMark == "" {
			continue
		}
		policies, err := rowSecurityPolicies(classes, name)
		if err != nil {
			return nil, err
		}
		parts[name] = fmt.Sprintf("alter policy %s on %s using (%s) with check (%s);\n",
			policies[0].Name, pgx.Identifier{"public", name}.Sanitize(), policies[0].Using, policies[0].WithCheck)
	}
	return classes.tableMigrations(agentRowsPolicies, parts)
}
