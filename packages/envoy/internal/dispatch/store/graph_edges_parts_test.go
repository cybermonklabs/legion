//go:build testhooks

package store

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const graphEdgesPartPrefix = "graph_edges_"

var graphEdgesPartWriter = regexp.MustCompile(`^-- Last written by (\d{14}_\w+)\.$`)

// TestGraphEdgesReadsWhatTheFilesOfItsPartsState: two branches that each write a view can merge without a conflict, and
// the migration that runs last then takes the other's change away. So each part of graph_edges has a file, a change of
// a part changes the first line of its file, and the migrated database holds what the files say.
func TestGraphEdgesReadsWhatTheFilesOfItsPartsState(t *testing.T) {
	t.Parallel()
	parts, migrations := readGraphEdgesParts(t), shippedMigrations(t)
	tx, err := openTestStore(t).Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	for _, fault := range graphEdgesPartFaults(t, tx, parts, migrations) {
		t.Error(fault)
	}
	if t.Failed() {
		return
	}

	asks := parts["asks"]
	varied := `create or replace view graph_edges_varied
  with (security_invoker = on) as
  select from_kind, from_id, kind::varchar, to_kind, to_id, created_at, source_seq, dependency_kind from graph_edges_asks`
	writesAsks := pgmigrate.Migration{Version: 29990101000000, Name: "29990101000000_asks_again.up.sql", SQL: asks}
	for _, control := range []struct {
		name, statement, part, want string
		files                       map[string]string
		later                       []pgmigrate.Migration
	}{
		{
			name:      "a migration writes an older text of a part",
			statement: strings.Replace(asks, "where k.node_kind is null", "", 1),
			part:      "asks",
			want:      "graph_edges_asks is not what graph_edges/asks.sql states",
		},
		{
			name:      "a migration writes a part, and its file does not name it",
			statement: asks,
			part:      "asks",
			later:     []pgmigrate.Migration{writesAsks},
			want:      "29990101000000_asks_again writes graph_edges_asks last, and the first line of graph_edges/asks.sql names",
		},
		{
			name:      "a migration leaves a part out of graph_edges",
			statement: graphEdgesOf(slices.DeleteFunc(slices.Sorted(maps.Keys(parts)), func(part string) bool { return part == "asks" })),
			part:      "asks",
			want:      "graph_edges leaves out graph_edges_asks",
		},
		{
			name: "a migration writes a select of a part into graph_edges itself",
			statement: graphEdgesOf(slices.Sorted(maps.Keys(parts))) +
				` union all select 'ask', ask_id::text, 'followed_by', 'session', session_id, since, null, null from ask_followers`,
			part: "ask_followers",
			want: "graph_edges holds a select that is none of the parts",
		},
		{
			name:      "a part has other rights than graph_edges",
			statement: `revoke select on graph_edges_asks from dispatch_app`,
			part:      "asks",
			want:      "graph_edges_asks has the rights",
		},
		{
			name:      "a part reads its tables past the row policies of its reader",
			statement: `alter view graph_edges_asks set (security_invoker = off)`,
			part:      "asks",
			want:      "graph_edges_asks is not what graph_edges/asks.sql states",
		},
		{
			name:      "a part has no file",
			statement: `create view graph_edges_planted with (security_invoker = on) as select * from graph_edges_asks`,
			part:      "planted",
			want:      "graph_edges_planted has no file graph_edges/planted.sql",
		},
		{
			name:      "a part has a column of another type",
			statement: varied + ";" + graphEdgesOf(append(slices.Sorted(maps.Keys(parts)), "varied")),
			files:     map[string]string{"varied": "-- Last written by 29990101000000_asks_again.\n" + varied},
			later:     []pgmigrate.Migration{{Version: 29990101000000, Name: "29990101000000_asks_again.up.sql", SQL: varied}},
			part:      "varied",
			want:      "graph_edges_varied has the columns",
		},
	} {
		t.Run("control: "+control.name, func(t *testing.T) {
			planted, err := tx.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer planted.Rollback(t.Context())
			if _, err := planted.Exec(t.Context(), control.statement); err != nil {
				t.Fatal(err)
			}
			files := maps.Clone(parts)
			maps.Copy(files, control.files)
			faults := graphEdgesPartFaults(t, planted, files, slices.Concat(migrations, control.later))
			if !slices.ContainsFunc(faults, func(fault string) bool { return strings.Contains(fault, control.want) }) {
				t.Errorf("the faults are %q, want one that says %q", faults, control.want)
			}
			for _, fault := range faults {
				if !strings.Contains(fault, control.part) {
					t.Errorf("a fault of another part than %s: %q", control.part, fault)
				}
			}
		})
	}
}

