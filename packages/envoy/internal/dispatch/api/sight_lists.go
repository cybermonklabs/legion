package api

// sight_lists.go is what a route's handler binds to hold the rows it answers to its caller's
// viewer, the routes classed sightFiltered (sight.go): the viewer itself, and the issues of a
// project the viewer does not see that a row of a project it does see names, which the answer
// leaves out (an issue's blocked_by, needs, parent and children, an event's payload, a map's
// cards). A viewer that sees every row (viewerSeesEveryRow) holds nothing, so each statement reads
// as it did before any project could be private, and a deployment that holds no private project
// and no restricted member answers every list as it did.

import (
	"context"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// heldViewer is the viewer r's handler holds the rows it answers to, and whether it holds any:
// the viewer the sight gate carried on r (requestViewer), else the one its caller resolves to now
// (callerViewer), and held false for one that sees every row. A caller that does not resolve is an
// error, never a viewer that sees everything.
func (s *server) heldViewer(r *http.Request) (model.Viewer, bool, error) {
	viewer, carried := viewerFrom(r.Context())
	if !carried {
		resolved, err := s.callerViewer(r)
		if err != nil {
			return model.Viewer{}, false, err
		}
		viewer = resolved
	}
	return viewer, !viewerSeesEveryRow(viewer), nil
}

// heldSight is heldViewer's viewer where r's handler holds the rows it answers to it, and nil for
// a caller that sees every row.
func (s *server) heldSight(r *http.Request) (*model.Viewer, error) {
	viewer, held, err := s.heldViewer(r)
	if err != nil || !held {
		return nil, err
	}
	return &viewer, nil
}

// hiddenIssueKeys is each of keys that names an issue of a project viewer does not see
// (access.ProjectClause over the issue's project, as it stands now, whatever cut ctx reads at). A
// key no issue holds is not among them.
func hiddenIssueKeys(ctx context.Context, q queryer, viewer model.Viewer, keys []string) (map[string]bool, error) {
	hidden := map[string]bool{}
	if len(keys) == 0 {
		return hidden, nil
	}
	rows, err := q.Query(asof.WithoutCut(ctx), `select i.key from public.issues i where i.key = any($1::text[]) and not `+
		access.ProjectClause("i.project_key", "$2"), keys, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read which named issues the caller does not see: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, fmt.Errorf("read which named issues the caller does not see: %w", err)
		}
		hidden[key] = true
	}
	return hidden, rows.Err()
}

// withoutHidden is keys in their order with each one hidden names left out: nil for nil, so a list
// the answer leaves out stays out, and empty, not nil, for a list every key of which is hidden.
func withoutHidden(keys []string, hidden map[string]bool) []string {
	if keys == nil {
		return nil
	}
	kept := make([]string, 0, len(keys))
	for _, key := range keys {
		if !hidden[key] {
			kept = append(kept, key)
		}
	}
	return kept
}
