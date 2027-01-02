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

	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const graphEdgesPartPrefix = "graph_edges_"

var graphEdgesWritersLine = regexp.MustCompile(`^-- Written by (\d{14}_\w+(?:, \d{14}_\w+)*)\.$`)

// TestGraphEdgesReadsWhatItsFilesState: two branches that each write a view can merge without a conflict, and the
// migration that runs last then takes the other's change away. So the list graph_edges and each of its parts has a
// file, a change of one changes the first line of its file, and the migrated database holds what the files say. A
// deployed database runs migrations in the order of the merges and this one in the order of their numbers, so the first
// line names every writer, and the numbers rise: both orders then end with the same text.
func TestGraphEdgesReadsWhatItsFilesState(t *testing.T) {
	t.Parallel()
	files, migrations := readGraphEdgesFiles(t), shippedMigrations(t)
	tx, err := openTestStore(t).Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	for _, fault := range graphEdgesFaults(t, tx, files, migrations) {
		t.Error(fault)
	}
	if t.Failed() {
		return
	}

	asks, list := files["graph_edges_asks"], files["graph_edges"]
	listWith := func(arm string) string { return strings.TrimSuffix(list, ";\n") + " union all " + arm }
	varied := `create or replace view graph_edges_varied
  with (security_invoker = on) as
  select from_kind, from_id, kind::varchar, to_kind, to_id, created_at, source_seq, dependency_kind from graph_edges_asks`
	first := func(sql string) pgmigrate.Migration {
		return pgmigrate.Migration{Version: 29990101000001, Name: "29990101000001_first.up.sql", SQL: sql}
	}
	second := func(sql string) pgmigrate.Migration {
		return pgmigrate.Migration{Version: 29990101000002, Name: "29990101000002_second.up.sql", SQL: sql}
	}
	alsoBy := func(text, names string) string { return strings.Replace(text, ".\n", ", "+names+".\n", 1) }
	for _, control := range []struct {
		name, statement, view, want string
		files                       map[string]string
		later                       []pgmigrate.Migration
	}{
		{
			name:      "a migration writes an older text of a part",
			statement: strings.Replace(asks, "where k.node_kind is null", "", 1),
			view:      "graph_edges_asks",
			want:      "-  WHERE k.node_kind IS NULL",
		},
		{
			name:  "a migration merges after one with a higher number that wrote the same part",
			view:  "graph_edges_asks",
			files: map[string]string{"graph_edges_asks": alsoBy(asks, "29990101000002_second")},
			later: []pgmigrate.Migration{first(asks), second(asks)},
			want:  "29990101000001_first writes graph_edges_asks, and the first line of graph_edges/asks.sql does not name it",
		},
		{
			name:  "the same migration is named after the one with the higher number",
			view:  "graph_edges_asks",
			files: map[string]string{"graph_edges_asks": alsoBy(asks, "29990101000002_second, 29990101000001_first")},
			later: []pgmigrate.Migration{first(asks), second(asks)},
			want:  "the first line of graph_edges/asks.sql names 29990101000001_first after 29990101000002_second",
		},
		{
			name:  "a migration merges after one with a higher number that wrote the list",
			view:  "graph_edges",
			files: map[string]string{"graph_edges": alsoBy(list, "29990101000002_second")},
			later: []pgmigrate.Migration{first(list), second(list)},
			want:  "29990101000001_first writes graph_edges, and the first line of graph_edges.sql does not name it",
		},
		{
			name:  "a file names a migration that does not write its view",
			view:  "graph_edges_asks",
			files: map[string]string{"graph_edges_asks": alsoBy(asks, "29990101000001_first")},
			later: []pgmigrate.Migration{first("select 1")},
			want:  "the first line of graph_edges/asks.sql names 29990101000001_first, which does not write graph_edges_asks",
		},
		{
			name:      "a migration leaves a part out of graph_edges",
			statement: strings.Replace(list, "  select * from graph_edges_asks\n  union all\n", "", 1),
			view:      "graph_edges_asks",
			want:      "graph_edges leaves out graph_edges_asks",
		},
		{
			name:      "a migration writes a select of a part into graph_edges itself",
			statement: listWith(`select 'ask', ask_id::text, 'followed_by', 'session', session_id, since, null, null from ask_followers`),
			view:      "ask_followers",
			want:      "graph_edges holds a select that is none of the parts",
		},
		{
			name:      "a part has no file",
			statement: `create view graph_edges_planted with (security_invoker = on) as select * from graph_edges_asks`,
			view:      "graph_edges_planted",
			want:      "graph_edges_planted has no file graph_edges/planted.sql",
		},
		{
			name:      "a part has a column of another type",
			statement: varied + ";" + listWith("select * from graph_edges_varied"),
			files: map[string]string{
				"graph_edges_varied": "-- Written by 29990101000001_first.\n" + varied,
				"graph_edges":        alsoBy(listWith("select * from graph_edges_varied"), "29990101000001_first"),
			},
			later: []pgmigrate.Migration{first(varied + ";" + list)},
			view:  "graph_edges_varied",
			want:  "graph_edges_varied has the columns",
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
			stated := maps.Clone(files)
			maps.Copy(stated, control.files)
			faults := graphEdgesFaults(t, planted, stated, slices.Concat(migrations, control.later))
			if !slices.ContainsFunc(faults, func(fault string) bool { return strings.Contains(fault, control.want) }) {
				t.Errorf("the faults are %q, want one that says %q", faults, control.want)
			}
			for _, fault := range faults {
				if !strings.Contains(fault, control.view) {
					t.Errorf("a fault of another view than %s: %q", control.view, fault)
				}
			}
		})
	}
}

