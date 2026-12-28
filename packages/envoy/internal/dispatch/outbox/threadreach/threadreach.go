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
