package goingtools

// agent_reads.go is the catalogue of every read the command bar's agent may make through the
// route table. One table names each read and the routes it reaches, so the routes a deployment
// mounts for the agent (api: registerGoingAgentRead), the path a named read resolves to
// (api: readPath) and the inventory that holds every route a person reads through to a tool
// (api: everyPersonReadHasATool) all read the same rows. A read bound here gives no permission:
// every request still goes through the route table as the person (dispatch://INFRA-1588/spec#b-r12).

import (
	"net/http"
	"slices"
)

// The reads that are the agent's own, which no dispatch tool names: the planner makes them while
// it builds a plan. agentwire names the first three, and this package may not import it, so the
// names are written out and held to agentwire's by a test.
const (
	ReadRoster       = "read_roster"
	ReadProgress     = "read_progress"
	ReadArchitecture = "read_architecture"
	ReadPeople       = "read_people"
	ReadAgents       = "read_agents"
	ReadLabels       = "read_labels"

	ReadAccess        = "read_access"
	ReadAgentWork     = "read_agent_work"
	ReadArtifacts     = "read_artifacts"
	ReadAsks          = "read_asks"
	ReadBroadcasts    = "read_broadcasts"
	ReadChecks        = "read_checks"
	ReadComment       = "read_comment"
	ReadDecisions     = "read_decisions"
	ReadDelivery      = "read_delivery"
	ReadDocumentParts = "read_document_parts"
	ReadEvents        = "read_events"
	ReadFollowers     = "read_followers"
	ReadHandoffs      = "read_handoffs"
	ReadInbox         = "read_inbox"
	ReadLegion        = "read_legion"
	ReadLenses        = "read_lenses"
	ReadMe            = "read_me"
	ReadMerge         = "read_merge"
	ReadMessages      = "read_messages"
	ReadOperations    = "read_operations"
	ReadPlans         = "read_plans"
	ReadReferences    = "read_references"
	ReadRepository    = "read_repository"
	ReadRoles         = "read_roles"
	ReadSettings      = "read_settings"
	ReadSteps         = "read_steps"
	ReadTree          = "read_tree"
	ReadWords         = "read_words"
	ReadWorkflow      = "read_workflow"
)

// The read routes the catalogue names beside those of reads.go.
const (
	Whoami             = "/api/v1/whoami"
	Limits             = "/api/v1/limits"
	Agents             = "/api/v1/agents"
	AgentsV2           = "/api/v2/agents"
	Priorities         = "/api/v2/priorities"
	Issues             = "/api/v2/issues"
	ProjectIssues      = "/api/v2/projects/{key}/issues"
	Projects           = "/api/v2/projects"
	ProjectLabels      = "/api/v2/projects/{key}/labels"
	ProjectTree        = "/api/v2/projects/{key}/architecture"
	ProjectSources     = "/api/v2/projects/{key}/architecture-sources"
	IssueComments      = "/api/v2/issues/{key}/comments"
	IssueCollaborators = "/api/v2/issues/{key}/collaborators"
)

// AgentRead is one read the agent may make: the name it is called by, the routes it reaches, and
// the query keys it fills from its arguments.
type AgentRead struct {
	Name   string
	Routes []Route
	// Query maps a query key of the route to the argument that fills it.
	Query map[string]string
}

// get is one GET route of a read, with the argument each placeholder of its path takes.
func get(pattern string, path map[string]string) Route {
	return Route{Method: http.MethodGet, Pattern: pattern, Path: path}
}