func graphEdgesFile(view string) string {
	if part, is := strings.CutPrefix(view, graphEdgesPartPrefix); is {
		return "graph_edges/" + part + ".sql"
	}
	return view + ".sql"
}

func readGraphEdgesFiles(t *testing.T) map[string]string {
	t.Helper()
	paths, err := filepath.Glob("graph_edges/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatal("graph_edges holds no file of a part")
	}
	views := []string{"graph_edges"}
	for _, path := range paths {
		views = append(views, graphEdgesPartPrefix+strings.TrimSuffix(filepath.Base(path), ".sql"))
	}
	files := map[string]string{}
	for _, view := range views {
		text, err := os.ReadFile(graphEdgesFile(view))
		if err != nil {
			t.Fatal(err)
		}
		files[view] = string(text)
	}
	return files
}

func graphEdgesFaults(t *testing.T, tx pgx.Tx, files map[string]string, migrations []pgmigrate.Migration) []string {
	t.Helper()
	var faults []string
	refuse := func(format string, args ...any) { faults = append(faults, fmt.Sprintf(format, args...)) }

	views := readGraphEdgesViews(t, tx)
	whole := views["graph_edges"]
	arms := map[string]int{}
	for _, arm := range strings.Split(strings.TrimSuffix(whole.definition, ";"), "\nUNION ALL\n") {
		arms[arm]++
	}
	covered, writers := graphEdgesWriters(migrations)
	for _, view := range slices.Sorted(maps.Keys(files)) {
		file := graphEdgesFile(view)
		standing, stands := views[view]
		if !stands {
			refuse("%s states %s, which no migration makes: add a migration with the text of the file", file, view)
			continue
		}
		stated, err := buildGraphEdgesView(t, tx, view, files[view])
		if err != nil {
			refuse("%s does not build %s: %v", file, view, err)
		} else if text := stated.text(); text != standing.text() {
			refuse("%s is not what %s states. Another branch can have changed it too. Put both changes into the file, write its whole text in a migration "+
				"that is newer than each that writes the view, and name that migration last in the first line of the file. From the file to the database:\n%s",
				view, file, dbcompare.SchemaDiff(text, standing.text()))
		}

		first, _, _ := strings.Cut(files[view], "\n")
		var named []string
		if line := graphEdgesWritersLine.FindStringSubmatch(first); line != nil {
			named = strings.Split(line[1], ", ")
		} else {
			refuse("the first line of %s is %q: write `-- Written by <each migration that writes %s>.`, so that two branches that change the file meet there", file, first, view)
		}
		for index, name := range named {
			if !covered[name] && !slices.Contains(writers[view], name) {
				refuse("the first line of %s names %s, which does not write %s: take it out", file, name, view)
			}
			if index > 0 && name <= named[index-1] {
				refuse("the first line of %s names %s after %s, and both write %s: a deployed database runs them in that order and a new one by their numbers, so give %s a newer number",
					file, name, named[index-1], view, name)
			}
		}
		for _, name := range writers[view] {
			if named != nil && !slices.Contains(named, name) {
				refuse("%s writes %s, and the first line of %s does not name it: name it last there. If another name there is newer, that one can have run in production "+
					"already, so first put both changes into the file and into the migration, and give the migration a newer number", name, view, file)
			}
		}

		if view == "graph_edges" {
			continue
		}
		if !slices.Equal(standing.columns, whole.columns) {
			refuse("%s has the columns %q, and graph_edges %q: PostgreSQL joins the parts before it plans a read only where each column has the same name and type in every part, so cast the column in %s",
				view, standing.columns, whole.columns, file)
		}
		switch arm := whole.armOver(view); arms[arm] {
		case 1:
		case 0:
			refuse("graph_edges leaves out %s: put `select * from %s` into graph_edges.sql, and write its text in a newer migration", view, view)
		default:
			refuse("graph_edges lists %s %d times: take it out of graph_edges.sql once, and write the text in a newer migration", view, arms[arm])
		}
		delete(arms, whole.armOver(view))
	}
	for _, arm := range slices.Sorted(maps.Keys(arms)) {
		refuse("graph_edges holds a select that is none of the parts: move it into the file of a part, and write graph_edges in a newer migration:\n%s", arm)
	}
	for _, view := range slices.Sorted(maps.Keys(views)) {
		if files[view] == "" {
			refuse("%s has no file %s: add one with its text, or drop the view in a newer migration", view, graphEdgesFile(view))
		}
	}
	return faults
}

