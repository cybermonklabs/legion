package asof

import "slices"

func artifactsShadow(cut string) string {
	return `select a.id as id,
		a.issue_key as issue_key,
		a.slug as slug,
		coalesce((
			select r.payload->>'previous_name' from (` + ownEvents("dispatch_artifact_renamed_event_keys", itemID("a.id"), `('artifact.renamed')`) + `) r
			where r.created_at > ` + cut + `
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
				order by e.seq limit 1) end as role,
		a.subject_project, a.owner, a.parties,
		a.writer_project, a.writer_person, a.writer_recorded, a.writer_decides,
		a.writer_project_known, a.writer_origin, a.recipient_project,
		a.target_project_keys, a.target_owner_required, a.target_parties,
		a.copied_project_keys, a.copied_owner_required, a.copied_parties
	from public.artifacts a
	left join public.artifact_retirements retirement on retirement.artifact_id = a.id
	where a.created_at <= ` + cut
}

var artifactDeletedTypes = []string{"artifact.removed", "artifact.restored"}

func ArtifactDeletedTypes() []string { return slices.Clone(artifactDeletedTypes) }

var artifactDeletedList = sqlList(artifactDeletedTypes)

func artifactDeletionsShadow(cut string) string {
	deletions := ownEvents("dispatch_artifact_deleted_event_keys", itemID("d.artifact_id"), artifactDeletedList)
	return `select d.artifact_id as artifact_id,
		case when mark.type = 'artifact.removed' then mark.created_at end as deleted_at,
		case when mark.type = 'artifact.removed' then mark.actor end as deleted_by,
		(select count(*) from (` + deletions + `) e where e.type = 'artifact.removed' and e.created_at <= ` + cut + `) as delete_count,
		d.subject_project, d.owner, d.parties,
		d.target_project_keys, d.target_owner_required, d.target_parties,
		d.copied_project_keys, d.copied_owner_required, d.copied_parties
	from public.artifact_deletions d
	cross join lateral (
		select e.type, e.created_at, e.actor from (` + deletions + `) e
		where e.created_at <= ` + cut + `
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
			else (latest.payload->>'versions_through')::bigint end as versions_through,
		r.project_key, r.owner, r.parties,
		r.target_project_keys, r.target_owner_required, r.target_parties,
		r.copied_project_keys, r.copied_owner_required, r.copied_parties
	from public.artifact_retirements r
	join public.artifacts a on a.id = r.artifact_id
	left join lateral (
		select e.created_at, e.payload
		from ` + documentRetiredOnOwner(` and r.last_retired_at > `+cut+` and created_at <= `+cut, "created_at desc") + `
		order by e.created_at desc limit 1) latest on true
	where r.retired_at <= ` + cut
}
