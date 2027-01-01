package searchkit

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	searchRankedWordsName   = "ranked_words"
	searchRankedAnyWordName = "ranked_any_word"
	searchRankedStepsName   = "ranked_steps"
	// searchRankedRepeats is how often a word may stand in a short text for searchRankedScore to
	// count it. ts_rank tells the counts below it apart.
	searchRankedRepeats = 100
)

// searchRankedWords is the with items that searchRankedScore reads. weighed selects the words of the
// search for each kind of item: kind, lexeme, qf, idf, avgdl and stamp, as a probe gives them, and
// any further mean. A kind for which a probe did not solve every word gets none.
func searchRankedWords(weighed string) string {
	steps, sum := make([]string, searchRankedRepeats), 0.0
	for at := range steps {
		term := 1 / float64((at+1)*(at+1))
		steps[at] = strconv.FormatFloat((sum+term/2)/1.64493406685, 'g', 17, 64)
		sum += term
	}
	return fmt.Sprintf(`%[1]s as materialized (
  select solved.*
    from (select weighed.*, array_to_tsvector(array[weighed.lexeme])::text::tsquery as query,
                 bool_and(weighed.idf is not null and (weighed.idf = 0 or weighed.avgdl is not null) and weighed.stamp is not null
                          and weighed.lexeme <> '`+core.SearchBM25ProbePadding+`') over (partition by weighed.kind) as solved
            from (%[4]s) weighed) solved
   where solved.solved),
     %[2]s as materialized (select string_agg(distinct asked.query::text, ' | ')::tsquery as query from %[1]s asked),
     %[3]s as materialized (select '{%[5]s}'::float8[] as steps)`,
		searchRankedWordsName, searchRankedAnyWordName, searchRankedStepsName, weighed, strings.Join(steps, ","))
}

// searchRankedScore is SQL for the exact score of the row c (kind, id and item) by the words of
// searchRankedWords for kind, with the mean length in the column mean. It parses no text. The counts
// of a long text are in search_items_bm25_terms. Those of a short one come from ts_rank over its
// stored vector: with even weights the rank of a word is the sum of 1/i² over its places, divided by
// a constant, and normalization 2 divides a rank by the length of the text.
//
// It is null where it cannot tell the score, and the caller then scores the text: no word solved or
// found, a word that stands searchRankedRepeats times or more in a short text, a long text with no
// counts of the present stamp, or a c with no row of search_items.
func searchRankedScore(kind, mean string) string {
	const anyWord = "(select " + searchRankedAnyWordName + ".query from " + searchRankedAnyWordName + ")"
	length := "round(ts_rank('{1,1,1,1}', text_words.words, " + anyWord + ")::float8 / nullif(ts_rank('{1,1,1,1}', text_words.words, " + anyWord + ", 2), 0))::int"
	return fmt.Sprintf(`(select case when held.long then
     (select -sum(asked.idf * %[3]s * asked.qf)
        from (select stored_terms.lexemes || '{}'::text[] as lexemes, stored_terms.counts || '{}'::int[] as counts, stored_terms.length
                from search_items_bm25_terms stored_terms
               where stored_terms.kind = c.kind and stored_terms.id = c.id and stored_terms.stamp = (select asked_stamp.stamp from %[1]s asked_stamp limit 1)
              offset 0) stored
       cross join %[1]s asked
       cross join lateral (select width_bucket(asked.lexeme collate "C", stored.lexemes) as at offset 0) found
       where asked.kind = %[2]s and stored.lexemes[found.at] = asked.lexeme)
     else
     (select case when max(counted.n) < %[7]d then -sum(counted.idf * %[4]s * counted.qf) end
        from (select asked.idf, asked.qf, asked.%[8]s as avgdl, sized.length,
                     width_bucket(ts_rank('{1,1,1,1}', sized.words, asked.query)::float8, (select %[6]s.steps from %[6]s)) as n
                from (select text_words.words, %[5]s as length from (select held.words as words offset 0) text_words offset 0) sized
               cross join %[1]s asked
               where asked.kind = %[2]s
              offset 0) counted
       where counted.n > 0) end
   from (select octet_length(s.text) > search_items_bm25_min_bytes() as long,
                case when octet_length(s.text) > search_items_bm25_min_bytes() then null
                     when s.kind = 'document' then s.search || to_tsvector('english', %[9]s)
                     else s.search || '' end as words
           from search_items s where s.ctid = c.item offset 0) held)`,
		searchRankedWordsName, kind,
		searchBM25TermWeight("stored.counts[found.at]", "stored.length", "asked."+mean), searchBM25TermWeight("counted.n", "counted.length", "counted.avgdl"),
		core.SearchKeywordListLengthOf(length), searchRankedStepsName, searchRankedRepeats, mean, store.SearchDocumentHeadIn("s.text", "s.node_id"))
}
