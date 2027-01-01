//go:build testhooks

package search_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func settleKeywordTable(t *testing.T, database *store.Store) {
	t.Helper()
	vacuums := 0
	testwait.Until(t, "an index-only scan of search_text_versions to read no row from its heap", func() (float64, bool) {
		scan, fetches := apitest.SpeedHeapFetches(t, database, "public.search_text_versions")
		if scan != "Index Only Scan" {
			t.Fatalf("a count of every row of search_text_versions reads it by a %s, so no index-only scan says whether its pages are all-visible", scan)
		}
		if fetches == 0 {
			return fetches, true
		}
		if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, "vacuum (index_cleanup on, disable_page_skipping on) public.search_text_versions"); err != nil {
			t.Fatalf("vacuum search_text_versions again: %v", err)
		}
		vacuums++
		return fetches, false
	})
	t.Logf("an index-only count of search_text_versions read 0 heap fetches after %d more vacuums", vacuums)
}
