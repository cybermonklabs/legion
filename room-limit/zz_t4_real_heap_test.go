//go:build !race && testhooks

package docs

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The rows of production's largest documents, each document's rows in the order of their versions.
// A name says sizes alone: this repository is public.
//
//nolint:paralleltest // it reads the heap of the whole process.
func TestT4TheChargeOfProductionsLargestCoversItsHeap(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(os.Getenv("T4_STATES"), "*.bin"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no stored rows in T4_STATES: %v", err)
	}
	slices.Sort(files)
	documents := map[string][][]byte{}
	var names []string
	for _, file := range files {
		row, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		name, _, _ := strings.Cut(filepath.Base(file), ".")
		if documents[name] == nil {
			names = append(names, name)
		}
		documents[name] = append(documents[name], row)
	}
	size := func(rows [][]byte) (total int) {
		for _, row := range rows {
			total += len(row)
		}
		return total
	}
	slices.SortFunc(names, func(a, b string) int { return cmp.Compare(size(documents[b]), size(documents[a])) })
	var shapes []openShape
	for _, name := range names {
		rows := documents[name]
		shapes = append(shapes, openShape{fmt.Sprintf("%d rows of %d bytes", len(rows), size(rows)), func(*testing.T) [][]byte { return rows }, ""})
	}
	chargeCoversOpenDocuments(t, shapes)
}
