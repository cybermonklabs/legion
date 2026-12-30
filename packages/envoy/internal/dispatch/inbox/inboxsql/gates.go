package inboxsql

import (
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RetiredDecisionsStep is the design-gate step the release before gated, a root issue's
// decisions document. This build stores it nowhere. The writes that admit and drop it and the
// reads that take a stored list of it alone as [spec] (gatedStepsWithout, supersededApprovalGates)
// name it, so it goes with the last of those.
//
// kept for one release: steps-write-admits
// kept for one release: check-narrowings
const RetiredDecisionsStep = "decisions"

// DocumentRolePredicate holds the artifacts row of the table aliased `alias` to the issue's
// document of one role: the role itself, or, for an issue's row a rolling deploy left with no
// role, the slug a document of that name carries, unless the document is retired, whose slug
// plays no role (documentPlays). A project document never plays a role, whatever its slug.
// `alias` is empty where the query names no alias.
func DocumentRolePredicate(alias, role string) string {
	table := "artifacts"
	if alias != "" {
		table = alias
		alias += "."
	}
	return `(` + alias + `role = '` + role + `' or (` + alias + `role is null and not exists (select 1 from artifact_retirements r where r.artifact_id = ` + table + `.id) and ` +
		alias + `issue_key is not null and ` + alias + `slug = '` + model.RoleDocumentSlugs[role] + `'))`
}

// AliasedVerificationRole is the same predicate for the Verification document of a query whose
// artifacts table is aliased `a`: the gate reads and the check resolver join it that way.
var AliasedVerificationRole = DocumentRolePredicate("a", model.ArtifactRoleVerification)

// IssueGateRoot uses the project prefix of the issue row aliased i. A parent in another
// project does not remove the issue from its own project's gate.
const IssueGateRoot = `(i.parent_key is null or split_part(i.parent_key, '-', 1) <> i.project_key)`

// VerificationApprovalApplies uses issue i and its project p.
const VerificationApprovalApplies = "(not " + IssueGateRoot + " or cardinality(p.gated_steps) > 0)"

var VerificationApprovalSQL = docs.StandingDesignVersionSQL("(case when " + VerificationApprovalApplies + " then a.id end)")

// VerificationInputVersion selects the same document input as the merge
// checks, in queries with artifact a and a lateral VerificationApprovalSQL.
const VerificationInputVersion = `coalesce(approved.version,
	(select max(number) from artifact_versions where artifact_id = a.id), 0)`

// gateStoredSteps is the project's stored list without the retired `decisions` step, as every
// read of a stored list reads it (gatedStepsWithout): a list of that step alone is [spec].
// kept for one release: check-narrowings
const gateStoredSteps = `case when p.gated_steps = array['` + RetiredDecisionsStep + `']::text[] then array['` + model.GatedStepSpec + `']::text[] ` +
	`else array_remove(p.gated_steps, '` + RetiredDecisionsStep + `') end`

// IssueGateSteps is that list for a root and no steps for a child.
const IssueGateSteps = `case when ` + IssueGateRoot + ` then ` + gateStoredSteps + ` else '{}'::text[] end`

// GateArtifactsTerms resolves only the artifacts selected by the stored steps, using the
// issue read's role predicates. All three statements in the batch take the same issue keys:
// pgx needs their arguments before it reads any result. All three read artifact_retirements
// through the shared role predicate (AliasedVerificationRole, DocumentRolePredicate); the last
// statement (GateVersions) adds the version probe, and the retired value it returns
// beside the latest version number.
var GateArtifactsTerms = `
	with gate_issues as (
		select i.key, ` + IssueGateSteps + ` as steps
		from issues i join projects p on p.key = i.project_key where i.key = any($1::text[])
	), gate_artifacts as (
		select i.key, a.id, a.kind, a.is_primary, ` + AliasedVerificationRole + ` as is_verification
		from gate_issues i join artifacts a on a.issue_key = i.key
		where (a.is_primary and (cardinality(i.steps) = 0 or '` + model.GatedStepSpec + `' = any(i.steps)))
		   or (` + AliasedVerificationRole + ` and '` + model.GatedStepCriteria + `' = any(i.steps))
	)
`

const gateDocumentTextIDs = `array(select id::text from gate_artifacts where kind = 'doc')`

// GateReviews reads the latest review of each gate document. The lateral stops at the first entry
// in each document's range of the ReviewOrder index.
var GateReviews = GateArtifactsTerms + `
	select latest.*
	from gate_artifacts d
	cross join lateral (
		select ` + docs.ReviewColumns + `
		from artifact_reviews
		where artifact_id = d.id and ` + docs.CurrentReviewAuthoritySQL + `
		order by ` + docs.ReviewOrder + `
		limit 1
	) latest
	where d.kind = 'doc'
`

// GateBindings reads the snapshot each gate document's latest review binds (ApprovalBindingsOf).
var GateBindings = ApprovalBindingsOf(GateReviews)

// ApprovalBindingsOf reads, of each latest review that reviews answers (in docs.ReviewColumns),
// the stored snapshot of its issue's spec query that it binds: the review's id, its document, the
// snapshot's revision and digest, and the digest of the issue's spec query head now. A review of
// any document but its issue's spec binds none. The heads keep no history, so no read at a cut
// takes it.
func ApprovalBindingsOf(reviews string) string {
	return `
	with latest as (` + reviews + `)
	select latest.id, latest.artifact_id, latest.query_revision, s.digest, h.digest
	from latest
	join artifacts a on a.id = latest.artifact_id::uuid and a.is_primary
	join spec_query_heads h on h.issue_key = a.issue_key
	join spec_query_snapshots s on s.issue_key = h.issue_key and s.revision = latest.query_revision
	where latest.query_revision is not null`
}

// GateOpenAsks and GateOpenAsksAtCut read the open approval request of each gate document, at the
// present and at a cut.
var GateOpenAsks = GateArtifactsTerms + OpenApprovalAsksFor(gateDocumentTextIDs)
var GateOpenAsksAtCut = GateArtifactsTerms + OpenApprovalAsksAtCutFor(gateDocumentTextIDs)

// GateVersions reads each selected document's latest version number and whether it is
// retired, the two facts applyApprovals takes beside the reviews and requests. The retirement is
// read as docs.ArtifactColumns reads it for an artifact read (model.Artifact.Retired).
var GateVersions = GateArtifactsTerms + `
	select i.key, i.steps, d.id::text, coalesce(d.is_primary, false), coalesce(d.is_verification, false),
	       case when d.kind = 'doc' then greatest(0,
	           (select max(v.number) from artifact_versions v where v.artifact_id = d.id)) end,
	       exists (select 1 from artifact_retirements r where r.artifact_id = d.id)
	from gate_issues i left join gate_artifacts d on d.key = i.key
`

// openApprovalAsksSelect is the select list shared by the present and historical request reads,
// in scanOpenApprovalRequests order.
const openApprovalAsksSelect = `
		select a.id::text, a.author, document ->> 'artifact_id', a.approval -> 'documents', ` + WaitingOnExpression

// OpenApprovalAsksFor reads the open approval requests naming any document in ids, an SQL array of
// document ids, with the turn WaitingOnExpression gives each; scanOpenApprovalRequests reads its
// rows. One row per document of each open request naming one of these documents, so a request
// that covers a spec and its Verification document is found by either and reported on both. A
// request is open as the Inbox picks an ask (AskOpenOf): the row's state keeps the read on the
// indexes of open asks, and the node's decides.
//
// It picks the pairs first: each open approval request and each document it names in ids, read
// from the request's row alone in a derived table that offset 0 fences, so the node's read of the
// open state (AskOpenOf) and the newest reply (LastReplyJoin) run for the matches only, never for
// every open request. The row's kind and state keep the pick on the indexes of open approval
// requests; the table answers the request's whole row (a.*) and the document under the names
// openApprovalAsksSelect, WaitingOnExpression, LastReplyJoin and AskOpenOf read. A document is
// compared with = any(ids), not looked up with ?| in the GIN index of the documents' ids: a generic
// plan, which cannot see the array's length, reads that index and probes it once for every id.
// With = any, a target id named twice repeats no row, where a join on the ids' unnest would.
// PostgreSQL hashes a constant array; against a parameter it searches the array once for each
// document the open requests name.
func OpenApprovalAsksFor(ids string) string {
	return openApprovalAsksSelect + `
		from (
			select a.*, named.document
			from asks a
			cross join lateral jsonb_array_elements(a.approval -> 'documents') named(document)
			where a.kind = 'approval' and a.state = '` + asks.StateOpen + `'
			  and named.document ->> 'artifact_id' = any(` + ids + `)
			offset 0
		) a` + LastReplyJoin + `
		where ` + AskOpenOf("a") + `
	`
}

// OpenApprovalAsksAtCutFor is OpenApprovalAsksFor for a read at a cut, where the asks
// shadow gives the approval of each request as its newest event at the cut wrote it. A request
// whose newest event at the cut is older than the documents of approval requests (event 186,599)
// holds no documents there: migration 20261102110100 filled them in the row with no event. Such a
// request named one document, its approval.artifact_id, and the statement finds the request by
// that document, with null documents (scanOpenApprovalRequests). Candidate ids come from matching
// historical events before the asks shadow reconstructs their state. The fenced lateral keeps that
// reconstruction per candidate, as issueCandidateChildren does for issues. The shadow's state and
// membership still decide the answer.
func OpenApprovalAsksAtCutFor(ids string) string {
	return openApprovalAsksSelect + `
		from (select distinct candidate_id from (` + asof.ApprovalAsksNamingDocuments(ids) + `) matching) candidate
		cross join lateral (
			select a.* from asks a where a.id = ` + store.CanonicalUUID("candidate.candidate_id") + ` and a.kind = 'approval' offset 0
		) a` + LastReplyJoin + `
		cross join lateral jsonb_array_elements(coalesce(a.approval -> 'documents',
			jsonb_build_array(jsonb_build_object('artifact_id', a.approval -> 'artifact_id')))) document
		where a.state = 'open'
		  and document ->> 'artifact_id' = any(` + ids + `)
	`
}
