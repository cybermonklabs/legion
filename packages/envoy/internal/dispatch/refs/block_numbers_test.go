package refs

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

func partIDs(parts []part) []string {
	ids := make([]string, len(parts))
	for at, block := range parts {
		ids[at] = block.id
	}
	return ids
}

// inOrder answers the stored blocks by their numbers, and fails where two share one or one has none.
func inOrder(t *testing.T, rows map[string]batchedBlock) []string {
	t.Helper()
	ids, numbers := make([]string, 0, len(rows)), map[int]string{}
	for id, row := range rows {
		if other, taken := numbers[row.position]; taken || row.position < 0 {
			t.Errorf("block %s has the number %d, and %q has it too: want one of its own", id, row.position, other)
		}
		numbers[row.position] = id
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b string) int { return rows[a].position - rows[b].position })
	return ids
}

// grow writes the next version of the document with one entry of a heading and two paragraphs at the block at, and
// answers the version's blocks and the stored blocks whose rows its pass wrote.
func (d parentDocument) grow(t *testing.T, version int, parts []part, at int) (grown []part, written []string) {
	t.Helper()
	entry := []part{
		{fmt.Sprintf("e%d", version), "heading", fmt.Sprintf("## Entry %d", version)},
		batchedParagraph(fmt.Sprintf("e%da", version), "What happened."), batchedParagraph(fmt.Sprintf("e%db", version), "What follows."),
	}
	grown = slices.Insert(slices.Clone(parts), at, entry...)
	before := d.storedRows(t)
	d.writeBatched(t, version, grown...).index(t, 10_000, 0)
	rows := d.storedRows(t)
	if want := partIDs(grown); !slices.Equal(inOrder(t, rows), want) {
		t.Fatalf("version %d: the blocks stand in another order than the text", version)
	}
	for id, row := range rows {
		if row.xmin != before[id].xmin {
			written = append(written, id)
		}
	}
	slices.Sort(written)
	return grown, written
}

func TestAnInsertedEntryWritesOnlyItsOwnBlocks(t *testing.T) {
	t.Parallel()
	const blocks = 2000
	document := newParentDocument(t, parentDatabase(t), "GROWS", "log")
	parts := make([]part, blocks)
	for at := range parts {
		parts[at] = batchedParagraph(fmt.Sprintf("b%d", at), fmt.Sprintf("Paragraph %d.", at))
	}
	document.writeBatched(t, 1, parts...).index(t, 10_000, 0)
	for version := 2; version <= 4; version++ {
		grown, written := document.grow(t, version, parts, 3)
		if want := partIDs(grown[3:6]); !slices.Equal(written, want) {
			t.Errorf("version %d adds 3 blocks near the top of %d, and its pass wrote %d rows, want those 3 alone", version, len(parts), len(written))
		}
		parts = grown
	}

	// The release before numbers the blocks 0, 1, 2 and so on, which leaves no gap.
	if _, err := document.database.Pool.Exec(t.Context(), `
		update document_blocks b set position = placed.place - 1
		from (select block_id, row_number() over (order by position) as place from document_blocks where artifact_id = $1::uuid) placed
		where b.artifact_id = $1::uuid and b.block_id = placed.block_id
	`, document.artifact); err != nil {
		t.Fatal(err)
	}
	parts, written := document.grow(t, 5, parts, 3)
	if len(written) != len(parts) {
		t.Errorf("the gap is full, and the pass wrote %d rows, want a new number for each of the %d blocks", len(written), len(parts))
	}
	grown, written := document.grow(t, 6, parts, 3)
	if want := partIDs(grown[3:6]); !slices.Equal(written, want) {
		t.Errorf("after the new numbers, a pass that adds 3 blocks wrote %d rows, want those 3 alone", len(written))
	}
}

func TestBlockNumbersRiseAfterAnyEdit(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(1, 2))
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	dense := make([]storedNumber, 40)
	for at := range dense {
		number := int32(at)
		dense[at] = storedNumber{number: &number, joined: now}
	}
	for _, place := range []struct {
		name string
		at   func(blocks int) int
	}{
		{"near the top", func(int) int { return 2 }},
		{"at the end", func(blocks int) int { return blocks }},
		{"before the last block", func(blocks int) int { return blocks - 1 }},
		{"anywhere", func(blocks int) int { return random.IntN(blocks + 1) }},
	} {
		blocks, renumbered := slices.Clone(dense), 0
		for edit := range 400 {
			if at := random.IntN(len(blocks)); edit%5 == 4 {
				moved := blocks[at]
				blocks = slices.Insert(slices.Delete(blocks, at, at+1), random.IntN(len(blocks)), moved)
			} else {
				added := make([]storedNumber, 1+random.IntN(6))
				for block := range added {
					added[block].joined = now.Add(time.Duration(edit+1) * time.Second)
				}
				blocks = slices.Insert(blocks, place.at(len(blocks)), added...)
			}
			rising := len(risingNumbers(blocks))
			numbers, kept := numberBlocks(blocks, true), 0
			for at, number := range numbers {
				if number < 0 || number > lastBlockNumber || at > 0 && number <= numbers[at-1] {
					t.Fatalf("%s, edit %d: block %d has the number %d after %v", place.name, edit, at, number, numbers[max(at-1, 0)])
				}
				if blocks[at].number != nil && *blocks[at].number == number {
					kept++
				}
				blocks[at].number = &numbers[at]
			}
			if kept < rising {
				renumbered++
			}
		}
		if renumbered > 10 {
			t.Errorf("%s: %d of 400 edits gave every block a new number, want 10 at most", place.name, renumbered)
		}
	}
}

// keepNumbers numbers the blocks, and fails where one that has a number gets another.
func keepNumbers(t *testing.T, what string, blocks []storedNumber) {
	t.Helper()
	numbers := numberBlocks(blocks, true)
	for at, number := range numbers {
		if held := blocks[at].number; held != nil && *held != number {
			t.Fatalf("%s: block %d of %d gets the number %d, want its %d kept", what, at, len(blocks), number, *held)
		}
		blocks[at].number = &numbers[at]
	}
}

func TestADocumentThatGrowsAtItsEndKeepsItsNumbers(t *testing.T) {
	t.Parallel()
	wholeRange := make([]storedNumber, 2000)
	for at := range wholeRange {
		number := int32((at + 1) * (lastBlockNumber / (len(wholeRange) + 1)))
		wholeRange[at].number = &number
	}
	for _, start := range []struct {
		name    string
		blocks  []storedNumber
		entries int
	}{
		{"with half of the numbers free at the end", make([]storedNumber, 2000), 400},
		{"with the blocks spread over all numbers", wholeRange, 200},
	} {
		blocks := start.blocks
		for entry := range start.entries {
			keepNumbers(t, fmt.Sprintf("%s, entry %d", start.name, entry), blocks)
			blocks = append(blocks, make([]storedNumber, 3)...)
		}
	}
}

func TestBlocksAddedBeforeANewLastOneLeaveTheOthersTheirNumbers(t *testing.T) {
	t.Parallel()
	blocks, now := make([]storedNumber, 2000), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	keepNumbers(t, "the first version", blocks)
	for edit, added := range []struct{ blocks, before int }{{1, 0}, {6, 1}, {6, 1}, {1, 0}, {6, 1}, {6, 1}} {
		joined := slices.Repeat([]storedNumber{{joined: now.Add(time.Duration(edit) * time.Second)}}, added.blocks)
		blocks = slices.Insert(blocks, len(blocks)-added.before, joined...)
		keepNumbers(t, fmt.Sprintf("edit %d", edit), blocks)
	}
}
