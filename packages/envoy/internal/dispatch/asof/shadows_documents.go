package asof

import "slices"

// artifactsShadow is decision 2's artifacts: each row made at or before the cut (created_at, which
// its insert's transaction writes: its now(), or a moment later in it for a row an upload inserts,
// graphstore.StatementTime). A document a build before this one removed has no row and is in no
// shadow: it answers 404 by id and is left out of every list at the cut, as it is now. A document
// this build deletes keeps its row, and its mark is read at the cut from the artifact_deletions
// shadow (artifactDeletionsShadow), which a statement that reads the mark joins.
//   - name: the previous_name of the first artifact.renamed after the cut, which records the
//     name the correction replaced (renameArtifact, api/artifact_rename.go); else the row's. The
//     rename names the document in its payload (artifact.id), by which events_artifact_renamed
//     keys it.
//   - last_seq: the newest seq of the document's own events at the cut, as the append sets it; 0
//     for a document whose events are its issue's.
//   - kind: the kind that the records at the cut give it (kindEvidence), which differs from the
//     row's for a document that a role-named Markdown upload made of a file or an image after the
//     cut. Where the records give that it held bytes but not whether it was a file or an image,
//     the shadow gives file, so a read at the cut reads it as the bytes it held. Where they do not
//     give whether it was a document then, the shadow gives the row's kind, so a read at the cut
//     reads each of its versions by what that version stores. The answer of each route that gives
//     the kind leaves it out in both cases (ArtifactKindsNotGivenStatement).
//   - role: null where the records give that it was a file or an image at the cut, since a role
//     belongs to an issue's document alone (artifacts_role_is_an_issue_document): the upload that
//     made a file a role's document set its role, and a later retirement's event records that
//     role. Else the row's if it was never retired. At or after its first retirement it is null,
//     even if a later rollback upload has set a role. Before the first retirement the shadow
//     reads the role recorded by that document.retired event, its owner's first for the document
//     by seq, which each owner's read finds at its first match in its index
//     (documentRetiredOnOwner). A row never retired that holds no role, and one first retired at
//     or before the cut, have no role at the cut whatever their kind, so the shadow answers both
//     before it reads the kind's evidence, which it reads only for a role it could give.
//   - Every other column: the row's. No write changes slug, is_primary, created_by, project_key,
//     ref_key or session_id.
//
// The versions of a document are artifact_versions' rows made at or before the cut
// (createdByTheCut). A version's summary and renamed_by_delete are the present ones: a comment's
// delete renames the version its accepted suggestion named (renameAcceptedVersion,
// api/comment_delete.go), and a post deleted after the cut reads at the cut as deleted, with no
// part of its body (decision 14).
func artifactsShadow(cut string) string {
	evidence := kindEvidence(cut)
	return `select a.id as id,
		a.issue_key as issue_key,
		a.slug as slug,
		coalesce((
			select r.payload->>'previous_name' from public.events r
			where r.type = 'artifact.renamed' and r.payload->'artifact'->>'id' = a.id::text
				and r.created_at > ` + cut + `
			order by r.id limit 1), a.name) as name,
		case ` + evidence + `
			when 'file' then 'file' when 'image' then 'image' when 'bytes' then 'file'
			else a.kind end as kind,
		a.is_primary as is_primary,
		a.created_by as created_by,
		a.created_at as created_at,
		a.project_key as project_key,
		a.ref_key as ref_key,
		coalesce((select e.seq from public.events e where e.artifact_id = a.id and e.created_at <= ` + cut + `
			order by e.seq desc limit 1), 0) as last_seq,
		a.session_id as session_id,
		case
			when retirement.artifact_id is null and a.role is null then null
			when retirement.retired_at <= ` + cut + ` then null
			when ` + evidence + ` in ('file', 'image', 'bytes') then null
			when retirement.artifact_id is null then a.role
			else (select nullif(e.payload->>'role', '') from ` + documentRetiredOnOwner("", "seq") + `
				order by e.seq limit 1) end as role
	from public.artifacts a
	left join public.artifact_retirements retirement on retirement.artifact_id = a.id
	where a.created_at <= ` + cut
}

