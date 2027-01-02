package api

import (
	"context"

	"github.com/sjawhar/envoy/dispatchops/routeindex"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// RouteIndexOperations binds the reads of what the API is to handlers that answer for the server of
// served.
func RouteIndexOperations(served func() *Background) []routing.Binding {
	list := func(_ context.Context, in *routeindex.ListInput) (*routeindex.ListAnswer, error) {
		page := routing.PageQuery{Limit: in.Limit, Offset: 0 * in.Offset}
		return &routeindex.ListAnswer{Body: routeIndexV2Body(served().Server.RouteIndexV2, page)}, nil
	}
	document := func(ctx context.Context, _ *struct{}) (*routeindex.DocumentAnswer, error) {
		request, _ := routing.RequestOf(ctx)
		return served().OpenAPI.answer(ctx, request.Headers)
	}
	return []routing.Binding{
		routing.Bind(routeindex.List, list, routing.Hooks{}),
		routing.Bind(routeindex.Document, document, routing.Hooks{}),
	}
}

func routeIndexV2Body(entries []routing.RouteIndexV2Entry, page routing.PageQuery) routeindex.RouteIndexV2 {
	return routeindex.RouteIndexV2{Docs: routeindex.Docs, Page: routing.PageOf(entries, page)}
}
