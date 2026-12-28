package store

const agentStandingsHeader = `-- An agent is hidden from a reader where the project that Dispatch stores for it is. The policy of agent_sessions hides
-- that row, so to dispatch_app a hidden agent and one without a row look the same. This function runs as the tables'
-- owner and says of each id that it is given, and of no other, whether the stored project is hidden from the caller. The
-- owner beside an id is the person that the record names for the agent, null where it names none, and comes back as given.
-- The project that a record names for an agent can be one that nobody has made, and that hides no agent. The policy of
-- projects makes such a name and a hidden project look the same, so the second function answers as the owner, too.
`

// The two words of dispatch_agent_standings. An agent of which Dispatch stores no project has neither.
const (
	AgentHidden = "hidden"
	AgentPlaced = "placed"
)

// RowSecurityAgentStandingsSQL renders the owner-run functions that say which of the agents an answer names have a stored
// project that is hidden from the caller, and which of the projects that it names exist and are hidden.
func RowSecurityAgentStandingsSQL() string {
	return agentStandingsHeader + requestReadSQL("dispatch_agent_standings", "asked text[], owners text[]", "text[], text[]", "table (id text, owner text, standing text)", "",
		`  select named.id, named.owner, case when t.project_key in (select unnest(`+requestRowViewer.Projects+`)) then '`+AgentPlaced+`' else '`+AgentHidden+`' end
    from unnest(asked, owners) as named(id, owner)
    join public.agent_sessions t on t.id = named.id
   where t.project_key is not null`) +
		requestReadSQL("dispatch_hidden_projects", "asked text[]", "text[]", "table (key text)", "", `  select t.key
    from public.projects t
   where t.key = any(asked)
     and t.key not in (select unnest(`+requestRowViewer.Projects+`))`)
}

// RowSecurityAgentStandingsDownSQL drops what RowSecurityAgentStandingsSQL creates.
func RowSecurityAgentStandingsDownSQL() string {
	return "drop function public.dispatch_agent_standings(text[], text[]);\ndrop function public.dispatch_hidden_projects(text[]);\n"
}
