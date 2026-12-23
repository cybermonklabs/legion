package main

import (
	"cmp"
	"net/http"
	"slices"
	"strings"
	"sync"
)

// mountedRoute is one route a Dispatch process mounts: the method it takes, "" for a mount that
// takes every method (the GitHub proxy), and the pattern it was registered under.
type mountedRoute struct {
	Method  string
	Pattern string
}

// mountPattern is a mounted route as its mux pattern and familyTable spell it: "<method> <path>",
// or the path alone for a mount that takes every method.
func mountPattern(route mountedRoute) string {
	if route.Method == "" {
		return route.Pattern
	}
	return route.Method + " " + route.Pattern
}

// mountMatches is whether a request line's (or mix route's) method and route are the mount's: its
// pattern, and its method unless the mount names every method.
func mountMatches(mountMethod, mountPattern, method, route string) bool {
	return route == mountPattern && (mountMethod == "" || method == mountMethod)
}

// The route families (K2 of dispatch://INFRA-7159's plan): the ten named families of the baseline
// (dispatch://INFRA-6722/artifact/baseline-md, "Route families"), "other" for every other route of
// the work Dispatch's clients send, and "none" for a mount that is no such work (the probes,
// /metrics, the web app's files, the test hooks) and for a route the server does not mount. Each
// route is a read (GET) or a write (every other method). mix-fetch, the replay, the judge, the
// access probe and prod-latency each class a route by classifyRoute alone.

// familiesVersion is the version of familyTable. A change of a route's family changes it, so a
// mix or a report names the table it was classed by.
const familiesVersion = 1

// routeFamily is one family of routes, by the id a measure of the report names it by
// (family.<id>.<kind>.<statistic>).
type routeFamily string

const (
	familyQuestionMap routeFamily = "question-map"
	familyAnswersPoll routeFamily = "answers-poll"
	familyComments    routeFamily = "comments"
	familyDocuments   routeFamily = "documents"
	familyIssueRead   routeFamily = "issue-read"
	familyReferences  routeFamily = "references"
	familyEvents      routeFamily = "events"
	familyAsks        routeFamily = "asks"
	familySearch      routeFamily = "search"
	familyWebsockets  routeFamily = "websockets"
	familyOther       routeFamily = "other"
	familyNone        routeFamily = "none"
)

// routeKind is whether a request reads (GET) or writes (every other method).
type routeKind string

const (
	kindRead  routeKind = "read"
	kindWrite routeKind = "write"
)

// routeClass is a route's family and the kind of a request of it.
type routeClass struct {
	Family routeFamily `json:"family"`
	Kind   routeKind   `json:"kind"`
}

// routeForm is one form of a route whose forms differ in cost and share one label: the request line
// tells them apart by the answer's bytes alone, and the replay sends each with its own query.
type routeForm struct {
	Name string
	// Query is what the replay sends the form with; "" for none.
	Query string
	// BelowBytes is the answer's bytes under which a line is of this form; 0 for the form of
	// every other answer.
	BelowBytes int64
}

// routeForms is the classifier's list of the routes whose forms differ in cost and share one
// label, by mount pattern: version 1 holds GET /api/v1/priorities, whose summary
// (?summary=true) answers under 1 KiB and whose full read answers more.
var routeForms = map[string][]routeForm{
	"GET /api/v1/priorities": {
		{Name: "summary", Query: "summary=true", BelowBytes: 1 << 10},
		{Name: "full"},
	},
}

