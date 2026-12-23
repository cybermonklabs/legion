package main

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// The replay's tables of the server's routes (mix_replay.go), each held to the server's own by a
// test of server_routes_test.go: what each hole of a path names, the writes it has a body for and
// what each read sends in its query.

// The resolvers of a path's holes.
const (
	resolveIssue   = "issue"
	resolveProject = "project"
	resolveSession = "session"
	resolveNumber  = "number"
	resolveUUID    = "uuid"
	resolveText    = "text"
)

// mixIDTable is the stored row an id hole names: its table, the column its value is and Where the
// rows of that table of the hole's kind ("" for every row); or no Table, and Why the replay can
// name no such row of the copy. Issue, for a row that is part of one issue, is the expression of
// that issue's key, which a route that names the issue beside the row is sent with
// (correlateOwned).
type mixIDTable struct {
	Table, Column, Where string
	Issue                string
	Why                  string
}

// pool names the pool of the copy's own ids of t (mixPools.ids).
func (t mixIDTable) pool() string {
	if t.Where == "" {
		return t.Table
	}
	return t.Table + " where " + t.Where
}

// How the copy holds the rows an id hole names, by its rule (copyRules): each replica writes its
// own row under the replica's id (copyReplicaID), or the copy keeps the clone's row once, under
// the id production gave it.
const (
	mixIDReplicated = "replicated"
	mixIDOnce       = "once"
)

// held is how the copy holds t's rows, mixIDReplicated or mixIDOnce, or "" and why it holds none
// a request could name. A replica's row holds an id of its own only in a uuid column (UUIDCols),
// which the copy writes through loadtest_copy.uid; it writes a text id, as a block's, through
// loadtest_copy.ids, which keeps it as the clone holds it, so the production value names the
// clone's row (columnExpr).
func (t mixIDTable) held() (how, why string) {
	if t.Table == "" {
		return "", t.Why
	}
	rule, ok := copyRules[t.Table]
	switch {
	case !ok:
		return "", t.Table + ", which no copy rule names"
	case rule.Table == copyRuleGlobal:
		return mixIDOnce, ""
	case rule.Table != copyRuleReplicate:
		return "", fmt.Sprintf("%s, which the copy holds no row of (its rule is %s)", t.Table, rule.Table)
	case slices.Contains(rule.UUIDCols, t.Column) && (rule.ReplicaWhere == "" || (t.Table == "workflow_nodes" && t.Issue != "")):
		return mixIDReplicated, ""
	}
	return mixIDOnce, ""
}

// mixUUIDTables are what each id hole ({id}, {room} or {block_id}) names, by the path segment
// before it. TestEveryIDHoleOfTheServerNamesATable holds it to every such hole of the server's
// workload routes and to the kind each route states its {id} is.
var mixUUIDTables = map[string]mixIDTable{
	"agent-tokens": {Table: "agent_tokens", Column: "id"},
	"artifacts":    {Table: "artifacts", Column: "id"},
	"asks":         {Table: "asks", Column: "id"},
	"blocks":       {Table: "document_block_texts", Column: "block_id"},
	"broadcasts":   {Table: "broadcasts", Column: "id"},
	"comments":     {Table: "comments", Column: "id"},
	// The secrets broker holds credential grants and requests, machine logins and sign-ins, in a
	// database the copy does not hold; Dispatch relays these routes to it.
	"credential-grants":   {Why: "a credential grant, which the secrets broker holds outside Dispatch's database"},
	"credential-requests": {Why: "a credential request, which the secrets broker holds outside Dispatch's database"},
	"decisions":           {Table: "document_block_texts", Column: "block_id"},
	"definitions":         {Table: "definitions", Column: "id"},
	"deploy-runs":         {Table: "delivery_runs", Column: "run_id"},
	"doc":                 {Table: "artifacts", Column: "id"},
	"documents":           {Table: "artifacts", Column: "id"},
	"going-requests":      {Table: "going_requests", Column: "id"},
	"going-runs":          {Table: "going_runs", Column: "id"},
	"handoffs":            {Table: "handoffs", Column: "id"},
	"machine-logins":      {Why: "a machine login, which the secrets broker holds outside Dispatch's database"},
	"messages":            {Table: "messages", Column: "id"},
	"near-copy-checks":    {Table: "near_copy_checks", Column: "id"},
	"nodes":               {Table: "graph_nodes", Column: "id"},
	"plans":               workflowNode(workflowstore.KindPlan),
	"priorities":          {Table: "priority_nodes", Column: "id"},
	"requests":            {Table: "going_requests", Column: "id"},
	"results":             {Table: "check_results", Column: "id"},
	"runs":                {Table: "delivery_runs", Column: "run_id"},
	"search-records":      {Table: "search_records", Column: "id"},
	"session-groups":      {Table: "delivery_session_groups", Column: "id"},
	"signins":             {Why: "a sign-in, which the secrets broker holds outside Dispatch's database"},
	"steps":               workflowNode(workflowstore.KindStep),
	"threads":             {Table: "user_threads", Column: "thread_id"},
	"{kind}":              {Why: "an item of whatever kind the path's {kind} names"},
}

