package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Comment thread followers: the sessions a person's later replies in a comment thread reach on
// their own topics. Every session that writes in a thread follows it, with no row of its own (the
// outbox reads the thread's authors, outbox.commentRecipientsQuery); these routes record a
// session's own choice beside that, on the thread's root comment (comment_thread_follows): to
// leave the thread, so its replies stop reaching it, or to follow it again, or to follow a thread
// it never wrote in. A later comment of the session in the thread rejoins it, as a reply to an ask
// follows the ask. A reply that mentions the session reaches it whatever it chose: a mention is a
// delivery of its own.
//
// Who may act is the ask followers' rule (followerActor, askFollowerActor): a credential acting as
// the addressed session for that session alone, and a person, with the `person` scope, for any
// session. An ask's thread is the ask's, so a comment in one is refused 409 ASK_THREAD, naming the
// ask its followers route serves. Both versions write through one core (writeThreadFollower), each
// behind its own front.

// The refusals of a follow and a leave of a comment thread, beside those of an ask's
// (followerSessionBlankRefusal, followOfAnotherSessionRefusal).
var (
	askThreadRefusal      = apicode.Refusal{Condition: apicode.CommentInAskThread, Code: apicode.AskThread}
	threadRootlessRefusal = apicode.Refusal{Condition: apicode.CommentThreadRootless, Code: apicode.ThreadRootless}
)

// PUT /api/v1/comments/{id}/followers/{session_id}
func (s *server) followCommentThread(w http.ResponseWriter, r *http.Request) {
	s.changeThreadFollower(w, r, true)
}

// DELETE /api/v1/comments/{id}/followers/{session_id}
func (s *server) unfollowCommentThread(w http.ResponseWriter, r *http.Request) {
	s.changeThreadFollower(w, r, false)
}