// agentReads is every read the agent may make, in the order a reader of the catalogue meets them:
// the reads of its own, then the reads a dispatch tool names.
var agentReads = []AgentRead{
	{Name: ReadRoster, Routes: []Route{get(Agents, nil)}},
	{Name: ReadProgress, Routes: []Route{
		get(Issue, map[string]string{"key": "issue"}),
		get(ProjectIssues, map[string]string{"key": "project"}),
	}},
	{Name: ReadArchitecture, Routes: []Route{get(ProjectTree, map[string]string{"key": "project"})}},
	{Name: "dispatch_whoami", Routes: []Route{get(Whoami, nil)}},
	{Name: "dispatch_limits", Routes: []Route{get(Limits, nil), get("/api/v2/limit-set", nil)}},
	{Name: "dispatch_priorities", Routes: []Route{get(Priorities, nil), get("/api/v2/priorities/{id}/acts", nil)}},
	{Name: "dispatch_search", Routes: []Route{get(Search, nil),
		get("/api/v2/search-records", nil), get("/api/v2/search-coverage", nil)}},
	{Name: "dispatch_read", Routes: []Route{
		get(Issue, map[string]string{"key": "issue"}),
		get(IssueComments, map[string]string{"key": "issue"}),
	}},
	{Name: "dispatch_doc_read", Routes: []Route{get(Document, map[string]string{"id": "artifact"})}},
	{Name: "dispatch_issues", Routes: []Route{
		get(Issues, nil),
		get(ProjectIssues, map[string]string{"key": "project"}),
	}, Query: map[string]string{"status": "status", "assignee": "assignee", "label": "label", "limit": "limit"}},
	{Name: "dispatch_projects", Routes: []Route{get(Projects, nil)}},
	{Name: "dispatch_architecture_source", Routes: []Route{get(ProjectSources, map[string]string{"key": "project"})}},
	{Name: "dispatch_followers", Routes: []Route{
		get(IssueCollaborators, map[string]string{"key": "issue"}),
		get("/api/v2/issues/{key}/subscribers", map[string]string{"key": "issue"}),
		get("/api/v2/artifacts/{id}/subscribers", map[string]string{"id": "artifact"}),
		get("/api/v2/comments/{id}/followers", map[string]string{"id": "comment"}),
	}},
	{Name: ReadPeople, Routes: []Route{get(People, nil), get("/api/v2/users", nil), get("/api/v2/members", nil)}},
	{Name: ReadAgents, Routes: []Route{get(AgentsV2, nil),
		get("/api/v2/agents/pods", nil), get("/api/v2/agents/states", nil), get("/api/v2/known-sessions", nil)}},
	{Name: ReadLabels, Routes: []Route{get(ProjectLabels, map[string]string{"key": "project"})}},
	{Name: ReadAccess, Routes: []Route{get("/api/v2/projects/{key}/access", map[string]string{"key": "project"})}},
	{Name: ReadAgentWork, Routes: []Route{
		get("/api/v2/agents/{session_id}/answers", map[string]string{"session_id": "session"}),
		get("/api/v2/agents/{session_id}/artifacts", map[string]string{"session_id": "session"}),
		get("/api/v2/agents/{session_id}/messages", map[string]string{"session_id": "session"}),
		get("/api/v2/agents/{session_id}/stream/history", map[string]string{"session_id": "session"}),
	}},
	{Name: ReadArtifacts, Routes: []Route{
		get("/api/v2/issues/{key}/artifacts", map[string]string{"key": "issue"}),
		get("/api/v2/projects/{key}/artifacts", map[string]string{"key": "project"}),
	}},
	{Name: ReadAsks, Routes: []Route{
		get("/api/v2/asks", nil),
		get("/api/v2/asks/{id}", map[string]string{"id": "ask"}),
		get("/api/v2/issues/{key}/asks", map[string]string{"key": "issue"}),
		get("/api/v2/artifacts/{id}/asks", map[string]string{"id": "artifact"}),
		get("/api/v2/projects/{key}/asks/waiting-count", map[string]string{"key": "project"}),
		get("/api/v2/me/asks/by-session", nil),
		get("/api/v2/me/asks/waiting-count", nil),
	}},
	{Name: ReadBroadcasts, Routes: []Route{
		get("/api/v2/broadcasts", nil),
		get("/api/v2/broadcasts/{id}", nil),
	}},
	{Name: ReadChecks, Routes: []Route{
		get("/api/v2/issues/{key}/checks", map[string]string{"key": "issue"}),
		get("/api/v2/issues/{key}/coverage", map[string]string{"key": "issue"}),
		get("/api/v2/issues/{key}/attestations", map[string]string{"key": "issue"}),
		get("/api/v2/projects/{key}/near-copy-checks", map[string]string{"key": "project"}),
		get("/api/v2/near-copy-checks/{id}", nil),
		get("/api/v2/related-check-stats", nil),
	}},
	{Name: ReadComment, Routes: []Route{
		get("/api/v2/comments/{id}", map[string]string{"id": "comment"}),
		get("/api/v2/comments/{id}/body", map[string]string{"id": "comment"}),
		get("/api/v2/comments/{id}/corrections", map[string]string{"id": "comment"}),
	}},
	{Name: ReadDecisions, Routes: []Route{get("/api/v2/issues/{key}/decisions", map[string]string{"key": "issue"})}},
	{Name: ReadDelivery, Routes: []Route{
		get("/api/v2/issues/{key}/pull-requests", map[string]string{"key": "issue"}),
		get("/api/v2/deploys", nil),
		get("/api/v2/dashboard-builds", nil),
		get("/api/v2/ci-verification", nil),
		get("/api/v2/ci-reconcile-passes", nil),
	}},
	{Name: ReadDocumentParts, Routes: []Route{
		get("/api/v2/artifacts/{id}/versions", map[string]string{"id": "artifact"}),
		get("/api/v2/artifacts/{id}/changes", map[string]string{"id": "artifact"}),
		get("/api/v2/artifacts/{id}/comments", map[string]string{"id": "artifact"}),
		get("/api/v2/artifacts/{id}/reviews", map[string]string{"id": "artifact"}),
		get("/api/v2/artifacts/{id}/blocks/{block_id}", map[string]string{"id": "artifact", "block_id": "block"}),
	}},
	{Name: ReadEvents, Routes: []Route{
		get("/api/v2/events", nil),
		get("/api/v2/events/pages", nil),
		get("/api/v2/issues/{key}/events", map[string]string{"key": "issue"}),
		get("/api/v2/artifacts/{id}/events", map[string]string{"id": "artifact"}),
	}},
	{Name: ReadHandoffs, Routes: []Route{
		get("/api/v2/handoffs/{id}", nil),
		get("/api/v2/issues/{key}/handoffs", map[string]string{"key": "issue"}),
	}},
	{Name: ReadInbox, Routes: []Route{
		get("/api/v2/me/inbox", nil),
		get("/api/v2/me/threads", nil),
		get("/api/v2/me/marks", nil),
		get("/api/v2/me/marks/{kind}/{id}", nil),
	}},
	{Name: ReadLegion, Routes: []Route{
		get("/api/v2/legion/admission-blocks", nil),
		get("/api/v2/projects/{key}/legion/board", map[string]string{"key": "project"}),
		get("/api/v2/projects/{key}/legion/daemon", map[string]string{"key": "project"}),
		get("/api/v2/projects/{key}/legion/observations", map[string]string{"key": "project"}),
		get("/api/v2/projects/{key}/controller", map[string]string{"key": "project"}),
	}},
	{Name: ReadLenses, Routes: []Route{get("/api/v2/lenses", nil), get("/api/v2/lens-kinds", nil)}},
	{Name: ReadMe, Routes: []Route{
		get("/api/v2/me", nil),
		get("/api/v2/me/answers", nil),
		get("/api/v2/me/github-account", nil),
		get("/api/v2/me/push", nil),
	}},
	{Name: ReadMerge, Routes: []Route{
		get("/api/v2/merge-bot/groups", nil),
		get("/api/v2/merge-bot/journal", nil),
		get("/api/v2/merge-bot/shadow", nil),
		get("/api/v2/merge-bot/staging", nil),
		get("/api/v2/merge-bot/tree-checks", nil),
		get("/api/v2/merge-window/decisions", nil),
		get("/api/v2/merge-window/labels", nil),
	}},
	{Name: ReadMessages, Routes: []Route{
		get("/api/v2/messages/{id}", map[string]string{"id": "message"}),
		get("/api/v2/messages/{id}/corrections", map[string]string{"id": "message"}),
		get("/api/v2/issues/{key}/messages", map[string]string{"key": "issue"}),
	}},
	{Name: ReadOperations, Routes: []Route{
		get("/api/v2/going-actions", nil),
		get("/api/v2/server-processes", nil),
		get("/api/v2/request-keys/{key}/received", nil),
	}},
	{Name: ReadPlans, Routes: []Route{get("/api/v2/projects/{key}/plans", map[string]string{"key": "project"})}},
	{Name: ReadReferences, Routes: []Route{
		get("/api/v2/references", nil),
		get("/api/v2/reference-targets", nil),
		get("/api/v2/reference-reads", nil),
		get("/api/v2/issues/{key}/references", map[string]string{"key": "issue"}),
		get("/api/v2/artifacts/{id}/references", map[string]string{"id": "artifact"}),
	}},
	{Name: ReadRepository, Routes: []Route{
		get("/api/v2/repositories/{owner}/{repo}/app-installation", map[string]string{"owner": "owner", "repo": "repository"}),
		get("/api/v2/repositories/{owner}/{repo}/forward-merge", map[string]string{"owner": "owner", "repo": "repository"}),
		get("/api/v2/repositories/{owner}/{repo}/snippet", map[string]string{"owner": "owner", "repo": "repository"}),
	}},
	{Name: ReadRoles, Routes: []Route{
		get("/api/v2/issues/{key}/role-holder-set", map[string]string{"key": "issue"}),
		get("/api/v2/issues/{key}/role-holder-session-set", map[string]string{"key": "issue"}),
	}},
	{Name: ReadSettings, Routes: []Route{
		get("/api/v2/settings/new-issue", nil),
		get("/api/v2/settings/delivery", nil),
		get("/api/v2/settings/text-model", nil),
		get("/api/v2/settings/credential-broker", nil),
	}},
	{Name: ReadSteps, Routes: []Route{
		get("/api/v2/issues/{key}/steps", map[string]string{"key": "issue"}),
		get("/api/v2/issues/{key}/step-tasks", map[string]string{"key": "issue"}),
	}},
	{Name: ReadTree, Routes: []Route{
		get("/api/v2/issues/{key}/tree", map[string]string{"key": "issue"}),
		get("/api/v2/issues/{key}/map", map[string]string{"key": "issue"}),
	}},
	{Name: ReadWords, Routes: []Route{
		get("/api/v2/words", nil),
		get("/api/v2/nodes", nil),
		get("/api/v2/block-links", nil),
		get("/api/v2/definitions/{id}", nil),
		get("/api/v2/me/definitions", nil),
	}},
	{Name: ReadWorkflow, Routes: []Route{
		get("/api/v2/workflow-changes", nil),
		get("/api/v2/design-gate-changes", nil),
	}},
}

