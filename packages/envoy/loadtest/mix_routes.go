package main

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const (
	resolveIssue   = "issue"
	resolveProject = "project"
	resolveSession = "session"
	resolveNumber  = "number"
	resolveUUID    = "uuid"
	resolveText    = "text"
)

type mixIDTable struct {
	Table, Column, Where string
	Issue                string
	Why                  string
}

func (t mixIDTable) pool() string {
	if t.Where == "" {
		return t.Table
	}
	return t.Table + " where " + t.Where
}

const (
	mixIDReplicated = "replicated"
	mixIDOnce       = "once"
)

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

var mixUUIDTables = map[string]mixIDTable{
	"agent-tokens":        {Table: "agent_tokens", Column: "id"},
	"artifacts":           {Table: "artifacts", Column: "id"},
	"asks":                {Table: "asks", Column: "id"},
	"blocks":              {Table: "document_block_texts", Column: "block_id"},
	"broadcasts":          {Table: "broadcasts", Column: "id"},
	"comments":            {Table: "comments", Column: "id"},
	"credential-grants":   {Why: "a credential grant, which the secrets broker holds outside Dispatch's database"},
	"credential-requests": {Why: "a credential request, which the secrets broker holds outside Dispatch's database"},
	"decisions":           {Table: "document_block_texts", Column: "block_id"},
	"definitions":         {Table: "definitions", Column: "id"},
	"doc":                 {Table: "artifacts", Column: "id"},
	"documents":           {Table: "artifacts", Column: "id"},
	"going-requests":      {Table: "going_requests", Column: "id"},
	"going-runs":          {Table: "going_runs", Column: "id"},
	"handoffs":            {Table: "handoffs", Column: "id"},
	"invocations":         {Why: "an invocation, named by its caller's own words, which the copy holds no row of"},
	"machine-logins":      {Why: "a machine login, which the secrets broker holds outside Dispatch's database"},
	"messages":            {Table: "messages", Column: "id"},
	"near-copy-checks":    {Table: "near_copy_checks", Column: "id"},
	"nodes":               {Table: "graph_nodes", Column: "id"},
	"plans":               workflowNode(workflowstore.KindPlan),
	"priorities":          {Table: "priority_nodes", Column: "id"},
	"push-subscriptions":  {Why: "a browser's push subscription, named by the digest of its endpoint, which only a browser's sign-in writes"},
	"requests":            {Table: "going_requests", Column: "id"},
	"results":             {Table: "check_results", Column: "id"},
	"search-records":      {Table: "search_records", Column: "id"},
	"signins":             {Why: "a sign-in, which the secrets broker holds outside Dispatch's database"},
	"steps":               workflowNode(workflowstore.KindStep),
	"threads":             {Table: "user_threads", Column: "thread_id"},
	"tokens":              {Table: "agent_tokens", Column: "id"},
	"waits":               {Table: "workflow_people_waits", Column: "id"},
	"{kind}":              {Why: "an item of whatever kind the path's {kind} names"},
}

func workflowNode(kind string) mixIDTable {
	return mixIDTable{Table: "workflow_nodes", Column: "id", Where: "kind = '" + kind + "' and exists (" +
		"select 1 from public.workflow_tuples owned join public.issues issue on issue.key = owned.to_id " +
		"where owned.from_kind = workflow_nodes.kind and owned.from_id = workflow_nodes.id " +
		"and owned.kind = 'part_of' and owned.to_kind = 'issue' and owned.asserted " +
		"and owned.to_id = workflow_nodes.attributes->>'issue')", Issue: "attributes->>'" + workflowstore.AttributeIssue + "'"}
}

