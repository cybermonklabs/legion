package recipients

import "strconv"

// MaxDepth bounds every walk along comments.reply_to, up to a thread's root and down from it, so a
// malformed cycle (comments.reply_to has no acyclicity constraint) ends at the bound rather than
// spinning the recursive query.
const MaxDepth = 32

var maxDepthSQL = strconv.Itoa(MaxDepth)

const (
	// HowExplicit is a session that follows the thread by its own link (ThreadFollows, the PUT of
	// /api/v1/comments/{id}/followers/{session_id}), whether or not it also wrote there, the
	// thread's document credits it or the issue's spec credits it.
	HowExplicit = "explicit"
	// HowWriter is a session that wrote a comment in the thread and recorded no follow of it.
	HowWriter = "writer"
	// HowDocument is a session the thread's document credits alone.
	HowDocument = "document"
	// HowSpec is a session the primary document (the spec) of the comment's issue credits and
	// that none of the three above names (PrimaryDocumentAuthors). It is listed only while that
	// issue has no route and no session claimant (ReachesSpecCredits), since delivery reaches it
	// only then.
	HowSpec = "spec"
)

// SessionListsIndex is the index by which DocumentCreditsSQL visits each list of sessions that a
// document's versions name once (migration 20270101173000). A table over the store's bound gets it
// from a background job after the release serves, and without it each step of the walk reads every
// version left, so the walk runs only once the catalog reads the index valid. Its first key is
// uuid_send(artifact_id) and the walk names a document by that alone, since no other index has it:
// named by artifact_id, the walk could take the index by document and number instead, and did where
// most documents have one version. A role that the row policies hold reads every version too: under a
// policy Postgres takes only leakproof functions as an index condition, and uuid_send is not one, so
// each step of the walk would read the whole table.
const SessionListsIndex = "artifact_versions_session_lists"

const (
	versionSessions     = `jsonb_path_query_array(v.authors, '$[*] ? (@.kind == "session").id')`
	versionSessionsHash = `md5((` + versionSessions + `)::text)::uuid`
	nextSessionList     = `select ` + versionSessionsHash + ` as hash, v.number, ` + versionSessions + ` as sessions
			from artifact_versions v
			where uuid_send(v.artifact_id) = `
	firstByHash = `
			order by ` + versionSessionsHash + `, v.number
			limit 1`
)

// DocumentCreditsSQL is the body of a CTE that lists, for each row of a relation
// documents(key, artifact_id) in scope, every session that document credits: the one that created it
// (artifacts.created_by) and every one a version lists (artifact_versions.authors). Each row has
// the key, the session's id and a rank: the creator first, then the versions in number order, and
// each version's sessions in its list's order. An artifact that is not a document credits no one.
// A person has no Envoy topic, so people are left out, and so is a session credit with no id.
//
// Thousands of versions can name the same few sessions, so lists visits each different list once,
// at the first version that has it, by SessionListsIndex. Until that index stands, and under the row
// policies, the last arm reads every version. A version's authors are a JSON array, or JSON null where a writer encoded a
// nil list, which every Go reader of the column decodes as no authors; that arm reads null the same
// way rather than failing on jsonb_array_elements' refusal of a scalar.
const DocumentCreditsSQL = `
	with recursive index_stands as (
		select exists (
			select from pg_catalog.pg_index
			where indexrelid = to_regclass('public.` + SessionListsIndex + `') and indisvalid
		) and not pg_catalog.row_security_active('public.artifact_versions') as valid
	),
	lists as (
		select d.key, a.id as artifact_id, list.hash, list.number, list.sessions
		from documents d
		join artifacts a on a.id = d.artifact_id and a.kind = 'doc'
		cross join lateral (
			` + nextSessionList + `uuid_send(a.id)` + firstByHash + `
		) list
		where (select valid from index_stands)
		union all
		select l.key, l.artifact_id, list.hash, list.number, list.sessions
		from lists l
		cross join lateral (
			` + nextSessionList + `uuid_send(l.artifact_id) and ` + versionSessionsHash + ` > l.hash` + firstByHash + `
		) list
	)
	select d.key, a.created_by->>'id' as session_id, array[1, 0, 0]::bigint[] as rank
	from documents d
	join artifacts a on a.id = d.artifact_id and a.kind = 'doc'
	where a.created_by->>'kind' = 'session' and a.created_by->>'id' <> ''
	union all
	select l.key, credit.session_id, array[1, l.number, credit.position]::bigint[]
	from lists l
	cross join lateral jsonb_array_elements_text(l.sessions) with ordinality as credit(session_id, position)
	where credit.session_id <> ''
	union all
	select d.key, credit.author->>'id', array[1, v.number, credit.position]::bigint[]
	from documents d
	join artifacts a on a.id = d.artifact_id and a.kind = 'doc'
	join artifact_versions v on v.artifact_id = a.id
	cross join lateral jsonb_array_elements(nullif(v.authors, 'null'::jsonb))
		with ordinality as credit(author, position)
	where not (select valid from index_stands)
		and credit.author->>'kind' = 'session' and credit.author->>'id' <> ''
`

