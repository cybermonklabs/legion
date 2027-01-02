package store

import (
	"context"
	"errors"
	"fmt"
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
	refusals := func(name, change string) []string {
		t.Helper()
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		if _, err := tx.Exec(t.Context(), change); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		rows, err := tx.Query(t.Context(), `select id from graph_nodes where kind = 'supertag'`)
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
		return statements.SchemaTypeRefusals(types)
	}
	if problems := refusals("the schema", ``); len(problems) != 0 {
		t.Fatalf("the schema: %q", problems)
	}
	newType := func(name string) string {
		return `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ('supertag', '` + name + `', 'supertag', 'project', 'live', now(), '{"kind": "system", "id": "test"}', 0)`
	}
	for _, row := range []struct{ name, change, want string }{
		{"a type with no statement", newType("parcel"), "node/parcel has no line"},
		{"a type with the name of a kind", newType("handoff"), "node/handoff is only a kind"},
		{"a type with the name of a kind that only the lines of its types give", newType("artifact"), "node/artifact is only a kind"},
		{"a type that is gone", `delete from graph_nodes where kind = 'supertag' and id = 'callout'`, "node/callout is a type"},
	} {
		if problems := refusals(row.name, row.change); len(problems) != 1 || !strings.Contains(problems[0], row.want) {
			t.Errorf("%s: %q, want %q", row.name, problems, row.want)
		}
	}
}

var (
	betweenArms = regexp.MustCompile(`(?m)^(?:UNION|INTERSECT|EXCEPT)(?: ALL)?$`)
	fixedKind   = regexp.MustCompile(`(?m)^(?: SELECT|   ) '([^']+)'::text AS (from_kind|kind|to_kind),$`)
)

func kindsOfTheView(t *testing.T, connection *pgx.Conn) []string {
	t.Helper()
	var found statements.Kinds
	var problems []string
	views := []string{"graph_edges"}
	for next := 0; next < len(views); next++ {
		view := views[next]
		var definition string
		if err := connection.QueryRow(t.Context(), `select pg_get_viewdef($1::text::regclass)`, view).Scan(&definition); err != nil {
			t.Fatal(err)
		}
		for i, arm := range betweenArms.Split(strings.TrimSuffix(definition, ";"), -1) {
			described, err := connection.Prepare(t.Context(), "", arm)
			if err != nil {
				t.Fatalf("describe arm %d of %s: %v\n%s", i+1, view, err, arm)
			}
			fixed := map[string]string{}
			for _, match := range fixedKind.FindAllStringSubmatch(arm, -1) {
				fixed[match[2]] = match[1]
			}
			for _, field := range described.Fields {
				if !slices.Contains([]string{"from_kind", "kind", "to_kind"}, field.Name) {
					continue
				}
				word, isFixed := fixed[field.Name]
				switch {
				case isFixed && field.Name == "kind":
					found.Links = append(found.Links, word)
				case isFixed:
					found.Ends = append(found.Ends, word)
				default:
					column, ofView := "no column", false
					if err := connection.QueryRow(t.Context(), `
						select a.attrelid::regclass || '.' || a.attname, c.relkind = 'v'
						from pg_attribute a join pg_class c on c.oid = a.attrelid where a.attrelid = $1 and a.attnum = $2`,
						field.TableOID, int16(field.TableAttributeNumber)).Scan(&column, &ofView); err != nil && !errors.Is(err, pgx.ErrNoRows) {
						t.Fatal(err)
					}
					table, name, _ := strings.Cut(column, ".")
					from := []string{"from_kind", "to_kind"}
					if field.Name == "kind" {
						from = []string{"kind"}
					}
					switch {
					case ofView && slices.Contains(from, name):
						if !slices.Contains(views, table) {
							views = append(views, table)
						}
					case !slices.Contains(kindstest.Tables.Links, table) || !slices.Contains(from, name):
						problems = append(problems, fmt.Sprintf("arm %d of %s takes its %s from %s, and no test reads the kinds there: give one fixed word, or a kind of a table of kindstest.Tables\n%s", i+1, view, field.Name, column, arm))
					}
				}
			}
		}
	}
	return append(problems, statements.KindRefusals(found)...)
}

func TestEveryKindOfTheViewSaysWhatItIs(t *testing.T) {
	t.Parallel()
	connection, err := pgx.Connect(t.Context(), openTestStore(t).Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { connection.Close(context.Background()) })
	if problems := kindsOfTheView(t, connection); len(problems) != 0 {
		t.Fatal(strings.Join(problems, "\n"))
	}
	for _, row := range []struct{ name, kind, from, want string }{
		{"a fixed word with a statement", `'part_of'`, `issues i`, ""},
		{"a new fixed word", `'carries'`, `issues i`, "link/carries has no line"},
		{"a word of a condition", `case when i.key like 'A%' then 'carries' else 'part_of' end`, `issues i`, "takes its kind from no column"},
		{"a kind that is read", `r.kind`, `issues i join refs r on true`, ""},
		{"a kind that is read through a subquery", `r.kind`, `issues i join (select kind from refs offset 0) r on true`, ""},
		{"a kind of a table that is not read", `m.kind`, `issues i join user_threads m on true`, "takes its kind from user_threads.kind"},
		{"the kind of an end in the place of the kind of a link", `r.to_kind`, `issues i join refs r on true`, "takes its kind from refs.to_kind"},
		{"a column that is no kind", `r.from_id`, `issues i join refs r on true`, "takes its kind from refs.from_id"},
		{"a new word in an arm of two selects", `'part_of'`, `issues i union select 'issue', i.key, 'carries', 'issue', i.key, i.created_at, null, null from issues i`, "link/carries has no line"},
	} {
		for _, view := range []string{"graph_edges", "graph_edges_parents"} {
			tx, err := connection.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(t.Context(), `
				do $do$ begin
					execute 'create or replace view `+view+` as ' || rtrim(pg_get_viewdef('`+view+`'::regclass), ';') || $arm$
						union all select 'issue', i.key, `+row.kind+`, 'issue', i.key, i.created_at, null::bigint, null::text from `+row.from+`$arm$;
				end $do$`); err != nil {
				t.Fatalf("%s in %s: %v", row.name, view, err)
			}
			problems := kindsOfTheView(t, connection)
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			if len(problems) != min(1, len(row.want)) || !strings.Contains(strings.Join(problems, "\n"), row.want) {
				t.Errorf("%s in %s: %q, want %q", row.name, view, problems, row.want)
			}
		}
	}
}

func TestAKindLeftInACopyOfTheTemplateFailsItsTest(t *testing.T) {
	t.Parallel()
	admin := adminDatabaseURL(t)
	template := migratedTemplates.template(t, admin, latestVersion)
	kindstest.MustCheck(t, func(t testing.TB) string { return isolatedDatabase(t, admin, template) })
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