// changeThreadFollower is /api/v1's front of a follow and a leave: a {id} that is no uuid is 400
// COMMENT_ID_INPUT, a blank session 400 FOLLOWER_INPUT, the actor followerActor's, and the answer
// 204.
func (s *server) changeThreadFollower(w http.ResponseWriter, r *http.Request, follow bool) {
	if !requireUUIDPath(w, r, "comment", apicode.CommentIDInput) {
		return
	}
	sessionID := strings.TrimSpace(r.PathValue("session_id"))
	if sessionID == "" {
		writeError(w, r, apicode.FollowerInput, "follower session id is required")
		return
	}
	actor, ok := s.followerActor(w, r, sessionID)
	if !ok {
		return
	}
	if _, ok := s.writeThreadFollower(w, r, actor, r.PathValue("id"), sessionID, follow); !ok {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// followCommentThreadV2 answers PUT /api/v2/comments/{id}/followers/{session_id}: 200 with the
// follower, since when the thread reaches the session, which /api/v1 answers 204. A follow of a
// session the thread reaches already changes nothing and answers the same.
func (s *server) followCommentThreadV2(w http.ResponseWriter, r *http.Request) {
	follower, ok := s.changeThreadFollowerV2(w, r, true)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, follower)
}

// unfollowCommentThreadV2 answers DELETE /api/v2/comments/{id}/followers/{session_id}: 204, also
// for a session whose leave stands.
func (s *server) unfollowCommentThreadV2(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.changeThreadFollowerV2(w, r, false); !ok {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// changeThreadFollowerV2 is /api/v2's front of a follow and a leave, in the order of the ask
// followers' (changeAskFollowerV2): the credential, a {id} no comment has (404 COMMENT_NOT_FOUND),
// a blank session, and who the credential acts for, from the body the decoder read; then the core.
func (s *server) changeThreadFollowerV2(w http.ResponseWriter, r *http.Request, follow bool) (model.ThreadFollower, bool) {
	actor, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return model.ThreadFollower{}, false
	}
	commentID := r.PathValue("id")
	if !s.requireCommentV2(w, r, commentID) {
		return model.ThreadFollower{}, false
	}
	sessionID := strings.TrimSpace(r.PathValue("session_id"))
	if sessionID == "" {
		writeError(w, r, apicode.FollowerInput, "follower session id is required")
		return model.ThreadFollower{}, false
	}
	// A person at a browser writes as themselves (followerActor); every other credential acts
	// as the addressed session, or as a person on another, as its body and scopes say.
	actor = actor.Recorded()
	if !human {
		var ok bool
		if actor, ok = s.askFollowerActor(w, r, actor, s.callerHoldsScope(r, model.ScopePerson), sessionID, v2Body[actorInput](r).Actor); !ok {
			return model.ThreadFollower{}, false
		}
	}
	return s.writeThreadFollower(w, r, actor, commentID, sessionID, follow)
}

// writeThreadFollower records that sessionID follows (follow) or left the thread the comment
// commentID is in, as actor, the write both versions' routes make once their fronts have read who
// acts: under the thread owner's lock, the thread's head (threadRootOf), refused 409 ASK_THREAD
// for an ask's thread, naming the ask's follower route under the request's own version, and 409
// for a thread that reaches no root; then the choice (setThreadFollow), and for a change one
// thread.follower_added or thread.follower_removed event, published once committed. It writes a
// refusal itself and answers false; else it answers the session's place in the thread, which for a
// follow is since when the thread reaches it.
func (s *server) writeThreadFollower(
	w http.ResponseWriter, r *http.Request, actor model.Actor, commentID, sessionID string, follow bool,
) (model.ThreadFollower, bool) {
	ctx := r.Context()
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.ThreadFollower{}, false
	}
	defer tx.Rollback(ctx)
	comment, err := s.loadComment(ctx, tx, commentID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.ThreadFollower{}, false
	}
	own := ownerOf(comment.IssueKey, comment.ArtifactID)
	if err := s.deps.Events.LockOwners(ctx, tx, own.event("", actor, nil)); err != nil {
		s.writeHandlerError(w, r, err)
		return model.ThreadFollower{}, false
	}
	// The thread's head, climbed under the owner's lock: its root comment, or the ask it hangs
	// under.
	root, askID, err := threadRootOf(ctx, tx, comment.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.ThreadFollower{}, false
	}
	if askID != "" {
		verb := "unfollow"
		if follow {
			verb = "follow"
		}
		writeError(w, r, apicode.AskThread, fmt.Sprintf(
			"comment %s is in the thread of ask %s, which is the ask's to follow: run `dispatch %s --ask %s` (%s %s/asks/%s/followers/%s)",
			comment.ID, askID, verb, askID, r.Method, versionPrefix(requestAPIVersion(r)), askID, sessionID))
		return model.ThreadFollower{}, false
	}
	if root == "" {
		writeError(w, r, apicode.ThreadRootless, fmt.Sprintf(
			"comment %s's thread has no root comment within %d replies above it", comment.ID, maxThreadFollowDepth))
		return model.ThreadFollower{}, false
	}
	changed, since, err := setThreadFollow(ctx, tx, root, sessionID, follow)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.ThreadFollower{}, false
	}
	follower := model.ThreadFollower{SessionID: sessionID, Since: since}
	if !changed {
		return follower, true
	}
	eventType := "thread.follower_removed"
	if follow {
		eventType = "thread.follower_added"
	}
	event, err := s.appendEvent(ctx, tx, own.event(eventType, actor, model.ThreadFollowerEventPayload{
		CommentID: root, SessionID: sessionID, By: actor,
	}))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.ThreadFollower{}, false
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return model.ThreadFollower{}, false
	}
	s.publish(ctx, event)
	return follower, true
}

// threadFollowState is what the store says of one session in one thread before a change: the
// session's recorded choice (comment_thread_follows), if any, when the session last wrote a comment
// in the thread, if ever, and when it first wrote one after its recorded choice, or ever where it
// recorded none.
type threadFollowState struct {
	recorded     bool
	follows      bool
	since        time.Time
	lastWritten  *time.Time
	firstWritten *time.Time
}

// following is whether the thread's replies reach the session by the thread itself: its choice
// to follow, or a comment it wrote there that no later leave stands over. It is the outbox's rule
// (outbox.commentRecipientsQuery) without the credits of the thread's document, which a thread
// names no session by.
func (state threadFollowState) following() bool {
	if state.recorded && state.follows {
		return true
	}
	return state.lastWritten != nil && (!state.recorded || state.lastWritten.After(state.since))
}

// followingSince is since when the thread reaches a session it reaches (following): the follow it
// recorded, or else the first comment it wrote there after the choice it recorded, or ever where it
// recorded none, the comment that made the thread reach it.
func (state threadFollowState) followingSince() time.Time {
	if state.recorded && state.follows {
		return state.since
	}
	return *state.firstWritten
}

// leaveStands is whether the session's recorded choice is a leave that no later comment of it in
// the thread has undone, which a repeated leave leaves as it is.
func (state threadFollowState) leaveStands() bool {
	return state.recorded && !state.follows &&
		(state.lastWritten == nil || !state.lastWritten.After(state.since))
}