// Only issue-owned workflow nodes are replicated; genuine globals remain once in the copy.
func workflowNode(kind string) mixIDTable {
	return mixIDTable{Table: "workflow_nodes", Column: "id", Where: "kind = '" + kind + "' and exists (" +
		"select 1 from public.workflow_tuples owned join public.issues issue on issue.key = owned.to_id " +
		"where owned.from_kind = workflow_nodes.kind and owned.from_id = workflow_nodes.id " +
		"and owned.kind = 'part_of' and owned.to_kind = 'issue' and owned.asserted " +
		"and owned.to_id = workflow_nodes.attributes->>'issue')", Issue: "attributes->>'" + workflowstore.AttributeIssue + "'"}
}

// holeResolver is how a hole of route is filled: the resolver and, for an id, the row it names;
// "" for a hole with no resolver.
func holeResolver(route, hole string) (resolver string, table mixIDTable) {
	if hole == "id" && strings.Contains(route, "/steps/{id}/rating") {
		table := workflowNode(workflowstore.KindStep)
		table.Where += " and attributes->>'kind' = '" + workflowstore.StepKindRetro + "'"
		return resolveUUID, table
	}
	segments := strings.Split(strings.TrimPrefix(route, "/"), "/")
	prev := ""
	for _, seg := range segments {
		if seg == "{"+hole+"}" {
			break
		}
		prev = seg
	}
	switch hole {
	case "key":
		if prev == "projects" {
			return resolveProject, mixIDTable{}
		}
		return resolveIssue, mixIDTable{}
	case "session_id":
		return resolveSession, mixIDTable{}
	case "number":
		return resolveNumber, mixIDTable{}
	case "id", "room", "block_id":
		table, ok := mixUUIDTables[prev]
		if !ok {
			table.Why = fmt.Sprintf("an id under %q, which mixUUIDTables names no table for", prev)
		}
		return resolveUUID, table
	case "slug", "phase", "owner", "repo":
		// A hole the mix keeps as a placeholder (keyOrUUID is false, mix_redact.go): a document
		// slug, a handoff phase, a GitHub owner or repository. The replay sends the placeholder
		// the spread drew; the real value was redacted and cannot be recovered.
		return resolveText, mixIDTable{}
	}
	return "", mixIDTable{}
}

// redactedHole is whether the spread of route r's hole holds a placeholder the redactor wrote for
// a value that was no key, id or number (mix_redact.go), which names nothing of the copy.
func redactedHole(r *mixRoute, hole string) bool {
	if r == nil {
		return false
	}
	for _, k := range r.Keys {
		if k.Hole != hole {
			continue
		}
		for _, top := range k.Top {
			if isRedactedHoleValue(hole, top.Key) {
				return true
			}
		}
	}
	return false
}

