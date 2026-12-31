package api

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type streamOrigins struct {
	server *server
	viewer model.Viewer
	unread error
	seen   map[string]bool
}

func (s *server) streamOriginsFor(ctx context.Context, w http.ResponseWriter) *streamOrigins {
	layer := originWriterWithin(w)
	if layer == nil || !layer.byBlock {
		return nil
	}
	_, unread := s.RequestViewer(ctx)
	viewer, _ := core.ViewerFrom(ctx)
	if access.SeesEveryRow(viewer) {
		return nil
	}
	layer.passes = true
	return &streamOrigins{server: s, viewer: viewer, unread: unread, seen: map[string]bool{}}
}

func originWriterWithin(w http.ResponseWriter) *originWriter {
	for {
		if layer, found := w.(*originWriter); found {
			return layer
		}
		wrapper, wraps := w.(interface{ Unwrap() http.ResponseWriter })
		if !wraps {
			return nil
		}
		w = wrapper.Unwrap()
	}
}

func (origins *streamOrigins) hide(ctx context.Context, tx pgx.Tx, texts [][]byte) error {
	named := make([]contracts.DispatchAgents, len(texts))
	var placed []contracts.DispatchWorkflowActor
	for index, text := range texts {
		agents, err := contracts.FindDispatchAgents(text)
		if err != nil {
			return err
		}
		named[index] = agents
		placed = append(placed, agents.Placed()...)
	}
	if len(placed) == 0 {
		return nil
	}
	if err := origins.ask(ctx, tx, placed); err != nil {
		return err
	}
	hides := agentsHiddenFrom(origins.viewer, origins.seen)
	for index := range texts {
		texts[index] = named[index].HideOrigins(hides)
	}
	return nil
}

func (origins *streamOrigins) ask(ctx context.Context, tx pgx.Tx, agents []contracts.DispatchWorkflowActor) error {
	asked := slices.DeleteFunc(agentsToAskFor(origins.viewer, agents), func(id string) bool {
		_, known := origins.seen[id]
		return known
	})
	var seen map[string]bool
	var unasked error
	if len(asked) > 0 {
		unasked = pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) (err error) {
			seen, err = origins.server.ProjectVisibleSessions(ctx, savepoint, asked, origins.viewer)
			return err
		})
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, id := range asked {
		origins.seen[id] = unasked == nil && seen[id]
	}
	if err := errors.Join(origins.unread, unasked); err != nil {
		origins.server.Log().WarnContext(ctx, "dispatch: a block of a list leaves without the origins of agents, since it could not be read which of them its caller sees",
			append([]any{"operation", core.RouteName(ctx)}, apirefusal.LogFields(err)...)...)
		origins.unread = nil
	}
	return nil
}
