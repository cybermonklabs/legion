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