// familyTable is every route of the work Dispatch's clients send, each once under its family, as
// its mount's pattern: "<method> <path>", or the path alone for a mount that takes every method
// (the GitHub proxy). Each /api/v2 route stands beside the /api/v1 route it answers for. A route
// the server mounts and this table does not hold fails TestEveryMountedRouteHasOneFamily by name,
// so a route added to the server is classed before a run reads it.
var familyTable = []struct {
	family routeFamily
	routes []string
}{
	// The poll's /api/v2 successor is a filter of GET /api/v2/asks (?source=), which a pattern
	// does not tell apart from the asks it lists, so that route is of the asks family.
	{familyQuestionMap, []string{
		"GET /api/v1/references/questions",
	}},
	{familyAnswersPoll, []string{
		"GET /api/v1/agents/{session_id}/answers",
		"GET /api/v2/agents/{session_id}/answers",
	}},
	{familyComments, []string{
		"GET /api/v1/artifacts/{id}/comments",
		"GET /api/v2/artifacts/{id}/comments",
		"POST /api/v1/artifacts/{id}/comments",
		"POST /api/v2/artifacts/{id}/comments",
		"DELETE /api/v1/comments/{id}",
		"DELETE /api/v2/comments/{id}",
		"GET /api/v1/comments/{id}",
		"GET /api/v2/comments/{id}",
		"PATCH /api/v1/comments/{id}",
		"PATCH /api/v2/comments/{id}",
		"POST /api/v1/comments/{id}/accept",
		"GET /api/v1/comments/{id}/blocks",
		"GET /api/v2/comments/{id}/corrections",
		"POST /api/v1/comments/{id}/deliveries",
		"POST /api/v2/comments/{id}/deliveries",
		"DELETE /api/v1/comments/{id}/followers/{session_id}",
		"PUT /api/v1/comments/{id}/followers/{session_id}",
		"GET /api/v1/comments/{id}/history",
		"POST /api/v1/comments/{id}/reject",
		"POST /api/v1/comments/{id}/reopen",
		"POST /api/v2/comments/{id}/replies",
		"POST /api/v1/comments/{id}/reply",
		"POST /api/v1/comments/{id}/resolve",
		"PUT /api/v2/comments/{id}/state",
		"GET /api/v1/issues/{key}/comments",
		"GET /api/v2/issues/{key}/comments",
		"POST /api/v1/issues/{key}/comments",
		"POST /api/v2/issues/{key}/comments",
		"GET /api/v2/comments/{id}/body",
		"PUT /api/v2/comments/{id}/body",
		"GET /api/v1/comments/{id}/followers",
		"GET /api/v2/comments/{id}/followers",
	}},
	{familyDocuments, []string{
		"GET /api/v1/agents/{session_id}/artifacts",
		"GET /api/v2/agents/{session_id}/artifacts",
		"POST /api/v1/agents/{session_id}/artifacts",
		"POST /api/v2/agents/{session_id}/artifacts",
		"GET /api/v1/agents/{session_id}/artifacts/{slug}",
		"GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}",
		"DELETE /api/v1/artifacts/{id}",
		"DELETE /api/v2/artifacts/{id}",
		"GET /api/v1/artifacts/{id}",
		"GET /api/v2/artifacts/{id}",
		"PATCH /api/v1/artifacts/{id}",
		"PATCH /api/v2/artifacts/{id}",
		"POST /api/v1/artifacts/{id}/approval-requests",
		"POST /api/v2/artifacts/{id}/approval-requests",
		"GET /api/v1/artifacts/{id}/blocks",
		"GET /api/v1/artifacts/{id}/blocks/{block_id}",
		"GET /api/v2/artifacts/{id}/blocks/{block_id}",
		"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep",
		"GET /api/v1/artifacts/{id}/changes",
		"GET /api/v2/artifacts/{id}/changes",
		"POST /api/v1/artifacts/{id}/edits",
		"POST /api/v2/artifacts/{id}/edits",
		"POST /api/v1/artifacts/{id}/plan-reviews",
		"POST /api/v2/artifacts/{id}/plan-reviews",
		"POST /api/v1/artifacts/{id}/rebuild",
		"POST /api/v2/artifacts/{id}/rebuilds",
		"GET /api/v1/artifacts/{id}/reviews",
		"GET /api/v2/artifacts/{id}/reviews",
		"POST /api/v1/artifacts/{id}/reviews",
		"POST /api/v2/artifacts/{id}/reviews",
		"GET /api/v1/artifacts/{id}/spec-form",
		"GET /api/v1/artifacts/{id}/subscribers",
		"GET /api/v2/artifacts/{id}/subscribers",
		"DELETE /api/v1/artifacts/{id}/subscribers/{session_id}",
		"DELETE /api/v2/artifacts/{id}/subscribers/{session_id}",
		"GET /api/v1/artifacts/{id}/text",
		"GET /api/v2/artifacts/{id}/versions",
		"POST /api/v1/artifacts/{id}/versions",
		"POST /api/v2/artifacts/{id}/versions",
		"GET /api/v1/artifacts/{id}/versions/{number}",
		"GET /api/v2/artifacts/{id}/versions/{number}",
		"POST /api/v1/artifacts/{id}/versions/{number}/reviews",
		"GET /api/v1/issues/{key}/artifacts",
		"GET /api/v2/issues/{key}/artifacts",
		"POST /api/v1/issues/{key}/artifacts",
		"POST /api/v2/issues/{key}/artifacts",
		"GET /api/v1/issues/{key}/artifacts/{slug}",
		"GET /api/v1/issues/{key}/artifacts/{slug}/blocks",
		"POST /api/v1/issues/{key}/artifacts/{slug}/edits",
		"GET /api/v1/issues/{key}/artifacts/{slug}/text",
		"POST /api/v1/issues/{key}/artifacts/{slug}/versions",
		"GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}",
		"GET /api/v1/issues/{key}/decisions",
		"GET /api/v2/issues/{key}/decisions",
		"PUT /api/v2/issues/{key}/decisions/{block_id}/state",
		"GET /api/v1/projects/{key}/artifacts",
		"GET /api/v2/projects/{key}/artifacts",
		"POST /api/v1/projects/{key}/artifacts",
		"POST /api/v2/projects/{key}/artifacts",
		"GET /api/v1/projects/{key}/artifacts/{slug}",
		"GET /api/v1/projects/{key}/artifacts/{slug}/blocks",
		"POST /api/v1/projects/{key}/artifacts/{slug}/edits",
		"GET /api/v1/projects/{key}/artifacts/{slug}/summary",
		"GET /api/v1/projects/{key}/artifacts/{slug}/text",
		"POST /api/v1/projects/{key}/artifacts/{slug}/versions",
		"GET /api/v1/projects/{key}/artifacts/{slug}/versions/{number}",
		"POST /api/v1/artifacts/{id}/restores",
		"POST /api/v2/artifacts/{id}/restores",
		"POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert",
	}},
	{familyIssueRead, []string{
		"GET /api/v1/issues/{key}",
		"GET /api/v2/issues/{key}",
	}},
	{familyReferences, []string{
		"GET /api/v1/artifacts/{id}/references",
		"GET /api/v2/artifacts/{id}/references",
		"GET /api/v1/block-links",
		"GET /api/v2/block-links",
		"GET /api/v1/issues/{key}/references",
		"GET /api/v2/issues/{key}/references",
		"GET /api/v1/reference-reads",
		"GET /api/v2/reference-reads",
		"GET /api/v1/reference-targets",
		"GET /api/v2/reference-targets",
		"GET /api/v1/references",
		"GET /api/v2/references",
	}},
	{familyEvents, []string{
		"GET /api/v1/artifacts/{id}/events",
		"GET /api/v2/artifacts/{id}/events",
		"GET /api/v2/events",
		"GET /api/v1/events/log",
		"GET /api/v1/issues/{key}/events",
		"GET /api/v2/issues/{key}/events",
		"GET /api/v2/events/pages",
	}},
	{familyAsks, []string{
		"GET /api/v1/artifacts/{id}/asks",
		"GET /api/v2/artifacts/{id}/asks",
		"POST /api/v1/artifacts/{id}/asks",
		"POST /api/v2/artifacts/{id}/asks",
		"GET /api/v2/asks",
		"GET /api/v1/asks/open",
		"GET /api/v1/asks/{id}",
		"GET /api/v2/asks/{id}",
		"PATCH /api/v1/asks/{id}",
		"PATCH /api/v2/asks/{id}",
		"PUT /api/v1/asks/{id}/agreement",
		"POST /api/v1/asks/{id}/answer",
		"PUT /api/v1/asks/{id}/asked-of",
		"POST /api/v1/asks/{id}/decline",
		"GET /api/v1/asks/{id}/followers",
		"DELETE /api/v1/asks/{id}/followers/{session_id}",
		"DELETE /api/v2/asks/{id}/followers/{session_id}",
		"PUT /api/v1/asks/{id}/followers/{session_id}",
		"PUT /api/v2/asks/{id}/followers/{session_id}",
		"POST /api/v1/asks/{id}/resolve",
		"PUT /api/v2/asks/{id}/state",
		"GET /api/v1/inbox",
		"GET /api/v2/me/inbox",
		"GET /api/v1/issues/{key}/asks",
		"GET /api/v2/issues/{key}/asks",
		"POST /api/v1/issues/{key}/asks",
		"POST /api/v2/issues/{key}/asks",
		"GET /api/v1/me/agreements",
		"GET /api/v1/me/answers",
		"GET /api/v2/me/answers",
		"DELETE /api/v1/me/asks/{id}/snooze",
		"PUT /api/v1/me/asks/{id}/snooze",
		"GET /api/v1/me/replies",
		"GET /api/v2/me/threads",
		"POST /api/v1/asks/{id}/rewrites",
		"POST /api/v2/asks/{id}/rewrites",
		"GET /api/v1/asks/{id}/rewrites/stream",
		"GET /api/v2/asks/{id}/rewrites/stream",
		"GET /api/v1/me/asks/by-session",
		"GET /api/v2/me/asks/by-session",
		"GET /api/v1/me/asks/waiting-count",
		"GET /api/v2/me/asks/waiting-count",
		"GET /api/v1/projects/{key}/asks/waiting-count",
		"GET /api/v2/projects/{key}/asks/waiting-count",
	}},
	{familySearch, []string{
		"GET /api/v1/projects/{key}/related",
		"POST /api/v1/projects/{key}/related",
		"POST /api/v2/projects/{key}/related-searches",
		"GET /api/v1/search",
		"GET /api/v2/search-results",
		"GET /api/v1/search/results",
	}},
	{familyWebsockets, []string{
		"GET /ws/doc/{room}",
		"GET /ws/live",
	}},
	{familyOther, []string{
		"GET /api/v1",
		"GET /api/v2",
		"GET /api/v2/access/projects/{key}/repositories",
		"GET /api/v1/access/person",
		"GET /api/v2/access/person",
		"GET /api/v1/agents",
		"GET /api/v2/agents",
		"GET /api/v1/agents/known",
		"POST /api/v1/agents/{session_id}/interrupts",
		"POST /api/v2/agents/{session_id}/interrupts",
		"GET /api/v1/agents/{session_id}/messages",
		"GET /api/v2/agents/{session_id}/messages",
		"POST /api/v1/agents/{session_id}/messages",
		"POST /api/v2/agents/{session_id}/messages",
		"/api/github/rest/",
		"GET /auth/callback",
		"GET /auth/github/callback",
		"GET /auth/github/complete",
		"POST /auth/github/complete",
		"POST /auth/github/start",
		"POST /auth/logout",
		"GET /auth/start",
		"GET /auth/whoami",
		"GET /api/v2/block-schema",
		"GET /api/v1/broadcasts",
		"GET /api/v2/broadcasts",
		"POST /api/v1/broadcasts",
		"POST /api/v2/broadcasts",
		"GET /api/v1/broadcasts/{id}",
		"GET /api/v2/broadcasts/{id}",
		"GET /api/v2/ci-reconcile-passes",
		"GET /api/v1/ci-reconcile/passes",
		"GET /api/v1/ci-verification",
		"GET /api/v2/ci-verification",
		"GET /api/v1/covered-repositories",
		"GET /api/v2/covered-repositories",
		"GET /api/v1/credential-grants",
		"GET /api/v2/credential-grants",
		"DELETE /api/v2/credential-grants/{id}",
		"POST /api/v1/credential-grants/{id}/revoke",
		"GET /api/v1/credential-requests",
		"GET /api/v2/credential-requests",
		"POST /api/v1/credential-requests/machine-lookup",
		"POST /api/v1/credential-requests/{id}/approve",
		"POST /api/v1/credential-requests/{id}/deny",
		"POST /api/v1/credential-requests/{id}/dismiss",
		"PUT /api/v2/credential-requests/{id}/state",
		"GET /api/v1/credentials/capabilities",
		"GET /api/v2/dashboard-builds",
		"GET /api/v1/dashboard/builds",
		"GET /api/v1/delivery/measures",
		"GET /api/v2/delivery/measures",
		"GET /api/v1/delivery/pipeline",
		"GET /api/v2/delivery/pipeline",
		"GET /api/v1/delivery/runs/{id}",
		"POST /api/v1/delivery/session-groups",
		"DELETE /api/v1/delivery/session-groups/{id}",
		"PATCH /api/v1/delivery/session-groups/{id}",
		"GET /api/v1/delivery/timeline",
		"GET /api/v2/delivery/timeline",
		"GET /api/v2/deploy-runs/{id}",
		"GET /api/v1/deploys",
		"GET /api/v2/deploys",
		"POST /api/v1/deploys",
		"POST /api/v2/deploys",
		"GET /api/v1/github/app-installation/{owner}/{repo}",
		"GET /api/v2/going-actions",
		"POST /api/v2/going-requests",
		"GET /api/v2/going-requests/{id}/stream",
		"POST /api/v2/going-runs",
		"GET /api/v2/going-runs/{id}",
		"GET /api/v2/going-runs/{id}/events",
		"PUT /api/v2/going-runs/{id}/state",
		"GET /api/v2/going-runs/{id}/plan",
		"GET /api/v1/going/capability",
		"GET /api/v1/going/catalogue",
		"POST /api/v1/going/requests",
		"GET /api/v1/going/requests/{id}/stream",
		"GET /api/v1/handoffs/{id}",
		"GET /api/v2/handoffs/{id}",
		"GET /api/v1/issues",
		"GET /api/v2/issues",
		"POST /api/v1/issues",
		"POST /api/v2/issues",
		"GET /api/v1/issues/resolve",
		"PATCH /api/v1/issues/{key}",
		"PATCH /api/v2/issues/{key}",
		"GET /api/v1/issues/{key}/attestations",
		"GET /api/v2/issues/{key}/attestations",
		"PUT /api/v1/issues/{key}/attestations/{generation}/{task}/{attester}/{place}",
		"PUT /api/v2/issues/{key}/attestations/{generation}/{task}/{attester}/{place}",
		"GET /api/v2/issues/{key}/checks",
		"DELETE /api/v1/issues/{key}/claim",
		"DELETE /api/v2/issues/{key}/claim",
		"POST /api/v1/issues/{key}/claim",
		"PUT /api/v2/issues/{key}/claim",
		"GET /api/v1/issues/{key}/collaborators",
		"GET /api/v2/issues/{key}/collaborators",
		"GET /api/v1/issues/{key}/coverage",
		"GET /api/v2/issues/{key}/coverage",
		"PUT /api/v1/issues/{key}/design-gates",
		"GET /api/v1/issues/{key}/handoffs",
		"GET /api/v2/issues/{key}/handoffs",
		"POST /api/v2/issues/{key}/handoffs",
		"GET /api/v1/issues/{key}/handoffs/bodies",
		"POST /api/v1/issues/{key}/handoffs/{phase}",
		"GET /api/v1/issues/{key}/handoffs/{phase}/latest",
		"GET /api/v1/issues/{key}/legion",
		"GET /api/v1/issues/{key}/messages",
		"GET /api/v2/issues/{key}/messages",
		"POST /api/v1/issues/{key}/messages",
		"POST /api/v2/issues/{key}/messages",
		"GET /api/v1/issues/{key}/messages/{id}",
		"PUT /api/v1/issues/{key}/plans/{id}",
		"PUT /api/v2/issues/{key}/plans/{id}",
		"GET /api/v1/issues/{key}/results",
		"POST /api/v1/issues/{key}/results",
		"POST /api/v2/issues/{key}/results",
		"POST /api/v1/issues/{key}/results/dry-run",
		"POST /api/v2/issues/{key}/results/dry-run",
		"GET /api/v2/issues/{key}/role-holder-set",
		"PUT /api/v2/issues/{key}/role-holder-set",
		"GET /api/v1/issues/{key}/role-holders",
		"PUT /api/v1/issues/{key}/role-holders",
		"POST /api/v1/issues/{key}/status-change",
		"GET /api/v2/issues/{key}/step-tasks",
		"GET /api/v1/issues/{key}/steps",
		"GET /api/v2/issues/{key}/steps",
		"PUT /api/v1/issues/{key}/steps/{id}",
		"PUT /api/v2/issues/{key}/steps/{id}",
		"PUT /api/v1/issues/{key}/steps/{id}/commit-set",
		"PUT /api/v2/issues/{key}/steps/{id}/commit-set",
		"PUT /api/v1/issues/{key}/steps/{id}/experiment",
		"PUT /api/v2/issues/{key}/steps/{id}/experiment",
		"PUT /api/v1/issues/{key}/steps/{id}/rating",
		"PUT /api/v2/issues/{key}/steps/{id}/rating",
		"GET /api/v1/issues/{key}/subscribers",
		"GET /api/v2/issues/{key}/subscribers",
		"DELETE /api/v1/issues/{key}/subscribers/{session_id}",
		"DELETE /api/v2/issues/{key}/subscribers/{session_id}",
		"GET /api/v1/issues/{key}/summary",
		"GET /api/v2/known-sessions",
		"GET /api/v2/limit-set",
		"GET /api/v1/limits",
		"POST /api/v2/machine-login-lookups",
		"GET /api/v1/machine-logins",
		"GET /api/v2/machine-logins",
		"DELETE /api/v2/machine-logins/{id}",
		"POST /api/v1/machine-logins/{id}/revoke",
		"POST /api/v2/markdown-file-round-trips",
		"POST /api/v2/markdown-round-trips",
		"POST /api/v1/markdown/file-round-trip",
		"POST /api/v1/markdown/round-trip",
		"GET /api/v1/members",
		"GET /api/v2/members",
		"PUT /api/v1/members/{email}",
		"PUT /api/v2/members/{email}",
		"GET /api/v2/me",
		"GET /api/v1/me/agent-tokens",
		"GET /api/v2/me/agent-tokens",
		"POST /api/v1/me/agent-tokens",
		"POST /api/v2/me/agent-tokens",
		"DELETE /api/v1/me/agent-tokens/{id}",
		"DELETE /api/v2/me/agent-tokens/{id}",
		"PATCH /api/v1/me/agent-tokens/{id}",
		"PATCH /api/v2/me/agent-tokens/{id}",
		"GET /api/v1/me/agents/state",
		"PUT /api/v1/me/agents/{session_id}/state",
		"GET /api/v1/me/documents/{id}/read",
		"PUT /api/v1/me/documents/{id}/read",
		"DELETE /api/v1/me/github-account",
		"DELETE /api/v2/me/github-account",
		"GET /api/v1/me/github-account",
		"GET /api/v2/me/github-account",
		"POST /api/v1/me/inbox/dismiss",
		"POST /api/v1/me/inbox/read",
		"PUT /api/v1/me/issues/{key}/state",
		"GET /api/v2/me/marks",
		"PATCH /api/v2/me/marks",
		"GET /api/v2/me/marks/{kind}/{id}",
		"PATCH /api/v2/me/marks/{kind}/{id}",
		"GET /api/v2/me/signins",
		"DELETE /api/v2/me/signins/{id}",
		"GET /api/v1/me/state",
		"PUT /api/v1/me/threads/{id}/read",
		"GET /api/v1/merge-window/repos/{owner}/{name}/tail",
		"DELETE /api/v1/messages/{id}",
		"DELETE /api/v2/messages/{id}",
		"GET /api/v1/messages/{id}",
		"GET /api/v2/messages/{id}",
		"PATCH /api/v1/messages/{id}",
		"PATCH /api/v2/messages/{id}",
		"GET /api/v1/messages/{id}/blocks",
		"GET /api/v2/messages/{id}/corrections",
		"POST /api/v1/messages/{id}/deliveries",
		"POST /api/v2/messages/{id}/deliveries",
		"POST /api/v1/messages/{id}/deliveries/{attempt}/accept",
		"PUT /api/v2/messages/{id}/deliveries/{attempt}/state",
		"GET /api/v1/messages/{id}/history",
		"POST /api/v2/messages/{id}/replies",
		"POST /api/v1/messages/{id}/reply",
		"GET /api/v1/near-copy-checks",
		"GET /api/v1/near-copy-checks/{id}",
		"GET /api/v2/near-copy-checks/{id}",
		"GET /api/v2/nodes",
		"GET /api/v1/people/{login}/nodes",
		"GET /api/v1/priorities",
		"GET /api/v2/priorities",
		"POST /api/v1/priorities",
		"POST /api/v2/priorities",
		"DELETE /api/v1/priorities/{id}",
		"DELETE /api/v2/priorities/{id}",
		"PATCH /api/v1/priorities/{id}",
		"PATCH /api/v2/priorities/{id}",
		"GET /api/v2/priorities/{id}/acts",
		"GET /api/v1/priorities/{id}/history",
		"GET /api/v1/projects",
		"GET /api/v2/projects",
		"POST /api/v1/projects",
		"POST /api/v2/projects",
		"PATCH /api/v2/projects/{key}",
		"GET /api/v1/projects/{key}/access",
		"GET /api/v2/projects/{key}/access",
		"PUT /api/v1/projects/{key}/access",
		"PUT /api/v2/projects/{key}/access",
		"DELETE /api/v1/projects/{key}/access/persons/{email}",
		"DELETE /api/v2/projects/{key}/access/persons/{email}",
		"PUT /api/v1/projects/{key}/access/persons/{email}",
		"PUT /api/v2/projects/{key}/access/persons/{email}",
		"GET /api/v1/projects/{key}/architecture",
		"GET /api/v2/projects/{key}/architecture",
		"GET /api/v1/projects/{key}/architecture-source",
		"POST /api/v1/projects/{key}/architecture-source/sync",
		"GET /api/v1/projects/{key}/architecture-sources",
		"GET /api/v2/projects/{key}/architecture-sources",
		"POST /api/v1/projects/{key}/architecture-sources/sync",
		"DELETE /api/v1/projects/{key}/architecture-sources/{owner}/{repo}",
		"DELETE /api/v2/projects/{key}/architecture-sources/{owner}/{repo}",
		"PUT /api/v1/projects/{key}/architecture-sources/{owner}/{repo}",
		"PUT /api/v2/projects/{key}/architecture-sources/{owner}/{repo}",
		"POST /api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync",
		"POST /api/v2/projects/{key}/architecture-syncs",
		"PUT /api/v1/projects/{key}/default-assignee",
		"PUT /api/v1/projects/{key}/default-repository",
		"GET /api/v2/projects/{key}/delivery",
		"PUT /api/v1/projects/{key}/gated-steps",
		"GET /api/v2/projects/{key}/issues",
		"GET /api/v1/projects/{key}/legion/board",
		"GET /api/v2/projects/{key}/legion/board",
		"DELETE /api/v1/projects/{key}/legion/daemon",
		"DELETE /api/v2/projects/{key}/legion/daemon",
		"GET /api/v1/projects/{key}/legion/daemon",
		"GET /api/v2/projects/{key}/legion/daemon",
		"PUT /api/v1/projects/{key}/legion/daemon",
		"PUT /api/v2/projects/{key}/legion/daemon",
		"GET /api/v1/projects/{key}/membership",
		"GET /api/v2/projects/{key}/membership",
		"GET /api/v2/projects/{key}/near-copy-checks",
		"GET /api/v2/projects/{key}/pipeline",
		"GET /api/v1/projects/{key}/plans",
		"GET /api/v2/projects/{key}/plans",
		"DELETE /api/v1/projects/{key}/proven-sessions",
		"PUT /api/v1/projects/{key}/proven-sessions",
		"GET /api/v1/projects/{key}/results",
		"POST /api/v1/projects/{key}/results",
		"GET /api/v1/projects/{key}/spec-sources",
		"DELETE /api/v1/projects/{key}/spec-sources/{owner}/{repo}",
		"PUT /api/v1/projects/{key}/spec-sources/{owner}/{repo}",
		"GET /api/v1/projects/{key}/controller",
		"GET /api/v2/projects/{key}/controller",
		"PUT /api/v1/projects/{key}/controller",
		"PUT /api/v2/projects/{key}/controller",
		"GET /api/v2/related-check-stats",
		"GET /api/v1/related-checks",
		"GET /api/v2/repositories/{owner}/{repo}/app-installation",
		"GET /api/v1/repositories/{owner}/{repo}/snippet",
		"GET /api/v2/repositories/{owner}/{repo}/snippet",
		"POST /api/v1/results/{id}/retract",
		"PUT /api/v2/results/{id}/state",
		"GET /api/v1/schema/blocks",
		"GET /api/v2/search-coverage",
		"GET /api/v1/search-records",
		"GET /api/v2/search-records",
		"POST /api/v1/search-records/{id}/opened-hits",
		"POST /api/v2/search-records/{id}/opened-hits",
		"GET /api/v1/search/coverage",
		"GET /api/v1/server-processes",
		"GET /api/v2/server-processes",
		"POST /api/v2/session-groups",
		"DELETE /api/v2/session-groups/{id}",
		"PATCH /api/v2/session-groups/{id}",
		"GET /api/v1/settings/architecture-sources",
		"GET /api/v2/settings/credential-broker",
		"GET /api/v1/settings/delivery",
		"GET /api/v2/settings/delivery",
		"PUT /api/v1/settings/delivery",
		"PUT /api/v2/settings/delivery",
		"GET /api/v1/settings/new-issue",
		"GET /api/v2/settings/new-issue",
		"PUT /api/v1/settings/new-issue",
		"PUT /api/v2/settings/new-issue",
		"DELETE /api/v1/settings/new-issue",
		"DELETE /api/v2/settings/new-issue",
		"GET /api/v1/settings/project-default-assignees",
		"GET /api/v2/settings/text-model",
		"GET /api/v1/signins",
		"POST /api/v1/signins/{id}/revoke",
		"GET /api/v2/source-maps/{file}",
		"GET /api/v1/users",
		"GET /api/v2/users",
		"GET /api/v1/whoami",
		"POST /api/csp-reports",
		"POST /api/v2/rum/forward",
		"GET /api/v1/agents/states",
		"GET /api/v2/agents/states",
		"GET /api/v1/agents/{session_id}/stream/history",
		"GET /api/v2/agents/{session_id}/stream/history",
		"POST /api/v1/definitions",
		"POST /api/v2/definitions",
		"GET /api/v1/definitions/{id}",
		"GET /api/v2/definitions/{id}",
		"POST /api/v1/delivery-rank",
		"POST /api/v2/delivery-rank",
		"GET /api/v2/design-gate-changes",
		"GET /api/v1/issues/{key}/constraints",
		"POST /api/v1/issues/{key}/constraints",
		"POST /api/v1/issues/{key}/lenses",
		"POST /api/v2/issues/{key}/lenses",
		"GET /api/v1/issues/{key}/map",
		"GET /api/v2/issues/{key}/map",
		"POST /api/v1/issues/{key}/nodes/{id}/findings",
		"POST /api/v1/issues/{key}/nodes/{id}/pointers",
		"POST /api/v1/issues/{key}/nodes/{id}/settle",
		"POST /api/v1/issues/{key}/nodes/{id}/state",
		"GET /api/v1/issues/{key}/proposed",
		"POST /api/v1/issues/{key}/risks",
		"GET /api/v2/issues/{key}/role-holder-session-set",
		"PUT /api/v2/issues/{key}/role-holder-session-set",
		"POST /api/v1/issues/{key}/status-writes",
		"POST /api/v2/issues/{key}/status-writes",
		"GET /api/v2/legion/admission-blocks",
		"GET /api/v2/lens-kinds",
		"GET /api/v1/lenses",
		"GET /api/v2/lenses",
		"GET /api/v1/me/definitions",
		"GET /api/v2/me/definitions",
		"POST /api/v1/me/inbox/dismiss-by-type",
		"POST /api/v1/me/inbox/read-by-type",
		"GET /api/v1/me/reviews",
		"GET /api/v2/merge-bot/groups",
		"GET /api/v2/merge-bot/journal",
		"GET /api/v2/merge-bot/shadow",
		"GET /api/v2/merge-bot/staging",
		"GET /api/v2/merge-bot/tree-checks",
		"GET /api/v2/merge-window/decisions",
		"GET /api/v2/openapi",
		"GET /api/v1/people",
		"POST /api/v1/projects/{key}/delivery-rank",
		"POST /api/v2/projects/{key}/delivery-rank",
		"GET /api/v2/projects/{key}/exclusion-roster",
		"POST /api/v2/projects/{key}/legion-outages",
		"GET /api/v1/projects/{key}/legion/observations",
		"GET /api/v2/projects/{key}/legion/observations",
		"GET /api/v2/repositories/{owner}/{repo}/forward-merge",
		"GET /api/v1/words",
		"GET /api/v2/words",
		"GET /api/v2/workflow-changes",
	}},
}