// routeHoles are the wildcards of a pattern, in order.
func routeHoles(route string) []string {
	var out []string
	for _, seg := range strings.Split(route, "/") {
		if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") {
			out = append(out, strings.TrimSuffix(strings.TrimPrefix(seg, "{"), "}"))
		}
	}
	return out
}

// mixBodyGen writes the body of a write of entry e: the run's marker in its text.
type mixBodyGen func(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (body any, target string)

// mixBodyGens are the writes the replay has a body for, by mount; any other write has none and
// is refused or left out (mixRefuseAbove). A DELETE has none on purpose: the replay deletes
// nothing of the copy.
var mixBodyGens = map[string]mixBodyGen{
	"POST /api/v1/issues":                           genIssueCreate,
	"POST /api/v1/issues/{key}/comments":            genComment,
	"POST /api/v1/issues/{key}/asks":                genAsk,
	"POST /api/v1/agents/{session_id}/messages":     genMessage,
	"POST /api/v1/issues/{key}/messages":            genIssueMessage,
	"PATCH /api/v1/issues/{key}":                    genPatchIssue,
	"POST /api/v1/issues/{key}/artifacts":           genUploadArtifact,
	"POST /api/v1/projects/{key}/artifacts":         genUploadArtifact,
	"POST /api/v1/issues/{key}/claim":               genClaim,
	"PUT /api/v1/issues/{key}/design-gates":         genDesignGates,
	"PUT /api/v1/issues/{key}/role-holders":         genRoleHolders,
	"POST /api/v1/issues/{key}/handoffs/{phase}":    genHandoff,
	"PUT /api/v1/issues/{key}/plans/{id}":           genPlanRecord,
	"PUT /api/v1/issues/{key}/steps/{id}":           genStepRecord,
	"PUT /api/v1/issues/{key}/steps/{id}/rating":    genStepRating,
	"POST /api/v1/issues/{key}/results":             genCheckResult,
	"POST /api/v1/issues/{key}/results/dry-run":     genCheckResult,
	"POST /api/v1/results/{id}/retract":             genRetract,
	"PATCH /api/v1/comments/{id}":                   genEditComment,
	"POST /api/v1/asks/{id}/answer":                 genAnswerAsk,
	"POST /api/v1/artifacts/{id}/approval-requests": genApprovalRequest,
	"POST /api/v1/artifacts/{id}/edits":             genArtifactEdit,
	"POST /api/v1/artifacts/{id}/plan-reviews":      genPlanReview,
	"POST /api/v1/deploys":                          genDeploy,
	"POST /api/v1/markdown/round-trip":              genMarkdownRoundTrip,
	"POST /api/v1/markdown/file-round-trip":         genFileRoundTrip,
	"PUT /api/v1/me/documents/{id}/read":            genDocumentRead,
	"PUT /api/v1/me/issues/{key}/state":             genUserState,
	"PUT /api/v1/me/threads/{id}/read":              genThreadRead,
	"POST /api/v1/me/inbox/dismiss":                 genInboxDismiss,
}

// mixBodyTargets are the writes whose body, not their path, names their target, with the event
// type of copy.json's write_targets whose split by project their targets follow.
var mixBodyTargets = map[string]string{
	"POST /api/v1/issues": "issue.created",
}

// These routes require a daemon session. Credential kind still comes from the saved mix.
var mixDaemonWrites = map[string]bool{
	"PUT /api/v1/issues/{key}/plans/{id}":        true,
	"PUT /api/v1/issues/{key}/role-holders":      true,
	"PUT /api/v1/issues/{key}/steps/{id}":        true,
	"PUT /api/v1/issues/{key}/steps/{id}/rating": true,
}

// legionDaemonSessionOf is the session of the Legion daemon of the project of issue key.
func legionDaemonSessionOf(key string) string {
	project, _, _ := strings.Cut(key, "-")
	return replayDaemonPrefix + project
}

// mixUploads are the writes the replay sends as the upload route's multipart form (mixUpload), each
// file of a size one of the copy's uploads took (mixPools.uploadSizes).
// TestEveryWriteOfTheServerHasABodyItsSchemaHoldsOrIsLeftOut holds it to the writes whose
// declared body is multipart.
var mixUploads = map[string]bool{
	"POST /api/v1/issues/{key}/artifacts":   true,
	"POST /api/v1/projects/{key}/artifacts": true,
}

// mixReadQuery is what the replay sends in the query of one read. Subject is the declared fields
// that name what the read reads, nil where its path names that or it reads a whole collection,
// which its other fields narrow. Query is the template modeledQuery fills, each of its draws
// (mixQueryDraw) a value of its own, "" for no query. A read with a Subject and no Query is left
// out (gap).
type mixReadQuery struct {
	Subject []string
	Query   string
}

// uses is whether q's template holds draw d.
func (q mixReadQuery) uses(d mixQueryDraw) bool {
	return strings.Contains(q.Query, string(d))
}

// mixQueryDraw is a placeholder of a read's query template, which the replay fills with a value it
// draws for each request.
type mixQueryDraw string

// The draws of the templates: a project by its issues, an issue by the issue read's spread, that
// issue as a dispatch:// reference, a repository of the copy's deploys, two words of the copy's
// text, the question map's kind and id, and a search's words and shape; and those correlate draws
// beside the item the path names, the ids of the issue's handoffs and two versions of the
// document.
const (
	drawProject     mixQueryDraw = "{project}"
	drawKey         mixQueryDraw = "{key}"
	drawKeyRef      mixQueryDraw = "{key_ref}"
	drawRepo        mixQueryDraw = "{repo}"
	drawWords       mixQueryDraw = "{words}"
	drawQuestion    mixQueryDraw = "{question}"
	drawSearch      mixQueryDraw = "{search}"
	drawHandoffIDs  mixQueryDraw = "{handoff_ids}"
	drawFromVersion mixQueryDraw = "{from_version}"
	drawToVersion   mixQueryDraw = "{to_version}"
)

// mixQueryDraws are the draws in the order modeledQuery fills them, the ones it draws from the
// request's stream first.
var mixQueryDraws = []mixQueryDraw{drawQuestion, drawSearch, drawProject, drawKeyRef, drawKey, drawRepo, drawWords,
	drawHandoffIDs, drawFromVersion, drawToVersion}

// mixCorrelation is how correlate fills a route's holes together, so its path points at an item
// the copy holds rather than at values drawn apart or at the redacted placeholders mix-fetch keeps
// for slug, phase, owner, repo and block holes.
type mixCorrelation int

// The correlations: a repository of the copy for {owner} and {repo}; a block of a document for
// {id} and {block_id}; a document of the owner {key} names for {slug} and any {number}; a
// handoff phase of the issue for {key} and {phase}; a version of a document for {id} and
// {number}; the handoffs of the issue {key} names for the query's {handoff_ids}; a document of two
// versions for {id} and the query's two versions; and the issue a row of {id} is part of for
// {key} (mixIDTable.Issue).
const (
	correlateNone mixCorrelation = iota
	correlateRepo
	correlateBlock
	correlateDoc
	correlatePhase
	correlateVersion
	correlateHandoffs
	correlateChange
	correlateOwned
)

// mixCorrelationOf is how correlate fills the holes of route, whose read sends q.
func mixCorrelationOf(route string, q mixReadQuery) mixCorrelation {
	holes := routeHoles(route)
	has := func(h string) bool { return slices.Contains(holes, h) }
	switch {
	case has("owner") && has("repo"):
		return correlateRepo
	case has("block_id"):
		return correlateBlock
	case has("slug"):
		return correlateDoc
	case has("phase"):
		return correlatePhase
	case has("number") && has("id"):
		return correlateVersion
	case q.uses(drawHandoffIDs):
		return correlateHandoffs
	case q.uses(drawFromVersion):
		return correlateChange
	case has("key") && has("id"):
		key, _ := holeResolver(route, "key")
		if _, table := holeResolver(route, "id"); key == resolveIssue && table.Issue != "" {
			return correlateOwned
		}
	}
	return correlateNone
}

// fills is whether c draws hole, so no spread of the mix gives its value.
func (c mixCorrelation) fills(hole string) bool {
	switch c {
	case correlateRepo:
		return hole == "owner" || hole == "repo"
	case correlateBlock:
		return hole == "id" || hole == "block_id"
	case correlateDoc:
		return hole == "key" || hole == "slug" || hole == "number"
	case correlatePhase:
		return hole == "key" || hole == "phase"
	case correlateVersion:
		return hole == "id" || hole == "number"
	case correlateHandoffs:
		return hole == "key"
	case correlateChange:
		return hole == "id"
	case correlateOwned:
		return hole == "key"
	}
	return false
}

// mixReadQueries are the workload reads whose declared query holds a field the server reads as no
// page, order or cut of the read, by mount. TestEveryReadOfTheServerSendsTheQueryItDeclares holds
// it to every such read the server mounts, to the fields each declares, and to the server's own
// page, order and cut keys (serverQueryModifiers).
var mixReadQueries = map[string]mixReadQuery{
	"GET /api/v1/access/person":                                          {Subject: []string{"person"}},
	"GET /api/v1/agents/known":                                           {Subject: []string{"id"}},
	"GET /api/v1/agents/states":                                          {Subject: []string{"id", "role"}},
	"GET /api/v1/agents/{session_id}/answers":                            {},
	"GET /api/v1/agents/{session_id}/stream/history":                     {Subject: []string{"before"}},
	"GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}": {},
	"GET /api/v1/artifacts/{id}/asks":                                    {},
	"GET /api/v1/artifacts/{id}/changes":                                 {Subject: []string{"from", "to"}, Query: "from={from_version}&to={to_version}"},
	"GET /api/v1/artifacts/{id}/events":                                  {},
	"GET /api/v1/artifacts/{id}/spec-form":                               {},
	"GET /api/v1/artifacts/{id}/text":                                    {},
	"GET /api/v1/artifacts/{id}/versions/{number}":                       {},
	"GET /api/v1/asks/open":                                              {Subject: []string{"author_session", "project"}, Query: "project={project}"},
	"GET /api/v1/block-links":                                            {Subject: []string{"from", "to"}},
	"GET /api/v1/ci-verification":                                        {Subject: []string{"issue", "owner", "repo", "number", "sha"}},
	"GET /api/v1/comments/{id}":                                          {},
	"GET /api/v1/comments/{id}/history":                                  {},
	"GET /api/v1/credential-grants":                                      {},
	"GET /api/v1/credential-requests":                                    {},
	"GET /api/v1/delivery/measures":                                      {},
	"GET /api/v1/delivery/pipeline":                                      {},
	"GET /api/v1/delivery/timeline":                                      {},
	"GET /api/v1/deploys":                                                {Subject: []string{"repo"}, Query: "repo={repo}"},
	"GET /api/v1/events/log":                                             {},
	"GET /api/v1/inbox":                                                  {},
	"GET /api/v1/issues":                                                 {Query: "project={project}"},
	"GET /api/v1/issues/resolve":                                         {Subject: []string{"ref"}, Query: "ref={key}"},
	"GET /api/v1/issues/{key}":                                           {},
	"GET /api/v1/issues/{key}/artifacts":                                 {},
	"GET /api/v1/issues/{key}/artifacts/{slug}/text":                     {},
	"GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}":        {},
	"GET /api/v1/issues/{key}/asks":                                      {},
	"GET /api/v1/issues/{key}/comments":                                  {Query: "artifact=spec"},
	"GET /api/v1/issues/{key}/events":                                    {Query: "after=0&limit=200"},
	"GET /api/v1/issues/{key}/handoffs/bodies":                           {Subject: []string{"ids"}, Query: "ids={handoff_ids}"},
	"GET /api/v1/issues/{key}/messages":                                  {},
	"GET /api/v1/issues/{key}/references":                                {},
	"GET /api/v1/issues/{key}/results":                                   {},
	"GET /api/v1/lenses":                                                 {Subject: []string{"on"}},
	"GET /api/v1/me/agreements":                                          {},
	"GET /api/v1/me/answers":                                             {},
	"GET /api/v1/me/replies":                                             {},
	"GET /api/v1/me/reviews":                                             {},
	"GET /api/v1/messages/{id}/history":                                  {},
	"GET /api/v1/near-copy-checks":                                       {Subject: []string{"project"}, Query: "project={project}"},
	"GET /api/v1/priorities":                                             {},
	"GET /api/v1/projects/{key}/artifacts":                               {},
	"GET /api/v1/projects/{key}/artifacts/{slug}/text":                   {},
	"GET /api/v1/projects/{key}/artifacts/{slug}/versions/{number}":      {},
	"GET /api/v1/projects/{key}/legion/observations":                     {Subject: []string{"from", "to"}},
	"GET /api/v1/projects/{key}/membership":                              {Subject: []string{"person"}},
	"GET /api/v1/projects/{key}/plans":                                   {},
	"GET /api/v1/projects/{key}/related":                                 {Subject: []string{"title", "text"}, Query: "title={words}"},
	"GET /api/v1/projects/{key}/results":                                 {Subject: []string{"commit"}},
	"GET /api/v1/reference-reads":                                        {Subject: []string{"read"}},
	"GET /api/v1/reference-targets":                                      {Subject: []string{"ref"}, Query: "ref={key_ref}"},
	"GET /api/v1/references":                                             {Subject: []string{"to", "from"}, Query: "to={key_ref}"},
	"GET /api/v1/references/questions":                                   {Subject: []string{"kind", "id"}, Query: "{question}"},
	"GET /api/v1/related-checks":                                         {},
	"GET /api/v1/repositories/{owner}/{repo}/snippet":                    {Subject: []string{"blob"}},
	"GET /api/v1/search":                                                 {Subject: []string{"q"}, Query: "{search}"},
	"GET /api/v1/search-records":                                         {Subject: []string{"from", "to"}},
	"GET /api/v1/search/results":                                         {Subject: []string{"q"}, Query: "{search}"},
	"GET /api/v1/words":                                                  {Subject: []string{"reader"}},
	"GET /api/v2/access/person":                                          {Subject: []string{"person"}},
	"GET /api/v2/agents/states":                                          {Subject: []string{"id", "role"}},
	"GET /api/v2/agents/{session_id}/answers":                            {},
	"GET /api/v2/agents/{session_id}/artifacts":                          {},
	"GET /api/v2/agents/{session_id}/messages":                           {},
	"GET /api/v2/agents/{session_id}/stream/history":                     {Subject: []string{"before"}},
	"GET /api/v2/artifacts/{id}":                                         {},
	"GET /api/v2/artifacts/{id}/asks":                                    {},
	"GET /api/v2/artifacts/{id}/changes":                                 {Subject: []string{"version_from", "version_to"}, Query: "version_from={from_version}&version_to={to_version}"},
	"GET /api/v2/artifacts/{id}/events":                                  {},
	"GET /api/v2/artifacts/{id}/references":                              {},
	"GET /api/v2/artifacts/{id}/versions/{number}":                       {},
	"GET /api/v2/asks":                                                   {},
	"GET /api/v2/asks/{id}":                                              {},
	"GET /api/v2/block-links":                                            {Subject: []string{"from", "to"}},
	"GET /api/v2/ci-reconcile-passes":                                    {},
	"GET /api/v2/ci-verification":                                        {Subject: []string{"issue", "owner", "repo", "number", "sha"}},
	"GET /api/v2/comments/{id}":                                          {},
	"GET /api/v2/comments/{id}/corrections":                              {},
	"GET /api/v2/delivery/measures":                                      {},
	"GET /api/v2/delivery/pipeline":                                      {},
	"GET /api/v2/delivery/timeline":                                      {},
	"GET /api/v2/deploys":                                                {Subject: []string{"repo"}, Query: "repo={repo}"},
	"GET /api/v2/design-gate-changes":                                    {Subject: []string{"day"}},
	"GET /api/v2/events":                                                 {},
	"GET /api/v2/events/pages":                                           {Subject: []string{"issue"}, Query: "issue={key}"},
	"GET /api/v2/issues":                                                 {Query: "project={project}"},
	"GET /api/v2/issues/{key}":                                           {},
	"GET /api/v2/issues/{key}/artifacts":                                 {},
	"GET /api/v2/issues/{key}/asks":                                      {},
	"GET /api/v2/issues/{key}/checks":                                    {},
	"GET /api/v2/issues/{key}/comments":                                  {},
	"GET /api/v2/issues/{key}/decisions":                                 {},
	"GET /api/v2/issues/{key}/events":                                    {},
	"GET /api/v2/issues/{key}/handoffs":                                  {},
	"GET /api/v2/issues/{key}/references":                                {},
	"GET /api/v2/known-sessions":                                         {Subject: []string{"id"}},
	"GET /api/v2/lenses":                                                 {Subject: []string{"on", "chain"}},
	"GET /api/v2/me/inbox":                                               {},
	"GET /api/v2/me/marks":                                               {},
	"GET /api/v2/me/threads":                                             {},
	"GET /api/v2/merge-bot/groups":                                       {Subject: []string{"repo", "day"}},
	"GET /api/v2/merge-bot/journal":                                      {Subject: []string{"repo", "day"}},
	"GET /api/v2/merge-bot/shadow":                                       {Subject: []string{"repo", "day"}},
	"GET /api/v2/merge-bot/staging":                                      {Subject: []string{"repo", "day"}},
	"GET /api/v2/merge-bot/tree-checks":                                  {Subject: []string{"repo", "day"}},
	"GET /api/v2/merge-window/decisions":                                 {Subject: []string{"repo", "day"}},
	"GET /api/v2/messages/{id}":                                          {},
	"GET /api/v2/messages/{id}/corrections":                              {},
	"GET /api/v2/nodes":                                                  {Subject: []string{"person"}},
	"GET /api/v2/priorities":                                             {},
	"GET /api/v2/projects":                                               {},
	"GET /api/v2/projects/{key}/artifacts":                               {},
	"GET /api/v2/projects/{key}/issues":                                  {},
	"GET /api/v2/projects/{key}/delivery":                                {},
	"GET /api/v2/projects/{key}/legion/observations":                     {Subject: []string{"from", "to"}},
	"GET /api/v2/projects/{key}/membership":                              {Subject: []string{"person"}},
	"GET /api/v2/projects/{key}/near-copy-checks":                        {},
	"GET /api/v2/projects/{key}/pipeline":                                {},
	"GET /api/v2/projects/{key}/plans":                                   {},
	"GET /api/v2/reference-reads":                                        {Subject: []string{"read"}},
	"GET /api/v2/reference-targets":                                      {Subject: []string{"ref"}, Query: "ref={key_ref}"},
	"GET /api/v2/references":                                             {Subject: []string{"to", "from"}, Query: "to={key_ref}"},
	"GET /api/v2/related-check-stats":                                    {},
	"GET /api/v2/repositories/{owner}/{repo}/forward-merge":              {Subject: []string{"base", "from", "to"}},
	"GET /api/v2/repositories/{owner}/{repo}/snippet":                    {Subject: []string{"blob"}},
	"GET /api/v2/search-records":                                         {Subject: []string{"from", "to"}},
	"GET /api/v2/search-results":                                         {Subject: []string{"q"}, Query: "{search}"},
	"GET /api/v2/words":                                                  {Subject: []string{"reader"}},
	"GET /api/v2/workflow-changes":                                       {Subject: []string{"day"}},
}
