package store

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// checkDownFiles applies each down file of the set fsys holds under migrations/ right after its up
// file, on a fresh database it walks in version order, and compares the schema the down file leaves
// with the one that stood before the up file. For each migration with a down file it migrates the
// database through the migration before it, dumps the schema (schemaDump), migrates through the
// migration itself, applies the down file on a connection of its own outside any transaction
// (applyStatements), as an operator's psql runs it, and dumps the schema again. It then deletes the
// migration's version row, so the next forward pass applies the up file again and the walk goes
// on over the schema the runner leaves. 20261125125702_after_merge_states.down.sql deletes its own
// row, and the delete then finds none.
//
// ran is each down file the walk applied, in version order. Each failure names the down file and
// its up file, with the diff of the two dumps (schemaDiff), whose lines name what the down file
// leaves or takes. A down file that fails leaves a schema no migration of the set was written for,
// so the walk goes on from a fresh database, which the next forward pass brings up from the first
// migration: each failure is the down file's own, never one an earlier down file left behind.
func checkDownFiles(t *testing.T, ctx context.Context, fsys fs.FS) (ran []string, failures []error) {
	t.Helper()
	// The runner reads the set as LoadBuilt does, so the walk does too; the caller holds ran to the
	// names of the *.down.sql files of the migrations directory, which it reads with no loader.
	migrations, err := pgmigrate.LoadBuilt(fsys, "migrations")
	if err != nil {
		t.Fatalf("load the set the down files belong to: %v", err)
	}
	// Both passes apply the same immutable set. Read it once, as a production Migrate does.
	loaded := func() ([]pgmigrate.Migration, error) { return migrations, nil }
	var store *Store
	for i, migration := range migrations {
		if migration.DownName == "" {
			continue
		}
		if store == nil {
			store = openEmptyTestStore(t)
		}
		// The first migration of a set has none before it: the schema before it is an empty
		// database's with the runner's version table, which the dump after it holds too.
		if i == 0 {
			_, err = store.prepareVersionTable(ctx, migrations)
		} else {
			err = store.migrateSet(ctx, loaded, migrations[i-1].Version)
		}
		if err != nil {
			t.Fatalf("migrate through the migration before %s: %v", migration.Name, err)
		}
		databaseURL := store.Pool.Config().ConnString()
		before := schemaDump(t, databaseURL)
		if err := store.migrateSet(ctx, loaded, migration.Version); err != nil {
			t.Fatalf("migrate through %s: %v", migration.Name, err)
		}
		conn, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
		if err != nil {
			t.Fatalf("connect to apply %s: %v", migration.DownName, err)
		}
		applied := applyStatements(ctx, conn, pgmigrate.Statements(migration.Down))
		_ = conn.Close(ctx)
		ran = append(ran, migration.DownName)
		if applied != nil {
			failures = append(failures, fmt.Errorf("%s, applied right after %s, fails: %w", migration.DownName, migration.Name, applied))
		} else if diff := schemaDiff(before, schemaDump(t, databaseURL)); diff != "" {
			failures = append(failures, fmt.Errorf(
				"%s does not restore the schema that stood before %s; the schema before %s (-) against the schema after it and %s (+):\n%s",
				migration.DownName, migration.Name, migration.Name, migration.DownName, diff))
		} else {
			if _, err := store.Pool.Exec(ctx, "delete from schema_migrations where version = $1", migration.Version); err != nil {
				t.Fatalf("delete the version row of %s after its down file: %v", migration.Name, err)
			}
			continue
		}
		store.Pool.Close()
		store = nil
	}
	return ran, failures
}

// Each down file of the store's set, applied right after its up file on real Postgres, leaves the
// schema that stood before the up file: an operator who takes a migration back by hand gets the
// schema the release before it ran on, not one that keeps a column, an index or a trigger that
// release never knew. The walk records the down files it ran, and the test holds that list to the
// names of the *.down.sql files of the migrations directory, read from the directory itself and not
// through pgmigrate.Load or any other loader: a new down file is tested with no change here, and a
// walk that passed one over, or a loader that did not give one with its migration, fails naming it.
func TestEveryDownFileRestoresTheSchemaBeforeItsUp(t *testing.T) {
	t.Parallel()
	ran, failures := checkDownFiles(t, context.Background(), migrationFiles)
	for _, name := range ran {
		t.Logf("ran %s", name)
	}
	paths, err := fs.Glob(migrationFiles, "migrations/*.down.sql")
	if err != nil {
		t.Fatalf("list the down files of the migrations directory: %v", err)
	}
	want := make([]string, 0, len(paths))
	for _, p := range paths {
		want = append(want, path.Base(p))
	}
	for _, name := range want {
		if !slices.Contains(ran, name) {
			t.Errorf("the walk did not run %s, a down file of the migrations directory", name)
		}
	}
	for _, name := range ran {
		if !slices.Contains(want, name) {
			t.Errorf("the walk ran %s, which is no *.down.sql file of the migrations directory", name)
		}
	}
	for _, failure := range failures {
		t.Error(failure)
	}
}

