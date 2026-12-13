package asof

import "slices"

// artifactsShadow is decision 2's artifacts: each row made at or before the cut (created_at, its
// insert's now()). A document a build before this one removed has no row and is in no shadow: it
// answers 404 by id and is left out of every list at the cut, as it is now. A document this build
// deletes keeps its row, and its mark is read at the cut from the artifact_deletions shadow
// (artifactDeletionsShadow), which a statement that reads the mark joins.
//   - name: the previous_name of the first artifact.renamed after the cut, which records the
//     name the correction replaced (renameArtifact, api/artifact_rename.go); else the row's. The
//     rename names the document in its payload (artifact.id), by which events_artifact_renamed
//     keys it.
//   - last_seq: the newest seq of the document's own events at the cut, as the append sets it; 0
//     for a document whose events are its issue's.
//   - role: the row's if it was never retired. At or after its first retirement it is null,
//     even if a later rollback upload has set a role. Before the first retirement the shadow
//     reads the role recorded by that document.retired event, its owner's first for the
//     document by seq, through dispatch_artifact_first_retirement, whose owner-keyed read stops
//     at its first match in the index.
//   - Every other column: the row's. No write changes slug, kind, is_primary, created_by,
//     project_key, ref_key or session_id.
//   - rule_project: null, so a read at a cut resolves the project from the historical rows.
//
// The versions of a document are artifact_versions' rows made at or before the cut
// (createdByTheCut). A version's summary and renamed_by_delete are the present ones: a comment's
// delete renames the version its accepted suggestion named (renameAcceptedVersion,
// api/comment_delete.go), and a post deleted after the cut reads at the cut as deleted, with no
// part of its body (decision 14).
//
// It reads the document's row and its retirement row under the viewer's row security, and its
// events through owner-run functions keyed by that document (form F2):
// dispatch_artifact_renamed_after, dispatch_artifact_last_seq_at and
// dispatch_artifact_first_retirement. The retirement lookup also takes the row's issue_key,
// since an issue's document's events belong to the issue, and a project document's to itself
// (migration 20261206113020_owner_lookups_document_retirements).
func artifactsShadow(cut string) string {
	return `select a.id as id,
		a.issue_key as issue_key,
		a.slug as slug,
		coalesce((select r.previous_name from public.dispatch_artifact_renamed_after(a.id::text, ` + cut + `) r), a.name) as name,
		a.kind as kind,
		a.is_primary as is_primary,
		a.created_by as created_by,
		a.created_at as created_at,
		a.project_key as project_key,
		a.ref_key as ref_key,
		coalesce((select l.seq from public.dispatch_artifact_last_seq_at(a.id, ` + cut + `) l), 0) as last_seq,
		a.session_id as session_id,
		case
			when retirement.artifact_id is null then a.role
			when retirement.retired_at <= ` + cut + ` then null
			else (select e.role from public.dispatch_artifact_first_retirement(a.id, a.issue_key) e) end as role,
		null::text as rule_project
	from public.artifacts a
	left join public.artifact_retirements retirement on retirement.artifact_id = a.id
	where a.created_at <= ` + cut
}

// artifactDeletedTypes are the events that mark a document deleted and live again: its delete's
// artifact.removed and its restore's artifact.restored (api/artifact_removal.go), each naming the
// document in its payload (artifact.id). The predicate of the partial index
// events_artifact_deleted (migration 20261130142333) names exactly these types, in this order, so
// that the planner can prove that the index serves artifactDeletionsShadow's read: a change here
// needs a new index.
var artifactDeletedTypes = []string{"artifact.removed", "artifact.restored"}

// ArtifactDeletedTypes are the event types the artifact_deletions shadow reads a document's
// deleted mark from, in the order of the predicate of events_artifact_deleted.
func ArtifactDeletedTypes() []string { return slices.Clone(artifactDeletedTypes) }

