package store

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/statements"
	"github.com/sjawhar/envoy/internal/dispatch/statements/kindstest"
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

var (
	viewKind  = regexp.MustCompile(`\bAS (from_kind|kind|to_kind)\b`)
	fixedKind = regexp.MustCompile(`'([^']+)'::text(?:\s+ELSE \w+\.\w+\s+END)? AS (from_kind|kind|to_kind)\b`)
)

func fixedKindsOf(t *testing.T, definition string) statements.Kinds {
	t.Helper()
	fixed := fixedKind.FindAllStringSubmatch(definition, -1)
	if named := viewKind.FindAllString(definition, -1); len(fixed) == 0 || len(fixed) != len(named) {
		t.Fatalf("graph_edges names a kind in %d places, and this test reads the word of %d: read the others too", len(named), len(fixed))
	}
	var found statements.Kinds
	for _, match := range fixed {
		if match[2] == "kind" {
			found.Links = append(found.Links, match[1])
		} else {
			found.Ends = append(found.Ends, match[1])
		}
	}
	return found
}

func TestEveryKindOfTheViewSaysWhatItIs(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	var definition string
	if err := database.Pool.QueryRow(t.Context(), `select pg_get_viewdef('public.graph_edges'::regclass)`).Scan(&definition); err != nil {
		t.Fatal(err)
	}
	for _, problem := range statements.KindRefusals(fixedKindsOf(t, definition)) {
		t.Error(problem)
	}
	control := strings.Replace(definition, "'child_of'::text AS kind", "'carries'::text AS kind", 1)
	if problems := statements.KindRefusals(fixedKindsOf(t, control)); len(problems) != 1 || !strings.Contains(problems[0], "link/carries has no line") {
		t.Errorf("control, a view with a new link: %q, want it named alone", problems)
	}
}

func TestTheReadOfTheKindsTakesEveryTableThatHasOne(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	rows, err := database.Pool.Query(t.Context(), `
		select c.relname::text from pg_class c
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p')
			and exists (select from pg_attribute a where a.attrelid = c.oid and a.attname = 'kind')
			and exists (select from pg_attribute a where a.attrelid = c.oid and a.attname in ('to_kind', 'supertag'))
		order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	holding, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if read := slices.Sorted(slices.Values(slices.Concat(kindstest.Tables.Nodes, kindstest.Tables.Links))); !slices.Equal(read, holding) {
		t.Errorf("kindstest.Tables has %q, and the tables with a kind of a node or a link are %q", read, holding)
	}
}
