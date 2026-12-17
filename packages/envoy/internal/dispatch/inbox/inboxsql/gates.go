package inboxsql

import (
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
// artifacts table is aliased `a`: the issue read, the coverage read and the check resolver all join
// it that way.
var AliasedVerificationRole = DocumentRolePredicate("a", model.ArtifactRoleVerification)

// gateRoot uses the same project prefix as legionProjectOf. A parent in another project
// does not put the issue under that project's gate or remove it from its own.
const gateRoot = `(i.parent_key is null or split_part(i.parent_key, '-', 1) <> i.project_key)`

// gateStoredSteps is the project's stored list without the retired `decisions` step, as every
// read of a stored list reads it (gatedStepsWithout): a list of that step alone is [spec].
// kept for one release: check-narrowings
const gateStoredSteps = `case when p.gated_steps = array['` + RetiredDecisionsStep + `']::text[] then array['` + model.GatedStepSpec + `']::text[] ` +
	`else array_remove(p.gated_steps, '` + RetiredDecisionsStep + `') end`

// IssueGateSteps is that list for a root and no steps for a child.
const IssueGateSteps = `case when ` + gateRoot + ` then ` + gateStoredSteps + ` else '{}'::text[] end`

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
		where artifact_id = d.id
		order by ` + docs.ReviewOrder + `
		limit 1
	) latest
	where d.kind = 'doc'
`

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

// openApprovalAsksHead is the select list, the from and the head of the lateral join that both
// statements of the open approval requests share, so the two scan alike
// (scanOpenApprovalRequests). Each statement goes on with the documents it joins.
const openApprovalAsksHead = `
		select a.id::text, a.author, document ->> 'artifact_id', a.approval -> 'documents', ` + WaitingOnExpression + `
		from asks a` + LastReplyJoin + `
		cross join lateral jsonb_array_elements(`

// OpenApprovalAsksFor reads the open approval requests naming any document in ids, with the
// turn WaitingOnExpression gives each; scanOpenApprovalRequests reads its rows. One row per
// document of each open request naming one of these documents, so a request that covers a spec
// and its Verification document is found by either and reported on both. A request is open as the
// Inbox picks an ask (AskOpenOf): the row's state keeps the read on the indexes of open asks, and
// the node's decides.
func OpenApprovalAsksFor(ids string) string {
	return openApprovalAsksHead + `a.approval -> 'documents') document
		where a.kind = 'approval' and ` + AskOpenOf("a") + `
		  and ` + docs.ApprovalDocumentsJSONPath + ` ?| ` + ids + `
		  and document ->> 'artifact_id' = any(` + ids + `)
	`
}

// OpenApprovalAsksAtCutFor is OpenApprovalAsksFor for a read at a cut, where the asks
// shadow gives the approval of each request as its newest event at the cut wrote it. A request
// whose newest event at the cut is older than the documents of approval requests (event 186,599)
// holds no documents there: migration 20261102110100 filled them in the row with no event. Such a
// request named one document, its approval.artifact_id, and the statement finds the request by
// that document, with null documents (scanOpenApprovalRequests). The shadow is a relation of its
// own, which the index asks_open_approval_documents does not serve, so the statement does not test
// the path of the documents.
func OpenApprovalAsksAtCutFor(ids string) string {
	return openApprovalAsksHead + `coalesce(a.approval -> 'documents',
			jsonb_build_array(jsonb_build_object('artifact_id', a.approval -> 'artifact_id')))) document
		where a.kind = 'approval' and a.state = 'open'
		  and document ->> 'artifact_id' = any(` + ids + `)
	`
}
