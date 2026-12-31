package delivery

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

func indexScanOf(t *testing.T, plan json.RawMessage, raw, index string) explaintest.IndexScan {
	t.Helper()
	var found []explaintest.IndexScan
	for _, scan := range explaintest.IndexScans(t, plan) {
		if scan.Index == index {
			found = append(found, scan)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the plan reads through %s %d times; want once:\n%s", index, len(found), raw)
	}
	return found[0]
}

func scannedRelations(t *testing.T, plan json.RawMessage) []string {
	t.Helper()
	var relations []string
	for _, scan := range explaintest.Scans(t, plan) {
		if !slices.Contains(relations, scan.Relation) {
			relations = append(relations, scan.Relation)
		}
	}
	return relations
}
