package threadreach

const MaxDepth = 32

const (
	HowExplicit = "explicit"
	HowWriter   = "writer"
	HowDocument = "document"
	HowSpec     = "spec"
)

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

const SessionCreditSQL = `author->>'kind' = 'session' and coalesce(author->>'id', '') <> ''`

// threadMembersSQL is the CTEs of the thread that each comment of the ids $1 stands in, as key: its first comment (roots),
// with the document that the comment is on, and every comment of it (members).
const threadMembersSQL = `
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
	),`

const RecipientsQuery = `
	with recursive` + threadMembersSQL + `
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

// LeavesQuery carries each comment's author and time down the thread. A second read of the comments by the ids of the walk can become a read of all comments,
// since PostgreSQL cannot know how many replies a comment has.
const LeavesQuery = `
	with recursive
	up as (
		select c.id as key, c.id, c.reply_to, c.author, c.created_at, 0 as depth
		from comments c
		where c.id = any($1::uuid[])
		union
		select u.key, c.id, c.reply_to, c.author, c.created_at, u.depth + 1
		from up u
		join comments c on c.id = u.reply_to
		where u.depth < $2
	),
	left_thread as (
		select u.key, u.id as root, u.author, u.created_at, f.session_id, f.since
		from up u
		join comment_thread_follows f on f.comment_id = u.id and not f.follows
		where u.reply_to is null
	)
	select l.key::text, l.session_id
	from left_thread l
	where not exists (
		with recursive below as (
			select l.root as id, l.author, l.created_at, 0 as depth
			union
			select c.id, c.author, c.created_at, b.depth + 1
			from below b
			join comments c on c.reply_to = b.id
			where b.depth < $2
		)
		select 1
		from below b
		where b.author->>'kind' = 'session' and b.author->>'id' = l.session_id
		  and b.created_at > l.since
	)
	order by 1, 2