// artifactDeletionsShadow is decision 2's artifact_deletions: the row of each document that holds
// a row of the table now and that a delete had marked at or before the cut, with its mark and its
// count as they stood at the cut.
//   - deleted_at and deleted_by: the created_at and the actor of the document's newest
//     artifact.removed or artifact.restored at or before the cut, by id, where that event is
//     artifact.removed, and null where it is artifact.restored. The delete writes the row's
//     deleted_at at its transaction's now() and deleted_by as the actor it appends
//     artifact.removed under, in the transaction that appends that event, so the event's
//     created_at and actor are the mark the row held from then until its restore, and the restore
//     clears it in the transaction that appends artifact.restored. A delete and a restore of one
//     document each hold its owner's lock, so their events' ids are in the order they committed.
//     One read of the events (the lateral mark) gives both columns and decides the row: a
//     document with neither event at or before the cut had not been deleted by then, and the
//     table held no row of it, as it holds none of a document never deleted.
//   - delete_count: the document's artifact.removed events at or before the cut. Each delete adds
//     one to the row's count in the transaction that appends its artifact.removed, a second delete
//     of a deleted document appends none and adds none, and the restore changes no count. It is a
//     scalar subquery of the select list, as issueClaimAt is, so a statement that reads only the
//     mark reads no more events for it.
//
// The events are read only for a document that holds a row of the table now. The delete inserts
// the row in the transaction that appends the document's first artifact.removed, and nothing but
// the removal of the document's artifacts row deletes it, so a document with no row has no
// artifact.removed in the log and is live at every cut. A statement that joins this shadow for
// such a document reads one probe of the table's primary key and no event: a statement that tests
// the mark for each row it reads, as the meaning arm of a search at a cut does for each window it
// checks (api's searchAsOfMeaningBody), reads no block of events for a document never deleted
// (api.TestASearchAtACutReadsNoMoreBlocksPerArmThanThePresent).
//
// The mark is read under the viewer's row security, which follows its artifact_id
// (migration 20261213161747_row_security_artifact_deletions). The owner lookups
// dispatch_artifact_deletion_at and dispatch_artifact_deletes_at take only that row's artifact_id
// and the cut (form F2), so no event of another document reaches the shadow.
func artifactDeletionsShadow(cut string) string {
	return `select d.artifact_id as artifact_id,
		case when mark.type = 'artifact.removed' then mark.created_at end as deleted_at,
		case when mark.type = 'artifact.removed' then mark.actor end as deleted_by,
		(select count(*) from public.dispatch_artifact_deletes_at(d.artifact_id::text, ` + cut + `)) as delete_count,
		null::text as rule_project
	from public.artifact_deletions d
	cross join lateral public.dispatch_artifact_deletion_at(d.artifact_id::text, ` + cut + `) mark`
}

// artifactRetirementsShadow includes each document first retired at or before the cut. Where the
// latest retirement follows the cut, last_retired_at and versions_through are those of the latest
// retirement at or before the cut, both read from its document.retired event, which records the
// version mark (docs.RetireDocument), on the document's owner: the newest by created_at at or
// before the cut (dispatch_artifact_retirement_at), which a row whose latest retirement is at or
// before the cut does not read. With no such event the first retirement's time stands and
// versions_through is null. updates_through is null wherever the latest retirement follows the
// cut: the events hold no update mark, and no past-time reader uses it. refs.DecisionsDocumentOf
// reads versions_through at a cut.
// It reads the retirement and its document under the viewer's row security and passes only that
// document's id and issue_key, and the cut, to the owner lookup (form F2).
// OFFSET 0 keeps the lateral guard above the function scan, so a retirement already at the cut
// reads its row alone, with no event lookup.
func artifactRetirementsShadow(cut string) string {
	return `select r.artifact_id, r.retired_at,
		case when r.last_retired_at <= ` + cut + ` then r.last_retired_at else coalesce(latest.created_at, r.retired_at) end as last_retired_at,
		case when r.last_retired_at <= ` + cut + ` then r.updates_through end as updates_through,
		case when r.last_retired_at <= ` + cut + ` then r.versions_through
			else (latest.payload->>'versions_through')::bigint end as versions_through,
		null::text as rule_project
	from public.artifact_retirements r
	join public.artifacts a on a.id = r.artifact_id
	left join lateral (
		select e.created_at, e.payload
		from public.dispatch_artifact_retirement_at(a.id, a.issue_key, ` + cut + `) e
		where r.last_retired_at > ` + cut + ` offset 0) latest on true
	where r.retired_at <= ` + cut
}