func holeResolver(route, hole string) (resolver string, table mixIDTable) {
	if hole == "id" && strings.Contains(route, "/steps/{id}/rating") {
		table := workflowNode(workflowstore.KindStep)
		table.Where += " and attributes->>'kind' = '" + workflowstore.StepKindRetro + "'"
		return resolveUUID, table
	}
	if hole == "id" && strings.HasSuffix(route, "/issues/{key}/messages/{id}") {
		return resolveUUID, mixIDTable{Table: "messages", Column: "id", Where: "issue_key is not null", Issue: "issue_key"}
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
	case "generation", "place":
		return resolveNumber, mixIDTable{}
	case "task", "attester":
		return resolveText, mixIDTable{}
	case "id", "room", "block_id":
		table, ok := mixUUIDTables[prev]
		if !ok {
			table.Why = fmt.Sprintf("an id under %q, which mixUUIDTables names no table for", prev)
		}
		return resolveUUID, table
	case "slug", "phase", "owner", "repo":
		return resolveText, mixIDTable{}
	case "login":
		return resolveLogin, mixIDTable{}
	}
	return "", mixIDTable{}
}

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

func routeHoles(route string) []string {
	var out []string
	for _, seg := range strings.Split(route, "/") {
		if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") {
			out = append(out, strings.TrimSuffix(strings.TrimPrefix(seg, "{"), "}"))
		}
	}
	return out
}

type mixBodyIn struct {
	marker   string
	session  string
	issue    string
	sessions []string
	target   *mixTarget
}

type mixBodyGen func(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (body any, target string)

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

	"PUT /api/v2/issues/{key}/role-holder-session-set":                             genRoleHolders,
	"PUT /api/v1/issues/{key}/attestations/{generation}/{task}/{attester}/{place}": genAttestation,
	"PUT /api/v1/issues/{key}/steps/{id}/commit-set":                               genStepCommits,
	"DELETE /api/v1/issues/{key}/claim":                                            genClaim,
	"POST /api/v1/projects/{key}/delivery-rank":                                    genDeliveryRank,
	"PATCH /api/v1/asks/{id}":                                                      genEditAsk,
	"POST /api/v1/asks/{id}/resolve":                                               genResolveAsk,
	"POST /api/v2/rum/forward":                                                     genRUMForward,
}

var mixBodyTargets = map[string]string{
	"POST /api/v1/issues": "issue.created",
}

var mixDaemonWrites = map[string]bool{
	"PUT /api/v1/issues/{key}/plans/{id}":        true,
	"PUT /api/v1/issues/{key}/role-holders":      true,
	"PUT /api/v1/issues/{key}/steps/{id}":        true,
	"PUT /api/v1/issues/{key}/steps/{id}/rating": true,

	"PUT /api/v2/issues/{key}/role-holder-session-set":                             true,
	"PUT /api/v1/issues/{key}/attestations/{generation}/{task}/{attester}/{place}": true,
	"PUT /api/v1/issues/{key}/steps/{id}/commit-set":                               true,
}

func legionDaemonSessionOf(key string) string {
	project, _, _ := strings.Cut(key, "-")
	return replayDaemonPrefix + project
}

var mixUploads = map[string]bool{
	"POST /api/v1/issues/{key}/artifacts":   true,
	"POST /api/v1/projects/{key}/artifacts": true,
}

type mixReadQuery struct {
	Subject []string
	Query   string
	Browser string
}

func (q mixReadQuery) uses(d mixQueryDraw) bool {
	return strings.Contains(q.Query, string(d))
}

type mixQueryDraw string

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

var mixQueryDraws = []mixQueryDraw{drawQuestion, drawSearch, drawProject, drawKeyRef, drawKey, drawRepo, drawWords,
	drawHandoffIDs, drawFromVersion, drawToVersion, drawListedSessions, drawSessionChunk, drawItems, drawReference, drawBaseBranch, drawApprovedHead, drawNewHead, drawEventAfter, drawEventLimit}

type mixCorrelation int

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
	correlateTarget
	correlateForwardMerge
	correlateBoardMove
	correlateClose
	correlateWeighed
	correlateReferenced
)

