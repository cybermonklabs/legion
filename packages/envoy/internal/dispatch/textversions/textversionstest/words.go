package textversionstest

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// DropStoredWords takes the column body from search_text_versions and from the two functions that fill it, as a later
// release does, so that a statement of the server that still names the column fails.
func DropStoredWords(t testing.TB, database *store.Store) {
	t.Helper()
	Commit(t, database, func(tx pgx.Tx) {
		rows, err := tx.Query(t.Context(), `select pg_get_functiondef(p.oid) from pg_proc p
			where p.pronamespace = 'public'::regnamespace and p.proname in ('search_text_version_add', 'search_text_version_rewrite')`)
		if err != nil {
			t.Fatalf("read the functions that fill the stored words: %v", err)
		}
		definitions, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the functions that fill the stored words: %v", err)
		}
		without := strings.NewReplacer("started_at, body, body_from", "started_at, body_from",
			"p_started_at, p_words, p_body_from", "p_started_at, p_body_from", "set body = p_words, body_from", "set body_from")
		for _, statement := range append(definitions, `alter table public.search_text_versions drop column if exists body`) {
			if _, err := tx.Exec(t.Context(), without.Replace(statement)); err != nil {
				t.Fatalf("drop the stored words of the keyword table: %v", err)
			}
		}
	})
}
