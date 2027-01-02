package store

import (
	"context"
	"log/slog"
)

const searchWordPairsIndex = "search_items_word_pairs"

// SearchWordPairsReadableSQL is a boolean SQL expression of the catalog alone: whether the index of
// the pairs of common words is valid, ready and live. A search reads it each time, because the
// index can be dropped while a process serves.
const SearchWordPairsReadableSQL = `exists (select from pg_index i join pg_class c on c.oid = i.indexrelid
	where i.indrelid = to_regclass('search_items') and c.relname = '` + searchWordPairsIndex + `' and ` + searchIndexReadable + `)`

// SearchWordPairsSQL is the numbers of the pairs of common words in a list of search words, as the
// index of the pairs holds them.
func SearchWordPairsSQL(words string) string { return "search_word_pairs(" + words + ")" }

// SearchWordPairsAskedSQL is a condition that each row s of search_items meets. It is the condition
// of the index of the pairs, so PostgreSQL reads that index only for a statement that names it.
const SearchWordPairsAskedSQL = "(s.kind || '') is not null"

const searchWordPairsHasStatisticsSQL = `select exists (select from pg_index i join pg_class c on c.oid = i.indexrelid
	join pg_attribute a on a.attrelid = i.indexrelid
	where i.indrelid = to_regclass('public.search_items') and c.relname = '` + searchWordPairsIndex + `' and ` + searchIndexReadable + `
	  and a.attnum = 3 and a.attstattarget is distinct from 0)`

func (s *Store) leaveOutSearchWordPairsStatistics(ctx context.Context) {
	var has bool
	err := s.Pool.QueryRow(ctx, searchWordPairsHasStatisticsSQL).Scan(&has)
	if err == nil && has {
		_, err = s.Pool.Exec(ctx, `alter index public.`+searchWordPairsIndex+` alter column 3 set statistics 0`)
	}
	if err != nil && ctx.Err() == nil {
		slog.Warn("dispatch: the index of word pairs keeps its statistics until the next round", "index", "public."+searchWordPairsIndex, "error", err)
	}
}
