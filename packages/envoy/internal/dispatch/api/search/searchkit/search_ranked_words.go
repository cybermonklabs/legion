package searchkit

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

// SearchRankedWordsMax is the most different words that the keyword half of one search ranks by,
// counted as the indexes split the text. pg_textsearch 1.5.1 holds one of the 200 locks that
// PostgreSQL allows a process for each word of a search that one written piece of an index holds,
// and a search that needs more fails. A search of more words reads no list of titles, since a title
// is found there only where it holds every word. A search of fewer whose words make more in a name
// reads none either, since that read would need a lock for each of them.
const SearchRankedWordsMax = contracts.SearchRankedWordsMax

const searchRankedPiecesSQL = `with searched as (select tsvector_to_array(to_tsvector('english', $1::text)) as words)
select greatest(length(to_tsvector('english', $3::text)), length(to_tsvector('english', $4::text))) > $2::int,
       cardinality(searched.words),
       (select coalesce(jsonb_agg(jsonb_build_object('alias', d.alias, 'text', d.token, 'words', case when alone.words <@ searched.words then alone.words else '{}' end) order by d.at), '[]')
          from ts_debug('english', $1::text) with ordinality as d(alias, description, token, dictionaries, dictionary, lexemes, at)
         cross join lateral (select tsvector_to_array(to_tsvector('english', d.token)) as words) alone
         where cardinality(d.lexemes) > 0
           and cardinality(searched.words) > $2::int)
  from searched`

type searchRankedPiece struct {
	Alias string   `json:"alias"`
	Text  string   `json:"text"`
	Words []string `json:"words"`
}

func (e searchEngine) withinRankedWords(ctx context.Context, querier searchQuerier, q string) (searchEngine, error) {
	if len(q) <= SearchRankedWordsMax {
		return e, nil
	}
	name, documentName := e.nameWords(q)
	var words int
	var pieces []searchRankedPiece
	if err := querier.QueryRow(ctx, searchRankedPiecesSQL, e.ranked, SearchRankedWordsMax, name, documentName).Scan(&e.untitled, &words, &pieces); err != nil {
		return searchEngine{}, fmt.Errorf("read the words the search ranks by: %w", err)
	}
	if words > SearchRankedWordsMax {
		ranked, used := searchRankedWithin(pieces, SearchRankedWordsMax)
		e.ranked, e.leftOut, e.untitled = ranked, words-used, true
	}
	return e, nil
}

func searchRankedWithin(pieces []searchRankedPiece, most int) (ranked string, used int) {
	order := make([]int, len(pieces))
	for at := range order {
		order[at] = at
	}
	slices.SortStableFunc(order, func(a, b int) int { return compareRankedPieces(pieces[a], pieces[b]) })
	kept := map[string]bool{}
	for _, at := range order {
		added := 0
		for _, word := range pieces[at].Words {
			if !kept[word] {
				added++
			}
		}
		if len(kept)+added > most {
			continue
		}
		for _, word := range pieces[at].Words {
			kept[word] = true
		}
	}
	texts := make([]string, 0, len(pieces))
	whole := false
	for at, piece := range pieces {
		part := at > 0 && piece.isPartAfter(pieces[at-1])
		if part && whole {
			continue
		}
		stays := len(piece.Words) > 0 && !slices.ContainsFunc(piece.Words, func(word string) bool { return !kept[word] })
		if !part {
			whole = stays
		}
		if stays {
			texts = append(texts, piece.Text)
		}
	}
	return strings.Join(texts, " "), len(kept)
}

func compareRankedPieces(a, b searchRankedPiece) int {
	digits := func(piece searchRankedPiece) int {
		if strings.ContainsFunc(piece.Text, unicode.IsDigit) {
			return 1
		}
		return 0
	}
	return cmp.Or(
		cmp.Compare(digits(b), digits(a)),
		cmp.Compare(utf8.RuneCountInString(b.Text), utf8.RuneCountInString(a.Text)),
	)
}

func (p searchRankedPiece) isPartAfter(before searchRankedPiece) bool {
	return strings.HasPrefix(p.Alias, "hword_") || p.Alias == "url_path" || p.Alias == "host" && before.Alias == "url"
}
