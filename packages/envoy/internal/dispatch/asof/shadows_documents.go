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

// artifactDeletedTypes are the events that marked a document deleted and live again in a build of
// the marked delete: its delete's artifact.removed and its restore's artifact.restored, each naming
// the document in its payload (artifact.id). This build appends artifact.removed only for a removal,
// which leaves no row for the shadow to mark. The predicate of the partial index
// events_artifact_deleted (migration 20261130142333) names exactly these types, in this order, so
// that the planner can prove that the index serves artifactDeletionsShadow's read: a change here
// needs a new index.
var artifactDeletedTypes = []string{"artifact.removed", "artifact.restored"}

// ArtifactDeletedTypes are the event types the artifact_deletions shadow reads a document's
// deleted mark from, in the order of the predicate of events_artifact_deleted.
func ArtifactDeletedTypes() []string { return slices.Clone(artifactDeletedTypes) }

// artifactDeletedList is artifactDeletedTypes as a SQL list (sqlList).
var artifactDeletedList = sqlList(artifactDeletedTypes)

// artifactDeletionsShadow is decision 2's artifact_deletions: the row of each document that holds
// a row of the table now and that a delete had marked at or before the cut, with its mark and its
// count as they stood at the cut. The rows are ones an earlier build's delete and restore wrote;
// no route of this build writes or clears one.
//   - deleted_at and deleted_by: the created_at and the actor of the document's newest
//     artifact.removed or artifact.restored at or before the cut, by id, where that event is
//     artifact.removed, and null where it is artifact.restored. That build's delete wrote the
//     row's deleted_at at its transaction's now() and deleted_by as the actor it appended
//     artifact.removed under, in the transaction that appended that event, so the event's
//     created_at and actor are the mark the row held from then until its restore, and the restore
//     cleared it in the transaction that appended artifact.restored. A delete and a restore of one
//     document each held its owner's lock, so their events' ids are in the order they committed.
//     One read of the events (the lateral mark) gives both columns and decides the row: a
//     document with neither event at or before the cut had not been deleted by then, and the
//     table held no row of it, as it holds none of a document never deleted.
//   - delete_count: the document's artifact.removed events at or before the cut. Each delete
//     added one to the row's count in the transaction that appended its artifact.removed, a
//     second delete of a deleted document appended none and added none, and the restore changed
//     no count. It is a scalar subquery of the select list, as issueClaimAt is, so a statement
//     that reads only the mark reads no more events for it.
//
// The events are read only for a document that holds a row of the table now. That build's delete
// inserted the row in the transaction that appended the document's first artifact.removed, and
// nothing but the removal of the document's artifacts row deletes it, so a live document with no
// row has no artifact.removed in the log and is live at every cut. This build's removal appends
// artifact.removed too, but it deletes the document's artifacts row, and with it the row of this
// table, so this shadow reads no event of it. A statement that joins this shadow for a document
// with no row reads one probe of the table's primary key and no event: a statement that tests
// the mark for each document it reads, as the document keyword legs of a search at a cut do (api's
// searchAsOfDocumentLegs), reads no block of events for a document never deleted.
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
