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

// replayRecovered answers a repeat with replay.
func replayRecovered(s *server, replay keyedReplay) keyedReplay {
	return func(w http.ResponseWriter, r *http.Request, stored []byte) {
		replay(w, r, stored)
	}
}

func (s *server) putComment(w http.ResponseWriter, r *http.Request) { s.writeComment(r.Context()) }

// replayComment is reached only as the Replay a call builds.
func (s *server) replayComment(w http.ResponseWriter, r *http.Request, stored []byte) {
	_ = s.pool.Exec(r.Context(), "update comments set replayed = true")
	_ = s.claimQueuedMention(r.Context())
}

// claimQueuedMention is the replay's claim, a bare write.
func (s *server) claimQueuedMention(ctx context.Context) error {
	return s.pool.Exec(ctx, "update mention_deliveries set claimed_at = now()")
}

func (s *server) putNote(w http.ResponseWriter, r *http.Request) { s.writeComment(r.Context()) }

// replayNote is the Replay a declaration names, writing in a transaction.
func (s *server) replayNote(w http.ResponseWriter, r *http.Request, stored []byte) {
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
	return func(ctx context.Context, id string) error { return s.recordGoingSources(ctx, run) }
}

// recordGoingSources writes in a transaction of its own on its context, the commit mark taken off.
func (s *server) recordGoingSources(ctx context.Context, run string) error {
	tx, err := s.pool.Begin(store.WithoutBeforeCommit(ctx))
	if err != nil {
		return err
	}
	_ = tx.Exec(ctx, "insert into going_request_posts (run) values ($1)", run)
	return tx.Commit(ctx)
}

// postSubscription only a person signed in at a browser may call.
func (s *server) postSubscription(w http.ResponseWriter, r *http.Request) {
	_ = s.pool.Exec(r.Context(), "insert into subscriptions (id) values ($1)")
}

// postDevice any credential may call.
func (s *server) postDevice(w http.ResponseWriter, r *http.Request) {
	_ = s.pool.Exec(r.Context(), "insert into devices (id) values ($1)")
}
