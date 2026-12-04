package asof

import "slices"

// artifactsShadow is decision 2's artifacts: each row made at or before the cut (created_at, its
// insert's now()). A document a build before this one removed has no row and is in no shadow: it
// answers 404 by id and is left out of every list at the cut, as it is now. A document this build
// deletes keeps its row, whose mark is read at the cut (deleted_at, deleted_by below).
//   - name: the previous_name of the first artifact.renamed after the cut, which records the
//     name the correction replaced (renameArtifact, api/artifact_rename.go); else the row's. The
//     rename names the document in its payload (artifact.id), by which events_artifact_renamed
//     keys it.
//   - last_seq: the newest seq of the document's own events at the cut, as the append sets it; 0
//     for a document whose events are its issue's.
//   - deleted_at and deleted_by: a document's mark as it stood at the cut (artifactDeletedMark),
//     and null on a file's or an image's row, as that row holds none now. A file's delete and a
//     version's delete append artifact.removed too (api/artifact_removal.go), and no
//     artifact.restored ever follows one, since an upload under the file's name makes it live
//     again and the delete of one version leaves it live: read from those events, a file would
//     read deleted at every cut after any delete of it. A file's mark is its newest version's as
//     that version stands now, at every cut (model.ArtifactMarkOf, which reads
//     public.artifact_versions, not its shadow), so a file deleted after the cut reads deleted at
//     the cut, as a post deleted after the cut does (decision 14): its bytes are gone; and a file
//     live now reads live at every cut, though the newest version the cut holds of it is one a
//     later delete took. A version is read through artifact_versions' shadow (createdByTheCut), as
//     its row stands now, so a version deleted after the cut reads deleted at the cut.
//   - delete_count: a document's artifact.removed events at or before the cut. Each delete of a
//     document adds one to the row's count in the transaction that appends its artifact.removed,
//     a second delete of a deleted document appends none and adds none, and the restore changes
//     no count. A file's or an image's row keeps its count, which no delete of a file or of a
//     version adds to, although each appends artifact.removed: a file has no room for the count
//     to fence.
//   - Every other column: the row's. No write changes slug, kind, is_primary, created_by,
//     project_key, ref_key or session_id; role is set from the slug, at the insert or at the
//     first version a release with the column writes (api/artifacts.go).
//
// The versions of a document are artifact_versions' rows made at or before the cut
// (createdByTheCut). A version's summary and renamed_by_delete are the present ones: a comment's
// delete renames the version its accepted suggestion named (renameAcceptedVersion,
// api/comment_delete.go), and a post deleted after the cut reads at the cut as deleted, with no
// part of its body (decision 14).
func artifactsShadow(cut string) string {
	return `select a.id as id,
		a.issue_key as issue_key,
		a.slug as slug,
		coalesce((
			select r.payload->>'previous_name' from public.events r
			where r.type = 'artifact.renamed' and r.payload->'artifact'->>'id' = a.id::text
				and r.created_at > ` + cut + `
			order by r.id limit 1), a.name) as name,
		a.kind as kind,
		a.is_primary as is_primary,
		a.created_by as created_by,
		a.created_at as created_at,
		a.project_key as project_key,
		a.ref_key as ref_key,
		coalesce((select e.seq from public.events e where e.artifact_id = a.id and e.created_at <= ` + cut + `
			order by e.seq desc limit 1), 0) as last_seq,
		a.session_id as session_id,
		a.role as role,
		case when a.kind = 'doc' then ` + artifactDeletedMark("created_at", cut) + ` end as deleted_at,
		case when a.kind = 'doc' then ` + artifactDeletedMark("actor", cut) + ` end as deleted_by,
		case when a.kind = 'doc' then (select count(*) from public.events d where d.type = 'artifact.removed'
			and d.payload->'artifact'->>'id' = a.id::text and d.created_at <= ` + cut + `)
			else a.delete_count end as delete_count
	from public.artifacts a
	where a.created_at <= ` + cut
}

// artifactDeletedTypes are the events that mark a document deleted and live again: its delete's
// artifact.removed and its restore's artifact.restored (api/artifact_removal.go), each naming the
// document in its payload (artifact.id). The predicate of the partial index
// events_artifact_deleted (migration 20261130142333) names exactly these types, in this order, so
// that the planner can prove that the index serves artifactDeletedMark's read: a change here needs
// a new index.
var artifactDeletedTypes = []string{"artifact.removed", "artifact.restored"}

// ArtifactDeletedTypes are the event types the artifacts shadow reads a document's deleted mark
// from, in the order of the predicate of events_artifact_deleted.
func ArtifactDeletedTypes() []string { return slices.Clone(artifactDeletedTypes) }

// artifactDeletedList is artifactDeletedTypes as a SQL list (sqlList).
var artifactDeletedList = sqlList(artifactDeletedTypes)

// artifactDeletedMark is column of the newest artifact.removed or artifact.restored of the document
// aliased a at or before the cut, by id, where that event is artifact.removed, and SQL null where
// it is artifact.restored or the document has neither: the document's mark as it stood at the
// cut. The delete writes the row's deleted_at at its transaction's now() and deleted_by as the
// actor it appends artifact.removed under, in the transaction that appends that event, so the
// event's created_at and actor are the mark the row held from then until its restore, and the
// restore clears it in the transaction that appends artifact.restored. A delete and a restore of
// one document each hold its owner's lock, so their events' ids are in the order they committed.
// It is a scalar subquery of the shadow's select list, one for each column, as issueClaimAt is,
// so a statement that reads neither column reads no event of the document. The shadow reads it
// for a document's row alone: a file's delete and a version's delete append artifact.removed too,
// which no artifact.restored follows (artifactsShadow), and the events_artifact_deleted index
// keeps its predicate, the types above, so it serves this read as it did.
func artifactDeletedMark(column, cut string) string {
	return `(select case when d.type = 'artifact.removed' then d.` + column + ` end from public.events d
			where d.payload->'artifact'->>'id' = a.id::text and d.type in ` + artifactDeletedList + `
				and d.created_at <= ` + cut + `
			order by d.id desc limit 1)`
}
