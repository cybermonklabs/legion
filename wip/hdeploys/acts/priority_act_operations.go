package issues

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/dispatchops/priorityacts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// PriorityActOperations binds the operation of a priority's acts to its handler, which runs on the server
// that server answers.
func PriorityActOperations(server func() *core.Server) []routing.Binding {
	handle := priorityActHandlers{server}
	return []routing.Binding{routing.Bind(priorityacts.List, handle.list, routing.Hooks{})}
}

type priorityActHandlers struct{ server func() *core.Server }

func (h priorityActHandlers) list(ctx context.Context, in *priorityacts.ListInput) (*priorityacts.ListAnswer, error) {
	s := &Server{Server: h.server()}
	_, held, err := prioritystore.Read(ctx, s.Deps.Store.Pool, in.ID)
	if err != nil {
		return nil, err
	}
	if !held {
		return nil, core.Errorf(apicode.PriorityNotFound, "no priority of the id %q", in.ID)
	}
	acts, err := priorityActsOf(ctx, s.Deps.Store.Pool, in.ID)
	if err != nil {
		return nil, err
	}
	if in.Sort == "at" {
		slices.Reverse(acts)
	}
	page := routing.PageOf(acts, routing.PageQuery{Limit: in.Limit, Offset: in.Offset})
	request, _ := routing.RequestOf(ctx)
	reader := s.ReadDisplayTrees(ctx, request.Headers.Get(texttrees.Header) == "1")
	shapePriorityActs(reader, page.Items)
	reader.Resolve()
	return &priorityacts.ListAnswer{Body: page}, nil
}
