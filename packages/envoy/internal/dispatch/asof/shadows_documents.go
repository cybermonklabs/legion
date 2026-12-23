package asof

import "slices"

// artifactsShadow is decision 2's artifacts: each row made at or before the cut (created_at, its
// insert's now()). A document a removal took has no row and is in no shadow: it answers 404 by id
// and is left out of every list at the cut, as it is now. A document a build of the marked delete
// deleted keeps its row, and its mark is read at the cut from the artifact_deletions shadow
// (artifactDeletionsShadow), which a statement that reads the mark joins.
//   - name: the previous_name of the first artifact.renamed after the cut, which records the
//     name the correction replaced (renameArtifact, api/artifact_rename.go); else the row's. The
//     rename names the document in its payload (artifact.id), which artifacts_history keeps as
//     document_id and artifacts_history_renamed keys.
//   - last_seq: the newest seq of the document's own events at the cut, as the append sets it; 0
//     for a document whose events are its issue's.
//   - role: the row's if it was never retired. At or after its first retirement it is null,
//     even if a later rollback upload has set a role. Before the first retirement the shadow
//     reads the role recorded by that document.retired event, its owner's first for the
//     document by seq, which each owner's read finds at its first match in its index
//     (artifactHistoryRetiredOnOwner).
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
			select r.previous_name from public.artifacts_history r
			where r.kind = 'artifact.renamed' and r.document_id = a.id
				and r.created_at > ` + cut + `
			order by r.event_id limit 1), a.name) as name,
		a.kind as kind,
		a.is_primary as is_primary,
		a.created_by as created_by,
		a.created_at as created_at,
		a.project_key as project_key,
		a.ref_key as ref_key,
		coalesce((select e.event_seq from public.artifacts_history e where e.artifact_id = a.id and e.created_at <= ` + cut + `
			order by e.event_seq desc limit 1), 0) as last_seq,
		a.session_id as session_id,
		case
			when retirement.artifact_id is null then a.role
			when retirement.retired_at <= ` + cut + ` then null
			else (select nullif(e.role, '') from ` + artifactHistoryRetiredOnOwner() + `
				order by e.event_seq limit 1) end as role
	from public.artifacts a
	left join public.artifact_retirements retirement on retirement.artifact_id = a.id
	where a.created_at <= ` + cut
}

// artifactsPayloadShadow is artifactsShadow by the payload derivation, by the same rules, which
// reads the renames from public.events by the document's id in their payload, through
// events_artifact_renamed, its own events by artifact_id, and the role of its first retirement
// from its owner's events (documentRetiredOnOwner).
func artifactsPayloadShadow(cut string) string {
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
			else (select nullif(e.payload->>'role', '') from ` + documentRetiredOnOwner("", "seq") + `
				order by e.seq limit 1) end as role
	from public.artifacts a
	left join public.artifact_retirements retirement on retirement.artifact_id = a.id
	where a.created_at <= ` + cut
}

// Each arm stops at its owner's first retirement. The outer order and limit preserve the merge
// of those ordered probes, rather than a bitmap read of every event of the owner.
func artifactHistoryRetiredOnOwner() string {
	arm := func(owner string) string {
		return `(select * from public.artifacts_history
				where ` + owner + ` and kind = 'document.retired' and document_id = a.id
				order by event_seq limit 1)`
	}
	return `(` + arm(`issue_key = a.issue_key`) + `
			union all
			` + arm(`a.issue_key is null and artifact_id = a.id`) + `) e`
}

var artifactDeletedTypes = []string{"artifact.removed", "artifact.restored"}

func ArtifactDeletedTypes() []string { return slices.Clone(artifactDeletedTypes) }

var artifactDeletedList = sqlList(artifactDeletedTypes)

func artifactDeletionsShadow(cut string) string {
	return `select d.artifact_id as artifact_id,
		case when mark.type = 'artifact.removed' then mark.created_at end as deleted_at,
		case when mark.type = 'artifact.removed' then mark.actor end as deleted_by,
		(select count(*) from public.events e where e.type = 'artifact.removed'
			and e.payload->'artifact'->>'id' = d.artifact_id::text and e.created_at <= ` + cut + `) as delete_count
	from public.artifact_deletions d
	cross join lateral (
		select e.type, e.created_at, e.actor from public.events e
		where e.payload->'artifact'->>'id' = d.artifact_id::text and e.type in ` + artifactDeletedList + `
			and e.created_at <= ` + cut + `
		order by e.id desc limit 1) mark`
}

func documentRetiredOnOwner(where, order string) string {
	arm := func(owner string) string {
		return `(select * from public.events
				where ` + owner + ` and type = 'document.retired' and payload->>'artifact_id' = a.id::text` + where + `
				order by ` + order + ` limit 1)`
	}
	return `(` + arm(`issue_key = a.issue_key`) + `
			union all
			` + arm(`a.issue_key is null and artifact_id = a.id`) + `) e`
}

func artifactRetirementsShadow(cut string) string {
	return `select r.artifact_id, r.retired_at,
		case when r.last_retired_at <= ` + cut + ` then r.last_retired_at else coalesce(latest.created_at, r.retired_at) end as last_retired_at,
		case when r.last_retired_at <= ` + cut + ` then r.updates_through end as updates_through,
		case when r.last_retired_at <= ` + cut + ` then r.versions_through
			else (latest.payload->>'versions_through')::bigint end as versions_through
	from public.artifact_retirements r
	join public.artifacts a on a.id = r.artifact_id
	left join lateral (
		select e.created_at, e.payload
		from ` + documentRetiredOnOwner(` and r.last_retired_at > `+cut+` and created_at <= `+cut, "created_at desc") + `
		order by e.created_at desc limit 1) latest on true
	where r.retired_at <= ` + cut
}
