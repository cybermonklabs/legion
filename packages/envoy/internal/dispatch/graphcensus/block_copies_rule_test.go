package graphcensus

import (
	"maps"
	"math"
	"slices"
	"testing"
	"time"
)

type copyCase struct {
	name     string
	document []valueRow
	noNode   bool
	block    []valueRow
	top      int64
	goes     []int64
	stays    map[string]int64
}

const (
	documentMoved  = "old and new rows of a document that moved"
	olderCopyStays = "a copy of a block whose newer copy stays"
)

func copyCases() []copyCase {
	at := func(minute int) time.Time {
		return time.Date(2026, 12, 1, 12, minute, 0, 0, time.UTC)
	}
	row := func(seq int64, minute int, event int64, value string) valueRow {
		return valueRow{seq: seq, at: at(minute), event: event, value: value, asserted: true}
	}
	takenBack := func(row valueRow) valueRow {
		row.asserted = false
		return row
	}
	return []copyCase{
		{
			name:     "written together with its document",
			document: []valueRow{row(1, 0, 10, "A")},
			block:    []valueRow{row(2, 0, 10, "A")},
			goes:     []int64{2},
		},
		{
			name:     "written together with its document, whose row has the later time",
			document: []valueRow{row(1, 1, 10, "A")},
			block:    []valueRow{row(2, 0, 10, "A")},
			goes:     []int64{2},
		},
		{
			name:     "of a block that came later",
			document: []valueRow{row(1, 0, 10, "A")},
			block:    []valueRow{row(2, 5, 11, "A")},
			goes:     []int64{2},
		},
		{
			name:     documentMoved,
			document: []valueRow{row(1, 0, 10, "A"), row(3, 5, 12, "B")},
			block:    []valueRow{row(2, 0, 10, "A"), row(4, 5, 12, "B")},
			goes:     []int64{2, 4},
		},
		{
			name:     "of a document that moved away and back",
			document: []valueRow{row(1, 0, 10, "A"), row(3, 5, 12, "B"), row(5, 9, 14, "A")},
			block:    []valueRow{row(2, 0, 10, "A"), row(4, 5, 12, "B"), row(6, 9, 14, "A")},
			goes:     []int64{2, 4, 6},
		},
		{
			name:     "of event 0, at or after the document's row",
			document: []valueRow{row(1, 0, 0, "A")},
			block:    []valueRow{row(2, 0, 0, "A"), row(3, 4, 0, "A")},
			goes:     []int64{2, 3},
		},
		{
			name:     "a later row of the document that restates the value",
			document: []valueRow{row(1, 0, 10, "A"), row(3, 5, 12, "A")},
			block:    []valueRow{row(2, 0, 10, "A")},
			goes:     []int64{2},
		},
		{
			name:     "another value than the document's row of the same event",
			document: []valueRow{row(1, 0, 9, "B"), row(2, 1, 10, "A")},
			block:    []valueRow{row(3, 1, 10, "B")},
			stays:    map[string]int64{staysOtherValueOfTheEvent: 1},
		},
		{
			name:     "another value than the document's row at that time",
			document: []valueRow{row(1, 0, 10, "A")},
			block:    []valueRow{row(2, 5, 11, "B")},
			stays:    map[string]int64{staysOtherValueAtTheTime: 1},
		},
		{
			name:     "no row of the document up to then",
			document: []valueRow{row(1, 5, 10, "A")},
			block:    []valueRow{row(2, 0, 9, "A")},
			stays:    map[string]int64{staysNoDocumentRow: 1},
		},
		{
			name:     "a document's row that takes the value back",
			document: []valueRow{row(1, 0, 10, "A"), takenBack(row(2, 3, 11, "A"))},
			block:    []valueRow{row(3, 5, 12, "A")},
			stays:    map[string]int64{staysDocumentTookBack: 1},
		},
		{
			name:     "a copy that takes a value back",
			document: []valueRow{row(1, 0, 10, "A")},
			block:    []valueRow{takenBack(row(2, 5, 11, "A"))},
			stays:    map[string]int64{staysCopyTakesBack: 1},
		},
		{
			name:     "a value that only a row written late with an earlier time has",
			document: []valueRow{row(1, 4, 10, "B"), row(2, 1, 11, "A")},
			block:    []valueRow{row(3, 8, 12, "A")},
			stays:    map[string]int64{staysWrittenLate: 1},
		},
		{
			name:     "event 0, where only a later row of event 0 has the value",
			document: []valueRow{row(1, 5, 0, "A")},
			block:    []valueRow{row(2, 0, 0, "A")},
			stays:    map[string]int64{staysLaterEventZero: 1},
		},
		{
			name:     "two rows of the document for one event",
			document: []valueRow{row(1, 0, 10, "B"), row(2, 0, 10, "A")},
			block:    []valueRow{row(3, 0, 10, "A")},
			stays:    map[string]int64{staysTwoDocumentRows: 1},
		},
		{
			name:     "a copy of a block whose older copy stays",
			document: []valueRow{row(1, 0, 10, "A"), row(3, 5, 12, "B")},
			block:    []valueRow{row(2, 0, 10, "C"), row(4, 5, 12, "B")},
			stays:    map[string]int64{staysOtherValueOfTheEvent: 1, staysWithAnother: 1},
		},
		{
			name:     olderCopyStays,
			document: []valueRow{row(1, 0, 10, "A"), row(3, 5, 12, "B")},
			block:    []valueRow{row(2, 0, 10, "A"), row(4, 5, 12, "C")},
			stays:    map[string]int64{staysOtherValueOfTheEvent: 1, staysWithAnother: 1},
		},
		{
			name:     "a copy whose document takes another value later that the block never got",
			document: []valueRow{row(1, 0, 10, "A"), row(3, 5, 12, "B")},
			block:    []valueRow{row(2, 0, 10, "A")},
			stays:    map[string]int64{staysLaterValueMissing: 1},
		},
		{
			name:     "a copy whose document took another value for a while that the block never got",
			document: []valueRow{row(1, 0, 10, "A"), row(3, 5, 12, "B"), row(4, 9, 14, "A")},
			block:    []valueRow{row(2, 0, 10, "A")},
			stays:    map[string]int64{staysLaterValueMissing: 1},
		},
		{
			name:     "a copy whose document's newest row in the log, written late, has another value",
			document: []valueRow{row(1, 5, 10, "A"), row(3, 1, 12, "B")},
			block:    []valueRow{row(2, 5, 10, "A")},
			stays:    map[string]int64{staysLaterValueMissing: 1},
		},
		{
			name:     "an address with rows in the log and no artifact node",
			document: []valueRow{row(1, 0, 10, "A")},
			noNode:   true,
			block:    []valueRow{row(2, 0, 10, "A")},
			stays:    map[string]int64{staysNoDocumentNode: 1},
		},
		{
			name:   "an address that names no document",
			noNode: true,
			block:  []valueRow{row(2, 0, 10, "A")},
			stays:  map[string]int64{staysNoDocument: 1},
		},
		{
			name:     "a block with a row written since the start",
			document: []valueRow{row(1, 0, 10, "A"), row(7, 5, 12, "B")},
			block:    []valueRow{row(2, 0, 10, "A"), row(8, 5, 12, "B")},
			top:      5,
			stays:    map[string]int64{staysWrittenSince: 1},
		},
		{
			name:     "a block that got another value since the start, which is not counted",
			document: []valueRow{row(1, 0, 10, "A")},
			block:    []valueRow{row(2, 0, 10, "A"), row(8, 5, 12, "B")},
			top:      5,
			stays:    map[string]int64{staysWithAnother: 1},
		},
	}
}

func TestACopyOfADocumentsValueGoesOnlyWhereTheLogStillGivesItsValue(t *testing.T) {
	t.Parallel()
	for _, c := range copyCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if c.top == 0 {
				c.top = math.MaxInt64
			}
			goes, stays := judgeCopies(c.block, documentRows{rows: c.document, node: !c.noNode}, c.top)
			slices.Sort(goes)
			counted := map[string]int64{}
			for _, reason := range stays {
				counted[reason]++
			}
			if !slices.Equal(goes, c.goes) || !maps.Equal(counted, c.stays) {
				t.Errorf("the rows %v go and %v stay, want %v and %v", goes, counted, c.goes, c.stays)
			}
		})
	}
}
