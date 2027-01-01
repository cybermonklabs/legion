package kindstest

import (
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/statements"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const (
	nodes  = `(kind text, supertag text)`
	tuples = `(kind text, from_kind text, to_kind text)`
)

func TestAKindLeftInADatabaseNeedsAStatement(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, statements string
		want             []string
	}{
		{"no table of the graph", `create table posts (kind text); insert into posts values ('parcel')`, nil},
		{"kinds with statements", `create table graph_nodes ` + nodes + `; insert into graph_nodes values ('artifact', 'document'), ('document version', 'document version');
			create table graph_tuples ` + tuples + `; insert into graph_tuples values ('mentions', 'comment', 'issue')`, nil},
		{"a kind that the test invents", `create table graph_nodes ` + nodes + `; insert into graph_nodes values ('` + statements.InventedKind + `parcel', '` + statements.InventedKind + `box')`, nil},
		{"a new kind and a new type", `create table graph_nodes ` + nodes + `; insert into graph_nodes values ('parcel', 'document'), ('artifact', 'folder')`, []string{"node/folder", "node/parcel"}},
		{"a priority", `create table priority_nodes ` + nodes + `; insert into priority_nodes values ('parcel', 'parcel')`, []string{"node/parcel"}},
		{"a run", `create table workflow_nodes ` + nodes + `; insert into workflow_nodes values ('parcel', 'parcel')`, []string{"node/parcel"}},
		{"a link and its ends", `create table graph_tuples ` + tuples + `; insert into graph_tuples values ('carries', 'parcel', 'folder')`, []string{"link/carries", "node/folder", "node/parcel"}},
		{"a link of a priority", `create table priority_tuples ` + tuples + `; insert into priority_tuples values ('carries', 'issue', 'issue')`, []string{"link/carries"}},
		{"a link of a run", `create table workflow_tuples ` + tuples + `; insert into workflow_tuples values ('carries', 'issue', 'issue')`, []string{"link/carries"}},
		{"an attribute is no link", `create table graph_tuples ` + tuples + `; insert into graph_tuples values ('weight', 'issue', 'value')`, nil},
		{"a link that only the view gives", `create table posts (id int); insert into posts values (1);
			create view graph_edges as select 'carries' as kind, 'issue' as from_kind, 'issue' as to_kind from posts`, []string{"link/carries"}},
		{"a link that the view makes from a tuple", `create table graph_tuples ` + tuples + `; insert into graph_tuples values ('mentions', 'comment', 'issue');
			create view graph_edges as select 'carries' as kind, from_kind, to_kind from graph_tuples`, []string{"link/carries"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ended := endedTest(t, newDatabase(t, row.statements))
			if len(ended.errors) != len(row.want) {
				t.Fatalf("the test fails with %q, want one error for each of %q", ended.errors, row.want)
			}
			for i, want := range row.want {
				if !strings.Contains(ended.errors[i], want+" has no line in ") {
					t.Errorf("error %d is %q, want %s named", i, ended.errors[i], want)
				}
			}
		})
	}
}

func TestALinkThatOnlyTheViewGivesIsFoundBesideKindsReadBefore(t *testing.T) {
	t.Parallel()
	made := newDatabase(t, `create table posts (id int); create table graph_tuples `+tuples+`; insert into graph_tuples values ('mentions', 'comment', 'issue');
		create view graph_edges as select kind, from_kind, to_kind from graph_tuples union all select 'carries', 'issue', 'issue' from posts`)
	for range 2 {
		if ended := endedTest(t, copyOf(t, made)); len(ended.errors) != 0 {
			t.Fatalf("with no row that the view shows as a new link: errors %q, want none", ended.errors)
		}
	}
	written := copyOf(t, made)
	execute(t, written, `insert into posts values (1)`)
	if ended := endedTest(t, written); len(ended.errors) != 1 || !strings.Contains(ended.errors[0], "link/carries has no line") {
		t.Errorf("with such a row: errors %q, want link/carries named", ended.errors)
	}
}

func TestADatabaseThatIsGoneOrClosedHasNoKinds(t *testing.T) {
	t.Parallel()
	gone := testdb.DatabaseURL(server(t), "dispatch_kinds_never_made")
	closed := newDatabase(t, `create table graph_nodes `+nodes+`; insert into graph_nodes values ('parcel', 'parcel')`)
	execute(t, serverURL(t), "alter database "+nameOf(t, closed)+" allow_connections false")
	for name, databaseURL := range map[string]string{"gone": gone, "closed": closed} {
		if ended := endedTest(t, databaseURL); len(ended.errors) != 0 || len(ended.logs) != 1 {
			t.Errorf("%s: errors %q and log %q, want no error and one line of log", name, ended.errors, ended.logs)
		}
	}
}

func TestAReadThatFailsIsAnError(t *testing.T) {
	t.Parallel()
	broken := newDatabase(t, `create table graph_nodes (kind text); insert into graph_nodes values ('artifact')`)
	refused := server(t)
	refused.Host = "127.0.0.1:1"
	for name, databaseURL := range map[string]string{"a table without its column": broken, "no server": testdb.DatabaseURL(refused, "dispatch_kinds")} {
		if ended := endedTest(t, databaseURL); len(ended.errors) != 1 || !strings.Contains(ended.errors[0], "read the kinds") {
			t.Errorf("%s: errors %q, want one that says that the kinds were not read", name, ended.errors)
		}
	}
}

type recorder struct {
	testing.TB
	errors, logs []string
	cleanups     []func()
}

func (r *recorder) Helper()          {}
func (r *recorder) Cleanup(f func()) { r.cleanups = append(r.cleanups, f) }
func (r *recorder) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}
func (r *recorder) Logf(format string, args ...any) {
	r.logs = append(r.logs, fmt.Sprintf(format, args...))
}

func endedTest(t *testing.T, databaseURL string) *recorder {
	t.Helper()
	ended := &recorder{TB: t}
	Check(ended, databaseURL)
	for _, cleanup := range slices.Backward(ended.cleanups) {
		cleanup()
	}
	return ended
}

func server(t *testing.T) url.URL {
	t.Helper()
	server, err := testdb.ServerOf("DISPATCH_TEST_DATABASE_URL", serverURL(t))
	if err != nil {
		t.Fatal(err)
	}
	return server
}

func serverURL(t *testing.T) string {
	t.Helper()
	named := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if named == "" {
		t.Skip("DISPATCH_TEST_DATABASE_URL is not set")
	}
	return named
}

func newDatabase(t *testing.T, statements string) string {
	t.Helper()
	database := testdb.DatabaseOn(t, serverURL(t), "", "dispatch_kinds")
	execute(t, database, statements)
	return database
}

func copyOf(t *testing.T, databaseURL string) string {
	t.Helper()
	return testdb.DatabaseOn(t, serverURL(t), nameOf(t, databaseURL), "dispatch_kinds")
}

func nameOf(t *testing.T, databaseURL string) string {
	t.Helper()
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimPrefix(parsed.Path, "/")
}

func execute(t *testing.T, databaseURL, statements string) {
	t.Helper()
	connection, err := pgx.Connect(t.Context(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close(t.Context())
	if _, err := connection.Exec(t.Context(), statements); err != nil {
		t.Fatal(err)
	}
}
