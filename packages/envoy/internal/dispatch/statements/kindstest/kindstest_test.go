package kindstest

import (
	"net/url"
	"os"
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
		{"a table of a test's own with a name of the graph", `create table graph_nodes (id int); insert into graph_nodes values (1)`, nil},
		{"kinds with statements", `create table graph_nodes ` + nodes + `; insert into graph_nodes values ('artifact', 'document'), ('document version', 'document version'), ('folder', 'folder');
			create table graph_tuples ` + tuples + `; insert into graph_tuples values ('mentions', 'comment', 'issue'), ('filed_in', 'artifact', 'folder')`, nil},
		{"kinds that the test invents", strings.ReplaceAll(`create table graph_nodes `+nodes+`; insert into graph_nodes values ('?parcel', '?box');
			create table graph_tuples `+tuples+`; insert into graph_tuples values ('?carries', '?parcel', '?box')`, "?", statements.InventedKind), nil},
		{"a new kind and a new type", `create table graph_nodes ` + nodes + `; insert into graph_nodes values ('parcel', 'document'), ('artifact', 'basket')`, []string{"node/basket has no line in ", "node/parcel has no line in "}},
		{"an invented type of a kind that stands, and a type that stands of an invented kind", strings.ReplaceAll(`create table graph_nodes `+nodes+`; insert into graph_nodes values ('artifact', '?box'), ('?parcel', 'document'),
			('document', '?box'), ('?parcel', 'artifact')`, "?", statements.InventedKind), []string{"node/artifact is only a kind in ", "node/document is only a type in "}},
		{"a type of another kind, and a kind with the name of a type", `create table graph_nodes ` + nodes + `; insert into graph_nodes values ('issue', 'document'), ('decision', 'decision')`,
			[]string{"node/decision is only a type in ", "node/document is the type of nodes of the kind artifact in "}},
		{"a link to a type", `create table refs ` + tuples + `; insert into refs values ('mentions', 'artifact', 'callout')`, []string{"node/callout is only a type in "}},
		{"a priority", `create table priority_nodes ` + nodes + `; insert into priority_nodes values ('parcel', 'parcel')`, []string{"node/parcel has no line in "}},
		{"a run", `create table workflow_nodes ` + nodes + `; insert into workflow_nodes values ('parcel', 'parcel')`, []string{"node/parcel has no line in "}},
		{"a link and its ends", `create table graph_tuples ` + tuples + `; insert into graph_tuples values ('carries', 'parcel', 'basket')`, []string{"link/carries has no line in ", "node/basket has no line in ", "node/parcel has no line in "}},
		{"a link of a priority", `create table priority_tuples ` + tuples + `; insert into priority_tuples values ('carries', 'issue', 'issue')`, []string{"link/carries has no line in "}},
		{"a link of a run", `create table workflow_tuples ` + tuples + `; insert into workflow_tuples values ('carries', 'issue', 'issue')`, []string{"link/carries has no line in "}},
		{"an attribute is no link", `create table graph_tuples ` + tuples + `; insert into graph_tuples values ('weight', 'issue', 'value')`, nil},
		{"a link that a text contains", `create table refs ` + tuples + `; insert into refs values ('carries', 'issue', 'basket')`, []string{"link/carries has no line in ", "node/basket has no line in "}},
		{"a link of a block", `create table block_refs (kind text, to_kind text); insert into block_refs values ('carries', 'basket')`, []string{"link/carries has no line in ", "node/basket has no line in "}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ended := endedTest(t, newDatabase(t, row.statements))
			if len(ended.errors) != len(row.want) {
				t.Fatalf("the test fails with %q, want one error for each of %q", ended.errors, row.want)
			}
			for i, want := range row.want {
				if !strings.Contains(ended.errors[i], want) || !strings.HasSuffix(ended.errors[i], "begin its name with "+statements.InventedKind) {
					t.Errorf("error %d is %q, want %q and the way out for an invented kind", i, ended.errors[i], want)
				}
			}
		})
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

func endedTest(t *testing.T, databaseURL string) *recorder {
	t.Helper()
	ended := &recorder{TB: t}
	Check(ended, databaseURL)
	ended.end()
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