`

const IssueSessionClaimantSQL = `coalesce(case when i.claimed_by ->> 'kind' = 'session' then i.claimed_by ->> 'id' end, '')`

func ReachesSpecCredits(route *string, claimant string) bool {
	return claimant == "" && (route == nil || *route == "")
}

// ReasonsQuery reads, for the thread of each comment of the ids $1, every entry that a session is named for in the list of
// the sessions that the thread reaches: the comment, the session, how the entry names it, the actor that wrote the entry,
// and the place that it gives the session in that list. A session's entries stand in the order in which the list prefers
// their how. $3 holds for each comment the time at which its thread is read, or null for now; credits are those of now. Of
// a session that has left the thread only later entries count, and of those only a follow and a comment, because a credit
// does not bring it back.
//
// comment_thread_follows holds the last choice of each session, but not who made it. Its event does, whose created_at is
// the start of the transaction that set the row's since by the clock. So the event is looked for in the minute before, and
// only where that holds none, as after a long wait for a lock, among all the events of the thread's issue or document. A
// choice that has been replaced since is read from those too. A follow without an event has no entry here.
var ReasonsQuery = `
	with recursive` + threadMembersSQL + `
	asked as (
		select a.key, coalesce(a.at, 'infinity') as at
		from unnest($1::uuid[], $3::timestamptz[]) a(key, at)
	),
	choosers as (
		select r.key, r.id::text as comment_id, f.session_id, f.follows, f.since, f.since - interval '1 minute' as made_after,
			asked.at, root.issue_key, root.artifact_id as document_id, root.created_at as thread_began
		from roots r
		join asked on asked.key = r.key
		join comments root on root.id = r.id
		join comment_thread_follows f on f.comment_id = r.id
	),
	choices as (
		select f.key, f.comment_id, f.session_id, f.follows, f.since, coalesce(near.id, far.id) as event,
			coalesce(near.actor, far.actor) as actor, f.issue_key, f.document_id, f.thread_began
		from choosers f
		left join lateral (
			select e.id, e.actor
			from public.events e
			where e.created_at >= f.made_after and e.created_at <= f.since and e.type = 'thread.follower_added'
			  and e.payload->>'comment_id' = f.comment_id and e.payload->>'session_id' = f.session_id
			order by e.created_at desc, e.id desc
			limit 1
		) near on f.follows
		left join lateral (
			select e.id, e.actor
			from (
				select e.id, e.type, e.actor
				from (` + choiceEventsSQL("f") + `) e
				where near.id is null and f.follows
				  and e.payload->>'comment_id' = f.comment_id and e.payload->>'session_id' = f.session_id
				order by e.id desc
				limit 1
			) e
			where e.type = 'thread.follower_added'
		) far on true
		where f.since <= f.at
		union all
		select f.key, f.comment_id, f.session_id, made.type = 'thread.follower_added', made.created_at, made.id, made.actor,
			f.issue_key, f.document_id, f.thread_began
		from choosers f
		cross join lateral (
			select e.id, e.type, e.created_at, e.actor
			from (` + choiceEventsSQL("f") + `) e
			where e.payload->>'comment_id' = f.comment_id and e.payload->>'session_id' = f.session_id and e.created_at <= f.at
			order by e.id desc
			limit 1
		) made
		where f.since > f.at
	),
	document_credits as (
		with documents as (
			select key, artifact_id from roots where artifact_id is not null
		)` + DocumentCreditsSQL + `
	),
	spec_credits as (
		with documents as (
			select r.key, a.id as artifact_id
			from roots r
			join comments c on c.id = r.id
			join issues i on i.key = c.issue_key
			join artifacts a on a.issue_key = i.key and a.is_primary
			where coalesce(i.route, '') = '' and ` + IssueSessionClaimantSQL + ` = ''
		)` + DocumentCreditsSQL + `
	),
	entries as (
		select key, session_id, '` + HowExplicit + `' as how, actor as author, array[2, event, 0]::bigint[] as rank
		from choices
		where follows and event is not null
		union all
		select w.key, w.author->>'id', '` + HowWriter + `', w.author, w.rank
		from (
			select m.key, c.author, c.created_at,
				array[0, row_number() over (partition by m.key order by c.reply_to is null desc, c.created_at, c.id), 0]::bigint[] as rank
			from members m
			join comments c on c.id = m.id
		) w
		join asked on asked.key = w.key
		left join choices f on f.key = w.key and f.session_id = w.author->>'id'
		where ` + SessionCreditSQL + ` and w.created_at <= asked.at and (f.session_id is null or w.created_at > f.since)
		union all
		select credit.key, credit.author->>'id', credit.how, credit.author, credit.rank
		from (
			select key, '` + HowDocument + `' as how, author, rank from document_credits
			union all
			select key, '` + HowSpec + `', author, array[3, rank[2], rank[3]] from spec_credits
		) credit
		left join choices f on f.key = credit.key and f.session_id = credit.author->>'id'
		where ` + SessionCreditSQL + ` and (f.session_id is null or f.follows and not exists (
			select 1
			from (` + choiceEventsSQL("f") + `) e
			where e.type = 'thread.follower_removed' and (f.event is null or e.id < f.event)
			  and e.payload->>'comment_id' = f.comment_id and e.payload->>'session_id' = f.session_id
		))
	)
	select key::text, session_id, how, author, row_number() over (order by rank)
	from entries
	order by array_position(array['` + HowExplicit + `', '` + HowWriter + `', '` + HowDocument + `', '` + HowSpec + `'], how), rank
`

// ChoicesQuery reads each time that the session $2 was made to follow or to leave the thread of the first comment $1,
// oldest first, from the events of the thread's issue or document.
var ChoicesQuery = `
	select e.type = 'thread.follower_added', e.created_at, e.actor
	from (select c.issue_key, c.artifact_id as document_id, c.created_at as thread_began from comments c where c.id = $1) f
	cross join lateral (` + choiceEventsSQL("f") + `) e
	where e.payload->>'comment_id' = $1::uuid::text and e.payload->>'session_id' = $2
	order by e.id
`

// choiceEventsSQL is the select of the events that change who follows a comment thread, among those of the issue or the
// document that thread names since the thread began. The caller tests which thread each is of.
func choiceEventsSQL(thread string) string {
	of := func(owner string) string {
		return `(
				select e.id, e.type, e.created_at, e.actor, e.payload
				from public.events e
				where ` + owner + ` and e.created_at >= ` + thread + `.thread_began
				  and e.type in ('thread.follower_added', 'thread.follower_removed')
				offset 0
			)`
	}
	return of(`e.issue_key = `+thread+`.issue_key`) + ` union all ` + of(`e.artifact_id = `+thread+`.document_id`)
}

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
