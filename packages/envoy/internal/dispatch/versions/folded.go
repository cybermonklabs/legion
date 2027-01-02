package versions

import (
	"strconv"
	"strings"
)

const foldedMarker = "folded "

// IsFolded is whether a version's search words stand in a section (artifact_version_sections) and its own search holds
// only the marker that says so.
func IsFolded(alias string) string {
	search := colPrefix(alias) + "search"
	return "(pg_column_size(" + search + ") < 100 and " + search + " @@ '''" + foldedMarker + "'':*'::tsquery)"
}

// SearchReadSizeOf bounds the bytes that SearchOf reads for a version: of a folded one, those of its whole section.
func SearchReadSizeOf(alias string) string {
	return "(case when " + IsFolded(alias) + " then (select sum(pg_column_size(s.words) + pg_column_size(s.places)) from public.artifact_version_sections s where " +
		sectionRowsOf(alias) + ") else " + SearchSizeOf(alias) + " end)"
}

func sectionRowsOf(alias string) string {
	p, size := colPrefix(alias), strconv.Itoa(sectionVersions)
	return "s.artifact_id = " + p + "artifact_id and s.section = (" + p + "number - 1) / " + size + " * " + size + " + 1"
}

// Query is a search for words, as SearchForQuery reads it. From names the relation that holds its one row, Words is the
// tsquery, and Needed is the same query without its negated words and with each phrase as its words alone, or null where it
// needs no word.
type Query struct{ From, Words, Needed string }

// SearchForQuery is SearchOf for a version that is only matched against one query, or ranked by it. Of a folded version it
// gives the query's words alone, and null where the version cannot match, and so it reads few rows of a section.
// alias needs the columns id, artifact_id, number and search. The query may name no beginning of a word (:*), which
// websearch_to_tsquery never makes.
func SearchForQuery(alias string, query Query) string {
	p := colPrefix(alias)
	return strings.NewReplacer(
		"{folded}", IsFolded(alias), "{search}", p+"search", "{id}", p+"id", "{rows}", sectionRowsOf(alias), "{offset}", "("+p+"number - s.section)",
		"{from}", query.From, "{query}", query.Words, "{needed}", "(select "+query.Needed+" from "+query.From+")",
	).Replace(strings.ReplaceAll(searchForQuery, "{found}", wordsFound))
}

const wordsFound = `from unnest((select array(select distinct replace(replace(quoted[1], '''''', ''''), '\\', '\')
                                                      from regexp_matches({query}::text, '''((?:[^'']|'''')+)''', 'g') quoted) from {from})::text[]) word (lexeme)
                       cross join lateral (select s.section, s.words, s.spans, s.starts, s.places from public.artifact_version_sections s
                                            where {rows} and s.word <= word.lexeme collate "C" order by s.word desc limit 1) s
                       cross join lateral (select array_position(s.words, word.lexeme collate "C") as i offset 0) spot
                      where {offset} between s.spans[spot.i] >> 7 and s.spans[spot.i] & 127`

const searchForQuery = `case when {folded} then
                  case when coalesce(coalesce((select array_to_tsvector(array_agg(word.lexeme)) {found}), '') @@ {needed}, true) then
                    (select coalesce(string_agg('''' || replace(replace(held.lexeme, '\', '\\'), '''', '''''') || ''':' || held.places, ' '), '')::tsvector
                       from (select word.lexeme, (select string_agg(((place.held & 16383) + piece.start)::text || (array['D', 'C', 'B', 'A'])[1 + ((place.held >> 14) & 3)], ',')
                                                    from unnest(s.places[s.starts[spot.i] + 1 : coalesce(s.starts[spot.i + 1], cardinality(s.places))]) place (held)
                                                    join (select pieces.number, pieces.start from public.artifact_version_forms f
                                                           cross join lateral unnest(f.word_pieces, f.word_starts) pieces (number, start)
                                                           where f.version_id = {id}) piece on piece.number = place.held >> 16) as places
                               {found}) held
                      where held.places is not null)
                  end
                else {search} end`