// kindEvidence is what the records at the cut give of the kind of the artifact aliased `a`, a SQL
// expression of text: null where they give the row's kind; 'file' or 'image', the kind they give
// it at the cut in the row's place; 'bytes' where they give that it held bytes, a file or an
// image, but not which; and 'unknown' where they do not give whether it was a document.
//
// One write alone changes a kind: a role-named Markdown upload makes an issue's file or image at
// the slug of a role's document that document (storeArtifact, api/artifacts.go). One statement
// sets the row's kind and its role, and the same transaction writes a version that stores the
// upload's Markdown; the file's versions keep their rows, and no write makes a document a file.
// An upload writes a version that stores bytes only while its row is a file or an image, and a
// document's writers store markdown, so what a version stores is the kind its row had when it was
// written. What it stores counts here as it counts for a version's read (serveArtifactVersion,
// api/artifacts.go): markdown, a document; bytes, a file or an image, whether the row holds them
// (content) or the file store does (content null, and sha256 naming them). A null content is no
// Markdown and no lost bytes. Bytes do not say whether they were a file or an image: only the
// artifact.created event that the upload appended records that (createdKind). A version that
// stores no markdown, no content and no sha256 records nothing of the kind, and could be the
// version of the upload that made the artifact a document, whose text no record holds.
//   - The row's kind (null): at every cut, a file or an image now, since only a document was ever
//     another kind; an issue's spec (is_primary), which is a document from its creation
//     (artifacts_primary_is_doc); a document that no issue owns, since only an issue's document
//     plays a role (api's documentRole), so only an issue's file is ever made a document; and a
//     document whose version 1 stores markdown, which it was written as. At this cut, the
//     document the row is, where a version at the cut stores markdown, since no write makes a
//     document a file again, or where no version at the cut shows bytes and the artifact.created
//     event records a document.
//   - The newest version shown to be written while the artifact was a file or an image is the
//     newest version at the cut that stores bytes, or version 1 where the artifact.created event
//     records a file or an image: the upload that made the artifact wrote its version 1. Where a
//     version at the cut that records nothing follows it, that version could be the one that
//     made it a document, and the kind is 'unknown'. Else it was a file or an image at the cut:
//     the one its artifact.created event records, or 'bytes' where no event records one.
//   - 'unknown' where nothing at the cut shows it a file, an image or a document.
//
// The scalar first-version lookup names artifact_id and number, whose unique key allows at most
// one row. No row gives null, which falls through this CASE as a false predicate does. Every
// read of the versions here is keyed by artifact_id.
//
// It reads createdKind once, and only where no version at the cut stores markdown: in a
// subquery of its own under the markdown test, which OFFSET 0 keeps the planner from pulling up
// into a copy of the read for each use of the kind it answers.
func kindEvidence(cut string) string {
	return `case
			when a.kind <> 'doc' or a.is_primary or a.issue_key is null or (
				select f.markdown is not null from public.artifact_versions f
				where f.artifact_id = a.id and f.number = 1) then null
			else (select case
					when held.markdown then null
					else (select case
							when held.bytes is null and created.kind = 'doc' then null
							when greatest(held.bytes, created.proof) is null
								or coalesce(held.nothing, 0) > greatest(held.bytes, created.proof) then 'unknown'
							when created.kind in ('file', 'image') then created.kind
							else 'bytes' end
						from (select k.kind, case when k.kind in ('file', 'image') then 1 end as proof
							from (select ` + createdKind + ` as kind offset 0) k) created) end
				from (select bool_or(v.markdown is not null) as markdown,
						max(v.number) filter (where v.markdown is null and (v.content is not null or v.sha256 is not null)) as bytes,
						max(v.number) filter (where v.markdown is null and v.content is null and v.sha256 is null) as nothing
					from public.artifact_versions v
					where v.artifact_id = a.id and v.created_at <= ` + cut + `) held)
		end`
}

