package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/going"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// postComment is a daemon's write: a bare write in its handler and in the work it hands the
// server's background tracker.
func (s *server) postComment(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	_ = s.optionalActor(ctx)
	s.versionAtTheCut(ctx)
	_ = s.pool.Exec(ctx, "insert into comments (id) values ($1)")
	_ = s.pool.Query(ctx, "select id from comments")
	s.writeComment(ctx)
	s.detached.Go(func() { _ = s.pool.Exec(ctx, "update issues set seen = true") })
	s.detached.Go(func() { s.writeComment(ctx) })
	s.mentions.enqueue(ctx, mentionSend{})
}

// getComments is a read: no daemon's write reaches it.
func (s *server) getComments(w http.ResponseWriter, r *http.Request) {
	_ = s.pool.Exec(r.Context(), "update comments set read = true")
}

// putFence is the raise, whose one write is the fence's own.
func (s *server) putFence(w http.ResponseWriter, r *http.Request) {
	_ = s.pool.Exec(r.Context(), "update legion_fences set epoch = $1")
}

// postBroadcast is the deployment's write, which the project check refuses a daemon first.
func (s *server) postBroadcast(w http.ResponseWriter, r *http.Request) {
	_ = s.pool.Exec(r.Context(), "insert into broadcasts (id) values ($1)")
}

// postToken needs the person scope, which the scope gate refuses a daemon first.
func (s *server) postToken(w http.ResponseWriter, r *http.Request) {
	_ = s.pool.Exec(r.Context(), "insert into tokens (id) values ($1)")
}

// postStatus needs the scope a daemon's credential holds.
func (s *server) postStatus(w http.ResponseWriter, r *http.Request) {
	_ = s.pool.Exec(r.Context(), "insert into statuses (id) values ($1)")
}

// createComment is the writer factory of a comment's Recovery binding: the literal it returns
// serves the route, writing in a transaction.
func (s *server) createComment(handle recoveryHandle[commentPoint]) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { s.writeComment(r.Context()) }
}

// replayComment is reached only as the replay the comment's Recovery binding is handed.
func (s *server) replayComment(w http.ResponseWriter, r *http.Request, point commentPoint, stored []byte) {
	_ = s.pool.Exec(r.Context(), "update comments set replayed = true")
	_ = s.claimQueuedMention(r.Context())
}

// claimQueuedMention is the replay's claim, which fencewrite.Allowed names.
func (s *server) claimQueuedMention(ctx context.Context) error {
	return s.pool.Exec(ctx, "update mention_deliveries set claimed_at = now()")
}

// createNote is the writer factory of a note's Recovery binding.
func (s *server) createNote(handle recoveryHandle[notePoint]) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { s.writeComment(r.Context()) }
}

// replayNote is the replay a note's binding is handed, writing in a transaction.
func (s *server) replayNote(w http.ResponseWriter, r *http.Request, point notePoint, stored []byte) {
	s.writeComment(r.Context())
}

// postGoing hands the answerer functions a call returns, which its request's fields hold.
func (s *server) postGoing(w http.ResponseWriter, r *http.Request) {
	_ = s.answerer.Run(r.Context(), going.Request{Search: s.goingSearch(), Bodies: s.goingBodies("run")})
}

func (s *server) goingSearch() func(ctx context.Context, q string) error {
	return func(ctx context.Context, q string) error {
		return s.pool.Exec(ctx, "insert into search_records (q) values ($1)", q)
	}
}

func (s *server) goingBodies(run string) func(ctx context.Context, id string) error {
	return func(ctx context.Context, id string) error { return s.recordGoingPosts(ctx, run) }
}

// recordGoingPosts writes in a transaction of its own on its context, aside from the request's
// attempt.
func (s *server) recordGoingPosts(ctx context.Context, run string) error {
	tx, err := s.pool.Begin(store.WithoutAttempt(ctx))
	if err != nil {
		return err
	}
	_ = tx.Exec(ctx, "insert into going_request_posts (run) values ($1)", run)
	return tx.Commit(ctx)
}
