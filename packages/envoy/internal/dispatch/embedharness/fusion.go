package embedharness

import (
	"cmp"
	"math"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// The fusion the head's search of the present runs, as internal/dispatch/api's searchBM25FusedSQL
// scores a hit and its page orders the hits: reciprocal rank fusion of three lists, the BM25 body
// list, the BM25 title list and the meaning list, each one list across every kind. The constants
// it reads are unexported constants of api, which this package cannot read, so the ones the
// harness needs are written again here, and TestHarnessFusionIsTheHeadsFusion holds Fuse to the
// head's own search: a change to one of them in api that is not made here fails it.
const (
	// FusionK is api's searchFusionK: a hit's place p in a list is worth 1/(FusionK + p).
	FusionK = 60
	// OwnKeyLead is api's searchOwnKeyLead: an issue the query names by its key scores it plus
	// 1/(1 + the key's position among the keys the query names), above every sum the lists can
	// give, so a keyword hit whose score is at least it is such an issue.
	OwnKeyLead = 1.0
	// issueAboveItsDocument is api's searchIssueAboveItsDocument: how far an issue that is a hit
	// scores at least above the best of its own documents that are hits.
	issueAboveItsDocument = 1e-9
)

// KindDepth is how many of its best rows each kind's list gives the fusion: api binds
// contracts.SearchKindDepth as each list's depth.
const KindDepth = contracts.SearchKindDepth

// ownWindowBudgets is each kind whose keyword hits take the meaning of their own windows, with
// the kind's window budget: api's searchOwnWindowKinds, whose budgets are contracts'
// (searchOwnWindowDocumentWindows, searchOwnWindowCommentWindows). Those kinds have no meaning
// arm of their own in the head's search of the present (api's searchMeaningUnindexedKinds).
var ownWindowBudgets = [...]struct {
	kind   string
	budget int
}{
	{KindDocument, contracts.SearchOwnWindowDocumentWindows},
	{KindComment, contracts.SearchOwnWindowCommentWindows},
}

// fusionTie is how far apart two fused scores may be and still be one. The head sums a hit's
// places as exact decimals, so two hits whose places are the same numbers in other lists tie, and
// its page orders them by time; Fuse adds a meaning place to the keyword-only answer's score, a
// float, which can leave such a tie a rounding apart. It is far below issueAboveItsDocument and
// below the gap of two places of one list at the deepest place a list reaches, about 2.3e-6.
const fusionTie = 1e-12

// KeywordAnswer is one query's keyword-only answer: the results of a keyword-only saved run's
// line, in the head's page order, each with the score the answer gave it; UpdatedAt, the time the
// head's arms order each hit by; and Own, each issue hit's own keyword score, the sum its places in
// the body and title lists give before the head lifts it above its documents, which the
// answer's score is not where the lift raised it. A saved run holds neither the times nor the own
// scores: keywordAnswerOf reads both from the database the answer is of, as the caller whose
// answer it is.
type KeywordAnswer struct {
	Hits      []RunResult
	UpdatedAt map[Item]time.Time
	Own       map[Item]float64
}

// OwnWindows is what the head's own-window legs read of a query's documents and comments:
// Nearest is each one's nearest window to the query, as a row of the meaning list at that
// window's cosine similarity, and Windows how many windows of it its kind's budget counts. An item
// that neither holds has no window.
type OwnWindows struct {
	Nearest map[Item]Row
	Windows map[Item]int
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
	ownLead   bool
	updatedAt time.Time
}

// compareMeaningPlaces orders two rows of the meaning list as the head's fusion places them: the
// nearest first, then the newest, then by kind and id.
func compareMeaningPlaces(a, b Row) int {
	return cmp.Or(cmp.Compare(b.Similarity, a.Similarity), b.UpdatedAt.Compare(a.UpdatedAt), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.ID, b.ID))
}

