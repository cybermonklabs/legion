package search

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/dispatchops/relatedsearches"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// RelatedOperations binds the check for related items to a handler that runs on the server that server
// answers.
func RelatedOperations(server func() *core.Server) []routing.Binding {
	handle := relatedHandlers{server}
	return []routing.Binding{routing.Bind(relatedsearches.Run, handle.run, routing.Hooks{Project: handle.project})}
}

type relatedHandlers struct{ server func() *core.Server }

func (h relatedHandlers) project(ctx context.Context, path routing.PathValues) (project string, private bool, err error) {
	s := h.server()
	return requestkit.Of(s).ProjectOfProject(ctx, s.Database(), path)
}

func (h relatedHandlers) run(ctx context.Context, in *relatedsearches.RunInput) (*relatedsearches.RunAnswer, error) {
	s := &Server{Server: h.server()}
	if _, err := s.LoadProject(ctx, s.Deps.Store.Pool, in.Project); err != nil {
		return nil, err
	}
	if length := text.Units16(in.Body.Title); length > contracts.IssueTitleMax {
		return nil, apiform.CapExceeded("title", length, contracts.IssueTitleMax)
	}
	viewer, err := in.Callers().Viewer(ctx)
	if err != nil {
		return nil, err
	}
	request, _ := routing.RequestOf(ctx)
	suggestions, err := s.related(ctx, viewer.(model.Viewer), in.Project, in.Body,
		slices.Contains(in.Include, relatedsearches.OtherProjects), request.Headers.Get(texttrees.Header) == "1")
	if err != nil {
		return nil, err
	}
	return &relatedsearches.RunAnswer{Body: *suggestions}, nil
}
