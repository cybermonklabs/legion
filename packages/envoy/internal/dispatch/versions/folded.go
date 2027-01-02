package versions

import (
	"strconv"
	"strings"
)

const (
	foldedMarker    = "folded "
	sectionVersions = 20
)

// IsFolded is whether a version's search words stand in a section (artifact_version_sections) and its own search holds
// only the marker that says so.
func IsFolded(alias string) string {
	search := colPrefix(alias) + "search"
	return "(pg_column_size(" + search + ") < 100 and " + search + " @@ '''" + foldedMarker + "'':*'::tsquery)"
}

// SearchReadSizeOf adds up the bytes that SearchOf reads for a version: of a folded one, those of the words and the places of
// its whole section, without those of spans and starts.
func SearchReadSizeOf(alias string) string {
	return "(case when " + IsFolded(alias) + " then (select sum(pg_column_size(s.words) + pg_column_size(s.places)) from public.artifact_version_sections s where " +
		sectionRowsOf(alias) + ") else " + SearchSizeOf(alias) + " end)"
}

func sectionRowsOf(alias string) string {
	p, size := colPrefix(alias), strconv.Itoa(sectionVersions)
	return "s.artifact_id = " + p + "artifact_id and s.section = (" + p + "number - 1) / " + size + " * " + size + " + 1"
}

// Query is a search for words, as SearchForQuery reads it. From names the relation that holds its one row, and Words is the
// tsquery.
type Query struct{ From, Words string }

// needed is the query without its negated words and with each phrase as its words alone, or null where it needs no word.
func (q Query) needed() string {
	return "case when querytree(" + q.Words + ") in ('T', '') then null else regexp_replace(querytree(" + q.Words + "), '<[0-9]*-?>', '&', 'g')::tsquery end"
}

// SearchForQuery is SearchOf for a version that is only matched against one query, or ranked by it. Of a folded version it
// gives the query's words alone, and null where the version cannot match, and so it reads few rows of a section. For a query
// with the beginning of a word (:*) or a weight it is SearchOf. Where the row that a word of the query would stand in is
// missing, or the pieces of a version that holds the words, it raises as SearchOf does. alias needs the columns id,
// artifact_id, number and search.
func SearchForQuery(alias string, query Query) string {
	return readForQuery(alias, query, "when "+wordsHeld+" then "+wordsPlaced)
}

// WordsForQuery is SearchForQuery for a version whose words are only a part of what the query is matched against: of a
// folded version that holds none of the query's words it gives an empty list.
func WordsForQuery(alias string, query Query) string {
	return readForQuery(alias, query, "else "+wordsPlaced)
}

func readForQuery(alias string, query Query, folded string) string {
	p := colPrefix(alias)
	return strings.NewReplacer(
		"{folded}", IsFolded(alias), "{search}", p+"search", "{whole}", SearchOf(alias), "{id}", p+"id", "{rows}", sectionRowsOf(alias),
		"{offset}", "("+p+"number - s.section)", "{from}", query.From, "{query}", query.Words, "{needed}", query.needed(),
	).Replace("case when {folded} then case when " + needsTheWhole + " then {whole} " + folded + " end else {search} end")
}

const needsTheWhole = `(select {query}::text ~ ''':[*A-D]' from {from})`

func wordsFoundOf(query string) string {
	return `from unnest((select array(select distinct replace(replace(quoted[1], '''''', ''''), '\\', '\')
                                                      from regexp_matches((` + query + `)::text, '''((?:[^'']|'''')+)''', 'g') quoted) from {from})::text[]) word (lexeme)
                       left join lateral (select s.section, s.ends, s.words, s.spans, s.starts, s.places from public.artifact_version_sections s
                                           where {rows} and s.word <= word.lexeme collate "C" order by s.word desc limit 1) s on true
                       cross join lateral (select array_position(s.words, word.lexeme collate "C") as i offset 0) spot
                      where case when s.words is null or word.lexeme collate "C" >= s.ends then public.artifact_version_folded_words({search}) is null
                                 else {offset} between s.spans[spot.i] >> 7 and s.spans[spot.i] & 127 end`
}

var wordsHeld = `coalesce(coalesce((select array_to_tsvector(array_agg(word.lexeme)) ` + wordsFoundOf("{needed}") + `), '') @@ (select {needed} from {from}), true)`

var wordsPlaced = `case when not exists (select from public.artifact_version_forms f where f.version_id = {id} and f.word_pieces is not null) then {whole}
                     else (select coalesce(string_agg('''' || replace(replace(held.lexeme, '\', '\\'), '''', '''''') || ''':' || held.places, ' '), '')::tsvector
                       from (select word.lexeme, (select string_agg(((place.held & 16383) + piece.start)::text || (array['D', 'C', 'B', 'A'])[1 + ((place.held >> 14) & 3)], ',')
                                                    from unnest(s.places[s.starts[spot.i] + 1 : coalesce(s.starts[spot.i + 1], cardinality(s.places))]) place (held)
                                                    join (select pieces.number, pieces.start from public.artifact_version_forms f
                                                           cross join lateral unnest(f.word_pieces, f.word_starts) pieces (number, start)
                                                           where f.version_id = {id}) piece on piece.number = place.held >> 16) as places
                               ` + wordsFoundOf("{query}") + ` offset 0) held
                      where held.places is not null) end`
