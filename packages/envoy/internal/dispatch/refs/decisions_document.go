package refs

// RetiredDecisionsSlug is the slug of an issue's decisions document, which the decisions step
// retires: the address `dispatch://KEY/artifact/<this slug>` of a
// retired one resolves to the issue KEY, as every retired document's address does
// (loadArtifactNodes). It is the one place the server spells that slug: api refuses a new
// document that would take it.
const RetiredDecisionsSlug = "decisions-md"

// RetiredOwedAgain is whether a retired decisions document is owed again, a condition over its
// artifact_retirements row aliased `r`: a version numbered above the retirement's version mark, a
// content-changing update above its update mark, or a prune checkpoint above that mark. The
// retirement probe (docs' retiredDecisionsOwed) reads it as `where RetiredOwedAgain`, and the
// present form of DecisionsDocumentOf as `RetiredOwedAgain is not true`. decisions_documents()
// (migration 20261117093337) spells the same three terms, since a migration's SQL cannot splice a
// Go constant: a change to one is a change to both.
//
// The version term reads the newest version alone, one probe of (artifact_id, number), and
// compares its number with the version mark (versions_through). The retirement reads that mark
// after its own transaction's versions (docs' insertArtifactRetirement), and its transaction holds
// the document owner's lock until it commits, the lock every writer of a version takes before it
// numbers one: so a version written after the retirement numbers above the mark whenever its
// transaction began. A version's created_at, its transaction's start, cannot tell: a writer of the
// release before begins its transaction before it takes the lock (its NamedVersion), so its
// version can number after the retirement and date before it.
//
// The update term is a stored update above the retirement's update mark (updates_through) that
// changed the document's content.
//
// The checkpoint term is a prune checkpoint whose ceiling is above the update mark, which can
// outlive the update rows it pruned.
// kept for one release: decisions-documents-fn
const RetiredOwedAgain = `(` + retiredVersionAboveMark + `
	or ` + retiredUpdateAboveMark + `
	or ` + retiredCheckpointAboveMark + `)`

// retiredVersionAboveMark, retiredUpdateAboveMark and retiredCheckpointAboveMark are the three
// terms of RetiredOwedAgain, whose comment says what each reads.
// kept for one release: decisions-documents-fn
const (
	retiredVersionAboveMark    = `(select v.number from artifact_versions v where v.artifact_id = r.artifact_id order by v.number desc limit 1) > r.versions_through`
	retiredUpdateAboveMark     = `exists (select 1 from doc_updates u where u.artifact_id = r.artifact_id and u.version > r.updates_through and u.content_changed)`
	retiredCheckpointAboveMark = `exists (select 1 from doc_checkpoints c where c.artifact_id = r.artifact_id and c.ceiling > r.updates_through)`
)

// retiredVersionOwedAtTheCut is the version term at a past cut. It compares by the version mark
// (retiredVersionAboveMark) where the shadow of artifact_retirements answers one, which it does
// where the latest retirement is at or before the cut, and by times only where the shadow answers
// null: the version mark of a retirement that a later retirement replaced is not recorded, as its
// update mark is not (asof's artifactRetirementsShadow), so there the newest version at the cut
// is owed where it was written after the latest retirement at the cut.
// kept for one release: decisions-documents-fn
const retiredVersionOwedAtTheCut = `coalesce(` + retiredVersionAboveMark + `,
				(select v.created_at from artifact_versions v where v.artifact_id = r.artifact_id order by v.number desc limit 1) > r.last_retired_at)`

// DecisionsDocumentOf is the FROM and WHERE of a read of the issue's decisions document while it
// stands, issue the SQL that names the issue's key (a parameter, or a column of an outer query),
// with the document's artifacts row aliased `a`: of the documents decisions_documents() answers
// for the issue, the oldest, by created_at and then id. The present lookup spells the function's
// rule (migration 20261117093337) over bare table names, through RetiredOwedAgain.
// At a past cut (atCut), the store binds artifacts, retirements and versions to their shadows,
// and the lookup reads the version term by the mark where the shadow answers one, else by times
// (retiredVersionOwedAtTheCut), so that version is the newest at the cut. Leave out the update
// and checkpoint terms there: doc_updates and doc_checkpoints keep no history that a past cut can
// read.
// kept for one release: decisions-documents-fn
func DecisionsDocumentOf(issue string, atCut bool) string {
	owedAgain := RetiredOwedAgain
	if atCut {
		owedAgain = `(` + retiredVersionOwedAtTheCut + `)`
	}
	return `from artifacts a
		where a.issue_key = ` + issue + ` and a.kind = 'doc'
		  and (a.role = 'decisions' or (a.role is null and a.slug = '` + RetiredDecisionsSlug + `'))
		  and not exists (
			select 1 from artifact_retirements r where r.artifact_id = a.id
			  and ` + owedAgain + ` is not true
		  )
		order by a.created_at, a.id limit 1`
}
