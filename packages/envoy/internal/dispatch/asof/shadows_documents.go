package asof

// artifactsShadow is decision 2's artifacts: each row made at or before the cut (created_at, its
// insert's now()). A document removed since has no row and is in no shadow: it answers 404 by id
// and is left out of every list at the cut, as it is now.
//   - name: the previous_name of the first artifact.renamed after the cut, which records the
//     name the correction replaced (renameArtifact, api/artifact_rename.go); else the row's. The
//     rename names the document in its payload (artifact.id), by which events_artifact_renamed
//     keys it.
//   - last_seq: the newest seq of the document's own events at the cut, as the append sets it; 0
//     for a document whose events are its issue's.
//   - Every other column: the row's. No write changes slug, kind, is_primary, created_by,
//     project_key, ref_key or session_id; role is set from the slug, at the insert or at the
//     first version a release with the column writes (api/artifacts.go).
//   - rule_project, INFRA-7591's copy of the project the document's rule reads: null, so no read
//     at a cut reads a copy (its spec's R4 lets no request statement name one), and a read at a
//     cut takes the base's branch, as the policies do while the copies are not read.
//
// The versions of a document are artifact_versions' rows made at or before the cut
// (createdByTheCut). A version's summary and renamed_by_delete are the present ones: a comment's
// delete renames the version its accepted suggestion named (renameAcceptedVersion,
// api/comment_delete.go), and a post deleted after the cut reads at the cut as deleted, with no
// part of its body (decision 14).
//
// It reads the document's row under the viewer's row security, and its events through owner-run
// functions given the document's id alone (plan D6, form F2): dispatch_artifact_renamed_after,
// which reads events_artifact_renamed as the owner, and dispatch_artifact_last_seq_at.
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
		a.role as role,
		null::text as rule_project
	from public.artifacts a
	where a.created_at <= ` + cut
}
