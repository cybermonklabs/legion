package refs

const RetiredDecisionsSlug = "decisions-md"

// kept for one release: decisions-documents-fn
const DecisionsDocumentShape = `(a.role = 'decisions' or (a.role is null and a.slug = '` + RetiredDecisionsSlug + `'))`

// kept for one release: decisions-documents-fn
const RetiredOwedAgain = `(
	` + retiredVersionAboveMark + `
	or exists (select 1 from doc_updates u where u.artifact_id = r.artifact_id and u.version > r.updates_through and u.content_changed)
	or exists (select 1 from doc_checkpoints c where c.artifact_id = r.artifact_id and c.ceiling > r.updates_through)
)`

// kept for one release: decisions-documents-fn
const retiredVersionAboveMark = `(select v.number from artifact_versions v where v.artifact_id = r.artifact_id order by v.number desc limit 1) > r.versions_through`

// kept for one release: decisions-documents-fn
func DecisionsDocumentOf(issue string, atCut bool) string {
	documents, owedAgain := RoleDocumentCandidates(issue, "decisions", RetiredDecisionsSlug), RetiredOwedAgain
	if atCut {
		documents, owedAgain = `artifacts`, `(`+retiredVersionAboveMark+`)`
	}
	return `from ` + documents + ` a
		where a.issue_key = ` + issue + ` and a.kind = 'doc'
		  and ` + DecisionsDocumentShape + `
		  and not exists (
			select 1 from artifact_retirements r where r.artifact_id = a.id
			  and ` + owedAgain + ` is not true
		  )
		order by a.created_at, a.id limit 1`
}
