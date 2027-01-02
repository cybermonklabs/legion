//go:build testhooks

package store

import (
	"maps"
	"slices"
	"strings"
)

// RowSecuritySessionTuplesSQL renders the functions that pass a session's keys on and read its mark.
//
// sessionTuplesPrepareSQL is how a session change counts up to 201 naming tuples under its row lock, then makes or resets
// its mark before it touches other tables, including its node. A mark keeps made_at, the earliest start of the
// transactions that made or reset it, across a repeated session change and every committed step. Up to 200 tuples are stamped in that commit
// when no mark exists (sessionTuplesFinishSQL); a session's node leaves those tuples to the session once the session has
// a row. Before the tuple fill starts, an existing unfilled session's first keys may pass over tuples, but a session-row
// insert never does.
func RowSecuritySessionTuplesSQL(classes RowSecurityList) (string, error) {
	var sql strings.Builder
	var installed []string
	for _, name := range slices.Sorted(maps.Keys(classes)) {
		if classes[name].installed() && len(classes[name].CustomKeyColumns) == 0 {
			installed = append(installed, name)
		}
	}
	for _, parent := range []string{"agent_sessions", "graph_nodes"} {
		propagation, err := classes.propagateSQL(parent, installed)
		if err != nil {
			return "", err
		}
		if propagation == "" {
			continue
		}
		function, _, _ := strings.Cut(propagation, "\ncreate or replace trigger ")
		sql.WriteString(function + "\n")
	}
	return sql.String(), nil
}
