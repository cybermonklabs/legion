package api

import (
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
	s.changeThreadFollower(w, r, true)
}

func (s *server) unfollowCommentThread(w http.ResponseWriter, r *http.Request) {
	s.changeThreadFollower(w, r, false)
}

func (s *server) changeThreadFollower(w http.ResponseWriter, r *http.Request, follow bool) {
	if !core.RequireUUIDPath(w, r, "comment", apicode.CommentIDInput) {
		return
	}
	sessionID, actor, ok := s.askRoutes().Follower(w, r, follow)
	if !ok {
		return
	}

	ctx := r.Context()
	tx, err := s.Begin(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	comment, err := s.LoadComment(ctx, tx, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	own := core.OwnerOf(comment.IssueKey, comment.ArtifactID)
	if err := s.Deps.Events.LockOwners(ctx, tx, own.Event("", actor, nil)); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	root, askID, err := threadRootOf(ctx, tx, comment.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if askID != "" {
		verb := "unfollow"
		if follow {
			verb = "follow"
		}
		core.WriteError(w, r, apicode.AskThread, fmt.Sprintf(
			"comment %s is in the thread of ask %s, which is the ask's to follow: run `dispatch %s --ask %s` (%s /api/v1/asks/%s/followers/%s)",
			comment.ID, askID, verb, askID, r.Method, askID, sessionID))
		return
	}
	if root == "" {
		writeThreadRootless(w, r, comment.ID)
		return
	}
	changed, err := setThreadFollow(ctx, tx, root, sessionID, follow)
	if err != nil {
		s.WriteHandlerError(w, r, err)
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
	event, err := s.AppendEvent(ctx, tx, own.Event(eventType, actor, model.ThreadFollowerEventPayload{
		CommentID: root, SessionID: sessionID, By: actor,
	}))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(ctx, event)
	w.WriteHeader(http.StatusNoContent)
}

const threadNotFollowed = "session does not follow this thread"

func (s *server) followedThreadRoot(w http.ResponseWriter, r *http.Request, q core.Queryer, commentID, sessionID string, follow bool) (string, bool) {
	root, askID, err := threadRootOf(r.Context(), q, commentID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return "", false
	}
	if askID != "" {
		verb := "unfollow"
		if follow {
			verb = "follow"
		}
		core.WriteError(w, r, apicode.AskThread, fmt.Sprintf(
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

func writeThreadRootless(w http.ResponseWriter, r *http.Request, commentID string) {
	core.WriteError(w, r, apicode.ThreadRootless, fmt.Sprintf(
		"comment %s's thread has no root comment within %d replies above it", commentID, threadreach.MaxDepth))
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
	How       string `json:"how" enum:"explicit,writer,document,spec" description:"Why the thread reaches the session: explicit, it followed the thread (PUT /api/v1/comments/{id}/followers/{session_id}); writer, it wrote a comment in the thread; document, the thread's document credits it and nothing else names it; spec, the spec of the comment's issue credits it and nothing else names it, listed only while that issue has no route and no session claimant."`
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
		writeThreadRootless(w, r, id)
		return
	}
	followers, err := s.readCommentThreadFollowers(ctx, pool, root)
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

func (s *server) readCommentThreadFollowers(ctx context.Context, q core.Queryer, root string) ([]commentThreadFollower, error) {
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
	followers, err := s.visibleThreadFollowers(ctx, q, root, followers)
	if err != nil {
		return nil, err
	}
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

// visibleThreadFollowers leaves the followers of root's thread that ctx's reader finds there, each with the way in which an
// entry that the reader sees names it, and in the place which those entries alone give it.
func (s *server) visibleThreadFollowers(ctx context.Context, q core.Queryer, root string, followers []commentThreadFollower) ([]commentThreadFollower, error) {
	viewer := projectionViewer(ctx)
	if access.SeesEveryRow(viewer) || len(followers) == 0 {
		return followers, nil
	}
	sessions := make([]string, len(followers))
	for index, follower := range followers {
		sessions[index] = follower.SessionID
	}
	seen, err := s.SessionsInList(ctx, sessions, viewer)
	if err != nil {
		return nil, err
	}
	followers = slices.DeleteFunc(slices.Clone(followers), func(follower commentThreadFollower) bool { return !seen[follower.SessionID] })
	ctx = core.WithHeldViewer(ctx, viewer)
	if every, err := core.SeesEveryWriter(ctx, q); err != nil || every {
		return followers, err
	}
	reasons, err := core.ThreadFollowReasons(ctx, q, []string{root}, nil)
	if err != nil {
		return nil, err
	}
	namings := make([]core.AgentNaming, len(followers))
	for index, follower := range followers {
		namings[index] = core.AgentNaming{Agent: follower.SessionID, Reasons: reasons[root][follower.SessionID]}
	}
	shown, err := core.ShownReasons(ctx, q, namings)
	if err != nil {
		return nil, err
	}
	type placed struct {
		commentThreadFollower
		place int64
	}
	var found []placed
	moved := false
	for index, follower := range followers {
		if len(shown[index]) == 0 && follower.SessionID != viewer.Session {
			continue
		}
		at := placed{commentThreadFollower: follower, place: math.MaxInt64}
		for _, reason := range shown[index] {
			at.place = min(at.place, reason.place)
		}
		if len(shown[index]) != len(namings[index].Reasons) {
			at.How, moved = shown[index][0].How, true
		}
		found = append(found, at)
	}
	if moved {
		slices.SortStableFunc(found, func(a, b placed) int { return cmp.Compare(a.place, b.place) })
	}
	listed := make([]commentThreadFollower, len(found))
	for index := range found {
		listed[index] = found[index].commentThreadFollower
	}
	return listed, nil
}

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

// threadWritersQuery reads when the session $2 last wrote in the thread of the first comment $1, for each of the writers
// that its comments there name.
const threadWritersQuery = `
	with recursive thread as (
		select id, 0 as depth from comments where id = $1
		union
		select c.id, t.depth + 1
		from thread t
		join comments c on c.reply_to = t.id
		where t.depth < $3
	)
	select c.author - 'origin', max(c.created_at)
	from thread t
	join comments c on c.id = t.id
	where c.author->>'kind' = 'session' and c.author->>'id' = $2
	group by c.author - 'origin'
`

// knownThreadFollowState is the session's place in root's thread as ctx's caller can tell it: stored, without each entry of
// the session's own whose writer the caller sees as dispatch. A write that changed something, and wrote its event, by such
// an entry would tell the caller who wrote it.
func knownThreadFollowState(ctx context.Context, q core.Queryer, stored threadFollowState, root, sessionID string) (threadFollowState, error) {
	if core.ViewerFrom(ctx).Session == sessionID {
		return stored, nil
	}
	if every, err := core.SeesEveryWriter(ctx, q); err != nil || every {
		return stored, err
	}
	type entry struct {
		follows bool
		at      time.Time
		by      model.Actor
	}
	failed := func(err error) (threadFollowState, error) {
		return threadFollowState{}, fmt.Errorf("read who wrote session %s's place in the thread of comment %s: %w", sessionID, root, err)
	}
	var writers []model.Actor
	read := func(columns func(*entry) []any, statement string, arguments ...any) ([]entry, error) {
		rows, err := q.Query(ctx, statement, arguments...)
		if err != nil {
			return nil, err
		}
		var entries []entry
		var next entry
		_, err = pgx.ForEachRow(rows, columns(&next), func() error {
			entries, writers = append(entries, next), append(writers, next.by)
			next.by = model.Actor{}
			return nil
		})
		return entries, err
	}
	comments, err := read(func(next *entry) []any { return []any{&next.by, &next.at} }, threadWritersQuery, root, sessionID, threadreach.MaxDepth)
	if err != nil {
		return failed(err)
	}
	var choices []entry
	if stored.recorded {
		choices, err = read(func(next *entry) []any { return []any{&next.follows, &next.at, &next.by} }, threadreach.ChoicesQuery, root, sessionID)
		if err != nil {
			return failed(err)
		}
	}
	hides, err := core.HiddenActorsOf(ctx, q, writers...)
	if err != nil {
		return failed(err)
	}
	var known threadFollowState
	for _, comment := range comments {
		if !hides(comment.by) && (known.lastWritten == nil || comment.at.After(*known.lastWritten)) {
			known.lastWritten = &comment.at
		}
	}
	for index, choice := range choices {
		if core.AgentsOwn(choice.by, sessionID) && hides(choice.by) {
			continue
		}
		known.recorded, known.follows, known.since = true, choice.follows, choice.at
		if index == len(choices)-1 {
			known.since = stored.since
		}
	}
	return known, nil
}
