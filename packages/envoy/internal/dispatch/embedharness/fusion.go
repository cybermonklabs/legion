package embedharness

import (
	"cmp"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// The fusion the head's search runs, as internal/dispatch/api's searchFusedSQL scores a row and
// its page orders the rows: a row's score is its keyword rank times searchKeywordWeight plus its
// cosine similarity times searchMeaningWeight, over searchFusionK + 1, and an issue the query
// names by its key takes searchOwnKeyLead on top. Those are unexported constants of api, which
// this package cannot read, so the three the harness needs are written again here, and
// TestHarnessFusionIsTheHeadsFusion holds Fuse to the head's own search: a change to one of them
// in api that is not made here fails it.
//
// The keyword weight is not among them. A keyword-only answer's score is already the keyword
// term of the fused score, weight and divisor included, since the keyword statement scores its
// rows by the same fused expression with no meaning row in it.
const (
	// MeaningWeight is api's searchMeaningWeight: what a meaning row's cosine similarity is worth
	// beside a keyword rank.
	MeaningWeight = 0.4
	// FusionK is api's searchFusionK: a row's weighted terms are divided by FusionK + 1.
	FusionK = 60
	// OwnKeyLead is api's searchOwnKeyLead: what an issue the query names by its key scores above
	// every other row. No sum of the two terms reaches it, so a keyword hit whose score is at
	// least it is such an issue.
	OwnKeyLead = 1.0
)

// KindDepth is how many of its best rows each kind's list gives the fusion: api binds
// contracts.SearchKindDepth as each list's depth.
const KindDepth = contracts.SearchKindDepth

// KeywordAnswer is one query's keyword-only answer: the results of a keyword-only saved run's
// line, in rank order, each with the score the answer gave it.
type KeywordAnswer struct {
	Hits []RunResult
	// Broadened is whether the answer came from the search's fallback: the query as typed matched
	// no row at all, so the search ran again over the query's rarest words (api's runSearch). A
	// full search runs that fallback only when its meaning list is empty too.
	Broadened bool
}

// FusedRow is one row of a fused answer, in the page's order: the item, its fused score, its
// owner as a saved run names it, and the block the meaning list matched, each nil where the row
// has none.
type FusedRow struct {
	Item
	Score   float64
	Owner   *string
	BlockID *string
}

// fusedRow is a FusedRow with what the page orders rows of one score by.
type fusedRow struct {
	FusedRow
	ownLead     bool
	keywordRank int
	updatedAt   time.Time
}

// Fuse is the answer the head's full search gives a query whose keyword-only answer is keyword
// and whose meaning list is meaning, at the similarity floor floor, as searchFusedSQL and the
// page that follows it compute it:
//
//   - only the meaning rows at or above the floor are ranked, and of each kind only the KindDepth
//     nearest;
//   - a row's score is its keyword score plus MeaningWeight times its similarity over FusionK + 1,
//     each term only where that list holds the row, so a row both lists hold scores the sum;
//   - the rows are ordered by that score; the issues the query names by key, which lead by
//     OwnKeyLead, among themselves by id; then rows of one score by the newest, and by id.
//
// A keyword answer that was broadened is the fallback of a query whose words matched nothing. The
// full search runs that fallback only when it found no row at all, so where the meaning list holds
// a row at or above the floor the fused answer is the meaning list alone, and the broadened
// keyword hits are no part of it.
//
// What a saved run does not hold bounds how exact this is: it holds the first page of a
// keyword-only answer, where the full search ranks each kind's KindDepth best keyword rows, so a
// keyword row past that page that a meaning row lifts is fused here on its meaning term alone;
// and it holds no time, so two rows of exactly one score are ordered by time only where both come
// from a meaning list that carries one, and otherwise as the keyword answer ordered them, then by
// id. TestHarnessFusionMatchesMainsFullSearch measures both on the copy.
func Fuse(keyword KeywordAnswer, meaning []Row, floor float64) []FusedRow {
	ranked := make([]Row, 0, len(meaning))
	for _, row := range meaning {
		if row.Similarity >= floor {
			ranked = append(ranked, row)
		}
	}
	SortRows(ranked)
	depth := map[string]int{}
	ranked = slices.DeleteFunc(ranked, func(row Row) bool {
		depth[row.Kind]++
		return depth[row.Kind] > KindDepth
	})

	rows := make([]fusedRow, 0, len(keyword.Hits)+len(ranked))
	at := map[Item]int{}
	if !keyword.Broadened || len(ranked) == 0 {
		for _, hit := range keyword.Hits {
			row := fusedRow{FusedRow: FusedRow{Item: hit.Item(), Owner: hit.Owner, BlockID: hit.BlockID}, keywordRank: hit.Rank}
			if hit.Score != nil {
				row.Score = *hit.Score
			}
			row.ownLead = row.Score >= OwnKeyLead
			at[row.Item] = len(rows)
			rows = append(rows, row)
		}
	}
	for _, found := range ranked {
		index, held := at[found.Item]
		if !held {
			index = len(rows)
			at[found.Item] = index
			rows = append(rows, fusedRow{FusedRow: FusedRow{Item: found.Item}})
			if found.Owner != "" {
				rows[index].Owner = &found.Owner
			}
		}
		rows[index].Score += MeaningWeight * found.Similarity / (FusionK + 1)
		rows[index].updatedAt = found.UpdatedAt
		// The page names the block of the row that carries a window, which is the meaning row.
		if found.BlockID != "" {
			rows[index].BlockID = &found.BlockID
		}
	}
	slices.SortStableFunc(rows, func(a, b fusedRow) int {
		if order := cmp.Compare(b.Score, a.Score); order != 0 {
			return order
		}
		if a.ownLead && b.ownLead {
			if order := cmp.Compare(a.ID, b.ID); order != 0 {
				return order
			}
		}
		if !a.updatedAt.IsZero() && !b.updatedAt.IsZero() {
			if order := b.updatedAt.Compare(a.updatedAt); order != 0 {
				return order
			}
		}
		if a.keywordRank > 0 && b.keywordRank > 0 {
			return cmp.Compare(a.keywordRank, b.keywordRank)
		}
		return cmp.Or(cmp.Compare(a.ID, b.ID), cmp.Compare(a.Kind, b.Kind))
	})
	fused := make([]FusedRow, len(rows))
	for index, row := range rows {
		fused[index] = row.FusedRow
	}
	return fused
}

// FusedResults is the first limit rows of a fused answer as a saved run's results, ranked from 1.
func FusedResults(rows []FusedRow, limit int) []RunResult {
	rows = rows[:min(len(rows), limit)]
	results := make([]RunResult, len(rows))
	for index, row := range rows {
		score := row.Score
		results[index] = RunResult{ID: row.ID, Kind: row.Kind, Owner: row.Owner, Rank: index + 1, Score: &score, BlockID: row.BlockID}
	}
	return results
}

// MeaningResults is the first limit rows of a meaning list as a saved run's results, ranked from
// 1, each scored by its cosine similarity.
func MeaningResults(rows []Row, limit int) []RunResult {
	rows = rows[:min(len(rows), limit)]
	results := make([]RunResult, len(rows))
	for index, row := range rows {
		similarity := row.Similarity
		result := RunResult{ID: row.ID, Kind: row.Kind, Rank: index + 1, Score: &similarity}
		if row.Owner != "" {
			owner := row.Owner
			result.Owner = &owner
		}
		if row.BlockID != "" {
			block := row.BlockID
			result.BlockID = &block
		}
		results[index] = result
	}
	return results
}
