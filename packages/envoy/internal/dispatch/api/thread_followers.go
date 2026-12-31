package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox/threadreach"
)

func (s *server) followCommentThread(w http.ResponseWriter, r *http.Request) {
	s.changeThreadFollowerV1(w, r, true)
}

func (s *server) unfollowCommentThread(w http.ResponseWriter, r *http.Request) {
	s.changeThreadFollowerV1(w, r, false)
}

func (s *server) changeThreadFollowerV1(w http.ResponseWriter, r *http.Request, follow bool) {
	if !core.RequireUUIDPath(w, r, "comment", apicode.CommentIDInput) {
		return
	}
	sessionID, actor, ok := s.askRoutes().Follower(w, r, follow)
	if ok && s.changeThreadFollower(w, r, sessionID, actor, follow, nil) {
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *server) followCommentThreadV2(w http.ResponseWriter, r *http.Request) {
	var following commentThreadFollower
	if s.changeThreadFollowerV2(w, r, true, func(ctx context.Context, tx pgx.Tx, root, sessionID, stamped string) error {
		followers, err := readCommentThreadFollowers(ctx, tx, root)
		if err != nil {
			return err
		}
		index := slices.IndexFunc(followers, func(follower commentThreadFollower) bool { return follower.SessionID == sessionID })
		if index < 0 {
			return fmt.Errorf("session %s follows the thread of comment %s, and the read of its followers finds no such session", sessionID, root)
		}
		following = followers[index]
		following.Title = cmp.Or(stamped, following.Title)
		return nil
	}) {
		core.WriteJSON(w, http.StatusOK, following)
	}
}

func (s *server) unfollowCommentThreadV2(w http.ResponseWriter, r *http.Request) {
	if s.changeThreadFollowerV2(w, r, false, nil) {
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *server) changeThreadFollowerV2(w http.ResponseWriter, r *http.Request, follow bool, read threadFollowRead) bool {
	if !s.requireCommentV2(w, r, r.PathValue("id")) {
		return false
	}
	sessionID, actor, ok := s.askRoutes().FollowerV2(w, r, follow, core.V2Body[core.ActorInput](r).Actor)
	return ok && s.changeThreadFollower(w, r, sessionID, actor, follow, read)
}

type threadFollowRead func(ctx context.Context, tx pgx.Tx, root, sessionID, stamped string) error

// The trigger that stores an event's session title runs at commit, after a threadFollowRead.
func titleStampedBy(actor model.Actor, sessionID string) string {
	if actor.Kind != "session" || actor.ID != sessionID || actor.Origin == nil {
		return ""
	}
	return actor.Origin.SessionTitle
}

func (s *server) changeThreadFollower(w http.ResponseWriter, r *http.Request, sessionID string, actor model.Actor, follow bool, read threadFollowRead) bool {
	ctx := r.Context()
	var comment model.Comment
	var own core.Owner
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		if comment, err = s.LoadComment(ctx, tx, r.PathValue("id")); err != nil {
			return err
		}
		own = core.OwnerOf(comment.IssueKey, comment.ArtifactID)
		return s.Deps.Events.LockOwners(ctx, tx, own.Event("", actor, nil))
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	defer tx.Rollback(ctx)
	root, err := followableThread(ctx, tx, core.RequestAPIVersion(r), comment.ID, sessionID, follow)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	changed, err := setThreadFollow(ctx, tx, root, sessionID, follow)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	if !changed {
		if read != nil {
			if err := read(ctx, tx, root, sessionID, ""); err != nil {
				s.WriteHandlerError(w, r, err)
				return false
			}
		}
		return true
	}
	kind := model.ThreadFollowerRemoved
	if follow {
		kind = model.ThreadFollowerAdded
	}
	event, err := s.AppendEvent(ctx, tx, kind.New(own.Event("", actor, nil), actor, model.ThreadFollowerEventPayload{
		CommentID: root, SessionID: sessionID, By: actor,
	}))
	if err == nil && read != nil {
		err = read(ctx, tx, root, sessionID, titleStampedBy(actor, sessionID))
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	s.Publish(ctx, event)
	return true
}

func followableThread(ctx context.Context, q core.Queryer, version core.ApiVersion, commentID, sessionID string, follow bool) (string, error) {
	root, askID, err := threadRootOf(ctx, q, commentID)
	switch {
	case err != nil:
		return "", err
	case askID != "":
		verb, method := "unfollow", http.MethodDelete
		if follow {
			verb, method = "follow", http.MethodPut
		}
		return "", core.Errorf(apicode.AskThread,
			"comment %s is in the thread of ask %s, which is the ask's to follow: run `dispatch %s --ask %s` (%s %s/asks/%s/followers/%s)",
			commentID, askID, verb, askID, method, core.VersionPrefix(version), askID, sessionID)
	case root == "":
		return "", threadRootless(commentID)
	}
	return root, nil
}

func threadRootOf(ctx context.Context, q core.Queryer, commentID string) (root, askID string, err error) {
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

func threadRootless(commentID string) error {
	return core.Errorf(apicode.ThreadRootless,
		"comment %s's thread has no root comment within %d replies above it", commentID, threadreach.MaxDepth)
}

func setThreadFollow(ctx context.Context, tx pgx.Tx, root, sessionID string, follow bool) (bool, error) {
	state, err := core.ReadThreadFollowState(ctx, tx, root, sessionID)
	if err != nil {
		return false, err
	}
	if follow && state.Following() || !follow && state.LeaveStands() {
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
	How       string `json:"how" enum:"explicit,writer,document,spec" description:"Why the thread reaches the session: explicit, it followed the thread (PUT /api/v2/comments/{id}/followers/{session_id}); writer, it wrote a comment in the thread; document, the thread's document credits it and nothing else names it; spec, the spec of the comment's issue credits it and nothing else names it, listed only while that issue has no route and no session claimant."`
}

type commentThreadFollowers struct {
	Followers []commentThreadFollower `json:"followers" nullable:"false"`
}

func (s *server) listCommentThreadFollowers(w http.ResponseWriter, r *http.Request) {
	ctx, pool, id := r.Context(), s.Deps.Store.Pool, r.PathValue("id")
	missing := core.Errorf(apicode.CommentNotFound, "no comment has the id %s", id)
	if _, err := uuid.Parse(id); err != nil {
		s.WriteHandlerError(w, r, missing)
		return
	}
	if !s.ReadsProjectOf(w, r, s.projectOfComment, missing) {
		return
	}
	root, askID, err := threadRootOf(ctx, pool, id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if askID != "" {
		core.WriteError(w, r, apicode.AskThread, fmt.Sprintf(
			"comment %s is in the thread of ask %s, whose followers the ask's own route lists: GET /api/v1/asks/%s/followers",
			id, askID, askID))
		return
	}
	if root == "" {
		s.WriteHandlerError(w, r, threadRootless(id))
		return
	}
	followers, err := readCommentThreadFollowers(ctx, pool, root)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, commentThreadFollowers{Followers: followers})
}

const commentIssueReachQuery = `
	select i.key, i.route, ` + threadreach.IssueSessionClaimantSQL + `
	from comments c
	join issues i on i.key = c.issue_key
	where c.id = $1
`

func readCommentThreadFollowers(ctx context.Context, q core.Queryer, root string) ([]commentThreadFollower, error) {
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

func specCredits(ctx context.Context, q core.Queryer, issueKey string, followers []commentThreadFollower) ([]commentThreadFollower, error) {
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
