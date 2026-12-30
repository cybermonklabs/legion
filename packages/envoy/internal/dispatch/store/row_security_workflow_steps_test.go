package store

import (
	"flag"
	"fmt"
	"testing"
)

var updateWorkflowStepRowSecurity = flag.Bool("update-workflow-step-row-security", false, "Write the workflow step row-security migrations")

func TestWorkflowStepRowSecurityMigrationsMatchTheRegistry(t *testing.T) {
	migrations, err := RowSecurityWorkflowStepMigrations()
	if err != nil {
		t.Fatal(err)
	}
	requireRenderedMigrations(t, migrations, *updateWorkflowStepRowSecurity, "-update-workflow-step-row-security")
}

func TestWorkflowStepRowSecurityDownFilesRestoreTheirPredecessors(t *testing.T) {
	migrations := shippedMigrations(t)
	ladder := newDownFileLadder(t, migrations)
	for index, migration := range migrations {
		if migration.Version < 20261229231400 || migration.Version > 20261229231701 || migration.DownName == "" {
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

func TestWorkflowStepProtectionColumnsAreReadable(t *testing.T) {
	t.Parallel()
	requireReadableProtection(t, workflowStepTables)
}
