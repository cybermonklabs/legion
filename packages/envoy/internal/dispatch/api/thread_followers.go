package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox/threadreach"
)

// Comment thread followers: the sessions a person's later replies in a comment thread reach on
// their own topics. Every session that writes in a thread follows it, with no row of its own (the
// outbox reads the thread's authors, threadreach.RecipientsQuery); these routes record a
// session's own choice beside that, on the thread's root comment (comment_thread_follows): to
// leave the thread, so its replies stop reaching it, or to follow it again, or to follow a thread
// it never wrote in. A later comment of the session in the thread rejoins it, as a reply to an ask
// follows the ask. A reply that mentions the session reaches it whatever it chose: a mention is a
// delivery of its own.
//
// Who may act is the ask followers' rule (followerActor): a credential acting as the addressed
// session for that session alone, and a person, with the `person` scope, for any session, which a
// follow holds to the sessions a message of the person's would reach (followReached). A leave of a
// session the person may not reach answers 204 and changes nothing, as a leave of a session that
// does not follow answers, so it tells the person nothing of whether the session follows. An ask's
// thread is the ask's, so a comment in one is refused 409 ASK_THREAD, naming the ask its followers
// route serves.

// PUT /api/v1/comments/{id}/followers/{session_id}
func (s *server) followCommentThread(w http.ResponseWriter, r *http.Request) {
	s.changeThreadFollower(w, r, true)
}

// DELETE /api/v1/comments/{id}/followers/{session_id}
func (s *server) unfollowCommentThread(w http.ResponseWriter, r *http.Request) {
	s.changeThreadFollower(w, r, false)
}

