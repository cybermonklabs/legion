//go:build testhooks

package storetest

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// TestEachStateOfAReleaseIsWhatItSays takes one database through the states in the order of production. Each state's
// control is the role of another one.
func TestEachStateOfAReleaseIsWhatItSays(t *testing.T) {
	t.Parallel()
	database := Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee) values ('STATE', 'State', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values ('STATE-1', 'STATE', 1, 'State', '{"kind":"user","id":"alice"}', 'A');
		insert into handoffs (issue_key, phase, version, body, author) values ('STATE-1', 'plan', 1, 'Before the release.', '{"kind":"user","id":"alice"}')`); err != nil {
		t.Fatal(err)
	}
	requests := RequestAsReleased(t, database)
	for _, state := range []struct {
		name         string
		enter        func(testing.TB, *store.Store)
		role, other  string
		paused, held bool
	}{
		{"as released", AsReleased, store.OpenRole, store.RequestRole, true, false},
		{"as the key fill begins", AsTheKeyFillBegins, store.RequestRole, store.OpenRole, false, false},
		{"as filled", AsFilled, store.RequestRole, store.OpenRole, false, true},
	} {
		state.enter(t, database)
		var body string
		var project *string
		var paused bool
		if err := database.Pool.QueryRow(t.Context(), `select h.body, h.project_key, c.paused from handoffs h, key_fill_control c`).Scan(&body, &project, &paused); err != nil {
			t.Fatal(err)
		}
		if body != "Before the release." || paused != state.paused || (project != nil) != state.held || project != nil && *project != "STATE" {
			t.Errorf("%s the handoff reads %q with the key %v and the key fill is paused: %t; want its words, a key: %t, and paused: %t",
				state.name, body, project, paused, state.held, state.paused)
		}
		RequireRoleOf(t, requests, state.name, state.role)
		var roles RequestRoles
		if _, err := requests.Pool.Exec(roles.Watch(store.WithViewer(t.Context(), store.Viewer{Person: "alice", Open: true}), "a read"), `select 1`); err != nil {
			t.Fatal(err)
		}
		if faults := roles.faults(state.other); len(faults) != 2 || !strings.HasPrefix(faults[0], "a read ran as "+state.role) {
			t.Errorf("control: %s the read counts as one of %s: %q", state.name, state.other, faults)
		}
	}
}

// TestARoleIsProvenByAReaderAlone: a request without a reader works as store.RequestRole in every state, so it neither
// proves nor refutes one, and a test whose requests all lack a reader has proven nothing.
func TestARoleIsProvenByAReaderAlone(t *testing.T) {
	t.Parallel()
	database := Open(t)
	requests := RequestAsReleased(t, database)
	var roles RequestRoles
	read := func(viewer store.Viewer) {
		t.Helper()
		if _, err := requests.Pool.Exec(roles.Watch(store.WithViewer(t.Context(), viewer), "a read"), `select 1`); err != nil {
			t.Fatal(err)
		}
	}
	read(store.Viewer{})
	for _, role := range []string{store.OpenRole, store.RequestRole} {
		if faults := roles.faults(role); len(faults) != 1 || !strings.HasPrefix(faults[0], "no request with a reader") {
			t.Errorf("after a read without a reader, %s has the faults %q, want that nothing is proven", role, faults)
		}
	}
	read(store.Viewer{Person: "alice", Open: true})
	if faults := roles.faults(store.OpenRole); len(faults) != 0 {
		t.Errorf("after a full member's read, %s has the faults %q, want none", store.OpenRole, faults)
	}
}

// TestTheKeysTakenAwayAreThoseThatTheReleaseAdds holds TakeKeysAway to columns that the schema before row security
// lacks. A column that it has holds what the release before wrote, and an emptied one would be no state of production.
func TestTheKeysTakenAwayAreThoseThatTheReleaseAdds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rows, err := OpenBeforeVersionForm(t).Pool.Query(ctx, `select table_name || '.' || column_name from information_schema.columns where table_schema = 'public'`)
	if err != nil {
		t.Fatal(err)
	}
	before, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	tables, err := emptiedKeys(ctx, Open(t).Pool)
	if err != nil {
		t.Fatal(err)
	}
	var emptied []string
	for _, table := range tables {
		for _, column := range table.columns {
			emptied = append(emptied, table.name+"."+column)
		}
	}
	for _, column := range emptied {
		if slices.Contains(before, column) {
			t.Errorf("%s stands in the schema before row security, so TakeKeysAway may not empty it (keysHeldBefore)", column)
		}
	}
	for table, column := range keysHeldBefore {
		if !slices.Contains(before, table+"."+column) {
			t.Errorf("keysHeldBefore names %s.%s, which the schema before row security lacks", table, column)
		}
	}
	for _, column := range []string{"comments.project_key", "messages.writer_project", "messages.recipient_decided", "search_records.maker_key"} {
		if !slices.Contains(emptied, column) {
			t.Errorf("TakeKeysAway leaves %s, a key of this release", column)
		}
	}
}
