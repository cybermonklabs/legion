package searchkit

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const SearchBM25NameGap = `''' '':100'::tsvector`

func SearchBM25ConditionAfter(scan, condition string) string {
	return `(select t.kind, t.id, t.written_at, t.item, t.name, t.body, t.score
   from ` + scan + ` t
   join search_items s on s.ctid = t.item
  where ` + condition + `)`
}

func SearchBM25Matching(name, chosen, kind, anyWord, filters, limit string) string {
	return fmt.Sprintf(`%[1]s as materialized (
  select s.kind, s.id, s.written_at, s.ctid as item, s.name, true as body, null::float8 as score
    from search_items s
   where %[2]s
     and (s.kind = %[3]s) is true and %[4]s%[5]s
   limit %[6]s)`, name, chosen, store.QuoteLiteral(kind), anyWord, filters, limit)
}

func SearchBM25MatchesOrScan(name, gate, ordered string, cutoff int) string {
	answered := fmt.Sprintf(`%[1]s and (select count(*) from %[2]s) <= %[3]d`, gate, name, cutoff)
	return fmt.Sprintf(`(select matched.kind, matched.id, matched.written_at, matched.item, matched.name, matched.body, matched.score
   from %[1]s matched
  where %[2]s)
union all
(select ordered.kind, ordered.id, ordered.written_at, ordered.item, ordered.name, ordered.body, ordered.score
   from %[3]s ordered
  where not (%[2]s))`, name, answered, ordered)
}

const SearchBM25CandidateText = `(select candidate_text.text from search_items candidate_text
                                                   where candidate_text.ctid = c.item)`

func SearchBM25TextScoreIn(text, index string) string {
	return `bm25_text_bm25query_score(` + text + `, to_bm25query($1, ` + index + `))`
}

const (
	SearchBM25ProbePadding = "zzqxzz"
	searchBM25ProbeJoint   = "zzqxyy"
)

type SearchQueryParts struct {
	Words, Conditions bool `json:"-" dispatch:"private"`
}

var SearchWordsAlone = SearchQueryParts{Words: true}
