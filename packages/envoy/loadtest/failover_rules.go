package main

import (
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type failoverRule struct {
	Nothing string

	Table, Key string
	Marked     []string
	Personal   bool
	Request    map[string]string
	Names      map[string]string
	Optional   map[string]string
	MovedNames map[string]string
	// Asks is the name under which the journal keeps the fields that a request asks to change.
	Asks string

	// Unmarked is the route whose rule judges a write of this one that carries no marker.
	Unmarked string

	From, Named, Holds string
	Trace              string

	Event, Is string
	Group     string
	Later     string
	Repeat    string
	Aside     string
	Weak      bool
	Since     string

	Mark string
	Slot []string

	Unstored func(named map[string]string) string
}

type failoverDocumentRows struct {
	Route, Table   string
	New, Key, Same string
	Events         []string
}

const (
	failoverEditRoute         = "POST /api/v1/artifacts/{id}/edits"
	failoverPlanReviewRoute   = "POST /api/v1/artifacts/{id}/plan-reviews"
	failoverGatesRoute        = "PUT /api/v1/issues/{key}/design-gates"
	failoverDocumentReadRoute = "PUT /api/v1/me/documents/{id}/read"
	failoverThreadReadRoute   = "PUT /api/v1/me/threads/{id}/read"

	failoverChangeRoute         = "/api/v1/issues/{key}"
	failoverUntitledChangeRoute = failoverChangeRoute + " with no title"

	failoverIssueEvent = "e.issue_key = w.v->>'path.key'"

	failoverPathID    = "case when w.v->>'path.id' ~ '^[0-9a-f-]{36}$' then (w.v->>'path.id')::uuid end"
	failoverDismissed = "substr(w.v->>'row', length('reply:') + 1)::uuid"
	failoverNewFile   = "not t.named and a.name in (w.marker || '.bin', w.marker || '.txt')"
)

var (
	failoverSameVersion = "o.authors = t.authors and " + versions.TextOf("o") + " = " + versions.TextOf("t")

	// The server and later writes add versions of their own to a new document, so only one with the
	// first version's author and text repeats the upload.
	failoverUploaded = "t.summary = w.marker or (" + failoverNewFile + ") or (not t.named and a.name = w.marker || '.md' and (t.number = 1" +
		" or exists (select 1 from public.artifact_versions o where o.artifact_id = t.artifact_id and o.number = 1 and " + failoverSameVersion + ")))"

	// The server gives a block that names no id a new one, so a document that it stored twice can have two texts.
	failoverUploadedAgain = "e.type = 'artifact.version' and e.payload->'version'->>'named' = 'false' and exists (select 1 from public.artifacts a" +
		" join public.artifact_versions o on o.artifact_id = a.id and o.number = 1 where a.id = (e.payload->>'artifact_id')::uuid" +
		" and a.name = w.marker || '.md' and o.authors = e.payload->'version'->'authors')"
)

// failoverAsked holds each field that an untitled change asks for to what the server stored for it.
func failoverAsked(status, priority, parent string) string {
	var held []string
	for _, field := range []struct{ name, value string }{{"status", status}, {"priority", priority}, {"parent", parent}} {
		held = append(held, "(not (w.v->>'asked')::jsonb ? '"+field.name+"' or "+field.value+" is not distinct from w.v->>'"+field.name+"')")
	}
	return strings.Join(held, " and ")
}

func failoverPerson(login string) string {
	return "(" + login + " = w.person or split_part(" + login + ", '@', 1) = w.person)"
}

func failoverSame(event, name string) string {
	return "(not w.v ? '" + name + "' or " + event + " = w.v->>'" + name + "')"
}

func failoverMarked(text string) string { return "position(w.marker in " + text + ") > 0" }

func failoverCreate(table, text, owner, event, eventOwner, payload string) *failoverRule {
	return &failoverRule{
		Table: table, Key: "id", Marked: []string{payload}, Names: map[string]string{"id": "id"},
		From: "public." + table + " t", Named: "t.id = (w.v->>'id')::uuid",
		Trace: "t." + owner + " and " + failoverMarked("t."+text),
		Event: "e.type = '" + event + "' and " + eventOwner, Is: failoverMarked("e.payload->>'"+payload+"'") + " and " + failoverSame("e.payload->>'id'", "id"),
	}
}

func failoverUpload(owner, event string) *failoverRule {
	return &failoverRule{
		Table: "artifact_versions", Key: "artifact_id, number", Marked: []string{"summary", "name"}, Names: map[string]string{"artifact_id": "artifact.id", "number": "version.number"},
		From:  "public.artifact_versions t join public.artifacts a on a.id = t.artifact_id",
		Named: "t.artifact_id = (w.v->>'artifact_id')::uuid and t.number = (w.v->>'number')::int and (" + failoverUploaded + ")",
		Trace: owner + " and (" + failoverUploaded + ")",
		Event: "e.type in ('artifact.created', 'artifact.version') and " + event,
		Is: "(e.type = 'artifact.created' and e.payload->'artifact'->>'name' in (w.marker || '.bin', w.marker || '.txt', w.marker || '.md') and " + failoverSame("e.payload->'artifact'->>'id'", "artifact_id") +
			") or (e.type = 'artifact.version' and e.payload->'version'->>'summary' = w.marker and " + failoverSame("e.payload->>'artifact_id'", "artifact_id") + ")",
		Repeat: failoverUploadedAgain,
	}
}

var failoverRowsOfDocuments = []failoverDocumentRows{
	{
		Route: failoverEditRoute, Table: "public.artifact_versions",
		New: "t.number > d.newest", Key: "jsonb_build_array(t.artifact_id, t.number, t.created_at)",
		Same: failoverSameVersion,
		Events: []string{
			"select jsonb_build_array(e.payload->>'artifact_id', (e.payload->'version'->>'number')::int, (e.payload->'version'->>'created_at')::timestamptz)" +
				" from pg_temp.failover_events e where e.type = 'artifact.version'",
			"select jsonb_build_array(e.payload->'artifact'->>'id', 1, e.created_at) from pg_temp.failover_events e where e.type = 'artifact.created'",
			"select jsonb_build_array(a.id, 1, e.created_at) from pg_temp.failover_events e join public.artifacts a on a.issue_key = e.issue_key where e.type = 'issue.created'",
		},
	},
	{
		Route: failoverPlanReviewRoute, Table: "public.artifact_reviews",
		New: "t.id not in (select id from held)", Key: "jsonb_build_array(t.artifact_id, t.version, t.created_at, t.state, t.kind, t.carries_version)",
		Same: "o.version = t.version and o.state = t.state and o.kind = t.kind and o.actor = t.actor and o.carries_version is not distinct from t.carries_version",
		Events: []string{
			"select jsonb_build_array(e.payload->>'artifact_id', (e.payload->>'version')::int, e.created_at, substr(e.type, length('artifact.') + 1), e.payload->>'kind', (e.payload->>'carries_version')::int)" +
				" from pg_temp.failover_events e where e.type in ('artifact.approved', 'artifact.changes_requested')",
		},
	},
}

var failoverRules = map[string]*failoverRule{
	"POST /api/v1/issues": {
		Table: "issues", Key: "key", Marked: []string{"title"}, Request: map[string]string{"project": "project"}, Names: map[string]string{"key": "key"},
		From: "public.issues t", Named: "t.key = w.v->>'key'",
		Trace: "t.project_key = w.v->>'project' and " + failoverMarked("t.title"),
		Event: "e.type = 'issue.created' and e.payload->>'project' = w.v->>'project'", Is: failoverMarked("e.payload->>'title'") + " and " + failoverSame("e.issue_key", "key"),
	},
	"POST /api/v1/issues/{key}/comments":        failoverCreate("comments", "body", "issue_key = w.v->>'path.key'", "comment.created", failoverIssueEvent, "body"),
	"POST /api/v1/issues/{key}/asks":            failoverCreate("asks", "question", "issue_key = w.v->>'path.key'", "ask.opened", failoverIssueEvent, "question"),
	"POST /api/v1/issues/{key}/messages":        failoverCreate("messages", "body", "issue_key = w.v->>'path.key'", "message.created", failoverIssueEvent, "body"),
	"POST /api/v1/agents/{session_id}/messages": failoverCreate("messages", "body", "target = 'session:' || (w.v->>'path.session_id') and t.in_reply_to is null", "message.created", "e.payload->>'target' = 'session:' || (w.v->>'path.session_id')", "body"),
	"PATCH " + failoverChangeRoute: {
		Table: "issues", Key: "key, title", Marked: []string{"title"}, Unmarked: failoverUntitledChangeRoute, Names: map[string]string{"key": "key"},
		From: "public.issues t", Named: "t.key = w.v->>'key'", Holds: failoverMarked("t.title"),
		Event: "e.type = 'issue.updated' and e.issue_key = w.v->>'path.key' and e.payload->'changed' ? 'title'", Is: failoverMarked("e.payload->>'title'"),
	},
	// No event or row of an untitled change names its write, so the ids that its answer names decide
	// whether it landed, and one with no answer is counted as one that the database cannot tell.
	"PATCH " + failoverUntitledChangeRoute: {
		Table: "issues", Key: "key, status, priority, parent_key, rank, external links", Asks: "asked", Names: map[string]string{"key": "key", "rank": "rank"},
		Optional: map[string]string{"actor": "actor.id", "status": "status", "priority": "priority", "parent": "parent", "links": "external_links"},
		From:     "public.issues t", Named: "t.key = w.v->>'key'",
		Holds: failoverAsked("t.status", "t.priority::text", "t.parent_key") + " and (not (w.v->>'asked')::jsonb ? 'rank' or t.rank = w.v->>'rank')" +
			" and (not (w.v->>'asked')::jsonb ? 'external_links' or (select count(*) from public.issue_external_links x where x.issue_key = t.key) = jsonb_array_length((w.v->>'links')::jsonb))",
		Event: "e.type in ('issue.updated', 'issue.closed') and " + failoverIssueEvent + " and not e.payload ? 'cause' and not e.payload->'changed' ? 'title'",
		Is:    failoverAsked("e.payload->>'status'", "e.payload->>'priority'", "e.payload->>'parent'"),
		Later: "e.type like 'issue.%' and " + failoverIssueEvent + " and e.payload->'changed' ?| array(select jsonb_array_elements_text((w.v->>'asked')::jsonb))",
		Group: "w.v->>'path.key'",
	},
	mixIssueUploadRoute: failoverUpload("a.issue_key = w.v->>'path.key'", failoverIssueEvent),
	mixProjectUploadRoute: failoverUpload("a.project_key = w.v->>'path.key' and a.issue_key is null and a.session_id is null",
		"e.artifact_id in (select p.id from public.artifacts p where p.project_key = w.v->>'path.key' and p.issue_key is null and p.session_id is null)"),
	"POST /api/v1/issues/{key}/claim": {
		Table: "issues", Key: "key, claimed_by", Optional: map[string]string{"actor": "actor.id"}, Names: map[string]string{"key": "key", "holder": "claim.actor.id", "at": "claim.at"},
		From: "public.issues t", Named: "t.key = w.v->>'key'", Holds: "t.claimed_by->>'id' = w.v->>'holder'",
		Event: "e.type in ('issue.claimed', 'issue.released') and e.issue_key = w.v->>'path.key'",
		Is:    "e.type = 'issue.claimed' and e.payload->'claim'->'actor'->>'id' = w.v->>'holder' and (e.payload->'claim'->>'at')::timestamptz = (w.v->>'at')::timestamptz",
		Group: "w.v->>'path.key'", Since: "at",
	},
	"DELETE /api/v1/issues/{key}/claim": {
		Table: "issues", Key: "key, claimed_by", Optional: map[string]string{"actor": "actor.id"}, Names: map[string]string{"key": "key"},
		From: "public.issues t", Named: "t.key = w.v->>'key'", Holds: "t.claimed_by is null",
		Event: "e.type in ('issue.claimed', 'issue.released') and " + failoverIssueEvent, Is: "e.type = 'issue.released'",
		Group: "w.v->>'path.key'",
	},
	failoverGatesRoute: {
		Table: "design_gate_changes, design_gates", Key: "issue", Request: map[string]string{"gates": "gates"}, Names: map[string]string{"issue": "issue", "gates": "gates"}, Optional: map[string]string{"open": "open"},
		MovedNames: map[string]string{"issue": "key"},
	},
	"PUT /api/v1/issues/{key}/role-holders": {
		Table: "issue_role_holders", Key: "issue_key, role", Request: map[string]string{"holders": "holders"}, Names: map[string]string{"issue": "issue", "recorded": "holders"},
		From: "public.issues t", Named: "t.key = w.v->>'issue'",
		Holds: failoverSameSet("select jsonb_build_object('role', h.role, 'session', h.session) from public.issue_role_holders h where h.issue_key = t.key", "w.v->>'holders'"),
		Event: "e.type = 'issue.role_holders_changed' and e.issue_key = w.v->>'path.key'",
		Is:    "e.payload->'holders' @> (w.v->>'recorded')::jsonb and jsonb_array_length(e.payload->'holders') = jsonb_array_length((w.v->>'recorded')::jsonb)",
	},
	"PUT /api/v2/issues/{key}/role-holder-session-set": {
		Table: "issue_role_session_holders", Key: "issue_key, role, session", Request: map[string]string{"holders": "holders"}, Names: map[string]string{"issue": "issue", "recorded": "holders"},
		From: "public.issues t", Named: "t.key = w.v->>'issue'",
		Holds: failoverSameSet("select jsonb_build_object('role', h.role, 'session', h.session, 'claim', h.claim, 'works_step', h.works_step) from public.issue_role_session_holders h where h.issue_key = t.key",
			"(select jsonb_agg(held - 'recorded_at') from jsonb_array_elements((w.v->>'recorded')::jsonb) as recorded(held))::text"),
		Event: "e.type = 'issue.role_holders_changed' and " + failoverIssueEvent,
		Is:    "(w.v->>'recorded')::jsonb @> (e.payload->'holders')",
	},
	"PUT /api/v1/issues/{key}/attestations/{generation}/{task}/{attester}/{place}": {
		Table: "workflow_nodes", Key: "kind attestation_run, issue, generation, task, attester, place, attempt, entry", Request: map[string]string{"attempt": "attempt", "entry": "entry", "step": "step"},
		Names: map[string]string{"issue": "issue"}, From: "public.workflow_nodes t", Named: failoverAttested, Trace: failoverAttested,
	},
	"POST /api/v1/issues/{key}/handoffs/{phase}": {
		Table: "handoffs", Key: "id", Marked: []string{"body"}, Names: map[string]string{"id": "id"},
		From: "public.handoffs t", Named: "t.id = (w.v->>'id')::uuid",
		Trace: "t.issue_key = w.v->>'path.key' and t.phase = w.v->>'path.phase' and " + failoverMarked("t.body"),
		Event: "e.type = 'handoff.recorded' and e.issue_key = w.v->>'path.key'", Is: "e.payload->>'handoff_id' = w.v->>'id'",
	},
	"PUT /api/v1/issues/{key}/plans/{id}": {
		Table: "workflow_nodes", Key: "kind plan, id", Request: map[string]string{"generation": "generation"}, Names: map[string]string{"id": "id", "tasks": "tasks"},
		Optional: map[string]string{"version": "version"},
		From:     "public.workflow_nodes t", Named: "t.kind = 'plan' and t.id = w.v->>'id'",
		Holds: "t.attributes->>'generation' = w.v->>'generation' and coalesce(t.attributes->>'version', '0') = coalesce(w.v->>'version', '0') and t.attributes->'tasks' @> jsonb_strip_nulls((w.v->>'tasks')::jsonb)",
		Event: "e.type = 'plan.recorded' and e.payload->>'id' = w.v->>'path.id'",
		Is:    "e.payload->>'generation' = w.v->>'generation' and e.payload->>'version' is not distinct from w.v->>'version'",
	},
	"PUT /api/v1/issues/{key}/steps/{id}": {
		Table: "workflow_nodes", Key: "kind step, id", Names: map[string]string{"id": "id"}, Optional: map[string]string{"started_at": "started_at", "ended_at": "ended_at", "result": "result"},
		From: "public.workflow_nodes t", Named: "t.kind = 'step' and t.id = w.v->>'id'",
		Holds: "(not w.v ? 'started_at' or (t.attributes->>'started_at')::timestamptz = (w.v->>'started_at')::timestamptz)" +
			" and (not w.v ? 'ended_at' or (t.attributes->>'ended_at')::timestamptz = (w.v->>'ended_at')::timestamptz)" +
			" and (coalesce(w.v->>'result', '') = '' or t.attributes->>'result' = w.v->>'result')",
		Event: "e.type = 'step.recorded' and e.payload->>'id' = w.v->>'path.id' and e.payload->'changed' ?| array['started_at', 'ended_at', 'result']",
		Is:    "case when w.v ? 'ended_at' then " + failoverStepTime("ended_at") + " else " + failoverStepTime("started_at") + " end",
	},
	"PUT /api/v1/issues/{key}/steps/{id}/commit-set": {
		Table: "workflow_nodes", Key: "kind step, id", Request: map[string]string{"start_commit": "start_commit"}, Optional: map[string]string{"end_commit": "end_commit"}, Names: map[string]string{"id": "id"},
		From: "public.workflow_nodes t", Named: "t.kind = 'step' and t.id = w.v->>'id'",
		Holds: "t.attributes->>'start_commit' = w.v->>'start_commit' and (not w.v ? 'end_commit' or t.attributes->>'end_commit' = w.v->>'end_commit')",
		Event: "e.type = 'step.recorded' and e.payload->>'id' = w.v->>'path.id' and e.payload->'changed' ?| array['start_commit', 'end_commit']",
		Is:    "e.payload->>'start_commit' = w.v->>'start_commit' and e.payload->>'end_commit' is not distinct from w.v->>'end_commit'",
	},
	"PUT /api/v1/issues/{key}/steps/{id}/rating": {
		Table: "workflow_nodes", Key: "kind step, id, rating_reason", Marked: []string{"rating_reason"}, Names: map[string]string{"id": "id"},
		From: "public.workflow_nodes t", Named: "t.kind = 'step' and t.id = w.v->>'id'", Holds: failoverMarked("t.attributes->>'rating_reason'"),
		Event: "e.type = 'step.recorded' and e.payload->>'id' = w.v->>'path.id' and e.payload->'changed' ? 'rating_reason'", Is: failoverMarked("e.payload->>'rating_reason'"),
	},
	"POST /api/v1/issues/{key}/results": {
		Table: "check_results", Key: "id", Marked: []string{"observed"}, Names: map[string]string{"id": "result.id"},
		From: "public.check_results t", Named: "t.id = (w.v->>'id')::uuid",
		Trace: "t.issue_key = w.v->>'path.key' and " + failoverMarked("t.observed"),
		Event: "e.type = 'result.recorded' and e.issue_key = w.v->>'path.key'", Is: "e.payload->>'result_id' = w.v->>'id'",
	},
	"POST /api/v1/issues/{key}/results/dry-run": {Nothing: "a dry run stores nothing"},
	"POST /api/v1/results/{id}/retract": {
		Table: "check_result_retractions", Key: "result_id", Marked: []string{"reason"}, Names: map[string]string{"result_id": "result_id"},
		MovedNames: map[string]string{"result_id": "id"},
		From:       "public.check_result_retractions t", Named: "t.result_id = (w.v->>'result_id')::uuid", Holds: failoverMarked("t.reason"),
		Trace: "t.result_id = " + failoverPathID + " and " + failoverMarked("t.reason"),
		Event: "e.type = 'result.retracted' and e.payload->>'result_id' = w.v->>'path.id'", Is: failoverMarked("e.payload->>'reason'"),
	},
	"PATCH /api/v1/comments/{id}": {
		Table: "comments", Key: "id, body", Marked: []string{"body"}, Names: map[string]string{"id": "id"},
		From: "public.comments t", Named: "t.id = (w.v->>'id')::uuid", Holds: failoverMarked("t.body"),
		Event: "e.type = 'comment.edited' and e.payload->>'id' = w.v->>'path.id'", Is: failoverMarked("e.payload->>'body'"),
	},
	"POST /api/v1/asks/{id}/answer": {
		Table: "asks", Key: "id, answer", Marked: []string{"text"}, Names: map[string]string{"id": "id"},
		From: "public.asks t", Named: "t.id = (w.v->>'id')::uuid", Holds: failoverMarked("t.answer->>'text'"),
		Event: "e.type = 'ask.answered' and e.payload->>'id' = w.v->>'path.id'", Is: failoverMarked("e.payload->'answer'->>'text'"),
	},
	"PATCH /api/v1/asks/{id}": {
		Table: "asks", Key: "id, question", Marked: []string{"question"}, Names: map[string]string{"id": "id"},
		From: "public.asks t", Named: "t.id = (w.v->>'id')::uuid", Holds: failoverMarked("t.question"),
		Event: "e.type = 'ask.edited' and e.payload->>'id' = w.v->>'path.id'", Is: failoverMarked("e.payload->>'question'"),
	},
	"POST /api/v1/asks/{id}/resolve": {
		Table: "asks", Key: "id, resolution", Marked: []string{"reason"}, Names: map[string]string{"id": "id"},
		From: "public.asks t", Named: "t.id = (w.v->>'id')::uuid", Holds: failoverMarked("t.resolution->>'reason'"),
		Event: "e.type = 'ask.resolved' and e.payload->>'id' = w.v->>'path.id'", Is: failoverMarked("e.payload->'resolution'->>'reason'"),
	},
	"POST /api/v1/artifacts/{id}/approval-requests": {
		Table: "asks", Key: "id, question", Marked: []string{"summary"}, Names: map[string]string{"id": "ask.id"},
		From: "public.asks t", Named: "t.id = (w.v->>'id')::uuid", Holds: failoverMarked("t.question"),
		Trace: "t.kind = 'approval' and " + failoverMarked("t.question"),
		Event: "e.type in ('ask.opened', 'ask.edited') and e.payload->'approval'->>'artifact_id' = w.v->>'path.id' and " + failoverSame("e.payload->>'id'", "id"),
		Is: failoverMarked("e.payload->>'question'") + " and not exists (select 1 from pg_temp.failover_events v" +
			" where v.type = 'artifact.version' and v.payload->>'artifact_id' = w.v->>'path.id' and v.created_at = e.created_at)",
	},
	failoverEditRoute: {
		Table: "artifact_versions", Key: "artifact_id, number, created_at", Optional: map[string]string{"actor": "actor.id"},
		Names: map[string]string{"changed": "changed", "number": "version.number", "created_at": "version.created_at"},
		From:  "public.artifact_versions t", Named: "t.artifact_id = " + failoverPathID + " and t.number = (w.v->>'number')::int and t.created_at = (w.v->>'created_at')::timestamptz",
		Event: "e.type = 'artifact.version' and e.payload->>'artifact_id' = w.v->>'path.id' and coalesce(e.payload->'version'->>'summary', '') not in" +
			" (select u.marker from pg_temp.failover_writes u where u.name in ('" + mixIssueUploadRoute + "', '" + mixProjectUploadRoute + "') and u.marker is not null)",
		Is:     "e.payload->'version'->>'number' = w.v->>'number' and (e.payload->'version'->>'created_at')::timestamptz = (w.v->>'created_at')::timestamptz",
		Group:  "w.v->>'path.id'",
		Repeat: "e.payload->'version'->'authors' @> jsonb_build_array(jsonb_build_object('kind', e.actor->'kind', 'id', e.actor->'id'))",
		Aside: "e.payload->'version'->'authors' = '[]' and e.payload->'version'->'named' = 'false' and exists (select 1 from public.artifact_versions v where v.artifact_id = " + failoverPathID +
			" and v.number = (e.payload->'version'->>'number')::int and v.created_at = (e.payload->'version'->>'created_at')::timestamptz and v.authors = '[]' and not v.named)",
		Unstored: func(named map[string]string) string {
			if named["changed"] == "false" {
				return "the edit changed no text"
			}
			return ""
		},
	},
	failoverPlanReviewRoute: {
		Table: "artifact_reviews", Key: "id", Optional: map[string]string{"actor": "actor.id"}, Names: map[string]string{"id": "id", "created_at": "created_at"},
		From: "public.artifact_reviews t", Named: "t.id = (w.v->>'id')::uuid and t.artifact_id = " + failoverPathID,
		Event: "e.type = 'artifact.approved' and e.payload->>'kind' = 'plan_review' and e.payload->>'carries_version' is null and e.payload->>'artifact_id' = w.v->>'path.id'",
		Is:    "e.created_at = (w.v->>'created_at')::timestamptz",
		Group: "w.v->>'path.id'",
	},
	"POST /api/v1/deploys": {
		Table: "deploys", Key: "id", Request: map[string]string{"repo": "repo", "program": "program", "commit": "commit"}, Names: map[string]string{"id": "deploy.id"}, MovedNames: map[string]string{"id": "id"},
		From: "public.deploys t", Named: "t.id = (w.v->>'id')::bigint and " + failoverDeploy, Trace: failoverDeploy,
	},
	"POST /api/v1/projects/{key}/delivery-rank": {Nothing: "a delivery rank is a read"},
	"POST /api/v2/rum/forward":                  {Nothing: "a batch of browser measurements is not stored"},
	"POST /api/v1/markdown/round-trip":          {Nothing: "a Markdown round trip stores nothing"},
	"POST /api/v1/markdown/file-round-trip":     {Nothing: "a Markdown round trip stores nothing"},
	failoverDocumentReadRoute: {
		Personal: true, Table: "user_document_reads", Key: "login, artifact_id, read_at", Names: map[string]string{"artifact_id": "artifact_id", "read_at": "read_at"},
		MovedNames: map[string]string{"artifact_id": "id", "read_at": "read_at"},
		From:       "public.user_document_reads t", Named: "t.artifact_id = " + failoverPathID + " and " + failoverPerson("t.login"),
		Mark: "t.read_at", Slot: []string{"path.id"},
	},
	"PUT /api/v1/me/issues/{key}/state": {
		Personal: true, Table: "user_issue_state", Key: "login, issue_key", Request: map[string]string{"last_read_seq": "last_read_seq"},
		From: "public.user_issue_state t", Named: "t.issue_key = w.v->>'path.key' and " + failoverPerson("t.login"), Holds: "t.last_read_seq = (w.v->>'last_read_seq')::int",
		Event: "e.type = 'user_state.updated' and e.payload->'state'->>'last_read_seq' = w.v->>'last_read_seq' and " + failoverPerson("e.payload->>'login'") +
			" and e.project_key = " + failoverProject,
		Is: "true", Weak: true, Group: "w.person || ' ' || " + failoverProject,
	},
	failoverThreadReadRoute: {
		Personal: true, Table: "user_threads", Key: "login, thread_id, read_through", Request: map[string]string{"read_through": "read_through"},
		From: "public.user_threads t", Named: "t.thread_id = " + failoverPathID + " and " + failoverPerson("t.login"),
		Mark: "t.read_through", Slot: []string{"path.id"},
	},
	"POST /api/v1/me/inbox/dismiss": {
		Personal: true, Table: "user_threads", Key: "login, thread_id, dismissed_at", Request: map[string]string{"row": "threads.0", "seen": "seen_replies.*.version"},
		Names: map[string]string{"dismissed": "dismissed"}, MovedNames: map[string]string{"dismissed": "updated"},
		From: "public.user_threads t", Named: "t.thread_id = " + failoverDismissed + " and " + failoverPerson("t.login"),
		Holds: "t.dismissed_at is not null or t.version > (w.v->>'seen')::bigint",
		Event: "e.type = 'user_thread_state.updated' and not e.payload ? 'thread_id' and " + failoverPerson("e.payload->>'login'"),
		Is:    "exists (select 1 from public.user_threads u where u.thread_id = " + failoverDismissed + " and " + failoverPerson("u.login") + " and u.project_key = e.project_key)",
		Weak:  true, Group: "w.person",
		Unstored: func(named map[string]string) string {
			if named["dismissed"] == "0" {
				return "the dismissal found no thread to dismiss"
			}
			return ""
		},
	},
}

const (
	failoverDeploy  = "t.repo = lower(w.v->>'repo') and t.program = w.v->>'program' and t.commit_sha = w.v->>'commit'"
	failoverProject = "regexp_replace(w.v->>'path.key', '-[0-9]+$', '')"

	// Each attestation of a run has an attempt of its own, so its key names one write.
	failoverAttested = "t.kind = 'attestation_run' and t.attributes->>'issue' = w.v->>'path.key' and t.attributes->>'generation' = w.v->>'path.generation'" +
		" and t.attributes->>'task' = w.v->>'path.task' and t.attributes->>'attester' = w.v->>'path.attester' and t.attributes->>'place' = w.v->>'path.place'" +
		" and t.attributes->>'attempt' = w.v->>'attempt' and t.attributes->>'entry' = w.v->>'entry' and t.attributes->>'run' = w.v->>'step'"
)

func failoverStepTime(name string) string {
	return "e.payload->'changed' ? '" + name + "' and (e.payload->>'" + name + "')::timestamptz = (w.v->>'" + name + "')::timestamptz"
}

func failoverSameSet(rows, want string) string {
	held := "coalesce((select jsonb_agg(held) from (" + rows + ") as rows(held)), '[]')"
	return held + " @> (" + want + ")::jsonb and (" + want + ")::jsonb @> " + held
}

func failoverRuleOf(method, path string) (route string, holes map[string]string, rule *failoverRule) {
	for _, name := range slices.Sorted(maps.Keys(failoverRules)) {
		ruled, pattern, _ := strings.Cut(name, " ")
		if ruled != method || strings.Contains(pattern, " ") {
			continue
		}
		if holes, ok := routeValues(pattern, path); ok {
			return pattern, holes, failoverRules[name]
		}
	}
	return "", nil, nil
}

func routeValues(pattern, path string) (map[string]string, bool) {
	want, got := strings.Split(pattern, "/"), strings.Split(path, "/")
	if len(want) != len(got) {
		return nil, false
	}
	values := map[string]string{}
	for i, segment := range want {
		if hole, ok := strings.CutPrefix(segment, "{"); ok {
			values["path."+strings.TrimSuffix(hole, "}")] = got[i]
		} else if segment != got[i] {
			return nil, false
		}
	}
	return values, true
}
