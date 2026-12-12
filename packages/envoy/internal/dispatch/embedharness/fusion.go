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

// KeywordAnswer is one query's keyword-only answer, with what the head's bm25 read of the query
// says beside it. Hits is the results of a keyword-only saved run's line, in the head's page
// order, each with the score the answer gave it, the issues the query names by key leading it.
// Own is each candidate of the head's keyword lists but those named issues, each kind's KindDepth
// best of the body and the title list, with its own keyword score, the sum its places in those
// lists give before the head lifts an issue above its documents: the answer's score of an issue
// the head lifted is the lifted one, and the answer gives none for a candidate past its page. Body
// is the read's body list in its order, every candidate of every kind, which the head's own-window
// legs walk. UpdatedAt is the time the head's arms order each hit and each candidate by, and
// Owners each one's owner as a saved run names it, which a document lifts its issue by.
// Conditions is the query's conditions as the bm25 read reads them, empty for a query that writes
// no operator, and Unmet each item they were tested on, true where they leave its meaning row out.
// A saved run holds none of these but the hits: keywordAnswerOf reads them from the database the
// answer is of, as the caller whose answer it is, all but Unmet, which testConditions fills for the
// rows of each meaning list before it is fused.
type KeywordAnswer struct {
	Hits       []RunResult
	Own        map[Item]float64
	Body       []Item
	UpdatedAt  map[Item]time.Time
	Owners     map[Item]string
	Conditions string
	Unmet      map[Item]bool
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

// meaningPlaces is the rows of meaning that can take a place in the meaning list at floor: those
// at or above it, in the order the head's fusion places them (compareMeaningPlaces), each kind's
// KindDepth nearest, as the head's meaning arms cut each kind to its depth before the query's
// conditions are tested on their rows (searchBM25MeaningPage's ranked and legs). Each kind's rows
// at a higher floor are among its rows at a lower one, so the rows at the lowest floor of a sweep
// are every meaning row a fusion of the sweep can place.
func meaningPlaces(meaning []Row, floor float64) []Row {
	list := make([]Row, 0, len(meaning))
	for _, row := range meaning {
		if row.Similarity >= floor {
			list = append(list, row)
		}
	}
	slices.SortFunc(list, compareMeaningPlaces)
	depth := map[string]int{}
	return slices.DeleteFunc(list, func(row Row) bool {
		depth[row.Kind]++
		return depth[row.Kind] > KindDepth
	})
}

// Fuse is the answer the head's full search of the present gives a query whose keyword-only
// answer and keyword lists are keyword, whose meaning arms answer meaning and whose documents and
// comments have the windows own, at the similarity floor floor. Each rule is the head's own:
//
//   - The hits are the keyword-only answer's (keyword.Hits), every candidate of the keyword lists
//     (keyword.Own) whether the answer's page holds it or not, as each takes its places in the
//     head's fusion (searchBM25QueryBody's ranked and legs), and every row of the meaning list.
//   - The meaning list holds the rows of meaning at or above the floor, each kind's KindDepth
//     nearest (searchBM25MeaningPage's ranked and legs), but for the rows whose items the query's
//     conditions leave out (keyword.Unmet): searchBM25MeaningPage's ranked keeps a meaning row of
//     a query that writes an operator only where its item meets them, after the arms have cut each
//     kind to its depth, so such a row takes no place and the rows after it move up.
//   - Beside those it holds the own-window rows (searchOwnWindowLegs): of each kind of
//     ownWindowBudgets, the kind's first KindDepth candidates of the body list (keyword.Body), in
//     the order searchBM25MeaningPage's ranked places them, walked while their windows together
//     fit the kind's budget, each with its nearest window where that is at or above the floor.
//     Every candidate meets the query's conditions, as the bm25 read holds it to them. A document
//     or a comment the walk does not reach has no meaning row, as the head finds none by meaning
//     alone.
//   - A hit's place in a list is its place among the list's distinct hits in the list's order
//     (searchBM25FusedSQL): the meaning list's nearest first, then the newest, then by kind and id.
//   - A hit's score is the sum of 1/(FusionK + place) over the lists that hold it
//     (searchBM25FusedSQL): its keyword score, which sums its body and title places, plus its
//     meaning place's. A hit's keyword score is keyword.Own's where it holds one, and the
//     keyword-only answer's otherwise. keywordAnswerOf places the keyword lists as searchBM25Legs
//     does for an issue the query names by key, and as searchBM25FusedSQL does for every hit.
//   - An issue the query names by key scores the own-key lead and its key's position whatever its
//     places (searchBM25FusedSQL), as its keyword-only score already does, and still takes its
//     place in the meaning list.
//   - An issue that is a hit scores at least issueAboveItsDocument above the best of its own
//     documents that are hits (searchBM25FusedSQL's documents_best and fused), its documents being
//     those whose owner is its key, those past the keyword-only answer's page among them.
//   - The page orders the hits by score, the named issues among themselves by id, then the newest
//     first, then by id (searchPageAndTailReading).
//
// The keyword-only answer gives the named issues' lead and the owner and block of each of its
// hits; every other keyword number Fuse reads is the head's bm25 read's. The lists a run of the
// harness gives it have bounds of their own (runHarness); TestHarnessFusionMatchesMainsFullSearch
// holds Fuse to main's full search on a copy, with the lists read through main's own arms and legs.
func Fuse(keyword KeywordAnswer, meaning []Row, own OwnWindows, floor float64) []FusedRow {
	rows := make([]fusedRow, 0, len(keyword.Hits)+len(keyword.Own)+len(meaning))
	at := make(map[Item]int, cap(rows))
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
	for item, score := range keyword.Own {
		if _, held := at[item]; held {
			continue
		}
		row := fusedRow{FusedRow: FusedRow{Item: item, Score: score}, updatedAt: keyword.UpdatedAt[item]}
		if owner := keyword.Owners[item]; owner != "" {
			row.Owner = &owner
		}
		at[item] = len(rows)
		rows = append(rows, row)
	}

	list := slices.DeleteFunc(meaningPlaces(meaning, floor), func(row Row) bool { return keyword.Unmet[row.Item] })
	for _, kind := range ownWindowBudgets {
		reach, walked := 0, 0
		for _, item := range keyword.Body {
			if item.Kind != kind.kind {
				continue
			}
			if walked++; walked > KindDepth {
				break
			}
			if reach += own.Windows[item]; reach > kind.budget {
				break
			}
			if nearest, held := own.Nearest[item]; held && nearest.Similarity >= floor {
				nearest.UpdatedAt = keyword.UpdatedAt[item]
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
