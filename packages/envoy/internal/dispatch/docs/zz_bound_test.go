package docs

// Scratch for INFRA-7437's near-bound timing (spec v8): never merged. Prints counts and times only.

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"runtime/debug"
	"slices"
	"strings"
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
	for _, row := range rows {
		for _, hold := range zzHolds() {
			zzSetHold(t, hold)
			zzRoomRow(t, row, 112)
		}
	}
}

// zzHolds are the modes each row runs in: the head with the stop at 112x (""), and the hold path at
// H with no refusal ("0") and with two planted refusals ("2").
func zzHolds() []string {
	if holds := os.Getenv("ZZ_HOLDS"); holds != "" {
		return strings.Split(holds, ",")
	}
	return []string{"", "0", "2"}
}

func zzSetHold(t *testing.T, hold string) {
	if hold == "" {
		os.Unsetenv("ZZ_HOLD")
	} else {
		os.Setenv("ZZ_HOLD", hold)
	}
	t.Cleanup(func() { os.Unsetenv("ZZ_HOLD") })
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
		fmt.Printf("ZZROOM %s, %s, %dx hold=%q: crafted=%d plain=%d first=%d stored=%d time=%v calls=%d base=%d limit=%d unit=%d stopped=%v unitAtStop=%d stoppedBlocks=%d stoppedRestores=%d readings=%d firstReadings=%d holdPasses=%d GOMAXPROCS=%s GOMEMLIMIT=%d\n",
			row.Name, what, mult, os.Getenv("ZZ_HOLD"), row.Crafted, row.Plain, len(first), len(stored), took, report.Calls, report.Base, report.Limit, report.Unit, report.Stopped, report.UnitAtStop,
			report.StoppedBlocks, report.StoppedRestores, report.Readings, report.FirstReadings, pmdoc.ZZHoldPasses(), os.Getenv("GOMAXPROCS"), debug.SetMemoryLimit(-1))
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

// TestZZRealRatio reads ZZ_REAL (jsonl.gz of {"id","md"}) and, for each document as a room holds
// it, prints the unit of one spelling and of a room write's whole settlement, with no stop, over
// the document's first-choice bytes.
func TestZZRealRatio(t *testing.T) {
	path := os.Getenv("ZZ_REAL")
	if path == "" {
		t.Skip("ZZ_REAL names no documents")
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	reader, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64<<20), 64<<20)
	os.Setenv("ZZ_NO_BOUND", "1")
	os.Setenv("ZZ_STACKS", "0")
	defer os.Unsetenv("ZZ_NO_BOUND")
	for scanner.Scan() {
		var record struct {
			ID string `json:"id"`
			MD string `json:"md"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			t.Fatal(err)
		}
		tree, err := pmdoc.ParseRendering(record.MD)
		if err != nil {
			t.Fatal(err)
		}
		pmdoc.EnsureBlockIDs(tree)
		first, err := pmdoc.ZZFirstChoice(tree)
		if err != nil {
			t.Fatal(err)
		}
		pmdoc.ZZBoundStart(len(first))
		started := time.Now()
		if _, err := settlementSpelling(tree); err != nil {
			t.Fatal(err)
		}
		took := time.Since(started)
		one := pmdoc.ZZBoundEnd()
		service, artifactID := newTestServiceTo(t, slog.New(slog.DiscardHandler))
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, "Start.\n")
		settleBrowserWrite(t, service, artifactID)
		editLiveTree(t, service, artifactID, func(*pmdoc.Node) *pmdoc.Node { return tree })
		waitForLandedAppends(t, service, artifactID)
		pmdoc.ZZBoundStart(len(first))
		started = time.Now()
		settleBrowserWrite(t, service, artifactID)
		settled := time.Since(started)
		write := pmdoc.ZZBoundEnd()
		fmt.Printf("ZZREAL %s first=%d spell unit=%d (%.2fx) %v readings=%d; room write unit=%d (%.2fx) %v calls=%d readings=%d\n", record.ID, len(first),
			one.Unit, float64(one.Unit)/float64(len(first)), took.Round(time.Millisecond), one.Readings,
			write.Unit, float64(write.Unit)/float64(len(first)), settled.Round(time.Millisecond), write.Calls, write.Readings)
	}
}
