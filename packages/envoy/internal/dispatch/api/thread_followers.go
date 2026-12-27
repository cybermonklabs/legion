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

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox/threadreach"
)

func (s *server) followCommentThread(w http.ResponseWriter, r *http.Request) {
	s.changeThreadFollower(w, r, true)
}

func (s *server) unfollowCommentThread(w http.ResponseWriter, r *http.Request) {
	s.changeThreadFollower(w, r, false)
}

func (s *server) changeThreadFollower(w http.ResponseWriter, r *http.Request, follow bool) {
	if !requireUUIDPath(w, r, "comment", apicode.CommentIDInput) {
		return
	}
	sessionID, ok := followerPathSession(w, r, follow)
	if !ok {
		return
	}
	ctx := r.Context()
	parent := func() bool {
		comment, err := s.loadComment(ctx, s.deps.Store.Pool, r.PathValue("id"))
		if err != nil {
			s.writeHandlerError(w, r, err)
			return false
		}
		_, ok := s.followedThreadRoot(w, r, s.deps.Store.Pool, comment.ID, sessionID, follow)
		return ok
	}
	if viewerHidesRows(ctx) && !parent() {
		return
	}
	caller, ok := s.readFollowerCaller(w, r)
	if !ok {
		return
	}
	actor, ok := s.admitFollower(w, r, caller, sessionID, follow, threadNotFollowed, parent)
	if !ok {
		return
	}

<<<<<<< 05a4f6ee
	if follow {
		if r, ok = s.prepareRecipientRequest(w, r, []string{"session:" + sessionID}); !ok {
			return
		}
	}
	ctx := r.Context()
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	ctx := r.Context()
=======
>>>>>>> origin/legion/i19-e812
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
	root, ok := s.followedThreadRoot(w, r, tx, comment.ID, sessionID, follow)
	if !ok {
		return
	}
	state, err := readThreadFollowState(ctx, tx, root, sessionID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
<<<<<<< 05a4f6ee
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
	if follow {
		if err := s.refuseStoredRecipients(ctx, tx, "comments", root, []string{"session:" + sessionID}, "follow this thread"); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	changed, err := setThreadFollow(ctx, tx, root, sessionID, follow)
||||||| d853902591c6066fe414bd7f2036c97f2a665487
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
	changed, err := setThreadFollow(ctx, tx, root, sessionID, follow)
=======
	changed, err := setThreadFollow(ctx, tx, state, root, sessionID, follow)
>>>>>>> origin/legion/i19-e812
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

const threadNotFollowed = "session does not follow this thread"

func (s *server) followedThreadRoot(w http.ResponseWriter, r *http.Request, q queryer, commentID, sessionID string, follow bool) (string, bool) {
	root, askID, err := threadRootOf(r.Context(), q, commentID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return "", false
	}
	if askID != "" {
		verb := "unfollow"
		if follow {
			verb = "follow"
		}
		writeError(w, r, apicode.AskThread, fmt.Sprintf(
			"comment %s is in the thread of ask %s, which is the ask's to follow: run `dispatch %s --ask %s` (%s /api/v1/asks/%s/followers/%s)",
			commentID, askID, verb, askID, r.Method, askID, sessionID))
		return "", false
	}
	if root == "" {
		writeThreadRootless(w, r, commentID)
		return "", false
	}
	return root, true
}

type threadFollowState struct {
	recorded    bool
	follows     bool
	since       time.Time
	lastWritten *time.Time
}

func (state threadFollowState) following() bool {
	if state.recorded && state.follows {
		return true
	}
	return state.lastWritten != nil && (!state.recorded || state.lastWritten.After(state.since))
}

func (state threadFollowState) leaveStands() bool {
	return state.recorded && !state.follows &&
		(state.lastWritten == nil || !state.lastWritten.After(state.since))
}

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

func writeThreadRootless(w http.ResponseWriter, r *http.Request, commentID string) {
	writeError(w, r, apicode.ThreadRootless, fmt.Sprintf(
		"comment %s's thread has no root comment within %d replies above it", commentID, threadreach.MaxDepth))
}

func readThreadFollowState(ctx context.Context, q queryer, root, sessionID string) (threadFollowState, error) {
	var state threadFollowState
	var follows *bool
	var since *time.Time
	if err := q.QueryRow(ctx, threadFollowStateQuery, root, sessionID, threadreach.MaxDepth).
		Scan(&follows, &since, &state.lastWritten); err != nil {
		return threadFollowState{}, fmt.Errorf("read session %s's place in the thread of comment %s: %w", sessionID, root, err)
	}
	if follows != nil && since != nil {
		state.recorded, state.follows, state.since = true, *follows, *since
	}
	return state, nil
}

func setThreadFollow(ctx context.Context, tx pgx.Tx, state threadFollowState, root, sessionID string, follow bool) (bool, error) {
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

type commentThreadFollower struct {
	SessionID string `json:"session_id"`
	Title     string `json:"title" description:"The newest title the session stamped on anything it wrote; empty where it stamped none."`
	How       string `json:"how" enum:"explicit,writer,document,spec" description:"Why the thread reaches the session: explicit, it followed the thread (PUT /api/v1/comments/{id}/followers/{session_id}); writer, it wrote a comment in the thread; document, the thread's document credits it and nothing else names it; spec, the spec of the comment's issue credits it and nothing else names it, listed only while that issue has no route and no session claimant."`
}

type commentThreadFollowers struct {
	Followers []commentThreadFollower `json:"followers" nullable:"false"`
}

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
	followers, err := s.readCommentThreadFollowers(ctx, pool, root)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, commentThreadFollowers{Followers: followers})
}

const commentIssueReachQuery = `
	select i.key, i.route, ` + threadreach.IssueSessionClaimantSQL + `
	from comments c
	join issues i on i.key = c.issue_key
	where c.id = $1
`

func (s *server) readCommentThreadFollowers(ctx context.Context, q queryer, root string) ([]commentThreadFollower, error) {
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
	followers, titled, err := s.visibleThreadFollowers(ctx, followers)
	if err != nil {
		return nil, err
	}
	titles, err := delivery.ResolveSessionTitles(ctx, q, titled)
	if err != nil {
		return nil, fmt.Errorf("read the titles of the followers of the thread of comment %s: %w", root, err)
	}
	for index := range followers {
		followers[index].Title = titles[followers[index].SessionID]
	}
	return followers, nil
}

func (s *server) visibleThreadFollowers(ctx context.Context, followers []commentThreadFollower) ([]commentThreadFollower, []string, error) {
	sessions := make([]string, len(followers))
	for index, follower := range followers {
		sessions[index] = follower.SessionID
	}
	viewer := projectionViewer(ctx)
	if viewerSeesEveryRow(viewer) {
		return followers, sessions, nil
	}
	seen, err := s.sessionsInList(ctx, sessions, viewer)
	if err != nil {
		return nil, nil, err
	}
	followers = slices.DeleteFunc(followers, func(follower commentThreadFollower) bool {
		return !seen[follower.SessionID]
	})
	return followers, slices.DeleteFunc(sessions, func(session string) bool { return !seen[session] }), nil
}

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