func mixCorrelationOf(route string, q mixReadQuery) mixCorrelation {
	holes := routeHoles(route)
	has := func(h string) bool { return slices.Contains(holes, h) }
	switch {
	case q.uses(drawApprovedHead):
		return correlateForwardMerge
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

func (c mixCorrelation) fills(hole string) bool {
	switch c {
	case correlateRepo, correlateForwardMerge:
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
	case correlateOwned, correlateBoardMove, correlateClose:
		return hole == "key"
	case correlateTarget:
		return hole == "id" || hole == "key"
	}
	return false
}

// mixOwnSessionReads are the reads that the server answers to the session of their path alone.
var mixOwnSessionReads = map[string]bool{
	"GET /api/v2/agents/{session_id}/check-ins":            true,
	"GET /api/v2/agents/{session_id}/unsubscribe-requests": true,
}

const mixReferencedBy = "to={key_ref}&surface=header&kind=affects,anchored_to,answers,attached_to,attests,authored_by,blocked_by,changed_by_run,child_of,constrained_by,depends_on,followed_by,has_kind,mentions,needs,owned_by,parent,part_of,prevented_by,replies_to,serves,shaped,triggered_by" +
	"&node_kind=artifact,ask,ask_block,block,comment,comment_block,component,constraint,interaction,issue,lens,lens_block,lens_kind,message,message_block,page,person,result,risk,role,session"

var mixReadQueries = map[string]mixReadQuery{
	"GET /api/internal/access/person":                                    {Subject: []string{"person"}},
	"GET /api/internal/agents/{session_id}/task":                         {},
	"GET /api/internal/merge-bot/first-readiness":                        {Subject: []string{"repo", "numbers"}},
	"GET /api/internal/merge-bot/shadow":                                 {Subject: []string{"repo", "day"}},
	"GET /api/internal/merge-bot/state":                                  {Subject: []string{"repo", "at"}},
	"GET /api/internal/projects/{key}/membership":                        {},
	"GET /api/v1/access/person":                                          {Subject: []string{"person"}},
	"GET /api/v1/agents/known":                                           {Subject: []string{"id"}},
	"GET /api/v1/agents/pods":                                            {Subject: []string{"id"}, Query: "{session_chunk}"},
	"GET /api/v1/agents/states":                                          {Subject: []string{"id", "role"}, Query: "{listed_sessions}"},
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
	"GET /api/v1/block-links":                                            {Subject: []string{"from", "to"}, Query: "{items}"},
	"GET /api/v1/ci-verification":                                        {Subject: []string{"issue", "owner", "repo", "number", "sha"}},
	"GET /api/v1/comments/{id}":                                          {},
	"GET /api/v1/comments/{id}/history":                                  {},
	"GET /api/v1/credential-grants":                                      {Subject: []string{"approver"}, Query: "approver=me"},
	"GET /api/v1/credential-requests":                                    {Subject: []string{"approver"}, Query: "approver=me"},
	"GET /api/v1/deploys":                                                {Subject: []string{"repo"}, Query: "repo={repo}"},
	"GET /api/v1/events/log":                                             {Query: mixEventPollLimit},
	"GET /api/v1/inbox":                                                  {},
	"GET /api/v1/issues":                                                 {Query: "project={project}"},
	"GET /api/v1/issues/resolve":                                         {Subject: []string{"ref"}, Query: "ref={key}"},
	"GET /api/v1/issues/{key}":                                           {Browser: "artifacts=documents&versions=latest"},
	"GET /api/v1/issues/{key}/artifacts":                                 {},
	"GET /api/v1/issues/{key}/artifacts/{slug}/text":                     {},
	"GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}":        {},
	"GET /api/v1/issues/{key}/asks":                                      {Browser: "state=all"},
	"GET /api/v1/issues/{key}/comments":                                  {Browser: "limit=100&order=activity"},
	"GET /api/v1/issues/{key}/decisions":                                 {},
	"GET /api/v1/issues/{key}/events":                                    {Query: mixIssueEventPage},
	"GET /api/v1/issues/{key}/handoffs/bodies":                           {Subject: []string{"ids"}, Query: "ids={handoff_ids}"},
	"GET /api/v1/issues/{key}/messages":                                  {},
	"GET /api/v1/issues/{key}/references":                                {Browser: "counts=only&versions=latest"},
	"GET /api/v1/issues/{key}/results":                                   {Browser: "results=standing&comparisons=none"},
	"GET /api/v1/lenses":                                                 {Subject: []string{"on"}},
	"GET /api/v1/me/agreements":                                          {},
	"GET /api/v1/me/answers":                                             {},
	"GET /api/v1/me/replies":                                             {Browser: "kind=reply%2Cagent&limit=1"},
	"GET /api/v1/me/reviews":                                             {},
	"GET /api/v1/messages/{id}/history":                                  {},
	"GET /api/v1/near-copy-checks":                                       {Subject: []string{"project"}, Query: "project={project}"},
	"GET /api/v1/people/{login}/nodes":                                   {Browser: "limit=50&offset=0"},
	"GET /api/v1/priorities":                                             {},
	"GET /api/v1/projects/{key}/artifacts":                               {},
	"GET /api/v1/projects/{key}/artifacts/{slug}/text":                   {},
	"GET /api/v1/projects/{key}/artifacts/{slug}/versions/{number}":      {},
	"GET /api/v1/projects/{key}/legion/observations":                     {Subject: []string{"from", "to"}},
	"GET /api/v1/projects/{key}/membership":                              {},
	"GET /api/v1/projects/{key}/plans":                                   {},
	"GET /api/v1/projects/{key}/related":                                 {Subject: []string{"title", "text"}, Query: "title={words}"},
	"GET /api/v1/projects/{key}/results":                                 {Subject: []string{"commit"}},
	"GET /api/v1/reference-reads":                                        {Subject: []string{"read"}, Query: "{items}"},
	"GET /api/v1/reference-row-count":                                    {Subject: []string{"to", "surface", "kind", "node_kind"}, Query: mixReferencedBy},
	"GET /api/v1/reference-rows":                                         {Subject: []string{"to", "surface", "kind", "node_kind"}, Query: mixReferencedBy},
	"GET /api/v1/reference-targets":                                      {Subject: []string{"ref"}, Query: "ref={key_ref}"},
	"GET /api/v1/references":                                             {Subject: []string{"to", "from"}, Query: "{reference}"},
	"GET /api/v1/references/questions":                                   {Subject: []string{"kind", "id"}, Query: "{question}"},
	"GET /api/v1/related-checks":                                         {},
	"GET /api/v1/repositories/{owner}/{repo}/snippet":                    {Subject: []string{"blob", "from"}},
	"GET /api/v1/search":                                                 {Subject: []string{"q"}, Query: "{search}"},
	"GET /api/v1/search-records":                                         {Subject: []string{"from", "to"}, Query: "{items}"},
	"GET /api/v1/search/results":                                         {Subject: []string{"q"}, Query: "{search}"},
	"GET /api/v1/words":                                                  {Subject: []string{"reader"}},
	"GET /api/v2/access/person":                                          {Subject: []string{"person"}},
	"GET /api/v2/agents":                                                 {},
	"GET /api/v2/agents/pods":                                            {Subject: []string{"id"}, Query: "{session_chunk}"},
	"GET /api/v2/agents/states":                                          {Subject: []string{"id", "role"}, Query: "{listed_sessions}"},
	"GET /api/v2/agents/{session_id}/answers":                            {},
	"GET /api/v2/agents/{session_id}/artifacts":                          {},
	"GET /api/v2/agents/{session_id}/messages":                           {},
	"GET /api/v2/agents/{session_id}/stream/history":                     {Subject: []string{"before"}},
	"GET /api/v2/artifacts/{id}":                                         {},
	"GET /api/v2/artifacts/{id}/asks":                                    {},
	"GET /api/v2/artifacts/{id}/changes":                                 {Subject: []string{"version_from", "version_to"}, Query: "version_from={from_version}&version_to={to_version}"},
	"GET /api/v2/artifacts/{id}/events":                                  {},
	"GET /api/v2/artifacts/{id}/references":                              {},
	"GET /api/v2/artifacts/{id}/spec-form":                               {},
	"GET /api/v2/artifacts/{id}/subscribers":                             {},
	"GET /api/v2/artifacts/{id}/versions/{number}":                       {},
	"GET /api/v2/asks":                                                   {},
	"GET /api/v2/asks/{id}":                                              {},
	"GET /api/v2/asks/{id}/rewrite":                                      {},
	"GET /api/v2/asks/{id}/rewrites/stream":                              {},
	"GET /api/v2/block-links":                                            {Subject: []string{"from", "to"}, Query: "{items}"},
	"GET /api/v2/ci-reconcile-passes":                                    {},
	"GET /api/v2/ci-verification":                                        {Subject: []string{"issue", "owner", "repo", "number", "sha"}},
	"GET /api/v2/comments/{id}":                                          {},
	"GET /api/v2/comments/{id}/corrections":                              {},
	"GET /api/v2/deploys":                                                {Subject: []string{"repo"}, Query: "repo={repo}"},
	"GET /api/v2/design-gate-changes":                                    {Subject: []string{"day"}},
	"GET /api/v2/events":                                                 {Query: mixEventPollLimit},
	"GET /api/v2/events/pages":                                           {Subject: []string{"issue"}, Query: "issue={key}"},
	"GET /api/v2/issues":                                                 {Query: "project={project}"},
	"GET /api/v2/issues/{key}":                                           {},
	"GET /api/v2/issues/{key}/artifacts":                                 {},
	"GET /api/v2/issues/{key}/ask-threads":                               {},
	"GET /api/v2/issues/{key}/asks":                                      {},
	"GET /api/v2/issues/{key}/checks":                                    {},
	"GET /api/v2/issues/{key}/close":                                     {},
	"GET /api/v2/issues/{key}/comment-threads":                           {Browser: "limit=100"},
	"GET /api/v2/issues/{key}/comments":                                  {},
	"GET /api/v2/issues/{key}/decisions":                                 {},
	"GET /api/v2/issues/{key}/events":                                    {},
	"GET /api/v2/issues/{key}/handoffs":                                  {},
	"GET /api/v2/issues/{key}/handoffs/bodies":                           {Subject: []string{"ids"}, Query: "ids={handoff_ids}"},
	"GET /api/v2/issues/{key}/message-threads":                           {},
	"GET /api/v2/issues/{key}/nodes":                                     {Subject: []string{"state"}, Query: "state=proposed"},
	"GET /api/v2/issues/{key}/references":                                {},
	"GET /api/v2/issues/{key}/reference-summary":                         {},
	"GET /api/v2/issues/{key}/runs":                                      {},
	"GET /api/v2/issues/{key}/runs/{run}/launches/{number}":              {Subject: []string{"task"}},
	"GET /api/v2/issues/{key}/subscribers":                               {},
	"GET /api/v2/issues/{key}/tree":                                      {},
	"GET /api/v2/known-sessions":                                         {Subject: []string{"id"}},
	"GET /api/v2/lenses":                                                 {Subject: []string{"on", "chain"}},
	"GET /api/v2/me/answers":                                             {},
	"GET /api/v2/me/inbox":                                               {},
	"GET /api/v2/me/invocations/{id}":                                    {},
	"GET /api/v2/me/marks":                                               {},
	"GET /api/v2/me/reviews":                                             {},
	"GET /api/v2/me/threads":                                             {},
	"GET /api/v2/merge-bot/groups":                                       {Subject: []string{"repo", "day"}},
	"GET /api/v2/merge-bot/journal":                                      {Subject: []string{"repo", "day"}},
	"GET /api/v2/merge-bot/shadow":                                       {Subject: []string{"repo", "day"}},
	"GET /api/v2/merge-bot/staging":                                      {Subject: []string{"repo", "day"}},
	"GET /api/v2/merge-bot/target-reports":                               {Subject: []string{"repo", "commit"}},
	"GET /api/v2/merge-window/decisions":                                 {Subject: []string{"repo", "day"}},
	"GET /api/v2/merge-window/labels":                                    {Subject: []string{"repo", "day"}},
	"GET /api/v2/merge-window/tail":                                      {Subject: []string{"repo"}},
	"GET /api/v2/messages/{id}":                                          {},
	"GET /api/v2/messages/{id}/corrections":                              {},
	"GET /api/v2/nodes":                                                  {Subject: []string{"person"}},
	"GET /api/v2/priorities":                                             {},
	"GET /api/v2/projects":                                               {},
	"GET /api/v2/projects/{key}/artifacts":                               {},
	"GET /api/v2/projects/{key}/issues":                                  {},
	"GET /api/v2/projects/{key}/legion/observations":                     {Subject: []string{"from", "to"}},
	"GET /api/v2/projects/{key}/membership":                              {},
	"GET /api/v2/projects/{key}/near-copy-checks":                        {},
	"GET /api/v2/projects/{key}/plans":                                   {},
	"GET /api/v2/projects/{key}/spec-check-results":                      {Subject: []string{"commit"}},
	"GET /api/v2/projects/{key}/spec-check-run-reads":                    {Subject: []string{"commit"}},
	"GET /api/v2/reference-reads":                                        {Subject: []string{"read"}, Query: "{items}"},
	"GET /api/v2/reference-row-count":                                    {Subject: []string{"to", "surface", "kind", "node_kind"}, Query: mixReferencedBy},
	"GET /api/v2/reference-rows":                                         {Subject: []string{"to", "surface", "kind", "node_kind"}, Query: mixReferencedBy},
	"GET /api/v2/reference-targets":                                      {Subject: []string{"ref"}, Query: "ref={key_ref}"},
	"GET /api/v2/references":                                             {Subject: []string{"to", "from"}, Query: "{reference}"},
	"GET /api/v2/related-check-stats":                                    {},
	"GET /api/v2/repositories/{owner}/{repo}/forward-merge":              {Subject: []string{"base", "from", "to"}, Query: "base={base_branch}&from={approved_head}&to={new_head}"},
	"GET /api/v2/repositories/{owner}/{repo}/snippet":                    {Subject: []string{"blob", "from"}},
	"GET /api/v2/search-records":                                         {Subject: []string{"from", "to"}, Query: "{items}"},
	"GET /api/v2/search-results":                                         {Subject: []string{"q"}, Query: "{search}"},
	"GET /api/v2/snippets":                                               {Subject: []string{"repo", "blob", "from"}},
	"GET /api/v2/words":                                                  {Subject: []string{"reader"}},
	"GET /api/v2/workflow-changes":                                       {Subject: []string{"day"}},
}

var mixBrowserTrees = map[string]string{
	"GET /api/v1/agents":                                  "capture",
	"GET /api/v1/agents/known":                            "client.ts getKnownSessions",
	"GET /api/v1/agents/pods":                             "capture",
	"GET /api/v1/agents/states":                           "capture",
	"GET /api/v1/agents/{session_id}/messages":            "capture",
	"GET /api/v1/artifacts/{id}":                          "capture",
	"GET /api/v1/artifacts/{id}/asks":                     "capture",
	"GET /api/v1/artifacts/{id}/blocks":                   "capture",
	"GET /api/v1/artifacts/{id}/comments":                 "capture",
	"GET /api/v1/artifacts/{id}/reviews":                  "client.ts listArtifactReviews",
	"GET /api/v1/artifacts/{id}/subscribers":              "capture",
	"GET /api/v1/artifacts/{id}/text":                     "capture",
	"GET /api/v1/artifacts/{id}/versions/{number}":        "client.ts getArtifactVersion",
	"GET /api/v1/asks/{id}":                               "capture",
	"GET /api/v1/comments/{id}":                           "capture",
	"GET /api/v1/credential-grants":                       "client.ts getCredentialGrants",
	"GET /api/v1/credential-requests":                     "capture",
	"GET /api/v1/credentials/capabilities":                "client.ts getCredentialCapabilities",
	"GET /api/v1/inbox":                                   "capture",
	"GET /api/v1/issues":                                  "capture",
	"GET /api/v1/issues/{key}":                            "capture",
	"GET /api/v1/issues/{key}/artifacts":                  "capture",
	"GET /api/v1/issues/{key}/asks":                       "capture",
	"GET /api/v1/issues/{key}/collaborators":              "client.ts getIssueCollaborators",
	"GET /api/v1/issues/{key}/comments":                   "capture",
	"GET /api/v1/issues/{key}/decisions":                  "capture",
	"GET /api/v1/issues/{key}/events":                     "capture",
	"GET /api/v1/issues/{key}/handoffs":                   "capture",
	"GET /api/v1/issues/{key}/messages":                   "capture",
	"GET /api/v1/issues/{key}/messages/{id}":              "client.ts getMessage",
	"GET /api/v1/issues/{key}/references":                 "capture",
	"GET /api/v1/issues/{key}/steps":                      "client.ts listSteps",
	"GET /api/v1/issues/{key}/subscribers":                "capture",
	"GET /api/v1/issues/{key}/summary":                    "capture",
	"GET /api/v1/me/agent-tokens":                         "client.ts listAgentTokens",
	"GET /api/v1/me/agents/state":                         "capture",
	"GET /api/v1/me/answers":                              "client.ts listMyAnswers",
	"GET /api/v1/me/asks/by-session":                      "capture",
	"GET /api/v1/me/asks/waiting-count":                   "capture",
	"GET /api/v1/me/documents/{id}/read":                  "capture",
	"GET /api/v1/me/replies":                              "capture",
	"GET /api/v1/me/state":                                "capture",
	"GET /api/v1/people/{login}/nodes":                    "capture",
	"GET /api/v1/priorities":                              "capture",
	"GET /api/v1/priorities/{id}/history":                 "client.ts getPriorityHistory",
	"GET /api/v1/projects":                                "capture",
	"GET /api/v1/projects/{key}/architecture":             "client.ts getArchitecture",
	"GET /api/v1/projects/{key}/architecture-sources":     "capture",
	"GET /api/v1/projects/{key}/artifacts":                "capture",
	"GET /api/v1/projects/{key}/artifacts/{slug}":         "capture",
	"GET /api/v1/projects/{key}/artifacts/{slug}/summary": "client.ts getProjectDocumentSummary",
	"GET /api/v1/projects/{key}/asks/waiting-count":       "capture",
	"GET /api/v1/projects/{key}/legion/daemon":            "client.ts getLegionDaemon",
	"GET /api/v1/projects/{key}/related":                  "client.ts relatedItems",
	"GET /api/v1/reference-reads":                         "capture",
	"GET /api/v1/reference-row-count":                     "client.ts getReferencedByCount",
	"GET /api/v1/reference-rows":                          "client.ts getReferencedByPage",
	"GET /api/v1/reference-targets":                       "capture",
	"GET /api/v1/references":                              "capture",
	"GET /api/v1/references/questions":                    "client.ts getReferenceQuestions",
	"GET /api/v1/search":                                  "capture",
	"GET /api/v1/search/results":                          "capture",
	"GET /api/v1/settings/architecture-sources":           "client.ts listArchitectureSources",
	"GET /api/v1/settings/delivery":                       "client.ts getDeliverySettings",
	"GET /api/v1/settings/project-default-assignees":      "client.ts listProjectDefaultAssignees",
	"GET /api/v1/signins":                                 "client.ts getSignIns",
	"GET /api/v1/users":                                   "client.ts listUsers",
	"GET /auth/whoami":                                    "capture",
	"PATCH /api/v1/priorities/{id}":                       "client.ts priorityPatchRequest",
	"POST /api/v1/agents/{session_id}/messages":           "client.ts agentMessageRequest",
	"POST /api/v1/artifacts/{id}/reviews":                 "client.ts createArtifactReviewRequest",
	"POST /api/v1/asks/{id}/answer":                       "client.ts answerAskRequest",
	"POST /api/v1/asks/{id}/decline":                      "client.ts declineAskRequest",
	"POST /api/v1/issues":                                 "client.ts createIssue",
	"POST /api/v1/issues/{key}/comments":                  "client.ts createComment",
	"POST /api/v1/me/agent-tokens":                        "client.ts createAgentToken",
	"POST /api/v1/me/inbox/dismiss":                       "client.ts inboxDismissRequest",
	"POST /api/v1/search-records/{id}/opened-hits":        "capture",
	"PUT /api/v1/asks/{id}/asked-of":                      "client.ts askHandOnRequest",
	"PUT /api/v1/me/agents/{session_id}/state":            "capture",
	"PUT /api/v1/me/documents/{id}/read":                  "capture",
	"PUT /api/v1/me/issues/{key}/state":                   "capture",
	"PUT /api/v1/me/threads/{id}/read":                    "capture",
}

func projectListRoutes() []string {
	var out []string
	for _, mount := range sortedKeys(mixReadQueries) {
		if strings.Contains(mixReadQueries[mount].Query, string(drawProject)) {
			out = append(out, mount)
		}
	}
	return out
}