func readGraphEdgesParts(t *testing.T) map[string]string {
	t.Helper()
	paths, err := filepath.Glob("graph_edges/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatal("graph_edges holds no file of a part")
	}
	parts := map[string]string{}
	for _, path := range paths {
		text, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		parts[strings.TrimSuffix(filepath.Base(path), ".sql")] = string(text)
	}
	return parts
}

func graphEdgesOf(parts []string) string {
	selects := make([]string, len(parts))
	for index, part := range parts {
		selects[index] = "select * from " + graphEdgesPartPrefix + part
	}
	return "create or replace view graph_edges with (security_invoker = on) as " + strings.Join(selects, " union all ")
}

func graphEdgesPartFaults(t *testing.T, tx pgx.Tx, parts map[string]string, migrations []pgmigrate.Migration) []string {
	t.Helper()
	var faults []string
	refuse := func(format string, args ...any) { faults = append(faults, fmt.Sprintf(format, args...)) }

	views := readGraphEdgesViews(t, tx)
	whole := views["graph_edges"]
	arms := map[string]int{}
	for _, arm := range strings.Split(strings.TrimSuffix(whole.definition, ";"), "\nUNION ALL\n") {
		arms[arm]++
	}
	known, writers := graphEdgesWriters(migrations)
	for _, part := range slices.Sorted(maps.Keys(parts)) {
		view, file := graphEdgesPartPrefix+part, "graph_edges/"+part+".sql"
		standing, stands := views[view]
		if !stands {
			refuse("%s states %s, which no migration makes: add a migration with the text of the file", file, view)
			continue
		}
		if stated := buildGraphEdgesPart(t, tx, part, parts[part]); standing.definition != stated.definition || standing.options != stated.options {
			refuse("%s is not what %s states: the database holds %q where the file has %q. Another branch can have changed this part too. "+
				"Put both changes into the file, write its whole text in a migration that is newer than each that writes the view, and name that migration in the first line of the file",
				view, file, standing.textBeside(stated), stated.textBeside(standing))
		}
		if !slices.Equal(standing.columns, whole.columns) {
			refuse("%s has the columns %q, and graph_edges %q: PostgreSQL joins the parts before it plans a read only where each column has the same name and type in every part, so cast the column in %s",
				view, standing.columns, whole.columns, file)
		}
		if standing.rights != whole.rights {
			refuse("%s has the rights %s, and graph_edges %s: grant the same ones", view, standing.rights, whole.rights)
		}
		first, _, _ := strings.Cut(parts[part], "\n")
		named, last := "", writers[view]
		if line := graphEdgesPartWriter.FindStringSubmatch(first); line != nil {
			named = line[1]
		}
		switch {
		case named == "":
			refuse("the first line of %s is %q: write `-- Last written by <the migration>.`, so that two branches that change the file meet there", file, first)
		case !known[named]:
			refuse("the first line of %s names %s, which is no migration: name %s", file, named, last)
		case last != "" && named != last:
			refuse("%s writes %s last, and the first line of %s names %s: put into the file what %s writes and name it there, or write the file's text in a newer migration",
				last, view, file, named, last)
		}
		switch arm := whole.armOver(view); arms[arm] {
		case 1:
		case 0:
			refuse("graph_edges leaves out %s: write graph_edges in a newer migration, with a `select * from` of each part", view)
		default:
			refuse("graph_edges lists %s %d times: write graph_edges in a newer migration, with a `select * from` of each part", view, arms[arm])
		}
		delete(arms, whole.armOver(view))
	}
	for _, arm := range slices.Sorted(maps.Keys(arms)) {
		refuse("graph_edges holds a select that is none of the parts: move it into the file of a part, and write graph_edges in a newer migration:\n%s", arm)
	}
	for _, view := range slices.Sorted(maps.Keys(views)) {
		if part, is := strings.CutPrefix(view, graphEdgesPartPrefix); is && parts[part] == "" {
			refuse("%s has no file graph_edges/%s.sql: add one with its text", view, part)
		}
	}
	return faults
}