type graphEdgesView struct {
	columns             []string
	definition, options string
}

func (v graphEdgesView) text() string { return v.options + "\n" + v.definition }

func (v graphEdgesView) armOver(view string) string {
	items := make([]string, len(v.columns))
	for index, column := range v.columns {
		name, _, _ := strings.Cut(column, " ")
		items[index] = view + "." + name
	}
	return " SELECT " + strings.Join(items, ",\n    ") + "\n   FROM " + view
}

const graphEdgesViewColumns = `
	array(select attname || ' ' || format_type(atttypid, atttypmod) from pg_attribute where attrelid = c.oid and attnum > 0 order by attnum),
	pg_get_viewdef(c.oid, true),
	coalesce(c.reloptions::text, '')`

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
	if _, err := pgx.ForEachRow(rows, []any{&name, &view.columns, &view.definition, &view.options}, func() error {
		views[name] = view
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return views
}

func buildGraphEdgesView(t *testing.T, tx pgx.Tx, view, text string) (built graphEdgesView, err error) {
	t.Helper()
	const opening = "create or replace view "
	if !slices.Equal(writtenIn(text), []string{"view " + view}) || strings.Count(text, opening+view+"\n") != 1 {
		return built, fmt.Errorf("it has to hold one statement, `%s%s`", opening, view)
	}
	scratch, err := tx.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer scratch.Rollback(t.Context())
	if _, err := scratch.Exec(t.Context(), strings.Replace(text, opening+view, opening+"pg_temp.stated", 1)); err != nil {
		return built, err
	}
	err = scratch.QueryRow(t.Context(), `select `+graphEdgesViewColumns+` from pg_class c where c.oid = 'pg_temp.stated'::regclass`).
		Scan(&built.columns, &built.definition, &built.options)
	return built, err
}

func graphEdgesWriters(migrations []pgmigrate.Migration) (covered map[string]bool, writers map[string][]string) {
	covered, writers = map[string]bool{}, map[string][]string{}
	for _, migration := range migrations {
		if migration.Baseline != nil {
			for _, file := range migration.Baseline.Covers {
				covered[strings.TrimSuffix(file.Identity.Name, ".up.sql")] = true
			}
			continue
		}
		if !strings.Contains(migration.SQL, "graph_edges") {
			continue
		}
		for _, object := range writtenIn(migration.SQL) {
			if view, is := strings.CutPrefix(object, "view "); is {
				writers[view] = append(writers[view], strings.TrimSuffix(migration.Name, ".up.sql"))
			}
		}
	}
	return covered, writers
}
