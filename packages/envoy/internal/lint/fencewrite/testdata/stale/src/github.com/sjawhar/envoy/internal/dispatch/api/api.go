// Package api stands in for the server's package api in a tree that keeps little of what the
// rule's censuses say: no routeLayers, no bare pool statement, no client beside it.
package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type writeScope string

type keyedReplay func(w http.ResponseWriter, r *http.Request, stored []byte)

type routeRow struct {
	Method      string
	Pattern     string
	Handler     http.HandlerFunc
	Scope       writeScope
	Replay      keyedReplay
	RaisesFence bool
}

func declareRoute(route struct{}) bool { return true }

func declareRow(row func(*server) routeRow) bool { return true }

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/comments", Handler: s.postComment,
		Scope: classVar, RaisesFence: raiseVar, Replay: replayVar}
})

var (
	classVar  writeScope = "project"
	raiseVar             = false
	replayVar keyedReplay
)

type server struct{ pool *store.Pool }

func (s *server) postComment(w http.ResponseWriter, r *http.Request) { s.writeIssue(r.Context()) }

// writeIssue writes in a transaction, the one function of fencewrite.Reached the walk reaches.
func (s *server) writeIssue(ctx context.Context) {
	if tx, err := s.pool.Begin(ctx); err == nil {
		_ = tx.Commit(ctx)
	}
}

// optionalActor is a stop no route reaches.
func (s *server) optionalActor(ctx context.Context) {
	_ = s.pool.Query(ctx, "select 1")
}

// claimWrite is a function of fencewrite.Reached no route reaches.
func (s *server) claimWrite(ctx context.Context) { s.writeIssue(ctx) }

// ensureSearchTermStats is an allowed function no route reaches.
func (s *server) ensureSearchTermStats() { s.writeIssue(context.Background()) }
