package embedqueue

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/explaintest"
)

// If this test fails because it is brittle, delete it.
func TestCoverageReadsNoWindowsTextAfterAnEmbedderChangeDropsEveryVector(t *testing.T) {
	t.Parallel()
	database := openSmallCoverageCorpus(t)
	ctx := context.Background()

	const newIdentity = "azure:example.services.ai.azure.com/embed-v-5-0"
	var dropped int64
	for _, kind := range windowCoverageKinds {
		step := coverStep{&dropped, dropForeignVectors, []any{kind, newIdentity, coverageStatementRows}}
		if err := step.run(ctx, Deps{Store: database}, kind); err != nil {
			t.Fatalf("drop the old identity's vectors of %s: %v", kind, err)
		}
	}
	if dropped == 0 {
		t.Fatalf("the identity step dropped no vector; the corpus holds none of another identity than %s", newIdentity)
	}
	mustExec(t, database.Pool, `analyze embeddings`)

	plan := explainPlanned(t, database)
	if explaintest.SeqScansRelation(t, plan, "embeddings") {
		t.Errorf("after the identity step dropped %d vectors, the recount's window statement reads embeddings by a Seq Scan:\n%s", dropped, plan)
	}
	var textFilters []string
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Relation == "embeddings" && strings.Contains(node.Filter, "text_snapshot") {
			textFilters = append(textFilters, node.Type+" (Filter: "+node.Filter+")")
		}
	}
	var bothIndexes bool
	for _, scan := range explaintest.BitmapHeapScans(t, plan, "embeddings") {
		if scan.OrOf(windowEmbeddedIndex, windowUnembeddedIndex) {
			bothIndexes = true
		}
	}
	if len(textFilters) > 0 {
		t.Errorf("after the identity step dropped %d vectors, the recount's window statement tests windows' text in a filter: %s\n%s", dropped, strings.Join(textFilters, "; "), plan)
	}
	if !bothIndexes {
		t.Errorf("after the identity step dropped %d vectors, the recount's window statement reads the windows through no BitmapOr of %s and %s:\n%s",
			dropped, windowEmbeddedIndex, windowUnembeddedIndex, plan)
	}
}
