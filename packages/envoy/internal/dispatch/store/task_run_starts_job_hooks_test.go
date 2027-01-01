//go:build testhooks

package store_test

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

//nolint:paralleltest // it swaps pmdoc's process-wide schema manifest (pmdoc.UseManifestForTest) to act as a build that reads a newer schema.
func TestAVersionInANewerSchemaIsLeftUncountedAndABuildThatReadsItFillsIt(t *testing.T) {
	db := store.OpenLatestMigratedTestStore(t)
	document := runStartsDoc(1)
	history := []runStartsVersion{runStartsTask("review"), {kind: runStartsNewer, tasks: []string{"review"}}}
	seedRunStartsHistory(t, db, document, history)
	if fill, err := fillRunStartsInOnePass(t, &store.TaskRunStartsFiller{}, db); err != nil || !fill.Ended || fill.Filled != 1 || fill.Unreadable != 0 {
		t.Fatalf("the fill returned %+v, %v; want its end with version 1 filled and nothing recorded", fill, err)
	}
	if got := runStartsShown(runStartsOutcomes(t, db, document)); !slices.Equal(got, []string{`{"review":1}`, "none"}) {
		t.Fatalf("values %v, want version 1's and none for the newer-schema version 2, which is not recorded", got)
	}
	newer, err := pmdoc.ManifestAsOfForTest(pmdoc.SchemaVersion() + 1)
	if err != nil {
		t.Fatal(err)
	}
	restore, err := pmdoc.UseManifestForTest(newer)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
	if !runStartsOwed(t, db) {
		t.Fatal("TaskRunStartsOwed reads false in a build that reads version 2's schema")
	}
	if fill, err := fillRunStartsInOnePass(t, &store.TaskRunStartsFiller{}, db); err != nil || !fill.Ended || fill.Filled != 1 {
		t.Fatalf("the fill of a build that reads the newer schema returned %+v, %v; want its end with version 2 filled", fill, err)
	}
	if got := runStartsShown(runStartsOutcomes(t, db, document)); !slices.Equal(got, []string{`{"review":1}`, `{"review":1}`}) {
		t.Errorf("values %v, want version 2 filled from version 1 by the build that reads its schema", got)
	}
}
