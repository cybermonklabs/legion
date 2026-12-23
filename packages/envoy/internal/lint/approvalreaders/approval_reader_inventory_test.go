//go:build !race

package approvalreaders

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestTheApprovalReadersAnalyzersAnchorsAreTheInventorys(t *testing.T) {
	t.Parallel()
	inventoryFile := filepath.Join("..", "..", "..", "..", "contracts", "testdata", "approval-readers.json")
	data, err := os.ReadFile(inventoryFile)
	if err != nil {
		t.Fatalf("read the inventory: %v", err)
	}
	var inventory struct {
		Readers []struct {
			ID      string     `json:"id"`
			Anchors [][]string `json:"anchors"`
		} `json:"readers"`
	}
	if err := json.Unmarshal(data, &inventory); err != nil {
		t.Fatalf("decode the inventory: %v", err)
	}
	var envoy []Anchor
	for _, reader := range inventory.Readers {
		for _, anchor := range reader.Anchors {
			if len(anchor) != 2 {
				t.Fatalf("an anchor of entry %s of the inventory is not [file, text]: %q", reader.ID, anchor)
			}
			if strings.HasPrefix(anchor[0], fileRoot) {
				envoy = append(envoy, Anchor{ID: reader.ID, File: anchor[0], Text: anchor[1]})
			}
		}
	}
	if len(envoy) == 0 {
		t.Fatalf("%s holds no anchor of an envoy file: point the test at the inventory", inventoryFile)
	}
	if differences := anchorDifferences(envoy, Anchors); len(differences) > 0 {
		t.Fatalf("approvalreaders.Anchors (internal/lint/approvalreaders) is not the inventory's anchors of envoy files, so the analyzer holds the module to another list than %s:\n\t%s",
			inventoryFile, strings.Join(differences, "\n\t"))
	}
	t.Logf("%d anchors of envoy files, the same in the inventory and in approvalreaders.Anchors", len(envoy))
}

func anchorDifferences(inventory, census []Anchor) []string {
	counts := map[Anchor]int{}
	for _, anchor := range inventory {
		counts[anchor]++
	}
	for _, anchor := range census {
		counts[anchor]--
	}
	var differences []string
	for anchor, count := range counts {
		switch {
		case count > 0:
			differences = append(differences, fmt.Sprintf("the inventory holds anchor %s %s %q %d time(s) more: add it to approvalreaders.Anchors", anchor.ID, anchor.File, anchor.Text, count))
		case count < 0:
			differences = append(differences, fmt.Sprintf("approvalreaders.Anchors holds anchor %s %s %q %d time(s) more than the inventory: take it off", anchor.ID, anchor.File, anchor.Text, -count))
		}
	}
	slices.Sort(differences)
	return differences
}
