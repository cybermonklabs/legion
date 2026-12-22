package api

import "github.com/sjawhar/envoy/internal/dispatch/model"

// unreadDirectRepliesCTE is the one definition of "a reply this login has not read in this
// session": a session's own reply under a root post this viewer wrote to that session (a post
// that starts a direct conversation, comments.direct_session_id naming the session, a broadcast's
// copy and a moved direct message included), newer than the later of the login's read mark and
// Clear for that session, and not one the login has read by its id (user_agent_reply_read, which
// the broadcast page writes for the replies it shows, so an older reply elsewhere stays unread
// where moving the mark would hide it). That scope is deliberate.
// A root the session only received a delivery of - an issue comment that mentions it, or a
// conversation of another session - is not a direct post this viewer sent it, so it is never
// unread for them; the conversation window still lists it by activity, like any other
// conversation the session is in. Every reply of a conversation is stored against its root
// (reply_to), so one join reaches them all. It is a part of a `with` query and ends in two
// relations: `unread_direct_replies(session_id, root_id, reply_id, created_at)`, and the marks it
// reads them against, `direct_marks(session_id, read_through, cleared_before, at)`, which is one
// of the three sources `GET /api/v1/me/agents/state` joins (the viewer's pin is the third). The
// roots are read through comments_direct_roots, whose predicate direct_roots spells.
//
// Both endpoints that read it build on this fragment rather than on a predicate of their own:
// `GET /api/v1/me/agents/state` counts its rows per session (`unread_replies`), and the
// conversation window (`GET /api/v1/agents/{session_id}/comments`, agentCommentRootsCTE) reads
// the same roots and marks. The two disagreeing is exactly LEGION-301's overflow defect - a reply
// counted, never shown, then marked read by a watermark that only moves forward - so one edit has
// to move both.
//
// Parameters, in this order, so a query appending its own starts at $4:
//
//	$1  the caller's canonical login (keys the read mark and the replies read by id, and matches
//	    the author of their own direct posts, which the identity source may spell in any casing)
//	$2  the caller's raw actor id (keys the Clear, user_agent_state, migration 0033)
//	$3  one session id to narrow to, or null for every session
//
// The login is bound once by unreadDirectRepliesArgs, referenced only inside this fragment
// (direct_roots, direct_marks and unread_direct_replies), and never in the window's root
// selection. An author predicate there would make the window omit conversations the caller did
// not start, instead of just excluding them from the caller's unread count.
//
// unreadDirectRepliesArgs builds them, so no call site spells the canonical login itself.
const unreadDirectRepliesCTE = `
	direct_roots as (
		select id as root_id, direct_session_id as session_id
		from comments
		where direct_session_id is not null and reply_to is null and author->>'kind' = 'user'
		  and lower(author->>'id') = $1
		  and ($3::text is null or direct_session_id = $3::text)
	),
	direct_thread as (
		select c.id, c.author, c.created_at, direct_roots.root_id, direct_roots.session_id
		from comments c join direct_roots on c.reply_to = direct_roots.root_id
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
	)`

// unreadDirectRepliesArgs is unreadDirectRepliesCTE's parameter list for one caller: their
// canonical login, their raw actor id, and the session to narrow to (nil for every session). A
// query appending its own parameters starts at $4.
func unreadDirectRepliesArgs(actorID string, sessionID *string) []any {
	return []any{model.CanonicalLogin(actorID), actorID, sessionID}
}
