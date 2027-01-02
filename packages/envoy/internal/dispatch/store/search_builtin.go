package store

// BuiltinSearchWords is the common table expression that holds each word of $1, a question's words, as a query of its
// own. BuiltinSearchScore reads it.
const BuiltinSearchWords = `builtin_words as materialized (
  select array_agg(('''' || replace(replace(word, '\', '\\'), '''', '''''') || '''')::tsquery) as each
    from unnest(tsvector_to_array(to_tsvector('english', $1))) word)`

const builtinSearchAnyWord = `replace(plainto_tsquery('english', $1)::text, ' & ', ' | ')::tsquery`

// BuiltinSearchScore renders the two columns that order a vector in the built-in ranking, each the lower the better:
// how many of the words of $1 it holds, then PostgreSQL's own rank.
func BuiltinSearchScore(vector string) string {
	return `-(select count(*) from unnest((select each from builtin_words)) word where ` + vector + ` @@ word)::float8 as first,
            -ts_rank(` + vector + `, ` + builtinSearchAnyWord + `)::float8 as second`
}

const SearchVectorByteLimit = 1 << 20
