//go:build testhooks

package docs

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestSeededTaskRunsDescribeTheStoredTextInsteadOfTheLiveTree(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service := newShutdownTestService(t, database, nil)
	artifactID := taskCountDocument(t, database, "TASKS-1", 1)
	tree, err := pmdoc.ParseRendering(":::plan_task{#live-task}\nThe browser's task.\n:::\n")
	if err != nil {
		t.Fatalf("parse the live tree: %v", err)
	}
	update, err := encodeDocumentTree(tree)
	if err != nil {
		t.Fatalf("encode the live tree: %v", err)
	}
	version, err := service.SeedStoredVersionForTest(context.Background(), artifactID,
		":::plan_task{#stored-task}\nThe recorded task.\n:::\n", update, SeedCounted)
	if err != nil {
		t.Fatalf("seed the divergent stored text and live tree: %v", err)
	}
	requireTaskCountRunStarts(t, database, artifactID, version.Number, map[string]int{"stored-task": 1})
}
