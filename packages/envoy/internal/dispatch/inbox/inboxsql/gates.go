package inboxsql

import (
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RetiredDecisionsStep names the stored gate step that reads treat as spec.
//
// kept for one release: steps-write-admits
// kept for one release: check-narrowings
const RetiredDecisionsStep = "decisions"

const documentRoleBeforeRole = `role = '`
const documentRoleBeforeNull = `' or (`
const documentRoleBeforeTable = `role is null and not exists (select 1 from artifact_retirements r where r.artifact_id = `
const documentRoleBeforeIssue = `.id) and `
const documentRoleBeforeSlug = `issue_key is not null and `
const documentRoleBeforeName = `slug = '`
const documentRoleEnd = `'))`

// DocumentRolePredicate holds an artifact to a role, accepting its legacy slug only when not retired.
// alias is the artifact's table alias, or empty for artifacts.
func DocumentRolePredicate(alias, role string) string {
	table := "artifacts"
	if alias != "" {
		table = alias
		alias += "."
	}
	return `(` + alias + documentRoleBeforeRole + role + documentRoleBeforeNull + alias + documentRoleBeforeTable +
		table + documentRoleBeforeIssue + alias + documentRoleBeforeSlug + alias + documentRoleBeforeName +
		model.RoleDocumentSlugs[role] + documentRoleEnd
}

// AliasedVerificationRole is DocumentRolePredicate for the Verification artifact aliased a.
const AliasedVerificationRole = `(a.` + documentRoleBeforeRole + model.ArtifactRoleVerification + documentRoleBeforeNull +
	`a.` + documentRoleBeforeTable + `a` + documentRoleBeforeIssue + `a.` + documentRoleBeforeSlug +
	`a.` + documentRoleBeforeName + model.VerificationDocumentSlug + documentRoleEnd

// IssueGateRoot excludes a parent in another project from the issue's own project's gate.
const IssueGateRoot = `(i.parent_key is null or split_part(i.parent_key, '-', 1) <> i.project_key)`

// kept for one release: check-narrowings
const gateStoredSteps = `case when p.gated_steps = array['` + RetiredDecisionsStep + `']::text[] then array['` + model.GatedStepSpec + `']::text[] ` +
	`else array_remove(p.gated_steps, '` + RetiredDecisionsStep + `') end`

// IssueGateSteps selects the project gate steps for a root, and no steps for a child.
const IssueGateSteps = `case when ` + IssueGateRoot + ` then ` + gateStoredSteps + ` else '{}'::text[] end`

// GateArtifactsTerms resolves the artifacts selected by the stored gate steps for issue keys in $1.
const GateArtifactsTerms = `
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

// GateReviews reads the latest authorized review of each gate document.
const GateReviews = GateArtifactsTerms + `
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

// GateOpenAsks reads each gate document's open approval request.
const GateOpenAsks = GateArtifactsTerms + openApprovalAsksBeforeIDs + gateDocumentTextIDs + openApprovalAsksAfterIDs

// GateOpenAsksAtCut reads each gate document's open approval request through historical ask shadows.
const GateOpenAsksAtCut = GateArtifactsTerms + openApprovalAsksAtCutBeforeIDs + gateDocumentTextIDs +
	openApprovalAsksAtCutBetweenIDs + gateDocumentTextIDs + openApprovalAsksAtCutAfterIDs

// GateVersions reads each gate document's latest version and retirement status.
const GateVersions = GateArtifactsTerms + `
	select i.key, i.steps, d.id::text, coalesce(d.is_primary, false), coalesce(d.is_verification, false),
	       case when d.kind = 'doc' then greatest(0,
	           (select max(v.number) from artifact_versions v where v.artifact_id = d.id)) end,
	       exists (select 1 from artifact_retirements r where r.artifact_id = d.id)
	from gate_issues i left join gate_artifacts d on d.key = i.key
`

const openApprovalAsksSelect = `
		select a.id::text, a.author, document ->> 'artifact_id', a.approval -> 'documents', ` + WaitingOnExpression
const openApprovalAsksBeforeIDs = openApprovalAsksSelect + `
		from (
			select a.*, named.document
			from asks a
			cross join lateral jsonb_array_elements(a.approval -> 'documents') named(document)
			where a.kind = 'approval' and a.state = '` + asks.StateOpen + `'
			  and named.document ->> 'artifact_id' = any(`
const openApprovalAsksAfterIDs = `)
			offset 0
		) a` + LastReplyJoin + `
		where ` + AliasedAskOpen + `
	`

// OpenApprovalAsksFor reads open requests naming any document in the SQL text-array expression ids.
// The fenced candidate read keeps node and newest-reply probes off unrelated requests.
func OpenApprovalAsksFor(ids string) string {
	return openApprovalAsksBeforeIDs + ids + openApprovalAsksAfterIDs
}

const openApprovalAsksAtCutBeforeIDs = openApprovalAsksSelect + `
		from (select distinct candidate_id from (` + asof.ApprovalAsksNamingDocumentsPrefix
const openApprovalAsksAtCutBetweenIDs = `) matching) candidate
		cross join lateral (
			select a.* from asks a where a.id = ` + store.CanonicalUUIDPrefix + `candidate.candidate_id` +
	store.CanonicalUUIDMiddle + `candidate.candidate_id` + store.CanonicalUUIDSuffix + ` and a.kind = 'approval' offset 0
		) a` + LastReplyJoin + `
		cross join lateral jsonb_array_elements(coalesce(a.approval -> 'documents',
			jsonb_build_array(jsonb_build_object('artifact_id', a.approval -> 'artifact_id')))) document
		where a.state = 'open'
		  and document ->> 'artifact_id' = any(`
const openApprovalAsksAtCutAfterIDs = `)
	`

// OpenApprovalAsksAtCutFor uses historical event candidates, then lets the ask shadow decide membership.
// Requests without documents use their legacy artifact_id instead.
func OpenApprovalAsksAtCutFor(ids string) string {
	return openApprovalAsksAtCutBeforeIDs + ids + openApprovalAsksAtCutBetweenIDs + ids + openApprovalAsksAtCutAfterIDs
}
