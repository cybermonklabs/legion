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
//   - role: the row's, but for a document retired after the cut (public.artifact_retirements),
//     whose retirement cleared its role (docs.RetireDocument): the role its first document.retired
//     event records it held (model.DocumentRetiredEventPayload.Role), null where that event names
//     none. The event is its owner's, an issue's or the project document's own, and is read
//     through the owner's index (events_outbox_owner); only a document retired after the cut reads
//     it. A role is set from the slug, at the insert or at the first version a release with the
//     column writes (api/artifacts.go), and only the retirement clears it.
//   - Every other column: the row's. No write changes slug, kind, is_primary, created_by,
//     project_key, ref_key or session_id.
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
		case when exists (
			select 1 from public.artifact_retirements r
			where r.artifact_id = a.id and r.retired_at > ` + cut + `
		) then (
			select nullif(r.payload->>'role', '') from public.events r
			where r.type = 'document.retired'
				and coalesce(r.issue_key, r.artifact_id::text, r.project_key) = coalesce(a.issue_key, a.id::text)
				and r.payload->>'artifact_id' = a.id::text
			order by r.id limit 1) else a.role end as role
	from public.artifacts a
	where a.created_at <= ` + cut
}

// artifactRetirementsShadow includes each document first retired at or before the cut.
// If the latest retirement follows the cut, read the last retirement event at the cut.
// Only the decisions step retires a document again, so those events belong to the issue.
// No past-time reader uses updates_through: old retirement events hold no update mark.
func artifactRetirementsShadow(cut string) string {
	return `select r.artifact_id, r.retired_at,
		case when r.last_retired_at <= ` + cut + ` then r.last_retired_at else coalesce((
			select max(e.created_at)
			from public.artifacts a join public.events e on e.issue_key = a.issue_key
			where a.id = r.artifact_id and e.type = 'document.retired'
				and e.payload->>'artifact_id' = a.id::text and e.created_at <= ` + cut + `
		), r.retired_at) end as last_retired_at,
		case when r.last_retired_at <= ` + cut + ` then r.updates_through end as updates_through
	from public.artifact_retirements r where r.retired_at <= ` + cut
}
