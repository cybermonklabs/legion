package storetest

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func logKeyNames(t testing.TB, database *store.Store) {
	if os.Getenv("KEY_NAMES") == "" {
		return
	}
	ctx, stop := context.WithTimeout(context.Background(), 20*time.Second)
	defer stop()
	report, err := database.SearchKeysByNames(ctx, 1000)
	if err != nil {
		t.Logf("KEYNAMES ERROR %v", err)
		return
	}
	var proven []string
	for _, table := range report.Tables {
		if table.Elsewhere != 0 {
			proven = append(proven, table.Table)
		}
		if table.Unread != "" {
			t.Logf("KEYNAMES UNREAD %s %s", table.Table, table.Unread)
		}
		for _, place := range table.Wrong {
			var row string
			_ = database.Pool.QueryRow(ctx, "select to_jsonb(t)::text from public."+table.Table+" t where position($1 in to_jsonb(t)::text) > 0 limit 1", strings.Fields(place.Keys[0] + " -")[0]).Scan(&row)
			if len(row) > 1200 {
				row = row[:1200]
			}
			t.Logf("KEYNAMES WRONG %s %s (%s) %d rows, %s lacks %s: %s", table.Table, place.Place, place.Kind, place.Rows, place.Keys[0], strings.Join(place.Lacks, " "), strings.ReplaceAll(row, "\n", " "))
		}
		for _, place := range table.Excepted {
			t.Logf("KEYNAMES EXCEPTED %s %s (%s): %s", table.Table, place.Place, place.Kind, place.Rule)
		}
	}
	t.Logf("KEYNAMES PROVEN %s", strings.Join(proven, " "))
}