// AgentReads is every read the agent may make, in catalogue order. Treat the rows as read-only.
func AgentReads() []AgentRead { return agentReads }

// AgentReadOf is the read name is called by, and whether the catalogue holds one.
func AgentReadOf(name string) (AgentRead, bool) {
	index := slices.IndexFunc(agentReads, func(read AgentRead) bool { return read.Name == name })
	if index < 0 {
		return AgentRead{}, false
	}
	return agentReads[index], true
}

// AgentReadRoute reports whether a read of the catalogue reaches the route pattern names, which is
// what a deployment mounts for the agent: a pattern no read reaches is mounted for nothing, and a
// read whose pattern is unmounted reaches nothing.
func AgentReadRoute(pattern string) bool {
	return slices.ContainsFunc(agentReads, func(read AgentRead) bool {
		return slices.ContainsFunc(read.Routes, func(route Route) bool { return route.Pattern == pattern })
	})
}

// AgentReadPatterns is every route pattern the catalogue reaches, sorted and without repeats.
func AgentReadPatterns() []string {
	patterns := make([]string, 0, len(agentReads))
	for _, read := range agentReads {
		for _, route := range read.Routes {
			patterns = append(patterns, route.Pattern)
		}
	}
	slices.Sort(patterns)
	return slices.Compact(patterns)
}
