package storetest

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SeedWithoutTriggers is PastTheTriggers for statements that write comments, whose triggers comments_watermark and
// comments_scope_marks always fire.
func SeedWithoutTriggers(t testing.TB, database *store.Store, statements ...string) {
	t.Helper()
	PastTheTriggers(t, database, "seed without triggers", slices.Concat([]string{
		`alter table comments disable trigger comments_watermark, disable trigger comments_scope_marks`,
	}, statements, []string{
		`alter table comments enable always trigger comments_watermark, enable always trigger comments_scope_marks`,
	})...)
}
