//go:build testhooks

package store

import "fmt"

const agentStandingsHeader = `-- An agent is hidden from a reader where the project that Dispatch stores for it is. The policy of agent_sessions hides
-- that row, so to dispatch_app a hidden agent and one without a row look the same. This function runs as the tables'
-- owner and says of each id that it is given, and of no other, whether the stored project is hidden from the caller. The
-- owner beside an id is the person that the record names for the agent, null where it names none, and comes back as given.
-- An agent without a stored project is named to every full member. Its title and directory come from its work, though, and
-- that can have been in a hidden project: one that a credential of the agent listed, or, where a credential had no list,
-- any that the person behind it sees. What those persons see is worked out here, at the read, so a title comes back once
-- the person has left the project. Where no use of the agent is recorded, one by nobody known is assumed.
-- The project that a record names for an agent can be one that nobody has made, and that hides no agent. The policy of
-- projects makes such a name and a hidden project look the same, so the second function answers as the owner, too.
`

// The words of dispatch_agent_standings. An untitled agent is one of which Dispatch stores no project, and whose title and
// directory can tell of a project that is hidden from the caller. Any other agent without a stored project has no word.
const (
	AgentHidden   = "hidden"
	AgentPlaced   = "placed"
	AgentUntitled = "untitled"
)

// RowSecurityAgentStandingsSQL renders the owner-run functions that say which of the agents an answer names have a stored
// project that is hidden from the caller, whose title goes, and which of the projects that it names exist and are hidden.
func RowSecurityAgentStandingsSQL() string {
	return agentStandingsHeader + requestReadSQL("dispatch_agent_standings", "asked text[], owners text[]", "text[], text[]", "table (id text, owner text, standing text)", "",
		`  with hidden as materialized (
    select p.key, p.owner, p.visibility from public.projects p where p.key not in (select unnest(`+requestRowViewer.Projects+`))
  ), named as materialized (
    select a.id, a.owner, t.project_key, t.target_project_keys, coalesce(t.used_without_list_by, array['']) as people
      from unnest(asked, owners) as a(id, owner)
      left join public.agent_sessions t on t.id = a.id
  ), insiders as materialized (
    `+peopleSeeingProjectsSQL("public.", "hidden")+`
		union select '' from hidden
  )
  select n.id, n.owner,
    case when n.project_key is null then '`+AgentUntitled+`' when n.project_key in (select unnest(`+requestRowViewer.Projects+`)) then '`+AgentPlaced+`' else '`+AgentHidden+`' end
    from named n
   where n.project_key is not null
      or exists (select from hidden h where h.key = any(n.target_project_keys))
      or exists (select from unnest(n.people) used(person) where used.person in (select i.person from insiders i))`) +
		requestReadSQL("dispatch_hidden_projects", "asked text[]", "text[]", "table (key text)", "", `  select t.key
    from public.projects t
   where t.key = any(asked)
     and t.key not in (select unnest(`+requestRowViewer.Projects+`))`)
}

// RowSecurityAgentStandingsDownSQL drops what RowSecurityAgentStandingsSQL creates.
func RowSecurityAgentStandingsDownSQL() string {
	return "drop function public.dispatch_agent_standings(text[], text[]);\ndrop function public.dispatch_hidden_projects(text[]);\n"
}

// peopleSeeingProjectsSQL selects each person who sees at least one row of projects, a relation with the columns key,
// owner and visibility. It is accessrule.PersonSeesProjectSQLIn read from the projects' side, for a question about many people.
func peopleSeeingProjectsSQL(schema, projects string) string {
	return fmt.Sprintf(`/* project access: PeopleSeeingProjectsSQLIn */ select p.owner as person from %[2]s p where p.owner is not null
		union select listed.principal from %[2]s p
			join %[1]sproject_access listed on listed.project_key = p.key and listed.principal_kind = 'person'
		union select member.person from %[2]s p
			join %[1]sproject_access listed on listed.project_key = p.key and listed.principal_kind = 'group'
			join %[1]saccess_group_members member on member.group_name = listed.principal
		union select everyone.email from %[1]speople everyone
			where everyone.member_kind = 'full' and exists (select from %[2]s p where p.visibility = 'public')`, schema, projects)
}
