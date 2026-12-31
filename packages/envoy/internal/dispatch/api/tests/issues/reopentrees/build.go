//go:build testhooks

package reopentrees

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// BuildFixture is the one test of the fixture action's builder (cmd/buildreopentrees). On a
// database of its own (storetest.Open) and the case's server (Serving), it creates the case's
// projects and files each row's tree through the API, in Rows' order, with the requests the case
// made (Build). Once the server has stopped, it makes that database the fixture's template and
// writes the template's rows to the file RowsOutEnv names (makeTemplate).
func BuildFixture(t *testing.T) {
	out := os.Getenv(RowsOutEnv)
	if out == "" {
		t.Fatalf("%s is unset: the fixture action names the file the rows go to", RowsOutEnv)
	}
	server := os.Getenv(storetest.DatabaseURLEnv)
	database := storetest.Open(t)
	var name string
	if err := database.Pool.QueryRow(t.Context(), `select current_database()`).Scan(&name); err != nil {
		t.Fatalf("read the database's name: %v", err)
	}
	// Cleanups run last first: this one runs after the server's, which stop it, and before
	// storetest's, which close the pool and drop the database (by then a name no database has).
	t.Cleanup(func() {
		if t.Failed() {
			return
		}
		if err := makeTemplate(context.Background(), database, server, name, out); err != nil {
			t.Errorf("make the fixture's template: %v", err)
		}
	})
	rig := testserver.NewBrokerTokenRigOn(t, Serving(database))
	CreateProjects(t, rig.Handler)
	issues := testserver.RuleRig{Handler: rig.Handler, Database: rig.Database}
	for _, row := range Rows() {
		Build(t, issues, row.Label(), row.Tree)
	}
	t.Logf("filed the %d rows' trees", len(Rows()))
}

// templateBudget bounds makeTemplate.
const templateBudget = 2 * time.Minute

// makeTemplate makes database, named name on server and no longer written, the fixture's template:
// it closes the database's pool, renames it TemplateName, writes every row of it to out (ReadRows,
// WriteRows) and closes it to connections. The rows are read from the template itself, so the file
// holds what each clone of it holds. The rename fails while any other session is connected to the
// database, and a session that wrote to it once its rows were read would have to connect again.
func makeTemplate(ctx context.Context, database *store.Store, server, name, out string) (err error) {
	ctx, cancel := context.WithTimeout(ctx, templateBudget)
	defer cancel()
	database.Pool.Close()
	admin, err := pgx.Connect(ctx, server)
	if err != nil {
		return fmt.Errorf("connect to the server: %w", err)
	}
	defer func() { err = errors.Join(err, admin.Close(context.WithoutCancel(ctx))) }()
	template := pgx.Identifier{TemplateName}.Sanitize()
	if _, err := admin.Exec(ctx, "alter database "+pgx.Identifier{name}.Sanitize()+" rename to "+template); err != nil {
		return fmt.Errorf("rename %s to %s: %w", name, TemplateName, err)
	}
	at, err := url.Parse(server)
	if err != nil {
		return errors.New("the server's URL does not parse")
	}
	at.Path = "/" + TemplateName
	conn, err := pgx.Connect(ctx, at.String())
	if err != nil {
		return fmt.Errorf("connect to %s: %w", TemplateName, err)
	}
	relations, err := ReadRows(ctx, conn)
	if closeErr := conn.Close(ctx); err == nil && closeErr != nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("read the rows of %s: %w", TemplateName, err)
	}
	if err := WriteRows(out, relations); err != nil {
		return fmt.Errorf("write the rows of %s: %w", TemplateName, err)
	}
	if _, err := admin.Exec(ctx, "alter database "+template+" with allow_connections false"); err != nil {
		return fmt.Errorf("close %s to connections: %w", TemplateName, err)
	}
	rows := 0
	for _, relation := range relations {
		rows += len(relation.Rows)
	}
	fmt.Fprintf(os.Stderr, "reopentrees: %s holds %d rows of %d relations\n", TemplateName, rows, len(relations))
	return nil
}
