package api

import (
	"context"

	"github.com/sjawhar/envoy/dispatchops/testreports"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// TestReportOperations binds the operation of a CI run's test report (package testreports) to its
// handler, which runs on the server that server answers.
func TestReportOperations(server func() *core.Server) []routing.Binding {
	handle := testReportHandlers{server}
	return []routing.Binding{
		routing.Bind(testreports.Record, handle.record, routing.Hooks{Project: handle.project}),
	}
}

type testReportHandlers struct{ server func() *core.Server }

// project is the project of the path's key, and whether it is private, as the server reads the
// project of every route whose path names one (routing.ProjectPathProject).
func (h testReportHandlers) project(ctx context.Context, path routing.PathValues) (string, bool, error) {
	s := h.server()
	return requestkit.Of(s).ProjectOfProject(ctx, s.Deps.Store.Pool, path)
}

func (h testReportHandlers) record(ctx context.Context, in *testreports.RecordInput) (*testreports.RecordAnswer, error) {
	receipt, err := (&server{Server: h.server()}).recordTestReport(ctx, in)
	if err != nil {
		return nil, err
	}
	return &testreports.RecordAnswer{Body: receipt}, nil
}
