//go:build testhooks

package store

import "github.com/cybermonklabs/legion/packages/envoy/internal/contracts"

// NamesAgentSQL is whether an entry shows its reader the agent that wrote it, in a statement of a request: api's rule of
// a hidden agent (hidesAgent) for the entry's whole actor. The statement has found the entry by agent, the id of its
// writer, and has judged that id itself, so what is left is what this one actor adds: its project, and the agent that
// acted. An actor of another kind passes. A request sees no hidden project and no hidden agent, so it asks the functions
// that do.
func NamesAgentSQL(actor, agent string) string {
	acting := actingSessionSQL(actor)
	// PostgreSQL counts ->> as leaky, so under the policy of agent_sessions no index finds the row of the agent that acted.
	// The function runs without the policy.
	actingIs := func(standing string) string {
		return `coalesce(` + acting + ` <> ` + agent + `, false) and exists (select from public.dispatch_agent_standings(array[` + acting + `], array[null]::text[]) named
           where named.standing = '` + standing + `')`
	}
	return `(` + unlessTheOwnerAsks + namesAgentSQL(actor, agent,
		`exists (select from public.dispatch_hidden_projects(`+actorProjectsSQL(actor, agent)+`))`,
		actingIs(AgentHidden),
		`exists (select from public.agent_sessions placed where placed.id = `+agent+`
             and placed.project_key = any((`+requestRowViewer.Projects+`)::text[]) offset 0)
           or `+actingIs(AgentPlaced)) + `)`
}

// ownerNamesAgentSQL is NamesAgentSQL in a function that runs as the tables' owner.
func ownerNamesAgentSQL(actor, agent string) string {
	return `(` + unlessTheOwnerAsks + ownerAgentRuleSQL(actor, agent) + `)`
}

// unlessTheOwnerAsks lets the tables' owner find every entry. dispatch_search_items has no such exception, since the
// server calls it as the owner for a caller who does not see everything (OwnerReadsSearchCandidates).
const unlessTheOwnerAsks = `not (select public.dispatch_request_role()) or `

// ownerAgentRuleSQL is the rule in a function that runs as the tables' owner. It judges agent too, since the function is
// given ids that nobody has judged. An agent without a project hides from nobody; to a reader who sees no project at all,
// "<> all" alone would hide it.
func ownerAgentRuleSQL(actor, agent string) string {
	seen := `(` + requestRowViewer.Projects + `)::text[]`
	return namesAgentSQL(actor, agent,
		`exists (select from public.projects named where named.key = any(`+actorProjectsSQL(actor, agent)+`)
           and named.key <> all(`+seen+`) offset 0)`,
		`exists (select from public.agent_sessions named where named.id = any(array[`+agent+`, `+actingSessionSQL(actor)+`])
           and named.project_key is not null and named.project_key <> all(`+seen+`) offset 0)`,
		`exists (select from public.agent_sessions placed where placed.id = any(array[`+agent+`, `+actingSessionSQL(actor)+`])
             and placed.project_key = any(`+seen+`) offset 0)`)
}

func actingSessionSQL(actor string) string { return `(` + actor + `->'act'->>'session')` }

func actorProjectsSQL(actor, agent string) string {
	daemonOf := func(session string) string {
		return `substring(` + session + ` from '^` + contracts.LegionDaemonSessionPrefix + `(.*)$')`
	}
	return `array[` + actor + `->>'project', ` + daemonOf(agent) + `, ` + daemonOf(actingSessionSQL(actor)) + `]`
}

func namesAgentSQL(actor, agent, hiddenProject, hiddenAgent, placed string) string {
	projects, seen := actorProjectsSQL(actor, agent), `(`+requestRowViewer.Projects+`)::text[]`
	return requestRowViewer.AllPublic + `
       or ` + actor + `->>'kind' is distinct from 'session'
       or ` + agent + ` = (select public.dispatch_viewer_session())
       or (array_remove(` + projects + `, null) <@ ` + seen + ` or not ` + hiddenProject + `)
      and (` + hiddenAgent + `) is not true
      and (` + requestRowViewer.Open + ` or ` + projects + ` && ` + seen + `
           or ` + placed + `
           or lower(btrim(` + actor + `->>'owner', E' \t\n\x0b\f\r')) = (select public.dispatch_viewer_person()))`
}