// The down-file walk finds a down file that leaves what its up file added: 0002 adds the column b
// and its down file drops nothing, so the schema after both still holds b, and the one failure
// names the down file, its up file and b's own line of the dump after them. The control is the same
// up file with a down file that drops b, which restores the schema and fails nothing, so the walk
// does not fail every down file.
func TestTheDownFileTestFindsAColumnItsDownFileLeaves(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	set := func(down string) fstest.MapFS {
		return fstest.MapFS{
			"migrations/0001_t.up.sql":   {Data: []byte("create table t (a integer)")},
			"migrations/0002_b.up.sql":   {Data: []byte("alter table t add column b integer")},
			"migrations/0002_b.down.sql": {Data: []byte(down)},
		}
	}
	ran, failures := checkDownFiles(t, ctx, set("-- Drops nothing, so the column b stays.\nselect 1"))
	if want := []string{"0002_b.down.sql"}; !slices.Equal(ran, want) {
		t.Errorf("the walk ran %v, want %v", ran, want)
	}
	if len(failures) != 1 {
		t.Fatalf("the walk failed %d times (%v), want once, naming 0002_b.down.sql and the column b", len(failures), failures)
	}
	message := failures[0].Error()
	t.Logf("the walk's failure: %s", message)
	for _, want := range []string{"0002_b.down.sql", "0002_b.up.sql", "\n+    b integer\n"} {
		if !strings.Contains(message, want) {
			t.Errorf("the failure does not name %q:\n%s", want, message)
		}
	}

	ran, failures = checkDownFiles(t, ctx, set("alter table t drop column b"))
	if want := []string{"0002_b.down.sql"}; !slices.Equal(ran, want) || len(failures) != 0 {
		t.Errorf("with a down file that drops b, the walk ran %v and failed with %v, want it to run %v and fail nothing", ran, failures, want)
	}
}

// An attestation of kind attestation names no pull request, and one of kind
// pull_request_attestation names both parts of one or, as its first write makes it, neither. The
// way back drops the check and keeps every node of both kinds, which the second application finds
// unchanged and checks again.
func TestAttestationPullRequestMigrationRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openTestStore(t)
	insert := func(kind, id, attributes string) error {
		_, err := db.Pool.Exec(ctx, `insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			values ($1, $2, $1, 'project', 'live', $3::jsonb, now(), '{}', 0)`, kind, id, attributes)
		return err
	}
	checkConstraint := func(round string) {
		t.Helper()
		for kind, refused := range map[string][]string{
			"attestation": {`{"repo":"acme/tool"}`, `{"pull_request":12}`, `{"repo":"acme/tool","pull_request":12}`},
			"pull_request_attestation": {
				`{"repo":"acme/tool"}`, `{"pull_request":12}`, `{"repo":"Acme/Tool","pull_request":12}`, `{"repo":"acme/tool","pull_request":0}`,
			},
		} {
			for i, attributes := range refused {
				err := insert(kind, fmt.Sprintf("%s-%d", round, i), attributes)
				if pgErr, ok := err.(interface{ SQLState() string }); !ok || pgErr.SQLState() != "23514" {
					t.Fatalf("%s: a %s node took %s: %v, want a check violation", round, kind, attributes, err)
				}
			}
		}
	}
	checkConstraint("first up")
	kept := []struct{ kind, id, attributes string }{
		{"attestation", "legacy", `{"issue":"LEG-1","task":"work"}`},
		{"pull_request_attestation", "named", `{"issue":"LEG-1","task":"work","repo":"acme/tool","pull_request":12}`},
		{"pull_request_attestation", "made", `{}`},
	}
	for _, node := range kept {
		if err := insert(node.kind, node.id, node.attributes); err != nil {
			t.Fatalf("insert the %s node %s: %v", node.kind, node.id, err)
		}
	}

	const migration = "migrations/20261221235101_attestation_pull_request.down.sql"
	down, err := fs.ReadFile(migrationFiles, migration)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, string(down), pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("take the migration back: %v", err)
	}
	if err := insert("attestation", "rollback", `{"repo":"acme/tool"}`); err != nil {
		t.Fatalf("the rollback did not remove the check: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `delete from workflow_nodes where kind = 'attestation' and id = 'rollback'`); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("reapply the migration: %v", err)
	}
	checkConstraint("second up")
	// A database that ran this migration under its first stamp holds the check already; running the
	// up file there again keeps the one check instead of failing.
	up, err := fs.ReadFile(migrationFiles, "migrations/20261221235101_attestation_pull_request.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, string(up), pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("run the migration over a database that already holds its check: %v", err)
	}
	checkConstraint("up over the check")
	for _, node := range kept {
		var same bool
		if err := db.Pool.QueryRow(ctx, `select attributes = $3::jsonb from workflow_nodes where kind = $1 and id = $2`, node.kind, node.id, node.attributes).Scan(&same); err != nil || !same {
			t.Fatalf("the %s node %s changed after rollback and reapply: matches=%t err=%v", node.kind, node.id, same, err)
		}
	}
}