// threadFollowStateQuery reads threadFollowState for the thread rooted at $1 and the session $2.
// It takes no row lock: every writer of comment_thread_follows holds the thread owner's lock
// (writeThreadFollower), so the row holds still until the caller commits. The walk down from the
// root reads every comment of the thread to the depth the outbox's walk stops at
// (maxThreadFollowDepth), legacy nested replies included.
const threadFollowStateQuery = `
	with recursive thread as (
		select id, 0 as depth from comments where id = $1
		union
		select c.id, t.depth + 1
		from thread t
		join comments c on c.reply_to = t.id
		where t.depth < $3
	),
	written as (
		select c.created_at as at
		from thread t
		join comments c on c.id = t.id
		where c.author->>'kind' = 'session' and c.author->>'id' = $2
	)
	select f.follows, f.since, (select max(at) from written),
	       (select min(at) from written where f.since is null or at > f.since)
	from (select 1) one
	left join comment_thread_follows f on f.comment_id = $1 and f.session_id = $2
`

// maxThreadFollowDepth bounds the walks up and down a thread, as the outbox's
// maxCommentThreadDepth bounds its walks, edge for edge (outbox.commentRecipientsQuery): a comment
// the outbox counts in a thread names that thread here. comments.reply_to has no acyclicity
// constraint, so a cycle ends at the bound rather than spinning.
const maxThreadFollowDepth = 32

// threadRootOf climbs reply_to from commentID to the head of its thread, as the outbox's walk up
// does: the root comment's id, or, where a comment of the chain is in an ask's thread, that ask's
// id instead. Both are empty for a chain that reaches no root within maxThreadFollowDepth replies,
// which only a cycle or a legacy chain deeper than the outbox reads can be.
func threadRootOf(ctx context.Context, tx pgx.Tx, commentID string) (root, askID string, err error) {
	var rootID, ask *string
	if err := tx.QueryRow(ctx, `
		with recursive up as (
			select id, reply_to, ask_id, 0 as depth from comments where id = $1
			union
			select c.id, c.reply_to, c.ask_id, u.depth + 1
			from up u
			join comments c on c.id = u.reply_to
			where u.depth < $2
		)
		select (select id::text from up where reply_to is null order by depth limit 1),
		       (select ask_id::text from up where ask_id is not null order by depth limit 1)
	`, commentID, maxThreadFollowDepth).Scan(&rootID, &ask); err != nil {
		return "", "", fmt.Errorf("find the thread of comment %s: %w", commentID, err)
	}
	if ask != nil {
		return "", *ask, nil
	}
	if rootID == nil {
		return "", "", nil
	}
	return *rootID, "", nil
}

// setThreadFollow records that sessionID follows (follow) or left the thread rooted at root, in the
// caller's transaction, and reports whether that changed anything and since when the session's
// place in the thread stands: a follow changes nothing for a session the thread already reaches
// (threadFollowState.following), answering since when it does (followingSince), and a leave nothing
// for one whose leave stands, answering when it left. A change writes the choice with the
// database's clock_timestamp(), the clock a comment's created_at is written on, so the outbox
// compares the two on one clock, and answers that time.
func setThreadFollow(ctx context.Context, tx pgx.Tx, root, sessionID string, follow bool) (bool, time.Time, error) {
	var state threadFollowState
	var follows *bool
	var recordedSince *time.Time
	if err := tx.QueryRow(ctx, threadFollowStateQuery, root, sessionID, maxThreadFollowDepth).
		Scan(&follows, &recordedSince, &state.lastWritten, &state.firstWritten); err != nil {
		return false, time.Time{}, fmt.Errorf("read session %s's place in the thread of comment %s: %w", sessionID, root, err)
	}
	if follows != nil && recordedSince != nil {
		state.recorded, state.follows, state.since = true, *follows, *recordedSince
	}
	switch {
	case follow && state.following():
		return false, state.followingSince(), nil
	case !follow && state.leaveStands():
		return false, state.since, nil
	}
	var since time.Time
	if err := tx.QueryRow(ctx, `
		insert into comment_thread_follows (comment_id, session_id, follows, since)
		values ($1, $2, $3, clock_timestamp())
		on conflict (comment_id, session_id) do update set follows = excluded.follows, since = excluded.since
		returning since
	`, root, sessionID, follow).Scan(&since); err != nil {
		return false, time.Time{}, fmt.Errorf("record session %s's place in the thread of comment %s: %w", sessionID, root, err)
	}
	return true, since, nil
}
