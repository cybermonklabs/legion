package api

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

// telemetryScope is the read of one project's numbers from the event store for the caller of r:
// the project, and every project the caller sees now as access.Resolve reads them through
// VisibleProjectsSQL (viewerOf), which each statement of the read filters by beside the project
// (telemetry.Scope). A project the caller does not see is errProjectNotFound, 404
// PROJECT_NOT_FOUND as every other read of a hidden project answers, so the answer tells a hidden
// project from a missing one no more than they do. The caller is the one the request already
// resolved where a layer before the handler read its projects (requestViewer), and is otherwise
// resolved here (callerViewer). It reads Postgres alone, so a route calls it whether or not the
// deployment configures a reader, and the caller's check never depends on ClickHouse.
func (s *server) telemetryScope(ctx context.Context, r *http.Request, project string) (telemetry.Scope, error) {
	viewer, err := s.requestViewer(ctx)
	if errors.Is(err, errNoRequestViewer) {
		viewer, err = s.callerViewer(r.WithContext(ctx))
	}
	if err != nil {
		return telemetry.Scope{}, err
	}
	// The check reads the list the statements filter by, so no project passes the one and fails
	// the other.
	if !slices.Contains(viewer.Sees, project) {
		return telemetry.Scope{}, errProjectNotFound()
	}
	return telemetry.Scope{Project: project, Visible: viewer.Sees}, nil
}
