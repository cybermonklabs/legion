package docs

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// recordSpellings records every spelling of a whole document tree holding a candidate that the
// package makes from here to the end of the test (documentSpellings), as recordRenders records
// its renders.
func recordSpellings(t *testing.T) *renderRecord {
	t.Helper()
	record := &renderRecord{}
	if !documentSpellings.CompareAndSwap(nil, record) {
		t.Fatal("another test is recording the document's spellings already")
	}
	testcleanup.Add(t, func() { documentSpellings.Store(nil) })
	return record
}

// seedPastTheBound is a seed within pmdoc.MaxDocumentBytes whose spelling with no bound passes
// it, and the markdown the seed stores: forty links sent as references, which every build writes
// inline, then filler paragraphs, then a title of two hundred line breaks, whose fallback writes
// each as two spaces.
func seedPastTheBound() (seed, stored string) {
	target := "https://u.test/" + strings.Repeat("a", 45)
	sent := "[r]: " + target + "\n\n" + strings.Repeat("[x][r]\n\n", 40)
	written := strings.Repeat("[x]("+target+")\n\n", 40)
	titled := func(title string) string { return "see [x](https://u.test \"" + title + "\")\n" }
	line := strings.Repeat("filler ", 13) + "end"
	room := pmdoc.MaxDocumentBytes - 1 - len(written) - len(titled(strings.Repeat("a\n\n", 200)+"b"))
	filler := strings.Repeat(line+"\n\n", room/(len(line)+2)-1) + line + strings.Repeat("x", room%(len(line)+2)) + "\n\n"
	return sent + filler + titled(strings.Repeat("a\n&#10;", 200)+"b"), written + filler + titled(strings.Repeat("a  ", 200)+"b")
}

// A write spells each tree it stores once. A settlement of a room a browser's edit left holding
// shapes no markdown spells spells its read once, and versions the read after its repair, which
// holds the tree the repair wrote, in the repair's own spelling, which reads back as that tree
// (repairSpellings): the base spelled its read four times, rendering it, finding its losses, in the
// repair's transaction and once more to version the repaired read. A seed whose spelling with no
// bound passes the bound spells once, within the bound (seedInForm): the base spelled it with no
// bound first.
//
//nolint:paralleltest // it records every spelling the package makes (documentSpellings).
func TestAWriteSpellsEachOfItsTreesOnce(t *testing.T) {
	t.Run("a settlement that repairs its room", func(t *testing.T) {
		service, artifactID, _ := roundTripService(t)
		seedRoom(t, service, artifactID, "Start.\n", roundTripLossyRoom())
		record := recordSpellings(t)
		settleBrowserWrite(t, service, artifactID)
		spelled := record.rendered()
		requireStored(t, service, artifactID, roundTripSpelledRoom, nil)
		if len(spelled) != 1 || rendersOf(spelled, roundTripSpelledRoom) != 1 {
			t.Fatalf("the settlement spelled %d trees, want the read alone, writing the stored text:\n%s", len(spelled), renderedList(spelled))
		}
	})
	t.Run("a seed whose spelling with no bound passes the bound", func(t *testing.T) {
		service, artifactID, _ := roundTripService(t)
		seed, stored := seedPastTheBound()
		record := recordSpellings(t)
		var answer string
		if err := joinedWrite(service, func(ctx context.Context) (err error) {
			answer, err = markdownOf(service.SeedText(ctx, artifactID, seed, model.Actor{Kind: "user", ID: "alice"}))
			return err
		}); err != nil {
			t.Fatalf("seed: %v", err)
		}
		if answer != stored {
			t.Fatalf("the seed answers %d bytes, want %d, the title's line breaks spaces", len(answer), len(stored))
		}
		if spelled := record.rendered(); len(spelled) != 1 || spelled[0] != stored {
			t.Fatalf("the seed spelled %d trees, want one, within the bound:\n%s", len(spelled), renderedList(spelled))
		}
	})
}

// An edit request whose spelling's update would pass the decode cap spells its tree once, before
// its lock: the tree as written that the write stores beside that spelling's rendering is taken
// from it (asWrittenSpelling), both before the lock and under it. It is a case of its own so that
// the case cap counts the time of its history near the decode cap apart from the other writes'.
//
//nolint:paralleltest // it records every spelling the package makes (documentSpellings).
func TestAnEditRequestPastTheDecodeCapSpellsItsTreeOnce(t *testing.T) {
	t.Run("an edit request whose spelling's update would pass the decode cap", func(t *testing.T) {
		service, artifactID, logs := roundTripService(t)
		nearCapHistory(t, service, artifactID, insertRoom(t, parsed(t, "Inserted.\n").Children[0]))
		record := recordSpellings(t)
		tries := editRequest(t, service, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: "Inserted.\n"}}, nil)
		spelled := record.rendered()
		sizes := make([]int, len(spelled))
		for index, markdown := range spelled {
			sizes[index] = len(markdown)
		}
		if tries != 1 || len(spelled) != 1 {
			t.Fatalf("the edit ran %d tries and %d spellings of %v bytes, want one of each: the tree as written takes the spelling's rendering", tries, len(spelled), sizes)
		}
		requireLossLines(t, logs, "edit", "decode-cap", slices.Repeat([]string{"writer=html shape=not-one-construct"}, nearCapHTML)...)
	})
}
