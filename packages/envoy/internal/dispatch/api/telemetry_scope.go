package api

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry"
)

func (s *server) telemetryScope(ctx context.Context, r *http.Request, project string) (telemetry.Scope, error) {
	viewer, err := s.requestViewer(ctx)
	if errors.Is(err, errNoRequestViewer) {
		viewer, err = s.callerViewer(r.WithContext(ctx))
	}
	if err != nil {
		return telemetry.Scope{}, err
	}
	if !slices.Contains(viewer.Sees, project) {
		return telemetry.Scope{}, errProjectNotFound()
	}
	return telemetry.Scope{Project: project, Visible: viewer.Sees}, nil
}
