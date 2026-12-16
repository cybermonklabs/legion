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
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// hiddenIssueKeys is each of keys that names what viewer may not read (issueKeyHiddenSQL): an issue
// of a project viewer does not see, and a key no issue holds whose prefix names such a project, so
// a key tells a hidden issue from a missing one to no viewer. Each is read as it stands now,
// whatever cut ctx reads at. It sends each key once: a listing names the same parent and the same
// issue its priority comes from for many rows, and the 7,421 rows of one priority's page named
// 18,814 keys. More than hiddenIssueKeysKeptPlan keys arrive under QueryExecModeDescribeExec, so
// Postgres plans the statement with them in hand, as refs.blockNodesAddressed sends a long list of
// blocks.
func hiddenIssueKeys(ctx context.Context, q store.Queryer, viewer model.Viewer, keys []string) (map[string]bool, error) {
	hidden := map[string]bool{}
	if len(keys) == 0 {
		return hidden, nil
	}
	keys = slices.Compact(slices.Sorted(slices.Values(keys)))
	arguments := []any{keys, access.VisibilityArgument(viewer)}
	if len(keys) > hiddenIssueKeysKeptPlan {
		arguments = append([]any{pgx.QueryExecModeDescribeExec}, arguments...)
	}
	rows, err := q.Query(asof.WithoutCut(ctx), hiddenIssueKeysStatement, arguments...)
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

// hiddenIssueKeysStatement is hiddenIssueKeys' read: the keys of $1 that name what the viewer bound
// at $2 may not read (issueKeyHiddenSQL).
var hiddenIssueKeysStatement = `select k.key from unnest($1::text[]) k(key) where ` + issueKeyHiddenSQL("k.key", "$2")

// hiddenIssueKeysKeptPlan is the most keys hiddenIssueKeys reads under the plan Postgres keeps for
// its statement rather than one it makes for the keys in hand. An array tells a generic plan
// nothing of its length, so that plan probes issues_pkey once for each key, as it would for a
// handful, and once Postgres keeps it, it serves every call on the connection, whatever the length.
// Measured on cmd/dispatch-seed's database at --scale 1 (20,000 issues), lagging statistics, at the
// seventh execution: the generic plan read the 18,814 keys that the 7,421 rows of one priority's
// page name in 23 ms, where the plan made for them took 4.5 ms; 8,000 keys took 15.7 ms against
// 6.1, and 20,000 took 34.6 against 7.5. From 1,000 to 5,000 keys the plan made for the keys cost
// at most 0.25 ms more than the kept one, its planning (3.10 ms against 3.03 at 1,000).
const hiddenIssueKeysKeptPlan = 1000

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