type graphEdgesView struct {
	columns                     []string
	definition, options, rights string
}

func (v graphEdgesView) armOver(view string) string {
	items := make([]string, len(v.columns))
	for index, column := range v.columns {
		name, _, _ := strings.Cut(column, " ")
		items[index] = view + "." + name
	}
	return " SELECT " + strings.Join(items, ",\n    ") + "\n   FROM " + view
}

func (v graphEdgesView) textBeside(other graphEdgesView) string {
	mine, others := strings.Split(v.options+"\n"+v.definition, "\n"), strings.Split(other.options+"\n"+other.definition, "\n")
	for index, line := range mine {
		if index >= len(others) || others[index] != line {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

const graphEdgesViewColumns = `
	array(select attname || ' ' || format_type(atttypid, atttypmod) from pg_attribute where attrelid = c.oid and attnum > 0 order by attnum),
	pg_get_viewdef(c.oid, true),
	coalesce(c.reloptions::text, ''),
	array(select held::text from unnest(c.relacl) held
		union all select attname || ' ' || attacl::text from pg_attribute where attrelid = c.oid and attacl is not null
		order by 1)::text`

func readGraphEdgesViews(t *testing.T, tx pgx.Tx) map[string]graphEdgesView {
	t.Helper()
	rows, err := tx.Query(t.Context(), `select c.relname::text, `+graphEdgesViewColumns+`
		from pg_class c where c.relkind = 'v' and c.relnamespace = 'public'::regnamespace and c.relname ~ '^graph_edges(_|$)'`)
	if err != nil {
		t.Fatal(err)
	}
	views := map[string]graphEdgesView{}
	var name string
	var view graphEdgesView
	if _, err := pgx.ForEachRow(rows, []any{&name, &view.columns, &view.definition, &view.options, &view.rights}, func() error {
		views[name] = view
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return views
}

func buildGraphEdgesPart(t *testing.T, tx pgx.Tx, part, text string) graphEdgesView {
	t.Helper()
	const opening = "create or replace view "
	view := graphEdgesPartPrefix + part
	if !slices.Equal(writtenIn(text), []string{"view " + view}) || strings.Count(text, opening+view+"\n") != 1 {
		t.Fatalf("graph_edges/%s.sql has to hold one statement, `%s%s`", part, opening, view)
	}
	stated := "stated_" + part
	if _, err := tx.Exec(t.Context(), strings.Replace(text, opening+view, opening+"pg_temp."+stated, 1)); err != nil {
		t.Fatalf("build the view of graph_edges/%s.sql: %v", part, err)
	}
	var built graphEdgesView
	if err := tx.QueryRow(t.Context(), `select `+graphEdgesViewColumns+` from pg_class c where c.oid = ('pg_temp.' || $1)::regclass`, stated).
		Scan(&built.columns, &built.definition, &built.options, &built.rights); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `drop view pg_temp.`+stated); err != nil {
		t.Fatal(err)
	}
	return built
}

func graphEdgesWriters(migrations []pgmigrate.Migration) (known map[string]bool, writers map[string]string) {
	known, writers = map[string]bool{}, map[string]string{}
	for _, migration := range slices.SortedFunc(slices.Values(migrations), func(a, b pgmigrate.Migration) int { return a.Version - b.Version }) {
		if migration.Baseline != nil {
			for _, covered := range migration.Baseline.Covers {
				known[strings.TrimSuffix(covered.Identity.Name, ".up.sql")] = true
			}
			continue
		}
		name := strings.TrimSuffix(migration.Name, ".up.sql")
		known[name] = true
		if !strings.Contains(migration.SQL, graphEdgesPartPrefix) {
			continue
		}
		for _, object := range writtenIn(migration.SQL) {
			if view, is := strings.CutPrefix(object, "view "); is {
				writers[view] = name
			}
		}
	}
	return known, writers
}