func (s *server) changeThreadFollower(w http.ResponseWriter, r *http.Request, follow bool) {
	if !requireUUIDPath(w, r, "comment", apicode.CommentIDInput) {
		return
	}
	sessionID, ok := followerPathSession(w, r)
	if !ok {
		return
	}
	actor, ok := s.followerActor(w, r, sessionID)
	if !ok {
		return
	}
	ctx := r.Context()
	// No write moves a comment to another issue or document, so the owner read here, with nothing
	// held, is the one the transaction below locks.
	judged, err := s.loadComment(ctx, s.deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reached, ok := s.followReach(w, r, actor, ownerOf(judged.IssueKey, judged.ArtifactID), sessionID)
	if !ok {
		return
	}
	if follow && !reached {
		writeError(w, r, apicode.FollowerInput, contracts.NoLiveSession+" "+sessionID)
		return
	}
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	comment, err := s.loadComment(ctx, tx, r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	own := ownerOf(comment.IssueKey, comment.ArtifactID)
	if err := s.deps.Events.LockOwners(ctx, tx, own.event("", actor, nil)); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// The thread's head, climbed under the owner's lock: its root comment, or the ask it hangs
	// under.
	root, askID, err := threadRootOf(ctx, tx, comment.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if askID != "" {
		verb := "unfollow"
		if follow {
			verb = "follow"
		}
		writeError(w, r, apicode.AskThread, fmt.Sprintf(
			"comment %s is in the thread of ask %s, which is the ask's to follow: run `dispatch %s --ask %s` (%s /api/v1/asks/%s/followers/%s)",
			comment.ID, askID, verb, askID, r.Method, askID, sessionID))
		return
	}
	if root == "" {
		writeThreadRootless(w, r, comment.ID)
		return
	}
	// A leave of a session actor may not reach answers as a leave that changes nothing, here, after
	// the refusals every leave meets, so its answer is a non-follower's in every case.
	if !reached {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	changed, err := setThreadFollow(ctx, tx, root, sessionID, follow)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !changed {
		w.WriteHeader(http.StatusNoContent)
		return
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
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(ctx, event)
	w.WriteHeader(http.StatusNoContent)
}

// threadFollowState is what the store says of one session in one thread before a change: the
// session's recorded choice (comment_thread_follows), if any, and when the session last wrote a
// comment in the thread, if ever.
type threadFollowState struct {
	recorded    bool
	follows     bool
	since       time.Time
	lastWritten *time.Time
}

// following is whether the thread's replies reach the session by the thread itself: its choice
// to follow, or a comment it wrote there that no later leave stands over. It is the outbox's rule
// (threadreach.RecipientsQuery) without the credits of the thread's document and of the issue's
// spec, which a thread names no session by.
func (state threadFollowState) following() bool {
	if state.recorded && state.follows {
		return true
	}
	return state.lastWritten != nil && (!state.recorded || state.lastWritten.After(state.since))
}

// leaveStands is whether the session's recorded choice is a leave that no later comment of it in
// the thread has undone, which a repeated leave leaves as it is.
func (state threadFollowState) leaveStands() bool {
	return state.recorded && !state.follows &&
		(state.lastWritten == nil || !state.lastWritten.After(state.since))
}

// threadFollowStateQuery reads threadFollowState for the thread rooted at $1 and the session $2.
// It takes no row lock: every writer of comment_thread_follows holds the thread owner's lock
// (changeThreadFollower), so the row holds still until the caller commits. The walk down from the
// root reads every comment of the thread to the depth the outbox's walk stops at
// (threadreach.MaxDepth), legacy nested replies included.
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
		select max(c.created_at) as at
		from thread t
		join comments c on c.id = t.id
		where c.author->>'kind' = 'session' and c.author->>'id' = $2
	)
	select f.follows, f.since, (select at from written)
	from (select 1) one
	left join comment_thread_follows f on f.comment_id = $1 and f.session_id = $2
`

// threadRootOf climbs reply_to from commentID to the head of its thread, as the outbox's walk up
// does: the root comment's id, or, where a comment of the chain is in an ask's thread, that ask's
// id instead. Both are empty for a chain that reaches no root within threadreach.MaxDepth replies,
// which only a cycle or a legacy chain deeper than the outbox reads can be.
func threadRootOf(ctx context.Context, q queryer, commentID string) (root, askID string, err error) {
	var rootID, ask *string
	if err := q.QueryRow(ctx, `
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
	`, commentID, threadreach.MaxDepth).Scan(&rootID, &ask); err != nil {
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

// writeThreadRootless writes the 409 THREAD_ROOTLESS refusal of the comment commentID, whose
// thread reaches no root comment within threadreach.MaxDepth replies (threadRootOf): the follow,
// the leave and the read of a thread's followers each refuse such a comment with it.
func writeThreadRootless(w http.ResponseWriter, r *http.Request, commentID string) {
	writeError(w, r, apicode.ThreadRootless, fmt.Sprintf(
		"comment %s's thread has no root comment within %d replies above it", commentID, threadreach.MaxDepth))
}

// setThreadFollow records that sessionID follows (follow) or left the thread rooted at root, in the
// caller's transaction, and reports whether that changed anything: a follow changes nothing for a
// session the thread already reaches (threadFollowState.following), and a leave nothing for one
// whose leave stands. A change writes the choice with the database's clock_timestamp(), the clock
// a comment's created_at is written on, so the outbox compares the two on one clock.
func setThreadFollow(ctx context.Context, tx pgx.Tx, root, sessionID string, follow bool) (bool, error) {
	var state threadFollowState
	var follows *bool
	var since *time.Time
	if err := tx.QueryRow(ctx, threadFollowStateQuery, root, sessionID, threadreach.MaxDepth).
		Scan(&follows, &since, &state.lastWritten); err != nil {
		return false, fmt.Errorf("read session %s's place in the thread of comment %s: %w", sessionID, root, err)
	}
	if follows != nil && since != nil {
		state.recorded, state.follows, state.since = true, *follows, *since
	}
	if follow && state.following() || !follow && state.leaveStands() {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `
		insert into comment_thread_follows (comment_id, session_id, follows, since)
		values ($1, $2, $3, clock_timestamp())
		on conflict (comment_id, session_id) do update set follows = excluded.follows, since = excluded.since
	`, root, sessionID, follow); err != nil {
		return false, fmt.Errorf("record session %s's place in the thread of comment %s: %w", sessionID, root, err)
	}
	return true, nil
}

// commentThreadFollower is one session GET /comments/{id}/followers lists.
type commentThreadFollower struct {
	SessionID string `json:"session_id"`
	// Title is the newest title the session stamped on anything it wrote
	// (delivery.ResolveSessionTitles), and empty for a session that stamped none.
	Title string `json:"title" description:"The newest title the session stamped on anything it wrote; empty where it stamped none."`
	How   string `json:"how" enum:"explicit,writer,document,spec" description:"Why the thread reaches the session: explicit, it followed the thread (PUT /api/v1/comments/{id}/followers/{session_id}); writer, it wrote a comment in the thread; document, the thread's document credits it and nothing else names it; spec, the spec of the comment's issue credits it and nothing else names it, listed only while that issue has no route and no session claimant."`
}

// commentThreadFollowers is the body GET /comments/{id}/followers answers.
type commentThreadFollowers struct {
	Followers []commentThreadFollower `json:"followers" nullable:"false"`
}

// listCommentThreadFollowers answers GET /api/v1/comments/{id}/followers and GET
// /api/v2/comments/{id}/followers: every session a person's later reply in the thread of the
// comment {id} reaches by the thread itself, in the order the outbox reads them
// (threadreach.RecipientsQuery), then, while the comment's issue has no route and no session
// claimant, every other session the issue's spec credits (threadreach.HowSpec), less the sessions
// whose leave of the thread stands (threadreach.LeavesQuery), each with its stored title
// (readCommentThreadFollowers), less each session the caller reads nothing of (hiddenSessionsOf).
// A comment of a project the caller does not read answers as one that does not exist
// (readsProjectOf). A comment of an ask's thread is refused 409 ASK_THREAD, and one whose thread
// reaches no root comment 409 THREAD_ROOTLESS, as the follow and the leave refuse them.
func (s *server) listCommentThreadFollowers(w http.ResponseWriter, r *http.Request) {
	ctx, pool, id := r.Context(), s.deps.Store.Pool, r.PathValue("id")
	missing := errorf(apicode.CommentNotFound, "no comment has the id %s", id)
	if _, err := uuid.Parse(id); err != nil {
		s.writeHandlerError(w, r, missing)
		return
	}
	if !s.readsProjectOf(w, r, s.projectOfComment, missing) {
		return
	}
	root, askID, err := threadRootOf(ctx, pool, id)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if askID != "" {
		writeError(w, r, apicode.AskThread, fmt.Sprintf(
			"comment %s is in the thread of ask %s, whose followers the ask's own route lists: GET /api/v1/asks/%s/followers",
			id, askID, askID))
		return
	}
	if root == "" {
		writeThreadRootless(w, r, id)
		return
	}
	followers, err := readCommentThreadFollowers(ctx, pool, root)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	sessions := make([]string, len(followers))
	for index, follower := range followers {
		sessions[index] = follower.SessionID
	}
	hidden, err := s.hiddenSessionsOf(ctx, sessions, func(context.Context) (model.Viewer, error) { return s.callerViewer(r) })
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	followers = slices.DeleteFunc(followers, func(follower commentThreadFollower) bool { return hidden[follower.SessionID] })
	WriteJSON(w, http.StatusOK, commentThreadFollowers{Followers: followers})
}

// commentIssueReachQuery reads the issue the thread rooted at $1 is on, that issue's route and its
// session claimant (threadreach.IssueSessionClaimantSQL): what threadreach.ReachesSpecCredits
// decides from, as the outbox's batch read gives it a comment event's issue. Every comment of a
// thread is on its root's issue, since a reply is held to its parent's owner (loadOwnedComment),
// so the root answers for any comment of the thread. A thread on a project document is on no issue
// and has no row.
const commentIssueReachQuery = `
	select i.key, i.route, ` + threadreach.IssueSessionClaimantSQL + `
	from comments c
	join issues i on i.key = c.issue_key
	where c.id = $1
`

// readCommentThreadFollowers reads the followers of the thread rooted at root: the rows of
// threadreach.RecipientsQuery in its order; then, where the thread's issue has no route and no
// session claimant (commentIssueReachQuery, threadreach.ReachesSpecCredits), the sessions the
// issue's spec credits that those rows do not name (specCredits); less the sessions of
// threadreach.LeavesQuery, spec credits included, as the outbox leaves them out (threadLeave);
// then the stored title of each (delivery.ResolveSessionTitles). Each session is listed once, by
// the first way that names it. The thread's recipients, its leaves and its issue's reach go in one
// batch, each read from root; the spec's read follows it, since its issue and whether it runs at
// all are the batch's answer. It answers an empty list, never nil, for a thread nobody follows.
func readCommentThreadFollowers(ctx context.Context, q queryer, root string) ([]commentThreadFollower, error) {
	followers := []commentThreadFollower{}
	left := map[string]bool{}
	var issueKey, claimant string
	var route *string
	thread := []string{root}
	batch := &pgx.Batch{}
	batch.Queue(threadreach.RecipientsQuery, thread, threadreach.MaxDepth).Query(func(rows pgx.Rows) error {
		var follower commentThreadFollower
		_, err := pgx.ForEachRow(rows, []any{nil, &follower.SessionID, &follower.How}, func() error {
			followers = append(followers, follower)
			return nil
		})
		return err
	})
	batch.Queue(threadreach.LeavesQuery, thread, threadreach.MaxDepth).Query(func(rows pgx.Rows) error {
		var sessionID string
		_, err := pgx.ForEachRow(rows, []any{nil, &sessionID}, func() error {
			left[sessionID] = true
			return nil
		})
		return err
	})
	batch.Queue(commentIssueReachQuery, root).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(&issueKey, &route, &claimant); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return nil
	})
	if err := q.SendBatch(ctx, batch).Close(); err != nil {
		return nil, fmt.Errorf("read who follows the thread of comment %s: %w", root, err)
	}
	if issueKey != "" && threadreach.ReachesSpecCredits(route, claimant) {
		var err error
		if followers, err = specCredits(ctx, q, issueKey, followers); err != nil {
			return nil, err
		}
	}
	followers = slices.DeleteFunc(followers, func(follower commentThreadFollower) bool { return left[follower.SessionID] })
	sessions := make([]string, len(followers))
	for index, follower := range followers {
		sessions[index] = follower.SessionID
	}
	titles, err := delivery.ResolveSessionTitles(ctx, q, sessions)
	if err != nil {
		return nil, fmt.Errorf("read the titles of the followers of the thread of comment %s: %w", root, err)
	}
	for index := range followers {
		followers[index].Title = titles[followers[index].SessionID]
	}
	return followers, nil
}

// specCredits appends to followers, after them and in threadreach.PrimaryDocumentAuthorsQuery's
// order, each session the spec of issueKey credits that followers do not already name, as
// threadreach.HowSpec: the statement the outbox reads them by (loadPrimaryDocumentAuthors).
func specCredits(ctx context.Context, q queryer, issueKey string, followers []commentThreadFollower) ([]commentThreadFollower, error) {
	listed := make(map[string]bool, len(followers))
	for _, follower := range followers {
		listed[follower.SessionID] = true
	}
	rows, err := q.Query(ctx, threadreach.PrimaryDocumentAuthorsQuery, []string{issueKey})
	if err != nil {
		return nil, fmt.Errorf("read the sessions the spec of %s credits: %w", issueKey, err)
	}
	var sessionID string
	if _, err := pgx.ForEachRow(rows, []any{nil, &sessionID}, func() error {
		if !listed[sessionID] {
			listed[sessionID] = true
			followers = append(followers, commentThreadFollower{SessionID: sessionID, How: threadreach.HowSpec})
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the sessions the spec of %s credits: %w", issueKey, err)
	}
	return followers, nil
}
