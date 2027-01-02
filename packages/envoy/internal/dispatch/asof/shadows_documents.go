package asof

func artifactsShadow(cut string) string {
	return `select a.id as id,
		a.issue_key as issue_key,
		a.slug as slug,
		coalesce((
			select r.payload->>'previous_name'
			from (` + ownEvents("dispatch_artifact_renamed_event_keys", "a.id", `('artifact.renamed')`) + `) r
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
		a.writer_project_known, a.writer_origin, a.recipient_project
	from public.artifacts a
	left join public.artifact_retirements retirement on retirement.artifact_id = a.id
	where a.created_at <= ` + cut + `
		or (` + DocumentMayStand("a", cut) + `
			and (select v.created_at from public.artifact_versions v where v.artifact_id = a.id and v.number = 1) <= ` + cut + `)`
}

// DocumentMayStand is a condition on a row of public.artifacts under the name document. It holds for
// each document that the artifacts view answers at the cut and for some made in the hour after it: a
// document's row can be dated later than its first version. A read that starts from many documents
// joins the table on it, which PostgreSQL can do in one pass, where it opens the view once for each
// document. Of the rows it keeps, take from the view the ones that it answers, and the name, last_seq and
// role, which are the document's at the cut. The view passes each other column on as the table holds it.
func DocumentMayStand(document, cut string) string {
	return document + `.created_at <= ` + cut + ` + ` + rowClockMargin
}

var artifactDeletedTypes = []string{"artifact.removed", "artifact.restored"}

var artifactDeletedList = sqlList(artifactDeletedTypes)

func artifactDeletedEvents(id string) string {
	return ownEvents("dispatch_artifact_deleted_event_keys", id, artifactDeletedList)
}

func artifactDeletionsShadow(cut string) string {
	return `select d.artifact_id as artifact_id,
		case when mark.type = 'artifact.removed' then mark.created_at end as deleted_at,
		case when mark.type = 'artifact.removed' then mark.actor end as deleted_by,
		(select count(*) from (` + artifactDeletedEvents("d.artifact_id") + `) e
			where e.type = 'artifact.removed' and e.created_at <= ` + cut + `) as delete_count,
		d.subject_project, d.owner, d.parties
	from public.artifact_deletions d
	cross join lateral (
		select e.type, e.created_at, e.actor from (` + artifactDeletedEvents("d.artifact_id") + `) e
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
		r.project_key, r.owner, r.parties
	from public.artifact_retirements r
	join public.artifacts a on a.id = r.artifact_id
	left join lateral (
		select e.created_at, e.payload
		from ` + documentRetiredOnOwner(` and r.last_retired_at > `+cut+` and created_at <= `+cut, "created_at desc") + `
		order by e.created_at desc limit 1) latest on true
	where r.retired_at <= ` + cut
}
