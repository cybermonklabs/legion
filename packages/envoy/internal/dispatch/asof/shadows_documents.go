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
//     document. RetireDocument appends it on the document's owner (docs' documentAskEvent): an
//     issue's document's event names the issue alone and is read by issue_key
//     (events_issue_key_seq_key, or events_issue_activity, whose predicate the type implies), a
//     project document's names the document alone (artifact_id) and is read through
//     events_artifact_id_seq_key.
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
		case
			when retirement.artifact_id is null then a.role
			when retirement.retired_at <= ` + cut + ` then null
			when a.issue_key is not null then (
			select nullif(r.payload->>'role', '') from public.events r
			where r.issue_key = a.issue_key and r.type = 'document.retired'
				and r.payload->>'artifact_id' = a.id::text
			order by r.seq limit 1)
			else (
			select nullif(r.payload->>'role', '') from public.events r
			where r.artifact_id = a.id and r.type = 'document.retired'
				and r.payload->>'artifact_id' = a.id::text
			order by r.seq limit 1) end as role
	from public.artifacts a
	left join public.artifact_retirements retirement on retirement.artifact_id = a.id
	where a.created_at <= ` + cut
}

// artifactRetirementsShadow includes each document first retired at or before the cut. Where the
// latest retirement follows the cut, last_retired_at and versions_through are those of the latest
// retirement at or before the cut, both read from its document.retired event, which records the
// version mark (docs.RetireDocument): the event is the document's owner's, read by issue_key for
// an issue's document and by artifact_id for a project document, as the role is (artifactsShadow),
// and with no such event the first retirement's time stands. updates_through is null there: the
// events hold no update mark, and no past-time reader uses it. refs.DecisionsDocumentOf reads
// versions_through at a cut.
func artifactRetirementsShadow(cut string) string {
	return `select r.artifact_id, r.retired_at,
		case when r.last_retired_at <= ` + cut + ` then r.last_retired_at else coalesce(latest.created_at, r.retired_at) end as last_retired_at,
		case when r.last_retired_at <= ` + cut + ` then r.updates_through end as updates_through,
		case when r.last_retired_at <= ` + cut + ` then r.versions_through
			else (latest.payload->>'versions_through')::bigint end as versions_through
	from public.artifact_retirements r
	join public.artifacts a on a.id = r.artifact_id
	left join lateral (
		select e.created_at, e.payload from public.events e
		where r.last_retired_at > ` + cut + ` and e.issue_key = a.issue_key and e.type = 'document.retired'
			and e.payload->>'artifact_id' = a.id::text and e.created_at <= ` + cut + `
		union all
		select e.created_at, e.payload from public.events e
		where r.last_retired_at > ` + cut + ` and a.issue_key is null and e.artifact_id = a.id and e.type = 'document.retired'
			and e.payload->>'artifact_id' = a.id::text and e.created_at <= ` + cut + `
		order by created_at desc limit 1) latest on true
	where r.retired_at <= ` + cut
}
