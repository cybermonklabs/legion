package store

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	racedFile      = "94000000-0000-4000-8000-000000000001"
	racedOtherFile = "94000000-0000-4000-8000-000000000002"
	racedAsk       = "94000000-0000-4000-8000-000000000003"
	racedComment   = "94000000-0000-4000-8000-000000000004"
)

func seedRacedChildren(t *testing.T, database *Store) {
	t.Helper()
	for _, project := range []string{"ALPHA", "BETA", "GAMMA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "issues", map[string]any{"key": "ALPHA-1", "project_key": "ALPHA", "number": 1})
	plant(t, database, "issues", map[string]any{"key": "ALPHA-2", "project_key": "ALPHA", "number": 2})
	changeRow(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by) values
		($1, 'writer', 'file', 'File', 'file', '{"kind":"user","id":"carol","project":"ALPHA"}'),
		($2, 'writer', 'other-file', 'Other file', 'file', '{"kind":"user","id":"carol","project":"ALPHA"}')`, racedFile, racedOtherFile)
	changeRow(t, database, `insert into artifact_versions (artifact_id, number, authors)
		values ($1, 1, '[{"kind":"user","id":"carol","project":"ALPHA"}]')`, racedFile)
	changeRow(t, database, `insert into reference_excerpt_freshness (artifact_id, version) values ($1, 1)`, racedFile)
	changeRow(t, database, `insert into asks (id, issue_key, author, question)
		values ($1, 'ALPHA-1', '{"kind":"user","id":"carol"}', 'first')`, racedAsk)
	changeRow(t, database, `insert into comments (id, issue_key, author, body)
		values ($1, 'ALPHA-1', '{"kind":"user","id":"carol"}', 'first')`, racedComment)
}

func TestAStampRefusesAParentThatDoesNotStampItAgain(t *testing.T) {
	t.Parallel()
	silent := maps.Clone(RowSecurityClasses)
	messages := silent["messages"]
	messages.Changes = nil
	silent["messages"] = messages
	if _, err := RowSecurityClasses.stampSQL("messages"); err != nil {
		t.Fatal(err)
	}
	if _, err := silent.stampSQL("messages"); err == nil || !strings.Contains(err.Error(), "a stamp of messages reads messages without a lock") {
		t.Errorf("a reply whose first message no longer stamps it again answers %v", err)
	}
	unpropagated := RowSecurityList{
		"kept":  {Class: RowSecurityProject, CustomKeyColumns: []RowSecurityColumn{{"project_key", "text"}}},
		"child": {Class: RowSecurityProject, Parents: from{rowOf("kept", "p.id = t.kept_id")}},
	}
	if _, err := unpropagated.stampSQL("child"); err == nil || !strings.Contains(err.Error(), "a stamp of child reads kept without a lock") {
		t.Errorf("a child whose parent propagates nothing answers %v", err)
	}
}

func withGraphTables() RowSecurityList {
	classes := maps.Clone(RowSecurityClasses)
	for _, name := range []string{"graph_nodes", "graph_tuples"} {
		table := classes[name]
		table.Unkeyed, table.Activated = false, true
		classes[name] = table
	}
	return classes
}

func TestEveryLiveSessionEdgeIsOrderedWithTheFirstUse(t *testing.T) {
	t.Parallel()
	classes := withGraphTables()
	ordered := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(classes)) {
		table := classes[name]
		if !table.installed() || len(table.CustomKeyColumns) != 0 {
			continue
		}
		for _, edge := range table.edges() {
			if edge.Copy || edge.Table != "agent_sessions" && edge.Table != "graph_nodes" {
				continue
			}
			stamp, err := classes.stampSQL(name)
			if err != nil {
				t.Fatal(err)
			}
			_, session, err := namedSession(edge)
			if err != nil {
				t.Fatal(err)
			}
			look := strings.Index(stamp, "from public.agent_sessions named where named.id = "+session+" for key share;")
			lock := strings.Index(stamp, "pg_advisory_xact_lock_shared(1397052243, hashtext("+session+"));")
			parents := strings.Index(stamp, " p where ")
			if look < 0 || lock < look || parents < lock {
				t.Errorf("%s on %q: the look for the session is at %d, its lock at %d and the first parent read at %d, want that order", name, edge.On, look, lock, parents)
			}
			ordered[name] = true
		}
	}
	for _, name := range []string{"session_owners", "write_suggestions", "events", "graph_nodes", "graph_tuples"} {
		if !ordered[name] {
			t.Errorf("no live session edge of %s was read", name)
		}
	}
	for _, edge := range []RowSecurityParent{rowOf("agent_sessions", "p.id = lower(t.session_id)"), rowOf("graph_nodes", "p.kind || p.id = t.node")} {
		unread := RowSecurityList{"agent_sessions": classes["agent_sessions"], "graph_nodes": {Class: RowSecurityProject},
			"child": {Class: RowSecurityOwned, Owner: deploymentOwned, Parents: from{edge}}}
		if _, err := unread.stampSQL("child"); err == nil || !strings.Contains(err.Error(), "the edge to "+edge.Table+" on ") {
			t.Errorf("an edge on %q answers %v, want a refusal to render it", edge.On, err)
		}
	}
}

func TestOnlyAnAbsentSessionNodeTakesTheFirstUseLock(t *testing.T) {
	t.Parallel()
	database, classes := openTestStore(t), withGraphTables()
	statements, err := rowSecuritySQL(classes, []string{"graph_nodes", "graph_tuples"})
	if err != nil {
		t.Fatal(err)
	}
	seedRacedChildren(t, database)
	changeRow(t, database, `insert into agent_sessions (id) values ('known')`)
	plant(t, database, "graph_nodes", map[string]any{"kind": "issue", "id": "ALPHA-8", "made_by": map[string]any{"kind": "user", "id": "carol"}})
	plant(t, database, "graph_tuples", map[string]any{"seq": 900000001, "from_kind": "issue", "from_id": "ALPHA-8", "kind": "touches", "to_kind": "issue", "to_id": "ALPHA-2", "who": map[string]any{"kind": "user", "id": "carol"}})
	for _, name := range []string{"graph_nodes", "graph_tuples"} {
		changeRow(t, database, statements.Columns[name])
	}
	changeRow(t, database, statements.Stamps)
	for _, write := range []struct {
		statement string
		locks     int
	}{
		{`update graph_nodes set id = 'ALPHA-9' where id = 'ALPHA-8'`, 0},
		{`update graph_nodes set kind = 'session', id = 'known' where id = 'ALPHA-8'`, 0},
		{`update graph_nodes set kind = 'session', id = 'absent' where id = 'ALPHA-8'`, 1},
		{`update graph_tuples set to_id = 'ALPHA-1' where seq = 900000001`, 0},
		{`update graph_tuples set to_kind = 'session', to_id = 'known' where seq = 900000001`, 0},
		{`update graph_tuples set to_kind = 'session', to_id = 'absent' where seq = 900000001`, 1},
		{`update graph_tuples set from_kind = 'session', from_id = 'known' where seq = 900000001`, 0},
		{`update graph_tuples set from_kind = 'session', from_id = 'absent' where seq = 900000001`, 1},
	} {
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if tag, err := tx.Exec(t.Context(), write.statement); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("%s: %d rows (%v)", write.statement, tag.RowsAffected(), err)
		}
		var locks int
		if err := tx.QueryRow(t.Context(), `select count(*) from pg_locks where locktype = 'advisory' and pid = pg_backend_pid() and classid::bigint = $1`, int64(SessionLockNamespace)).Scan(&locks); err != nil {
			t.Fatal(err)
		}
		if locks != write.locks {
			t.Errorf("%s takes %d first-use locks, want %d", write.statement, locks, write.locks)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestATieAndAPlacingUseOfOneSessionBothCommit(t *testing.T) {
	t.Parallel()
	const tie = `insert into session_owners (session_id, login) values ('shared', 'dave')`
	for _, row := range []struct{ name, first, second string }{
		{"the tie first", tie, recordSessionUse},
		{"the use first", recordSessionUse, tie},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			database := openTestStore(t)
			seedRacedChildren(t, database)
			if _, err := RecordSessionUse(ctx, database.Pool, SessionUse{Session: "shared", Person: "carol"}); err != nil {
				t.Fatal(err)
			}
			changeRow(t, database, `insert into session_owners (session_id, login) values ('shared', 'carol')`)
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from agent_sessions t`), `{"person":"carol", "project_key":null}`)

			args := func(statement string) []any {
				if statement == recordSessionUse {
					return []any{"shared", "carol", "ALPHA", []string{"ALPHA"}, true}
				}
				return nil
			}
			first, firstPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			second, secondPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := first.Exec(ctx, row.first, args(row.first)...); err != nil {
				t.Fatal(err)
			}
			answered := startRowSecurityStatement(t, ctx, second, row.second, args(row.second)...)
			if err, early := awaitBlockedBy(t, database, firstPID, secondPID, answered); early {
				t.Fatalf("the second write did not wait for the session's row: %v", err)
			}
			if err := first.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the second write after the first commits", answered); err != nil {
				t.Fatal(err)
			}
			if err := second.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from agent_sessions t`), `{"person":"carol", "project_key":"ALPHA"}`)
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from session_owners t where login = 'dave'`), `{"project_key":"ALPHA"}`)
		})
	}
}
