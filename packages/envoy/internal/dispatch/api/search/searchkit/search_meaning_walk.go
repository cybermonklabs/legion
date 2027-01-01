package searchkit

import (
	"math"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const MeaningKeptOrWalked = 2

const MeaningKeptPastBound = "null"

const meaningKeptVectorWalkRows = 3

const MeaningListedIssueFromHeap = "i.updated_at as not_from_an_index_alone"

func MeaningWalkBreakEvenVectors(depth int, copies int64) int64 {
	walked := float64(depth) * float64(copies)
	return int64(max(math.Sqrt(walked/meaningKeptVectorWalkRows), walked/MeaningScanTuples))
}

const MeaningItemsAuthorTest = "(s." + store.FilteredPassAuthorIDSQL + ") = q.author_filter"

func MeaningItemsOfAuthor(project, kind string) string {
	columns, values := "(s.project_key, s.kind, (s."+store.FilteredPassAuthorIDSQL+"))", "("+project+", "+kind+", q.author_filter)"
	return columns + " >= " + values + " and " + columns + " <= " + values + " and " + MeaningItemsAuthorTest
}

const MeaningItemsWrittenOrder = "s.project_key, s.kind, s.written_at"
