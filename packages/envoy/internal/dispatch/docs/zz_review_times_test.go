package docs

import (
	"encoding/json"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestZZReviewTimes(t *testing.T) {
	const changes = 30
	var table, many strings.Builder
	for word := range 2*changes + 4 {
		fmt.Fprintf(&table, "word %d; ", word)
	}
	table.WriteString("end.\n\n| Key | What it says | Why |\n| --- | --- | --- |\n")
	for row := range 2000 {
		fmt.Fprintf(&table, "| key %[1]d | Part %[1]d says **what** it says. %[2]s | Since %[1]d. |\n", row, strings.Repeat("It goes on. ", 28))
	}
	for index := range 10000 {
		fmt.Fprintf(&many, "p %d\n\n", index)
	}
	note := model.EditAttributes{"kind": json.RawMessage(`"note"`)}
	mixed := []model.EditOp{{Op: "retype", Block: "held", Type: "callout", Attributes: note}}
	for at := 1; at <= 2*changes; at++ {
		if at%2 == 1 {
			mixed = append(mixed, model.EditOp{Op: "replace", Find: fmt.Sprintf("Part %d says", at*20), With: "The *passage* says"})
		} else {
			mixed = append(mixed, model.EditOp{Op: "replace", Find: fmt.Sprintf("word %d;", at), With: "one\n\ntwo"})
		}
	}
	for _, row := range []struct {
		name, markdown string
		ops            []model.EditOp
	}{
		{"callout made, 30 rows and 30 replaces by blocks", table.String(), mixed},
		{"10,000 paragraphs into a callout", "alpha\n\nlast\n", []model.EditOp{{Op: "retype", Block: "held", Type: "callout", Attributes: note}, {Op: "replace", Find: "alpha", With: many.String()}}},
		{"10,000 paragraphs into a stored callout", ":::callout{#c1 kind=\"note\" title=\"T\"}\nalpha\n:::\n\nlast\n", []model.EditOp{{Op: "replace", Find: "alpha", With: many.String()}}},
	} {
		tree, err := pmdoc.Parse(row.markdown)
		if err != nil {
			t.Fatal(err)
		}
		if tree.Children[0].Type == "paragraph" {
			tree.Children[0].SetID("held")
		}
		valid, err := pmdoc.ValidateDocument(tree, "test")
		if err != nil {
			t.Fatal(err)
		}
		rendered := renderingThatReadsBack(t, valid)
		var times []time.Duration
		var allocated uint64
		for range 7 {
			start, err := editTree(valid, func() (*pmdoc.Node, error) { return tree, nil })
			if err != nil {
				t.Fatal(err)
			}
			start.rendered = rendered
			runtime.GC()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			began := time.Now()
			if _, err := applyBatch(start, row.ops, nil, notInTransaction); err != nil {
				t.Fatalf("%s: %v", row.name, err)
			}
			times = append(times, time.Since(began))
			runtime.ReadMemStats(&after)
			allocated = after.TotalAlloc - before.TotalAlloc
		}
		slices.Sort(times)
		fmt.Printf("ZZTIME %s: %.1f ms (%.1f to %.1f), %.1f MB allocated\n", row.name, float64(times[3].Microseconds())/1000, float64(times[0].Microseconds())/1000, float64(times[6].Microseconds())/1000, float64(allocated)/1e6)
	}
}
