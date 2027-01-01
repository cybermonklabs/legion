package store

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/statements"
)

func TestEveryNodeTypeSaysWhatItIs(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	refusals := func() []string {
		t.Helper()
		rows, err := database.Pool.Query(t.Context(), `select id from graph_nodes where kind = 'supertag'`)
		if err != nil {
			t.Fatalf("read the types of nodes of the schema: %v", err)
		}
		types, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the types of nodes of the schema: %v", err)
		}
		if len(types) == 0 {
			t.Fatal("the schema has no type of node, so nothing was compared")
		}
		return statements.KindRefusals(statements.Kinds{Ends: types})
	}
	for _, problem := range refusals() {
		t.Error(problem)
	}
	if t.Failed() {
		return
	}

	if _, err := database.Pool.Exec(t.Context(), `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('supertag', 'parcel', 'supertag', 'project', 'live', now(), '{"kind": "system", "id": "test"}', 0)`); err != nil {
		t.Fatal(err)
	}
	if problems := refusals(); len(problems) != 1 || !strings.Contains(problems[0], "node/parcel has no line") {
		t.Errorf("control, a type with no statement: %q, want it named alone", problems)
	}
}
