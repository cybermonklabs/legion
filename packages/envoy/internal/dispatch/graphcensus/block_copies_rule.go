package graphcensus

import (
	"cmp"
	"maps"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
)

type valueRow struct {
	seq      int64
	at       time.Time
	event    int64
	value    string
	asserted bool
	whole    string
}

type documentRows struct {
	rows []valueRow
	node bool
}

const (
	staysOtherValueOfTheEvent = "another_value_of_the_event"
	staysOtherValueAtTheTime  = "another_value_at_the_time"
	staysNoDocumentRow        = "no_document_row_by_then"
	staysDocumentTookBack     = "document_took_it_back"
	staysCopyTakesBack        = "copy_takes_it_back"
	staysWrittenLate          = "value_written_late"
	staysLaterEventZero       = "later_row_of_event_0"
	staysTwoDocumentRows      = "two_document_rows_of_the_event"
	staysWithAnother          = "another_row_of_the_block_stays"
	staysLaterValueMissing    = "later_document_value_missing"
	staysNoDocumentNode       = "no_document_node"
	staysNoDocument           = "no_document"
	staysWrittenSince         = "written_since_the_start"
)

func judgeCopies(block []valueRow, document documentRows, top int64) (goes []int64, stays map[int64]string) {
	stays = map[int64]string{}
	keep := func(reason string) ([]int64, map[int64]string) {
		for _, row := range block {
			if _, own := stays[row.seq]; !own {
				stays[row.seq] = reason
			}
		}
		maps.DeleteFunc(stays, func(seq int64, _ string) bool { return seq > top })
		return nil, stays
	}
	if !document.node {
		if len(document.rows) > 0 {
			return keep(staysNoDocumentNode)
		}
		return keep(staysNoDocument)
	}
	rows := slices.SortedFunc(slices.Values(document.rows), inTime)
	taken := map[int64]bool{}
	first := len(rows)
	for _, copied := range block {
		source, reason := sourceOf(copied, rows)
		if reason != "" {
			stays[copied.seq] = reason
			continue
		}
		taken[rows[source].seq] = true
		first = min(first, source)
	}
	switch {
	case len(stays) > 0:
		return keep(staysWithAnother)
	case laterValueMissing(rows[first:], taken) || !newest(block).says(newest(rows)):
		return keep(staysLaterValueMissing)
	case newest(block).seq > top:
		return keep(staysWrittenSince)
	}
	for _, copied := range block {
		goes = append(goes, copied.seq)
	}
	return goes, nil
}

func (r valueRow) says(other valueRow) bool {
	return r.value == other.value && r.asserted == other.asserted
}

func inTime(a, b valueRow) int {
	return cmp.Or(a.at.Compare(b.at), cmp.Compare(a.seq, b.seq))
}

func newest(rows []valueRow) valueRow {
	return slices.MaxFunc(rows, func(a, b valueRow) int { return cmp.Compare(a.seq, b.seq) })
}

func laterValueMissing(rows []valueRow, taken map[int64]bool) bool {
	for index := 1; index < len(rows); index++ {
		if !rows[index].says(rows[index-1]) && !taken[rows[index].seq] {
			return true
		}
	}
	return false
}

func sourceOf(copied valueRow, rows []valueRow) (source int, stays string) {
	if !copied.asserted {
		return 0, staysCopyTakesBack
	}
	source, ofTheEvent := -1, false
	for index, row := range rows {
		if copied.event == graphstore.NoEvent || row.event != copied.event {
			continue
		}
		if ofTheEvent {
			return 0, staysTwoDocumentRows
		}
		source, ofTheEvent = index, true
	}
	for index := 0; !ofTheEvent && index < len(rows) && !rows[index].at.After(copied.at); index++ {
		source = index
	}
	switch {
	case source >= 0 && !rows[source].asserted:
		return 0, staysDocumentTookBack
	case source >= 0 && rows[source].value == copied.value:
		return source, ""
	case ofTheEvent:
		return 0, staysOtherValueOfTheEvent
	case copied.event == graphstore.NoEvent && slices.ContainsFunc(rows[source+1:], func(later valueRow) bool {
		return later.event == graphstore.NoEvent && later.says(copied)
	}):
		return 0, staysLaterEventZero
	case source < 0:
		return 0, staysNoDocumentRow
	case slices.ContainsFunc(rows[:source], func(earlier valueRow) bool {
		return earlier.seq > rows[source].seq && earlier.says(copied)
	}):
		return 0, staysWrittenLate
	default:
		return 0, staysOtherValueAtTheTime
	}
}