// ThreadFollows reads the sessions that follow the thread of the root comment root (a text
// expression of its id) or left it: each row is a session's id (session_id), whether it follows
// (follows) and since when (since). That is the session's newest followed_by link from the
// comment, and a leave is such a link taken back, which a read of the links that stand
// (graphstore.CurrentOut) leaves out. A session that only wrote in the thread has no link.
// Without the offset, the planner can use a caller's condition on the session and read every link
// to that session instead of the few links from the comment.
func ThreadFollows(root string) string {
	return `select distinct on (link.to_id) link.to_id as session_id, link.asserted as follows, link.at as since
		from graph_tuples link
		where link.from_kind = 'comment' and link.from_id = ` + root + `
		  and link.kind = 'followed_by' and link.to_kind = 'session'
		order by link.to_id, link.seq desc offset 0`
}

// threadUp is the CTE up: each comment of comments (a uuid[] expression), as key, with itself and
// the comments above it in its thread, to MaxDepth.
func threadUp(comments string) string {
	return `up as (
		select c.id as key, c.id, c.reply_to, c.anchor, c.artifact_id, 0 as depth
		from comments c
		where c.id = any(` + comments + `)
		union
		select u.key, c.id, c.reply_to, c.anchor, c.artifact_id, u.depth + 1
		from up u
		join comments c on c.id = u.reply_to
		where u.depth < ` + maxDepthSQL + `
	)`
}

