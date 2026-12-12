// Package threadreach holds the statements that read whom a person's later reply in a comment
// thread reaches by the thread itself: the sessions that wrote in it, the sessions its document
// credits and the sessions that follow it (RecipientsQuery), less the sessions whose leave of it
// stands (LeavesQuery), and the bound every walk of a thread stops at (MaxDepth). It also holds
// the rule by which a person's comment in any thread of an issue reaches the sessions the issue's
// spec credits, while the issue has no route and no session claimant (ReachesSpecCredits, over
// the claimant IssueSessionClaimantSQL reads), and the statement that reads those sessions
// (PrimaryDocumentAuthorsQuery). The outbox runs them to deliver a reply
// (internal/dispatch/outbox), and the API runs them to list a thread's followers (GET
// /api/v1/comments/{id}/followers, internal/dispatch/api), so the list names what a reply reaches
// by these rules. It imports neither package: the outbox's tests import the API.
package threadreach

// MaxDepth bounds each walk along comments.reply_to to at most this many reply steps.
// RecipientsQuery answers a chain this deep whole and reports each comment whose longer chain it
// cuts with a cut row.
// Its visited guard ends a cycle before it revisits a row.
// Root walks without that guard end a cycle at this bound and find no root.
const MaxDepth = 32

// How a session follows a thread: RecipientsQuery's third column names the first three, and the
// API names HowSpec for a row of PrimaryDocumentAuthorsQuery that no row of RecipientsQuery names.
const (
	// HowExplicit is a session whose recorded follow of the thread names it
	// (comment_thread_follows.follows, the PUT of /api/v1/comments/{id}/followers/{session_id}),
	// whether or not it also wrote there, the thread's document credits it or the issue's spec
	// credits it.
	HowExplicit = "explicit"
	// HowWriter is a session that wrote a comment in the thread and recorded no follow of it.
	HowWriter = "writer"
	// HowDocument is a session the thread's document credits alone.
	HowDocument = "document"
	// HowSpec is a session the primary document (the spec) of the comment's issue credits and
	// that none of the three above names (PrimaryDocumentAuthorsQuery). It is listed only while
	// that issue has no route and no session claimant (ReachesSpecCredits), since delivery
	// reaches it only then.
	HowSpec = "spec"
)

// DocumentCreditsSQL is the body of a CTE that lists, for each row of a relation
// documents(key, artifact_id) in scope, every actor that document credits: the one that created it
// (artifacts.created_by) and every one a version lists (artifact_versions.authors). Each row has
// the key, the author's actor JSON and a rank: the creator first, then the versions in number
// order, and each version's authors in its list's order. An artifact that is not a document
// credits no one. A version's authors are a JSON array, or JSON null where a writer encoded a nil
// list, which every Go reader of the column decodes as no authors; the CTE reads null the same way
// rather than failing on jsonb_array_elements' refusal of a scalar. Every read of a document's
// credits reads it (RecipientsQuery, PrimaryDocumentAuthorsQuery, and the outbox's read of a
// document's credits), so a document credits the same sessions for each.
const DocumentCreditsSQL = `
	select d.key, a.created_by as author, array[1, 0, 0]::bigint[] as rank
	from documents d
	join artifacts a on a.id = d.artifact_id and a.kind = 'doc'
	union all
	select d.key, credit.author, array[1, v.number, credit.position]::bigint[]
	from documents d
	join artifacts a on a.id = d.artifact_id and a.kind = 'doc'
	join artifact_versions v on v.artifact_id = a.id
	cross join lateral jsonb_array_elements(nullif(v.authors, 'null'::jsonb))
		with ordinality as credit(author, position)
`

// SessionCreditSQL keeps the credits that name a session by its id. A person has no Envoy topic,
// so people are left out, and so is a session credit with no id, which has no topic either.
const SessionCreditSQL = `author->>'kind' = 'session' and coalesce(author->>'id', '') <> ''`

