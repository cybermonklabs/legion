package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// detach runs work on a goroutine of its own, for work that outlives the request.
func (s *server) detach(work func()) {
	go work()
}

// A Drops stop that hands its write to a helper another caller hands a write of its own: the pin
// holds the stop's write alone.
// corpus: writes/admitted-drops-param-at-call
func (s *server) storeCommentTree(ctx context.Context, key string) {
	s.detach(func() {
		pool, err := s.readyPool()
		if err != nil {
			return
		}
		_, _ = pool.Exec(detachedFrom(ctx), `insert into comment_trees (key) values ($1) on conflict do nothing`, key)
	})
}

// auditComment hands detach a write of its own, beneath no stop.
func (s *server) auditComment(ctx context.Context, key string) {
	s.detach(func() {
		pool, err := s.readyPool()
		if err != nil {
			return
		}
		_, _ = pool.Exec(detachedFrom(ctx), `insert into comment_audits (key) values ($1)`, key)
	})
}

// commentTrees stores comments' display trees; main wires it into Deps.
type commentTrees struct{}

// Store stores key's display tree.
func (t *commentTrees) Store(ctx context.Context, key string) {
	_, _ = sharedPool.Exec(ctx, `insert into comment_tree_rows (key) values ($1) on conflict do nothing`, key)
}

// A Drops stop that writes through the method of a Deps field: the pin holds the method's write.
// corpus: writes/admitted-drops-deps-call
func (s *server) storeCommentTreeRows(ctx context.Context, key string) {
	serverDeps.Trees.Store(ctx, key)
}

// A Drops stop whose statement's table its code builds at run time: the pin holds a write of a
// table it cannot read, not of the alias after the table.
// corpus: writes/admitted-drops-runtime-table
func (s *server) markCommentsSeen(ctx context.Context, table, key string) {
	pool, err := s.readyPool()
	if err != nil {
		return
	}
	_, _ = pool.Exec(ctx, "update "+table+" d set seen = true where d.key = $1", key)
}

// A Drops stop whose statement's text Postgres's scanner does not read, which names no write the
// census knows: the census cannot tell what it writes, and the pins do not hold that.
// corpus: writes/unscannable-text-beneath-a-stop
func (s *server) markStepsSeen(ctx context.Context, key string) {
	pool, err := s.readyPool()
	if err != nil {
		return
	}
	_, _ = pool.Exec(ctx, "select mark_steps_seen($1, 'seen)", key)
}

// A Drops stop whose reason names the table it writes, and whose statement's table its code builds
// at run time: the stop pins the code of the function that writes what the census cannot read.
// corpus: writes/admitted-unread-writer-pinned
func (s *server) markStepsPinned(ctx context.Context, table, key string) {
	pool, err := s.readyPool()
	if err != nil {
		return
	}
	_, _ = pool.Exec(ctx, "update "+table+" d set pinned = true where d.key = $1", key)
}

// The same stop, whose pin of that code is from before an edit of it.
// corpus: writes/unread-writer-code-moved
func (s *server) markStepsMoved(ctx context.Context, table, key string) {
	pool, err := s.readyPool()
	if err != nil {
		return
	}
	_, _ = pool.Exec(ctx, "update "+table+" d set moved = true where d.key = $1", key)
}

// A Drops stop whose reason names the table it writes, and whose statement's text Postgres's
// scanner does not read, in a function the program keeps no text of: the stop pins that
// function's code as a stop's code pin reads any function's (Facts.Code).
// corpus: writes/admitted-unread-writer-of-no-text-pinned
func (s *server) markStepsHidden(ctx context.Context, key string) {
	pool, err := s.readyPool()
	if err != nil {
		return
	}
	_, _ = pool.Exec(ctx, "select mark_steps_hidden($1, 'hidden)", key)
}

// answerNoComment answers a comment's write that the layer let through.
func answerNoComment(w http.ResponseWriter, r *http.Request) {}

// A Holds walk stop that returns the layer it gates a comment's write with: the refusal the
// layer makes is beneath the stop.
// corpus: writes/admitted-walk-stop-wrapper
func (s *server) gateCommentKey(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Idempotency-Key") == "" {
			writeError(w, r, apicode.PreconditionFailed, "a comment's write takes an Idempotency-Key")
			return
		}
		next(w, r)
	}
}

// lateCommentBody is the body and the status of a comment's write that came too late.
func lateCommentBody(r *http.Request) (string, int) {
	name, status := refusalPair(r, apicode.IssueClosed)
	return name, status
}

// A Holds walk stop that writes the status a helper returns as its second result: the pin holds
// the refusal of the code that status is the status of.
// corpus: writes/admitted-walk-stop-status-result
func (s *server) answerCommentLate(w http.ResponseWriter, r *http.Request) {
	body, status := lateCommentBody(r)
	WriteJSON(w, status, body)
}
