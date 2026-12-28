package api

import (
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const unreadDirectRepliesCTE = `
	direct_roots as (
		select id as root_id, substr(target, length('session:') + 1) as session_id
		from messages
		where issue_key is null and in_reply_to is null and target like 'session:%'
		  and author->>'kind' = 'user' and lower(author->>'id') = $1
		  and ($3::text is null or target = 'session:' || $3::text)
	),
	direct_thread as (
		select m.id, m.author, m.created_at, m.body, m.in_reply_to, direct_roots.root_id, direct_roots.session_id
		from messages m join direct_roots on m.in_reply_to = direct_roots.root_id
		union all
		select m.id, m.author, m.created_at, m.body, m.in_reply_to, direct_thread.root_id, direct_thread.session_id
		from direct_thread
		join lateral (
			select id, author, created_at, body, in_reply_to from messages where in_reply_to = direct_thread.id offset 0
		) m on true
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
		  -- A session's moved-Send reply that its own cannot-tell reply replaced (replacesMovedReply)
		  -- is no answer any more: no attempt of the message it answers names it, and an attempt of
		  -- that session holds the cannot-tell reason and no reply. The web app draws no such reply
		  -- (shownReplies, packages/dispatch/web/src/features/conversation/attempt-outcome.ts), so it is
		  -- counted unread nowhere either, or the badge would count a reply no page shows.
		  and not (
			direct_thread.body = '` + contracts.MovedAcceptedSendReply + `'
			and not exists (
				select 1 from message_deliveries naming
				where naming.message_id = direct_thread.in_reply_to and naming.reply_id = direct_thread.id
			)
			and exists (
				select 1 from message_deliveries replaced
				where replaced.message_id = direct_thread.in_reply_to
				  and replaced.session_id = direct_thread.author->>'id'
				  and replaced.reply_id is null and replaced.reply_reason = 'transcript_unread'
			)
		  )
	)`

func unreadDirectRepliesArgs(actorID string, sessionID *string) []any {
	return []any{model.CanonicalLogin(actorID), actorID, sessionID}
}