// Fuse is the answer the head's full search of the present gives a query whose keyword-only
// answer is keyword, whose meaning arms answer meaning and whose documents and comments have the
// windows own, at the similarity floor floor. Each rule is the head's own:
//
//   - The meaning list holds the rows of meaning at or above the floor, each kind's KindDepth
//     nearest (searchBM25MeaningPage's ranked and legs), and the own-window rows
//     (searchOwnWindowLegs): of each kind of ownWindowBudgets, the kind's hits of the keyword
//     answer, walked in the answer's order while their windows together fit the kind's budget,
//     each with its nearest window where that is at or above the floor. A document or a comment
//     that is no keyword hit has no meaning row, as the head finds none by meaning alone.
//   - A hit's place in a list is its place among the list's distinct hits in the list's order
//     (searchBM25FusedSQL): the meaning list's nearest first, then the newest, then by kind and id.
//   - A hit's score is the sum of 1/(FusionK + place) over the lists that hold it
//     (searchBM25FusedSQL): its keyword score, which sums its body and title places, plus its
//     meaning place's. An issue's keyword score is keyword.Own's where it holds one, and every
//     other hit's the keyword-only answer's. keywordAnswerOf places the keyword lists as
//     searchBM25Legs does for an issue the query names by key, and as searchBM25FusedSQL does for
//     every hit.
//   - An issue the query names by key scores the own-key lead and its key's position whatever its
//     places (searchBM25FusedSQL), as its keyword-only score already does, and still takes its
//     place in the meaning list.
//   - An issue that is a hit scores at least issueAboveItsDocument above the best of its own
//     documents that are hits (searchBM25FusedSQL's documents_best and fused), its documents being
//     those whose owner is its key.
//   - The page orders the hits by score, the named issues among themselves by id, then the newest
//     first, then by id (searchPageAndTailReading).
//
// meaning is the list as the arms answer it for a query that writes no operator: the head holds
// each meaning row of a query that writes one (a quoted phrase, an exclusion, an OR) to the
// query's conditions before the row takes a place, which Fuse does not.
//
// What a saved keyword-only run does not hold bounds how exact this is:
//
//   - It holds the first page of the keyword answer, where the full search fuses each kind's
//     KindDepth best rows of each keyword list. A hit past the page that the meaning arms hold is
//     fused here on its meaning place alone, and a document or a comment past the page takes no
//     meaning place at all, since only a keyword hit takes one.
//   - It holds no list a hit came from, so the own-window walk takes each kind's hits in the
//     answer's order, where the head walks the body list's. A document the title list ranks
//     higher can spend its kind's budget out of the head's order, and a document only the title
//     list holds is walked here and not by the head. A comment has no title, and comes in the
//     body list's order.
//
// The lists a run of the harness gives it have bounds of their own (runHarness).
// TestHarnessFusionMatchesMainsFullSearch measures how far these bounds move a copy's top 10.
func Fuse(keyword KeywordAnswer, meaning []Row, own OwnWindows, floor float64) []FusedRow {
	rows := make([]fusedRow, 0, len(keyword.Hits)+len(meaning))
	at := make(map[Item]int, len(keyword.Hits)+len(meaning))
	for _, hit := range keyword.Hits {
		row := fusedRow{FusedRow: FusedRow{Item: hit.Item(), Owner: hit.Owner, BlockID: hit.BlockID}, updatedAt: keyword.UpdatedAt[hit.Item()]}
		if hit.Score != nil {
			row.Score = *hit.Score
		}
		row.ownLead = row.Score >= OwnKeyLead
		if own, held := keyword.Own[row.Item]; held && !row.ownLead {
			row.Score = own
		}
		at[row.Item] = len(rows)
		rows = append(rows, row)
	}

	list := make([]Row, 0, len(meaning))
	for _, row := range meaning {
		if row.Similarity >= floor {
			list = append(list, row)
		}
	}
	slices.SortFunc(list, compareMeaningPlaces)
	depth := map[string]int{}
	list = slices.DeleteFunc(list, func(row Row) bool {
		depth[row.Kind]++
		return depth[row.Kind] > KindDepth
	})
	for _, kind := range ownWindowBudgets {
		reach, walked := 0, 0
		for _, hit := range keyword.Hits {
			if hit.Kind != kind.kind {
				continue
			}
			if walked++; walked > KindDepth {
				break
			}
			item := hit.Item()
			if reach += own.Windows[item]; reach > kind.budget {
				break
			}
			if nearest, held := own.Nearest[item]; held && nearest.Similarity >= floor {
				nearest.UpdatedAt = rows[at[item]].updatedAt
				list = append(list, nearest)
			}
		}
	}
	slices.SortFunc(list, compareMeaningPlaces)

	for place, found := range list {
		index, held := at[found.Item]
		if !held {
			index = len(rows)
			at[found.Item] = index
			rows = append(rows, fusedRow{FusedRow: FusedRow{Item: found.Item}, updatedAt: found.UpdatedAt})
			if found.Owner != "" {
				rows[index].Owner = &found.Owner
			}
		}
		row := &rows[index]
		if !row.ownLead {
			row.Score += 1 / float64(FusionK+place+1)
		}
		if row.updatedAt.IsZero() {
			row.updatedAt = found.UpdatedAt
		}
		// The page names the block of the row that carries a window, which is the meaning row.
		if found.BlockID != "" {
			row.BlockID = &found.BlockID
		}
	}

	documents := map[string]float64{}
	for _, row := range rows {
		if row.Kind == KindDocument && row.Owner != nil {
			if best, seen := documents[*row.Owner]; !seen || row.Score > best {
				documents[*row.Owner] = row.Score
			}
		}
	}
	for index := range rows {
		if row := &rows[index]; row.Kind == KindIssue {
			if best, held := documents[row.ID]; held {
				row.Score = max(row.Score, best+issueAboveItsDocument)
			}
		}
	}

	slices.SortStableFunc(rows, func(a, b fusedRow) int {
		if math.Abs(a.Score-b.Score) > fusionTie {
			return cmp.Compare(b.Score, a.Score)
		}
		if a.ownLead && b.ownLead {
			if order := cmp.Compare(a.ID, b.ID); order != 0 {
				return order
			}
		}
		return cmp.Or(b.updatedAt.Compare(a.updatedAt), cmp.Compare(a.ID, b.ID), cmp.Compare(a.Kind, b.Kind))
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