// createdKind is the kind that the artifact.created event of the artifact aliased `a` records, or
// null where no such event is found. The read runs only for an issue's document, whose upload
// appended that event on the issue, in the transaction that inserted the row: the event's
// created_at is the transaction's start, and the row's is a moment later in the same transaction
// (graphstore.StatementTime). So the event is the artifact's newest artifact.created on the issue
// at or before the row's created_at. The read takes it by the artifact's id through
// events_artifact_created_at (migration 20261207095716).
const createdKind = `(select c.payload->'artifact'->>'kind' from public.events c
				where c.issue_key = a.issue_key and c.type = 'artifact.created'
					and c.payload->'artifact'->>'id' = a.id::text and c.created_at <= a.created_at
				order by c.created_at desc limit 1)`

// ArtifactKindsNotGivenStatement reads, of the artifacts whose ids $1 holds (uuid[]), the id of
// each whose kind at the cut $2 (timestamptz) no record gives (reason E, kindEvidence): one that
// held bytes then with no record of whether they were a file or an image, to which the artifacts
// shadow gives the kind file, and one that may have been a document then or not, to which it
// gives the row's kind, a document. What an answer leaves out of each is api's
// documentsAtTheCut's to name. The statement names each table by its schema, so the store's
// binding at a cut does not read a shadow in its place (Bind).
var ArtifactKindsNotGivenStatement = `select a.id::text from public.artifacts a
	where a.id = any($1::uuid[]) and ` + kindEvidence("$2::timestamptz") + ` in ('bytes', 'unknown')`

// artifactDeletedTypes are the events that mark a document deleted and live again: its delete's
// artifact.removed and its restore's artifact.restored (api/artifact_removal.go), each naming the
// document in its payload (artifact.id). The predicate of the partial index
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
// count as they stood at the cut.
//   - deleted_at and deleted_by: the created_at and the actor of the document's newest
//     artifact.removed or artifact.restored at or before the cut, by id, where that event is
//     artifact.removed, and null where it is artifact.restored. The delete writes the row's
//     deleted_at at its transaction's now() and deleted_by as the actor it appends
//     artifact.removed under, in the transaction that appends that event, so the event's
//     created_at and actor are the mark the row held from then until its restore, and the restore
//     clears it in the transaction that appends artifact.restored. A delete and a restore of one
//     document each hold its owner's lock, so their events' ids are in the order they committed.
//     One read of the events (the lateral mark) gives both columns and decides the row: a
//     document with neither event at or before the cut had not been deleted by then, and the
//     table held no row of it, as it holds none of a document never deleted.
//   - delete_count: the document's artifact.removed events at or before the cut. Each delete adds
//     one to the row's count in the transaction that appends its artifact.removed, a second delete
//     of a deleted document appends none and adds none, and the restore changes no count. It is a
//     scalar subquery of the select list, as issueClaimAt is, so a statement that reads only the
//     mark reads no more events for it.
//
// The events are read only for a document that holds a row of the table now. The delete inserts
// the row in the transaction that appends the document's first artifact.removed, and nothing but
// the removal of the document's artifacts row deletes it, so a document with no row has no
// artifact.removed in the log and is live at every cut. A statement that joins this shadow for
// such a document reads one probe of the table's primary key and no event: a statement that tests
// the mark for each row it reads, as the meaning arm of a search at a cut does for each window it
// checks (api's searchAsOfMeaningBody), reads no block of events for a document never deleted
// (api.TestASearchAtACutReadsNoMoreBlocksPerArmThanThePresent).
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
// orders the union by the same order and limits it to one row, because the plan depends on it.
// For a document whose owner holds 500 events after its retirement, with the outer order and
// limit Postgres reads the role read's arms as a Merge Append of their ordered index scans, and
// reads 2 rows of the owner's events: the owner's first event and the retirement. Without them,
// it reads the issue's arm through a bitmap scan of events_issue_activity (issue_key, created_at),
// which leaves out issue.created, so it fetches the 501 other events of the owner, filters 500 of
// them out and sorts the one left: 501 rows. With an order and a limit above the union and none
// in the arms, it reads 501 and 502 rows.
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