// familyIndex is familyTable by mount pattern.
var familyIndex = sync.OnceValue(func() map[string]routeFamily {
	index := map[string]routeFamily{}
	for _, group := range familyTable {
		for _, route := range group.routes {
			index[route] = group.family
		}
	}
	return index
})

// workloadMounts is every workload route the server mounts, read from familyTable and sorted by
// pattern and then method: the routes mix-fetch counts and route-census reads. The load test does
// not import the server, so TestEveryMountedRouteHasOneFamily holds familyTable to the server's
// own list of its mounts, which makes this list the build's own.
var workloadMounts = sync.OnceValue(func() []mountedRoute {
	var out []mountedRoute
	for _, group := range familyTable {
		for _, route := range group.routes {
			method, pattern, named := strings.Cut(route, " ")
			if !named {
				method, pattern = "", route
			}
			out = append(out, mountedRoute{Method: method, Pattern: pattern})
		}
	}
	slices.SortFunc(out, func(left, right mountedRoute) int {
		return cmp.Or(cmp.Compare(left.Pattern, right.Pattern), cmp.Compare(left.Method, right.Method))
	})
	return out
})

// familyMounts are the routes familyTable holds under family, in its order.
func familyMounts(family routeFamily) []mountedRoute {
	var out []mountedRoute
	for _, group := range familyTable {
		if group.family != family {
			continue
		}
		for _, route := range group.routes {
			method, pattern, named := strings.Cut(route, " ")
			if !named {
				method, pattern = "", route
			}
			out = append(out, mountedRoute{Method: method, Pattern: pattern})
		}
	}
	return out
}

// classifyRoute is the family and kind of a request of method to the route pattern names, as a
// request line and a series name them: pattern is the mount's pattern ("/api/v1/issues/{key}"),
// "unmatched" for a path no route answered. A route the table does not hold is of family none.
func classifyRoute(method, pattern string) routeClass {
	class := routeClass{Family: familyNone, Kind: kindWrite}
	if method == http.MethodGet {
		class.Kind = kindRead
	}
	index := familyIndex()
	if family, ok := index[method+" "+pattern]; ok {
		class.Family = family
	} else if family, ok := index[pattern]; ok {
		// A mount that takes every method is held under its path alone.
		class.Family = family
	}
	return class
}
