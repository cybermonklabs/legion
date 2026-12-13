package pmdoc

import (
	"crypto/sha256"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// The measurement parent runs this in a separate first-render process for the same input as the
// portable Render-only timing leaf. Deterministic tests hold its counts and spelling unchanged.
func TestCodeSpanCostCounts(t *testing.T) {
	// Not parallel: the measurement process has exactly one Render and records its counters.
	shape := os.Getenv("PMDOC_COST_SHAPE")
	if shape == "" {
		t.Skip("measurement child; requires PMDOC_COST_SHAPE")
	}
	place := os.Getenv("PMDOC_COST_PLACE")
	if place == "" {
		place = "top"
	}
	budget := 1 << 20
	if os.Getenv("PMDOC_COST_HALF") == "1" {
		budget /= 2
	}
	input := codeSpanCostInput(t, shape, place, os.Getenv("PMDOC_COST_CRLF") == "1", budget)
	written := codeBudgetRender
	if strings.HasPrefix(shape, "readback-") {
		// Go reads that text back as another tree, as main does, which codeBudgetRender refuses.
		written = codeBudgetWork
	}
	r := written(t, input.tree)
	work := r.codeWork
	writingsFirst := shape == "paragraphs" || strings.HasPrefix(shape, "readback-") && (strings.HasSuffix(shape, "-writings") || strings.HasSuffix(shape, "-rewrites"))
	if writingsFirst && budget == 1<<20 && (work.limit.kind != "writings" || work.readUnits >= codeLineReadBudget) {
		t.Fatalf("%s must reach W first: %+v", shape, work)
	}
	if len(r.b.Bytes()) > budget {
		t.Fatalf("%d bytes exceed %d", r.b.Len(), budget)
	}
	md := r.b.String()
	t.Logf("name=%s reads=%d bytes=%d units=%d B=%d writings=%d writing_units=%d W=%d Cw=%d bound=%s run=%d break=%d offset=%d sha256=%x", input.name, work.reads, work.bytes, work.readUnits, codeLineReadBudget, work.writings, work.writingUnits, codeLineWritingBudget, codeLineWritingBytes, work.limit.kind, work.limit.at.run, work.limit.at.lineBreak, work.limit.at.offset, sha256.Sum256([]byte(md)))
	if path := os.Getenv("PMDOC_COST_RECORD"); path != "" {
		tree, err := r.writtenTree().JSON()
		if err != nil {
			t.Fatal(err)
		}
		record := struct {
			Name, Markdown                                               string
			Tree                                                         json.RawMessage
			ReadUnits, Reads, Bytes, WritingUnits, Writings, B, C, W, Cw int
			Limit                                                        string
			Run, Break, Offset                                           int
		}{input.name, md, tree, work.readUnits, work.reads, work.bytes, work.writingUnits, work.writings, codeLineReadBudget, codeLineReadBytes, codeLineWritingBudget, codeLineWritingBytes, work.limit.kind, work.limit.at.run, work.limit.at.lineBreak, work.limit.at.offset}
		data, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(data, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCodeSpanBudgetManyWritingsInContainers(t *testing.T) {
	// Not parallel: changes the work budgets and the default logger.
	codeBudgetLimits(t, 100000, 12)
	for _, place := range []string{"top", "quote", "item", "footnote"} {
		input := codeSpanCostInput(t, "many-writings", place, false, 4096)
		after, err := Parse("after\n\n# after heading\n")
		if err != nil {
			t.Fatal(err)
		}
		input.tree.Children = append(input.tree.Children, after.Children...)
		r := codeBudgetRender(t, input.tree)
		if place == "top" && (!r.codeWork.spent || r.codeWork.limit.kind != "writings" || r.codeWork.writings < 2) {
			t.Fatalf("chain did not reach W after writing its run again: %+v", r.codeWork)
		}
		t.Logf("%s writings=%d writing_units=%d bound=%s", place, r.codeWork.writings, r.codeWork.writingUnits, r.codeWork.limit.kind)
	}
}
