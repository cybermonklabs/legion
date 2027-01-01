package store

const searchWordPairsIndex = "search_items_word_pairs"

// SearchWordPairsReadableSQL is a boolean SQL expression of the catalog alone: whether the index of
// the pairs of common words is valid, ready and live. A search reads it each time, because the
// index can be dropped while a process serves.
const SearchWordPairsReadableSQL = `exists (select from pg_index i join pg_class c on c.oid = i.indexrelid
	where i.indrelid = to_regclass('search_items') and c.relname = '` + searchWordPairsIndex + `' and ` + searchIndexReadable + `)`

// SearchWordPairsSQL is the numbers of the pairs of common words in a list of search words, as the
// index of the pairs holds them.
func SearchWordPairsSQL(words string) string { return "search_word_pairs(" + words + ")" }