// Recipients reads the sessions a person's reply under each comment of comments (a uuid[]
// expression) reaches by the comment's thread, to MaxDepth. Each row is the comment's id,
// a session's id and how the session follows the thread (HowExplicit, HowWriter, HowDocument). The
// walk up (up) finds each comment's thread root. comments.reply_to has no acyclicity constraint,
// so the walk unions on the visited row and stops at the depth bound: a cycle then has no
// reply_to-is-null row and gives no root, rather than spinning. The walk down (thread) reads every
// comment under that root, to the same depth, for legacy nested rows. The thread's members are
// both walks' comments, so a cycle still reaches the authors of the comments the walk up visited,
// the replied-to comment's among them. The thread's document is the root's anchor's artifact, or
// the root's own artifact for a comment on a whole project artifact, since a reply carries no
// anchor.
//
// The rows of one comment come in this order: every session that wrote a comment in the thread
// (its root's writer first, then each reply's in the order it was written), then every session
// the thread's document credits (DocumentCreditsSQL; none when the thread is on no document),
// then every session that follows the thread and is neither, in the order the follows were made;
// each once. A member of the thread ranks array[0, ...] and a credit of the document
// array[1, ...], and the group's min(rank) decides, so a session that is both comes out a writer.
// A Postgres array is 1-indexed, so that first element is (min(rank))[1].
//
// A session that left the thread is still read here: Leaves reads who left. People are left out,
// and so is a comment that has no row.
func Recipients(comments string) string {
	return `
	with recursive
	` + threadUp(comments) + `,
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
		where t.depth < ` + maxDepthSQL + `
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
		select m.key, c.author->>'id' as session_id,
			array[0, row_number() over (partition by m.key order by c.reply_to is null desc, c.created_at, c.id), 0]::bigint[] as rank
		from members m
		join comments c on c.id = m.id
		where c.author->>'kind' = 'session' and c.author->>'id' <> ''
		union all
		select key, session_id, rank from credits
	),
	found as (
		select key, session_id, min(rank) as rank
		from credited
		group by key, session_id
	),
	followed as (
		select r.key, f.session_id, f.since
		from roots r
		cross join lateral (` + ThreadFollows("r.id::text") + `) f
		where f.follows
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
}

// Leaves reads, for each comment of comments (a uuid[] expression), the sessions whose leave of
// its thread stands, to MaxDepth; each row is the comment's id and a session's id. The
// walk up (up) finds each comment's thread root, as Recipients' does, and a leave is a session's
// link from that root (ThreadFollows, the DELETE of
// /api/v1/comments/{id}/followers/{session_id}) that no comment of the session in the thread, read
// down from the root to the same depth, is later than: such a comment rejoins the thread, as a
// reply to an ask follows the ask. The walk down (below) and the read of its comments (written)
// run once for each root that a leave is recorded on, not once for each leave, since a thread can
// hold many leavers and many replies: written is materialized, as Postgres would otherwise inline
// it into the rejoin test and read the comments again for each leave. The two times are written on
// one clock (clock_timestamp()), and a tie keeps the leave, as the API reads it
// (threadFollowState.leaveStands). It reads no document credit, so no row a credit read refuses
// can fail it.
func Leaves(comments string) string {
	return `
	with recursive
	` + threadUp(comments) + `,
	left_thread as (
		select u.key, u.id as root, f.session_id, f.since
		from up u
		cross join lateral (` + ThreadFollows("u.id::text") + `) f
		where u.reply_to is null and not f.follows
	),
	below as (
		select l.root, l.root as id, 0 as depth
		from (select distinct root from left_thread) as l
		union
		select b.root, c.id, b.depth + 1
		from below b
		join comments c on c.reply_to = b.id
		where b.depth < ` + maxDepthSQL + `
	),
	written as materialized (
		select b.root, c.author->>'id' as session_id, c.created_at
		from below b
		join comments c on c.id = b.id
		where c.author->>'kind' = 'session'
	)
	select l.key::text, l.session_id
	from left_thread l
	where not exists (
		select 1
		from written w
		where w.root = l.root and w.session_id = l.session_id and w.created_at > l.since
	)
	order by 1, 2
`
}

// IssueSessionClaimantSQL is the id of the session that holds the claim of the issue aliased i,
// or the empty string where none does: an issue nobody claims, or one a person claims, since a
// person has no Envoy topic.
const IssueSessionClaimantSQL = `coalesce(case when i.claimed_by ->> 'kind' = 'session' then i.claimed_by ->> 'id' end, '')`

// ReachesSpecCredits reports whether a person's comment on an issue, or a question that names
// nobody to answer it, reaches the sessions the issue's primary document credits
// (PrimaryDocumentAuthors), given the issue's route and its session claimant
// (IssueSessionClaimantSQL): only where the issue has neither, since the holder of either hears it
// in their place.
func ReachesSpecCredits(route *string, claimant string) bool {
	return claimant == "" && (route == nil || *route == "")
}

// PrimaryDocumentAuthors reads the sessions the primary document (the spec) of each issue of
// issues (a text[] expression of issue keys) credits (DocumentCreditsSQL). Each row is the issue's
// key and a session's id: the document's creator first, then each version's authors, each once.
// People, and session credits with no id, are left out. The documents are the
// issues' primary artifacts (artifacts.is_primary, one per issue at most), so an issue with no
// primary document has no row.
func PrimaryDocumentAuthors(issues string) string {
	return `
	with documents as (
		select issue_key as key, id as artifact_id
		from artifacts
		where issue_key = any(` + issues + `) and is_primary
	),
	credited as (` + DocumentCreditsSQL + `)
	select key, session_id
	from credited
	group by key, session_id
	order by key, min(rank)
`
}

// DocumentSessionAuthors reads the sessions each document of artifacts (a uuid[] expression)
// credits (DocumentCreditsSQL): each row is the document's id and a session's id, the creator
// first, then each version's authors, each once. People, and session credits with no id, are left
// out; an artifact that is not a document has no row.
func DocumentSessionAuthors(artifacts string) string {
	return `
	with documents as (
		select id as key, id as artifact_id
		from unnest(` + artifacts + `) as id
	),
	credited as (` + DocumentCreditsSQL + `)
	select key::text, session_id
	from credited
	group by key, session_id
	order by key, min(rank)
`
}

// Followers reads the followers of each ask of asks (a uuid[] expression) from rows, the select of
// the rows of asks' followers (Rules.AskFollowers): each row is the ask's id and a session's id,
// each ask's in the order the sessions followed it.
func Followers(rows, asks string) string {
	return `
		select ask_id::text, session_id from ` + rows + ` f
		where ask_id = any(` + asks + `)
		order by ask_id, since, session_id
	`
}

// WithdrawnAnswers reads, for each take-back of takeBacks (a bigint[] expression of event ids), the
// ask.answered event that gave the answer it takes back. A take-back is an ask.opened whose
// withdrawn_answer is an object, and the event that gave its answer is the ask's latest
// ask.answered before it whose answer has the same user and the same at, compared as times, so
// that two spellings of one time match; an at that is no time matches nothing. Each row is the
// take-back's id, the id of the answer's event, and the targets the answer's text named
// (named_targets), its strings in their order. A take-back that no ask.answered event gave has no
// row.
func WithdrawnAnswers(takeBacks string) string {
	return `
		select t.id, answered.id, array(
			select named.value #>> '{}'
			from jsonb_array_elements(case when jsonb_typeof(answered.payload->'named_targets') = 'array'
			                               then answered.payload->'named_targets' else '[]'::jsonb end)
			     with ordinality as named (value, rank)
			where jsonb_typeof(named.value) = 'string'
			order by named.rank)
		from events t
		cross join lateral (
			select a.id, a.payload from events a
			where a.type = 'ask.answered' and a.payload->>'id' = t.payload->>'id' and a.id < t.id
			  and a.payload->'answer'->>'user' = t.payload->'withdrawn_answer'->>'user'
			  and ` + timeOf("a.payload->'answer'->>'at'") + ` = ` + timeOf("t.payload->'withdrawn_answer'->>'at'") + `
			order by a.id desc
			limit 1
		) as answered
		where t.id = any(` + takeBacks + `) and t.type = 'ask.opened'
		  and jsonb_typeof(t.payload->'withdrawn_answer') = 'object'
	`
}

// timeOf reads text as a timestamptz, or null where it is no time, so that no stored value can
// fail the statement that reads it.
func timeOf(text string) string {
	return `(case when pg_input_is_valid(` + text + `, 'timestamptz') then (` + text + `)::timestamptz end)`
}

// AnswerReached reads whom the ask.answered event answered (a bigint expression) was recorded
// reaching by the issue's route, its claimant and the ask's followers: each row is one of its
// event_recipients rows of those reasons, its kind, addressee, reason and place. A row at a
// negative place, a copy that a mention decided, says nothing of those three, and neither does a
// row that the catch-up pass wrote (published); both are left out.
//
// A role's row of the route or of an answer party that names the session the role's copy reached
// (event_recipients.holder, which the outbox writes at its record) adds a row of that session, of
// the role row's reason and place: the take-back reaches the session that had the answer, whoever
// holds the role by then, beside the role itself. A role's row that names no session adds none, and
// its take-back goes to the role alone, to whoever holds it then: the row of an answer sent before
// the column, of a copy kept for the role's next holder or skipped, or of one whose record the
// outbox did not write because its process stopped between the send and the record.
func AnswerReached(answered string) string {
	return `
		select addressee_kind, addressee, reason, place from event_recipients
		where event_id = ` + answered + ` and reason in ('route', 'claimant', 'follower') and place > 0
		union all
		select 'session', holder, reason, place from event_recipients
		where event_id = ` + answered + ` and addressee_kind = 'role' and holder is not null
		  and reason in ('route', 'answer-party') and place > 0
	`
}

// RootCommentAuthors reads, for each comment of comments (a uuid[] expression), its thread root's
// author: the walk up its reply_to chain to the comment humans reply under, to MaxDepth.
// Each row is the comment's id and the root's author JSON. comments.reply_to has no acyclicity
// constraint, so the walk unions on the visited row and stops at the depth bound: a cycle then
// finds no reply_to-is-null row and gives no row rather than spinning.
func RootCommentAuthors(comments string) string {
	return `
		with recursive chain as (
			select id as start, id, reply_to, author, 0 as depth
			from comments where id = any(` + comments + `)
			union
			select h.start, c.id, c.reply_to, c.author, h.depth + 1
			from comments c join chain h on c.id = h.reply_to
			where h.depth < ` + maxDepthSQL + `
		)
		select start::text, author
		from chain
		where reply_to is null
		order by start, depth
	`
}

// MessageAuthors reads the author of each message of messages (a uuid[] expression) from the comment
// of the same id, which each message is stored as: each row is the message's id and its author JSON,
// and a message that does not exist has no row.
func MessageAuthors(messages string) string {
	return `select id::text, author from comments where id = any(` + messages + `)`
}
