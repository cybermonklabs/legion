package storetest

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SeedWithoutTriggers runs statements in one transaction in which no trigger fires, those of comments that always fire
// included, for a list too long to write row by row through the triggers.
func SeedWithoutTriggers(t testing.TB, database *store.Store, statements ...string) {
	t.Helper()
	statement := ""
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		for _, statement = range slices.Concat([]string{
			`set local session_replication_role = replica`,
			`alter table comments disable trigger comments_watermark, disable trigger comments_scope_marks`,
		}, statements, []string{
			`alter table comments enable always trigger comments_watermark, enable always trigger comments_scope_marks`,
		}) {
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed without triggers: %s: %v", statement, err)
	}
}