// RecipientsQuery reads the sessions a person's reply under each comment of $1 (a uuid[]) reaches
// by the comment's thread, $2 being MaxDepth.
// Each recipient row is the comment's id, a session's id, how the session follows the thread
// (HowExplicit, HowWriter, HowDocument), and cut=false.
// Each comment whose walk the depth bound cut has one cut row: its id, null session and how, and
// cut=true.
// The walk up (up) finds each comment's thread root.
// The walk down (thread) reads every comment under that root, for legacy nested rows.
// The walk stops at two limits.
//
//   - The visited guard stops a cycle at its first repeat.
//     comments.reply_to has no acyclicity constraint, so the walk up carries the ids it has
//     visited and never steps onto one again (c.id <> all(u.visited)).
//     Each row also carries its depth, so another lap would otherwise be a row the union has not
//     seen and the walk would continue until the depth bound stopped it.
//     A cycle has no reply_to-is-null row and gives no root.
//     The walk down needs no visited guard: it starts from a root whose reply_to is null, and
//     each row it reaches replies to the row it came from, so it reaches no row twice.
//   - The depth bound stops a chain of replies that never repeats a row.
//     Neither walk takes more than $2 steps, so a chain that deep is answered whole and a longer
//     one is cut at the bound.
//     The walk up is cut when a row at the bound still replies to a row it has not visited
//     (reply_to <> all(visited)).
//     A row that replies to one already visited closes a cycle and cuts nothing.
//     The walk down is cut when a row at the bound has a reply.
//
// The thread's members are both walks' comments, so a cycle or a cut chain still reaches the
// authors of the comments the walk up visited, the replied-to comment's among them.
// The thread's document is the root's anchor's artifact, or the root's own artifact for a comment
// on a whole project artifact, since a reply carries no anchor.
//
// The recipient rows of one comment come in this order: every session that wrote a comment in the
// thread (its root's writer first, then each reply's in the order it was written), then every
// session the thread's document credits (DocumentCreditsSQL; none when the thread is on no
// document), then every session that follows the thread and is neither, in the order the follows
// were made; each once.
// A member of the thread ranks array[0, ...] and a credit of the document array[1, ...].
// The group's min(rank) decides, so a session that is both comes out a writer.
// A Postgres array is 1-indexed, so that first element is (min(rank))[1].
//
// A session that left the thread is still read here: LeavesQuery reads who left. People are left
// out (SessionCreditSQL), and so is a comment that has no row.
const RecipientsQuery = `
	with recursive
	up as (
		select c.id as key, c.id, c.reply_to, c.anchor, c.artifact_id, 0 as depth, array[c.id] as visited
		from comments c
		where c.id = any($1::uuid[])
		union
		select u.key, c.id, c.reply_to, c.anchor, c.artifact_id, u.depth + 1, u.visited || c.id
		from up u
		join comments c on c.id = u.reply_to
		where u.depth < $2 and c.id <> all(u.visited)
	),
	roots as (
		select key, id, coalesce((anchor->>'artifact_id')::uuid, artifact_id) as artifact_id
		from up
		where reply_to is null
	),
	thread as (
		select key, id, 0 as depth from roots
		union
		select t.key, c.id, t.depth + 1
		from thread t
		join comments c on c.reply_to = t.id
		where t.depth < $2
	),
	members as (
		select key, id from up
		union
		select key, id from thread
	),
	documents as (
		select key, artifact_id from roots where artifact_id is not null
	),
	credits as (
		` + DocumentCreditsSQL + `
	),
	credited as (
		select m.key, c.author,
			array[0, row_number() over (partition by m.key order by c.reply_to is null desc, c.created_at, c.id), 0]::bigint[] as rank
		from members m
		join comments c on c.id = m.id
		union all
		select key, author, rank from credits
	),
	found as (
		select key, author->>'id' as session_id, min(rank) as rank
		from credited
		where ` + SessionCreditSQL + `
		group by key, author->>'id'
	),
	followed as (
		select r.key, f.session_id, f.since
		from roots r
		join comment_thread_follows f on f.comment_id = r.id and f.follows
	),
	cuts as (
		select key from up where depth = $2 and reply_to is not null and reply_to <> all(visited)
		union
		select t.key from thread t
		where t.depth = $2 and exists (select 1 from comments c where c.reply_to = t.id)
	)
	select key::text, session_id, how, cut
	from (
		select coalesce(found.key, followed.key) as key,
			coalesce(found.session_id, followed.session_id) as session_id,
			case
				when followed.session_id is not null then '` + HowExplicit + `'
				when (found.rank)[1] = 0 then '` + HowWriter + `'
				else '` + HowDocument + `'
			end as how,
			false as cut, found.rank, followed.since
		from found
		full join followed on followed.key = found.key and followed.session_id = found.session_id
		union all
		select key, null, null, true, null, null
		from cuts
	) walked
	order by key, rank nulls last, since, session_id
`

