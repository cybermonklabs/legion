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
//     document by seq, which each owner's read finds at its first match in its index
//     (documentRetiredOnOwner).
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
			else (select nullif(e.payload->>'role', '') from ` + documentRetiredOnOwner("", "seq") + `
				order by e.seq limit 1) end as role
	from public.artifacts a
	left join public.artifact_retirements retirement on retirement.artifact_id = a.id
	where a.created_at <= ` + cut
}

// documentRetiredOnOwner is the FROM of a read of a document.retired event of the document
// aliased `a` on the document's owner, aliased `e`: the first by order of those that meet where
// (empty, or starting with `and`). RetireDocument appends the event on the owner (docs'
// documentAskEvent): an issue's document's events name the issue alone and are read by issue_key
// (events_issue_key_seq_key, or events_issue_activity, whose predicate the type implies), and a
// project document's name the document alone (artifact_id) and are read through
// events_artifact_id_seq_key. The two reads are the arms of one UNION ALL, each with its own order
// and limit. Their owner conditions exclude each other, the issue's arm needing a.issue_key and
// the project's arm needing it null, so the union holds at most one row. Each arm's order and
// limit let it stop at its first match where its index scan supplies the order, as the role read's
// seq does through events_issue_key_seq_key and events_artifact_id_seq_key. The caller still
// orders the union by the same order and limits it to one row, because the plan depends on it:
// TestTheShadowsUseTheirIndexes requires the role read of a document whose owner holds 500 events
// after its retirement to read at most roleReadBound (2) rows of the owner's events. With the
// outer order and limit, Postgres reads the role read's arms as a Merge Append of their ordered
// index scans, and reads 2. Without them, it reads the issue's arm through a bitmap scan of
// events_issue_activity (issue_key, created_at), which leaves out issue.created, so it fetches
// the 501 other events of the owner, filters 500 of them out and sorts the one left, and the test
// fails at 501. With an order and a limit above the union and none in the arms, it reads 501 and
// 502 rows and fails too.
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

// artifactRetirementsShadow includes each document first retired at or before the cut. Where the
// latest retirement follows the cut, last_retired_at and versions_through are those of the latest
// retirement at or before the cut, both read from its document.retired event, which records the
// version mark (docs.RetireDocument), on the document's owner: the newest by created_at at or
// before the cut (documentRetiredOnOwner), which a row whose latest retirement is at or before
// the cut does not read. With no such event the first retirement's time stands and
// versions_through is null. updates_through is null wherever the latest retirement follows the
// cut: the events hold no update mark, and no past-time reader uses it. refs.DecisionsDocumentOf
// reads versions_through at a cut.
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

// artifactVersionCountsShadow is the shadow of artifact_version_counts: no row, at every cut. A
// row holds the artifact's present count of versions, and no record gives the count it held at
// the cut. An artifact with no row has a count not stored yet, which every reader counts with
// count(*) of its versions (api's keptVersionCount), and at a cut that count reads the
// artifact_versions shadow, so it is the number of the versions made at or before the cut, never
// the present count and never the highest version number.
func artifactVersionCountsShadow(string) string {
	return "select artifact_id, version_count from public.artifact_version_counts where false"
}
