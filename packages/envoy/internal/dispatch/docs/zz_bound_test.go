package docs

// Scratch for INFRA-7437's near-bound timing (spec v8): never merged. Prints counts and times only.

import (
	"fmt"
	"log/slog"
	"os"
	"runtime/debug"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// TestZZBoundRoomEdit writes each crafted document into a room as a browser does, then times the
// settlement from its start to its commit (settleBrowserWrite, no settle delay), with the scratch
// bound over the document's first-choice bytes; then it edits one crafted paragraph and times that
// settlement too.
func TestZZBoundRoomEdit(t *testing.T) {
	if os.Getenv("GOMAXPROCS") == "9" {
		debug.SetMemoryLimit(18 << 30)
	}
	rows, err := pmdoc.ZZBoundRows(os.Getenv("ZZ_ROWS"))
	if err != nil {
		t.Fatal(err)
	}
	mults, err := pmdoc.ZZMults("112,8,0")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		for _, mult := range mults {
			zzRoomRow(t, row, mult)
		}
	}
}

func zzRoomRow(t *testing.T, row pmdoc.ZZBoundRow, mult int) {
	service, artifactID := newTestServiceTo(t, slog.New(slog.DiscardHandler))
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Start.\n")
	settleBrowserWrite(t, service, artifactID)

	settle := func(what string, tree *pmdoc.Node) {
		first, err := pmdoc.ZZFirstChoice(tree)
		if err != nil {
			t.Fatal(err)
		}
		editLiveTree(t, service, artifactID, func(*pmdoc.Node) *pmdoc.Node { return tree })
		waitForLandedAppends(t, service, artifactID)
		pmdoc.ZZBoundStartMult(len(first), mult)
		started := time.Now()
		settleBrowserWrite(t, service, artifactID)
		took := time.Since(started)
		report := pmdoc.ZZBoundEnd()
		stored := latestVersionMarkdown(t, service, artifactID)
		fmt.Printf("ZZROOM %s, %s, %dx: crafted=%d plain=%d first=%d stored=%d time=%v calls=%d base=%d limit=%d unit=%d stopped=%v unitAtStop=%d stoppedBlocks=%d stoppedRestores=%d readings=%d firstReadings=%d GOMAXPROCS=%s GOMEMLIMIT=%d\n",
			row.Name, what, mult, row.Crafted, row.Plain, len(first), len(stored), took, report.Calls, report.Base, report.Limit, report.Unit, report.Stopped, report.UnitAtStop,
			report.StoppedBlocks, report.StoppedRestores, report.Readings, report.FirstReadings, os.Getenv("GOMAXPROCS"), debug.SetMemoryLimit(-1))
	}
	settle("the document written into the room", row.Tree)

	// One crafted paragraph, as the room now holds it, gains a word at its end.
	room := liveTree(t, service, artifactID)
	edited := &pmdoc.Node{Type: room.Type, Attrs: room.Attrs, Children: slices.Clone(room.Children)}
	for index, block := range edited.Children {
		if len(block.Children) > 100 {
			changed := *block
			changed.Children = append(slices.Clone(block.Children), &pmdoc.Node{Type: "text", Text: " edited"})
			edited.Children[index] = &changed
			break
		}
	}
	settle("one paragraph edited after it", edited)
}
