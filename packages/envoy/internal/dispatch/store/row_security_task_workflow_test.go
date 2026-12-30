package store

import (
	"flag"
	"fmt"
	"testing"
)

var updateTaskWorkflowRowSecurity = flag.Bool("update-task-workflow-row-security", false, "Write the task workflow row-security migrations")

func TestTaskWorkflowRowSecurityMigrationsMatchTheRegistry(t *testing.T) {
	migrations, err := RowSecurityTaskWorkflowMigrations()
	if err != nil {
		t.Fatal(err)
	}
	requireRenderedMigrations(t, migrations, *updateTaskWorkflowRowSecurity, "-update-task-workflow-row-security")
}

func TestTaskWorkflowRowSecurityDownFilesRestoreTheirPredecessors(t *testing.T) {
	migrations := shippedMigrations(t)
	ladder := newDownFileLadder(t, migrations)
	for index, migration := range migrations {
		if migration.Version < 20261229211500 || migration.Version > 20261229211601 || migration.DownName == "" {
			continue
		}
		t.Run(fmt.Sprint(migration.Version), func(t *testing.T) {
			ran, failures := checkDownFiles(t, t.Context(), migrations, ladder, index, index+1)
			if len(ran) != 1 {
				t.Errorf("ran %v, want %s", ran, migration.DownName)
			}
			for _, failure := range failures {
				t.Error(failure)
			}
		})
	}
}

func TestTaskWorkflowProtectionColumnsAreReadable(t *testing.T) {
	t.Parallel()
	requireReadableProtection(t, taskWorkflowTables)
}

func requireReadableProtection(t *testing.T, tables []string) {
	t.Helper()
	database := openTestStore(t)
	for _, table := range tables {
		for _, column := range rowSecurityStoredColumns(RowSecurityClasses, table) {
			var readable bool
			if err := database.Pool.QueryRow(t.Context(), `select has_column_privilege('dispatch_reader', ('public.' || $1)::regclass, $2, 'SELECT')`,
				table, column.Name).Scan(&readable); err != nil {
				t.Fatal(err)
			}
			if !readable {
				t.Errorf("dispatch_reader cannot read %s.%s", table, column.Name)
			}
		}
	}
}
