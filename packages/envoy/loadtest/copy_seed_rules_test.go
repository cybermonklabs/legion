package main

import (
	"testing"
	"time"
)

func TestASeedAtOneTimesIsCopiedOnASchemaWithoutRules(t *testing.T) {
	t.Parallel()
	database := openCopyFixture(t)
	failures, err := copyCatalogRuleFailures(t.Context(), database.Pool, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(failures) == 0 {
		t.Skip("each table of this schema has a rule")
	}
	rec, err := copyDatabase(t.Context(), newStoreTestCopyTarget(t, database), copyOptions{CopyID: "seed", Multiple: 1,
		PrivateProjects: []string{}, RecoveryPoint: time.Now().UTC(), OutDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Source.Kind != copySourceSeed || rec.Multiple != 1 {
		t.Errorf("the copy's source is %q at %d times, want a seed at one", rec.Source.Kind, rec.Multiple)
	}
	if _, err := copyDatabase(t.Context(), newStoreTestCopyTarget(t, database), copyOptions{CopyID: "seed", CheckComplete: true, PrivateProjects: []string{}}); err != nil {
		t.Errorf("the check of the finished copy: %v", err)
	}
}
