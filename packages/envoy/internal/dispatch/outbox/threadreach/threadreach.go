// Package threadreach holds the statements that read whom a person's later reply in a comment
// thread reaches by the thread itself: the sessions that wrote in it, the sessions its document
// credits and the sessions that follow it (RecipientsQuery), less the sessions whose leave of it
// stands (LeavesQuery), and the bound every walk of a thread stops at (MaxDepth). The outbox runs
// them to deliver a reply (internal/dispatch/outbox), and the API runs them to list a thread's
// followers (GET /api/v1/comments/{id}/followers, internal/dispatch/api), so the list names what a
// reply reaches. It imports neither package: the outbox's tests import the API.
package threadreach

// MaxDepth bounds every walk along comments.reply_to, up to a thread's root and down from it, so a
// malformed cycle (comments.reply_to has no acyclicity constraint) ends at the bound rather than
// spinning the recursive query.
const MaxDepth = 32

// How a session follows a thread, as RecipientsQuery's third column names it.
const (
	// HowExplicit is a session whose recorded follow of the thread names it
	// (comment_thread_follows.follows, the PUT of /api/v1/comments/{id}/followers/{session_id}),
	// whether or not it also wrote there or the thread's document credits it.
	HowExplicit = "explicit"
	// HowWriter is a session that wrote a comment in the thread and recorded no follow of it.
	HowWriter = "writer"
	// HowDocument is a session the thread's document credits alone.
	HowDocument = "document"
)

// DocumentCreditsSQL is the body of a CTE that lists, for each row of a relation
// documents(key, artifact_id) in scope, every actor that document credits: the one that created it
// (artifacts.created_by) and every one a version lists (artifact_versions.authors). Each row has
// the key, the author's actor JSON and a rank: the creator first, then the versions in number
// order, and each version's authors in its list's order. An artifact that is not a document
// credits no one. A version's authors are a JSON array, or JSON null where a writer encoded a nil
// list, which every Go reader of the column decodes as no authors; the CTE reads null the same way
// rather than failing on jsonb_array_elements' refusal of a scalar. Every read of a document's
// credits reads it (RecipientsQuery, and the outbox's reads of a document's and of an issue's
// primary document's credits), so a document credits the same sessions for each.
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
// by the comment's thread, $2 being MaxDepth. Each row is the comment's id, a session's id and how
// the session follows the thread (HowExplicit, HowWriter, HowDocument). The walk up (up) finds
// each comment's thread root. comments.reply_to has no acyclicity constraint, so the walk unions on
// the visited row and stops at the depth bound: a cycle then has no reply_to-is-null row and gives
// no root, rather than spinning. The walk down (thread) reads every comment under that root, to the
// same depth, for legacy nested rows. The thread's members are both walks' comments, so a cycle
// still reaches the authors of the comments the walk up visited, the replied-to comment's among
// them. The thread's document is the root's anchor's artifact, or the root's own artifact for a
// comment on a whole project artifact, since a reply carries no anchor.
//
// The rows of one comment come in this order: every session that wrote a comment in the thread
// (its root's writer first, then each reply's in the order it was written), then every session
// the thread's document credits (DocumentCreditsSQL; none when the thread is on no document),
// then every session that follows the thread and is neither, in the order the follows were made;
// each once. A member of the thread ranks array[0, ...] and a credit of the document
// array[1, ...], and the group's min(rank) decides, so a session that is both comes out a writer.
// A Postgres array is 1-indexed, so that first element is (min(rank))[1].
//
// A session that left the thread is still read here: LeavesQuery reads who left. People are left
// out (SessionCreditSQL), and so is a comment that has no row.
const RecipientsQuery = `
	with recursive
	up as (
		select c.id as key, c.id, c.reply_to, c.anchor, c.artifact_id, 0 as depth
		from comments c
		where c.id = any($1::uuid[])
		union
		select u.key, c.id, c.reply_to, c.anchor, c.artifact_id, u.depth + 1
		from up u
		join comments c on c.id = u.reply_to
		where u.depth < $2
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
	)
	select coalesce(found.key, followed.key)::text,
		coalesce(found.session_id, followed.session_id),
		case
			when followed.session_id is not null then '` + HowExplicit + `'
			when (found.rank)[1] = 0 then '` + HowWriter + `'
			else '` + HowDocument + `'
		end as how
	from found
	full join followed on followed.key = found.key and followed.session_id = found.session_id
	order by 1, found.rank nulls last, followed.since, 2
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