// LeavesQuery reads, for each comment of $1 (a uuid[]), the sessions whose leave of its thread
// stands, $2 being MaxDepth; each row is the comment's id and a session's id. The walk up (up)
// finds each comment's thread root, as RecipientsQuery's does, and a leave is a session's choice
// recorded on that root (comment_thread_follows, the DELETE of
// /api/v1/comments/{id}/followers/{session_id}) that no comment of the session in the thread, read
// down from the root to the same depth, is later than: such a comment rejoins the thread, as a
// reply to an ask follows the ask. The two times are written on one clock (clock_timestamp()), and
// a tie keeps the leave, as the API reads it (threadFollowState.leaveStands). It reads no document
// credit, so no row a credit read refuses can fail it.
const LeavesQuery = `
	with recursive
	up as (
		select c.id as key, c.id, c.reply_to, 0 as depth
		from comments c
		where c.id = any($1::uuid[])
		union
		select u.key, c.id, c.reply_to, u.depth + 1
		from up u
		join comments c on c.id = u.reply_to
		where u.depth < $2
	),
	left_thread as (
		select u.key, u.id as root, f.session_id, f.since
		from up u
		join comment_thread_follows f on f.comment_id = u.id and not f.follows
		where u.reply_to is null
	)
	select l.key::text, l.session_id
	from left_thread l
	where not exists (
		with recursive below as (
			select l.root as id, 0 as depth
			union
			select c.id, b.depth + 1
			from below b
			join comments c on c.reply_to = b.id
			where b.depth < $2
		)
		select 1
		from below b
		join comments c on c.id = b.id
		where c.author->>'kind' = 'session' and c.author->>'id' = l.session_id
		  and c.created_at > l.since
	)
	order by 1, 2
`

// IssueSessionClaimantSQL is the id of the session that holds the claim of the issue aliased i,
// or the empty string where none does: an issue nobody claims, or one a person claims, since a
// person has no Envoy topic. The outbox's batch read takes each event's claimant from it
// (readBatchSQL), and the API reads the claim of a comment's issue through it to list the
// thread's followers, so both decide ReachesSpecCredits over one reading of the claim.
const IssueSessionClaimantSQL = `coalesce(case when i.claimed_by ->> 'kind' = 'session' then i.claimed_by ->> 'id' end, '')`

// ReachesSpecCredits reports whether a person's comment on an issue reaches the sessions the
// issue's primary document credits (PrimaryDocumentAuthorsQuery), given the issue's route and its
// session claimant (IssueSessionClaimantSQL): only where the issue has neither, since the holder
// of either hears the comment in their place. The outbox asks it of each comment event
// (takesPrimaryAuthors), and the API asks it of the comment whose thread's followers it lists.
func ReachesSpecCredits(route *string, claimant string) bool {
	return claimant == "" && (route == nil || *route == "")
}

// PrimaryDocumentAuthorsQuery reads the sessions the primary document (the spec) of each issue of
// $1 (a text[] of issue keys) credits (DocumentCreditsSQL). Each row is the issue's key and a
// session's id: the document's creator first, then each version's authors, each once. People, and
// session credits with no id, are left out (SessionCreditSQL). The documents are the issues'
// primary artifacts (artifacts.is_primary, one per issue at most), so an issue with no primary
// document has no row. The outbox runs it for the issues of a batch whose comments
// ReachesSpecCredits admits (loadPrimaryDocumentAuthors), and the API for the issue of a comment
// whose thread's followers it lists (HowSpec).
const PrimaryDocumentAuthorsQuery = `
	with documents as (
		select issue_key as key, id as artifact_id
		from artifacts
		where issue_key = any($1::text[]) and is_primary
	),
	credited as (` + DocumentCreditsSQL + `)
	select key, author->>'id'
	from credited
	where ` + SessionCreditSQL + `
	group by key, author->>'id'
	order by key, min(rank)
`
