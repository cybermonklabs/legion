package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

const blockRefProbeKindTest = "projected.kind = edge.stated and "

func TestTheBlockRefProbeRestatementAnswersWhatTheRestatementBeforeItAnswered(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openEmptyTestStore(t)
	if err := store.migrate(ctx, migrationsWithout(t, kindsRestatement, readerColumnGrants, viewRowSecurity, viewLoginAccess, viewCatalogue)); err != nil {
		t.Fatalf("migrate without %s, %s, %s, %s and %s: %v", kindsRestatement, readerColumnGrants, viewRowSecurity, viewLoginAccess, viewCatalogue, err)
	}
	probe := readMigrationText(t, probeRestatement+".up.sql")
	if count := strings.Count(probe, blockRefProbeKindTest); count != 1 {
		t.Fatalf("%s holds %q %d times, not once", probeRestatement, blockRefProbeKindTest, count)
	}
	withoutKind := strings.Replace(probe, blockRefProbeKindTest, "", 1)
	before := readMigrationText(t, storeClassLastRestatement+".up.sql")

	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	writeEveryGraphEdgesArm(t, tx)
	requireEveryGraphEdgesArmAnswers(t, tx)
	migrated := graphEdgesInOrder(t, tx)
	unheld := [5]string{"block", restatedStoredBlock, "mentions", "issue", "CORE-1"}
	if graphEdgesAnswered(t, tx)[unheld] {
		t.Errorf("graph_edges as migrated answers %v, whose block_refs row names another kind", unheld)
	}

	restate := func(name, text string) []string {
		t.Helper()
		if _, err := tx.Exec(ctx, text); err != nil {
			t.Fatalf("restate graph_edges %s: %v", name, err)
		}
		return graphEdgesInOrder(t, tx)
	}
	control := restate("with the probe's test of the kind taken out", withoutKind)
	if !graphEdgesAnswered(t, tx)[unheld] || slices.Equal(migrated, control) {
		t.Errorf("graph_edges with the probe's test of the kind taken out answers the rows the migrated view answers, so the comparison cannot fail:\n%q",
			rowsMissingFrom(control, migrated))
	} else {
		t.Logf("graph_edges with the probe's test of the kind taken out answers rows the migrated view does not, as the control must: %q",
			rowsMissingFrom(control, migrated))
	}
	restated := restate("as "+storeClassLastRestatement+" states it", before)
	if !slices.Equal(migrated, restated) {
		t.Errorf("graph_edges as migrated answers %d rows and as %s states it %d\nonly as migrated: %q\nonly as %s states it: %q",
			len(migrated), storeClassLastRestatement, len(restated),
			rowsMissingFrom(migrated, restated), storeClassLastRestatement, rowsMissingFrom(restated, migrated))
	}
}

func TestTheBlockRefProbeRollbackStatesTheViewBeforeIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openEmptyTestStore(t)
	if err := store.migrate(ctx, migrationsWithout(t, kindsRestatement, readerColumnGrants, viewRowSecurity, viewLoginAccess, viewCatalogue)); err != nil {
		t.Fatalf("migrate without %s, %s, %s, %s and %s: %v", kindsRestatement, readerColumnGrants, viewRowSecurity, viewLoginAccess, viewCatalogue, err)
	}
	down := readMigrationText(t, probeRestatement+".down.sql")
	before := readMigrationText(t, storeClassLastRestatement+".up.sql")
	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	migrated := graphEdgesDefinition(t, tx)
	if _, err := tx.Exec(ctx, down); err != nil {
		t.Fatalf("run %s.down.sql: %v", probeRestatement, err)
	}
	rolledBack := graphEdgesDefinition(t, tx)
	if _, err := tx.Exec(ctx, before); err != nil {
		t.Fatalf("restate graph_edges as %s states it: %v", storeClassLastRestatement, err)
	}
	restated := graphEdgesDefinition(t, tx)
	if rolledBack != restated {
		t.Errorf("%s.down.sql states graph_edges other than %s does\nthe rollback:\n%s\n%s:\n%s",
			probeRestatement, storeClassLastRestatement, rolledBack, storeClassLastRestatement, restated)
	}
	if rolledBack == migrated {
		t.Errorf("%s.down.sql leaves graph_edges as the database migrated it:\n%s", probeRestatement, migrated)
	}
}

func readMigrationText(t *testing.T, name string) string {
	t.Helper()
	text, err := migrationFiles.ReadFile("migrations/" + name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(text)
}

func graphEdgesDefinition(t *testing.T, tx pgx.Tx) string {
	t.Helper()
	var definition string
	if err := tx.QueryRow(context.Background(), `select pg_get_viewdef('graph_edges', true)`).Scan(&definition); err != nil {
		t.Fatalf("read graph_edges' definition: %v", err)
	}
	return definition
}
