package inboxsql

import (
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// kept for one release: steps-write-admits
// kept for one release: check-narrowings
const RetiredDecisionsStep = "decisions"

func DocumentRolePredicate(alias, role string) string {
	table := "artifacts"
	if alias != "" {
		table = alias
		alias += "."
	}
	return `(` + alias + `role = '` + role + `' or (` + alias + `role is null and not exists (select 1 from artifact_retirements r where r.artifact_id = ` + table + `.id) and ` +
		alias + `issue_key is not null and ` + alias + `slug = '` + model.RoleDocumentSlugs[role] + `'))`
}

var AliasedVerificationRole = DocumentRolePredicate("a", model.ArtifactRoleVerification)

// IssueGateRoot uses the project prefix of the issue row aliased i. A parent in another
// project does not remove the issue from its own project's gate.
const IssueGateRoot = `(i.parent_key is null or split_part(i.parent_key, '-', 1) <> i.project_key)`

// kept for one release: check-narrowings
const gateStoredSteps = `case when p.gated_steps = array['` + RetiredDecisionsStep + `']::text[] then array['` + model.GatedStepSpec + `']::text[] ` +
	`else array_remove(p.gated_steps, '` + RetiredDecisionsStep + `') end`

const IssueGateSteps = `case when ` + IssueGateRoot + ` then ` + gateStoredSteps + ` else '{}'::text[] end`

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

var GateOpenAsks = GateArtifactsTerms + OpenApprovalAsksFor(gateDocumentTextIDs)
var GateOpenAsksAtCut = GateArtifactsTerms + OpenApprovalAsksAtCutFor(gateDocumentTextIDs)

var GateVersions = GateArtifactsTerms + `
	select i.key, i.steps, d.id::text, coalesce(d.is_primary, false), coalesce(d.is_verification, false),
	       case when d.kind = 'doc' then greatest(0,
	           (select max(v.number) from artifact_versions v where v.artifact_id = d.id)) end,
	       exists (select 1 from artifact_retirements r where r.artifact_id = d.id)
	from gate_issues i left join gate_artifacts d on d.key = i.key
`

const openApprovalAsksSelect = `
		select a.id::text, a.author, document ->> 'artifact_id', a.approval -> 'documents', ` + WaitingOnExpression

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
