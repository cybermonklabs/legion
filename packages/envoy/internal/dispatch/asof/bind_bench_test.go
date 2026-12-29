package asof_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
)

var benchmarkStatements = []string{
	`select a.id, a.issue_key, a.question from asks a where a.state = 'open' order by a.created_at, a.id`,
	`select i.key, i.status, i.rank from issues i
				where ($1 = '' or i.project_key = $1) and (not $2::boolean or i.closed_at is null)
				order by i.rank asc, i.created_at asc, i.key asc`,
	`select exists(select 1 from people where email = $1)`,
	`
	with recursive subjects as (select $1::text as key), priority_resolved_chain as (
		select s.key as start, i.key, i.parent_key, i.priority, 0 as depth
		from subjects s join issues i on i.key = s.key
		union all
		select c.start, p.key, p.parent_key, p.priority, c.depth + 1
		from priority_resolved_chain c join issues p on p.key = c.parent_key
		where c.priority is null and c.depth < 32
	), priority_resolved as (
		select c.start as key, max(c.priority) as priority,
		       max(c.key) filter (where c.depth > 0) as source
		from priority_resolved_chain c
		where c.priority is not null
		group by c.start
	)
	select i.priority, i.parent_key, priority_resolved.priority, priority_resolved.source,
	       i.project_key, p.visibility = 'private', p.proven_sessions
	from issues i
	join projects p on p.key = i.project_key
	left join priority_resolved on priority_resolved.key = i.key
	where i.key = $1`,
	`
		with recursive
	direct_roots as (
		select id as root_id, substr(target, length('session:') + 1) as session_id
		from messages
		where issue_key is null and in_reply_to is null and target like 'session:%'
		  and author->>'kind' = 'user' and lower(author->>'id') = $1
		  and ($3::text is null or target = 'session:' || $3::text)
	),
	direct_thread as (
		select m.id, m.author, m.created_at, direct_roots.root_id, direct_roots.session_id
		from messages m join direct_roots on m.in_reply_to = direct_roots.root_id
		union all
		select m.id, m.author, m.created_at, direct_thread.root_id, direct_thread.session_id
		from messages m join direct_thread on m.in_reply_to = direct_thread.id
	),
	-- $1 (canonical) keys user_agent_read and $2 (raw) keys user_agent_state: the deliberate
	-- asymmetry between 0048's convention and 0033's, which nothing here is free to swap. Swapping
	-- them is caught by TestAViewersRepliesCountAndClearWhateverTheCasingOfTheirLogin alone.
	-- That the Clear write stays raw is held by TestClearIsKeyedOnTheRawActorID; why it stays raw
	-- is held by neither that test nor any other, because canonicalising the write and this read
	-- together is self-consistent and green. The reason is the deploy: a Dispatch image predating
	-- user_agent_read wrote cleared_before under the raw actor id and must still read it back
	-- across a rolling deploy, which is rehearsed rather than tested (LEGION-301, #1533).
	direct_marks as (
		select coalesce(marked.session_id, cleared.session_id) as session_id,
		       marked.read_through, cleared.cleared_before,
		       greatest(marked.read_through, cleared.cleared_before) as at
		from (
			select session_id, read_through from user_agent_read
			where login = $1 and ($3::text is null or session_id = $3::text)
		) marked
		full join (
			select session_id, cleared_before from user_agent_state
			where login = $2 and ($3::text is null or session_id = $3::text)
		) cleared on cleared.session_id = marked.session_id
	),
	unread_direct_replies as (
		select direct_thread.session_id, direct_thread.root_id,
		       direct_thread.id as reply_id, direct_thread.created_at
		from direct_thread
		left join direct_marks on direct_marks.session_id = direct_thread.session_id
		where direct_thread.author->>'kind' = 'session'
		  and direct_thread.created_at > coalesce(direct_marks.at, '-infinity'::timestamptz)
		  and not exists (
			select 1 from user_agent_reply_read
			where user_agent_reply_read.login = $1 and user_agent_reply_read.reply_id = direct_thread.id
		  )
	),
		-- Two indexed branches rather than one scan with an OR across two tables: the roots
		-- targeted at this session (messages_session_roots) and the roots one of its deliveries
		-- names (message_deliveries_session). An OR spanning messages and message_deliveries can
		-- use neither index, and Postgres reads every root there is.
		candidates as (
			select m.id, m.issue_key, m.author, m.body, m.target, m.in_reply_to, m.broadcast_id, m.created_at, m.replies_to_block, m.edited_at, m.deleted_at, m.deleted_by
			from messages m
			where m.in_reply_to is null and m.target = 'session:' || $3::text
			union
			select m.id, m.issue_key, m.author, m.body, m.target, m.in_reply_to, m.broadcast_id, m.created_at, m.replies_to_block, m.edited_at, m.deleted_at, m.deleted_by
			from messages m
			join message_deliveries d on d.message_id = m.id
			where m.in_reply_to is null and d.session_id = $3::text
		),
		-- One walk down every candidate's replies, not one per candidate. A lateral per root
		-- estimates at the recursive walk's cost times the number of roots, which put the plan
		-- a million units over jit_above_cost: on production's own data the read spent 780 ms
		-- compiling and 3 ms running (LEGION-301).
		descendants as (
			select candidates.id as root_id, reply.id, reply.created_at
			from messages reply join candidates on reply.in_reply_to = candidates.id
			union all
			select descendants.root_id, reply.id, reply.created_at
			from messages reply join descendants on reply.in_reply_to = descendants.id
		),
		activity as (
			select root_id, max(created_at) as latest from descendants group by root_id
		),
		roots as (
			select c.id::text as id, c.issue_key, c.author, c.body, c.target,
			       c.in_reply_to::text as in_reply_to, c.broadcast_id, c.created_at, c.replies_to_block,
			       c.edited_at, c.deleted_at, c.deleted_by,
			       greatest(c.created_at, activity.latest) as moved,
			       unread.root_id is not null as unread
			from candidates c
			left join activity on activity.root_id = c.id
			left join (select distinct root_id from unread_direct_replies) unread
			  on unread.root_id = c.id
		),
		ranked as (
			select *, row_number() over (order by moved desc, id desc) as rank from roots
		)
		select id::text, issue_key, author, body, target, in_reply_to::text, broadcast_id::text, created_at, replies_to_block, edited_at, deleted_at, deleted_by, unread
		from ranked
		where rank <= 50 or unread
		order by moved desc, id desc
	`,
	`
		with recursive thread as (
			select id, target, in_reply_to from messages where id = $1
			union all
			select m.id, m.target, m.in_reply_to from messages m join thread t on m.id = t.in_reply_to
		) search depth first by id set ordering cycle id set looped to 'Y' default 'N' using path
		select
			(select target from thread where in_reply_to is null),
			(select d.delivery from message_deliveries d join thread t on d.message_id = t.id
			 order by d.created_at desc, d.attempt desc limit 1)
	`,
	`select case
	when (a.kind = 'approval'
		and case when a.approval ? 'documents'
			then jsonb_path_exists(a.approval, '$.documents[*] ? (@.requested_version < @.version)')
			else jsonb_path_exists(a.approval, '$ ? (@.requested_version < @.version)') end)
	then 'agent'
	when a.kind = 'approval' and lr.id = a.handed_back_reply_id
	then 'human'
	else coalesce(lr.turn, 'human')
end
		from asks a
		left join lateral (select c.id, c.author, c.created_at, c.turn from comments c
			where c.ask_id = a.id
			order by c.created_at desc, c.id desc
			limit 1) lr on true
		where a.id = $1 and a.state = 'open'`,
	`with x as (select $$ ) insert into t $$ as b, E'it\'s ) delete' as e, 'a'') update' as s, "update)" from events) select * from x`,
	"-- events\nselect 'issues' as a, E'asks' as b, $q$ comments $q$ as c /* messages */ from people",
	`set local statement_timeout = '10000ms'`,
}

// BenchmarkBind times Bind over benchmarkStatements at one cut: each op binds every statement
// once. Each statement binds with no error, which the benchmark checks once before it times
// anything, so the time is that of the binds a route makes and not of a refusal.
func BenchmarkBind(b *testing.B) {
	cut, err := asof.ParseCut("2026-12-01T00:00:00Z")
	if err != nil {
		b.Fatal(err)
	}
	for _, statement := range benchmarkStatements {
		if _, err := asof.Bind(statement, cut); err != nil {
			b.Fatalf("Bind(%q): %v", statement, err)
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		for _, statement := range benchmarkStatements {
			_, _ = asof.Bind(statement, cut)
		}
	}
}
