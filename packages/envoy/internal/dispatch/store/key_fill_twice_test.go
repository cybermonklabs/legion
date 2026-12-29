package store

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

// keyFillBatches is more than a step needs for the few rows of a test.
const keyFillBatches = 100

// TestASecondKeyFillFindsEveryRowDone fills each world twice. A step ends after a walk that finds no row left, so one that
// counts a row with the right keys never ends, and row security is never switched on.
func TestASecondKeyFillFindsEveryRowDone(t *testing.T) {
	forEachRowSecurityKeyCase(t, func(t *testing.T, database *Store, fixture rowSecurityKeyCase) {
		storeSuggestedNote(t, database)
		stripRowSecurityProtection(t, database, fixture.Tables)
		if err := database.SettleItemClaimMarks(t.Context(), ""); err != nil {
			t.Fatal(err)
		}
		fillKeysInFewBatches(t, database)
		fillRowSecurityKeys(t, database)
		before := keyFillRowVersions(t, database)
		changeRow(t, database, `delete from key_fills`)
		fillKeysInFewBatches(t, database)
		for table, versions := range keyFillRowVersions(t, database) {
			if versions != before[table] {
				t.Errorf("a second key fill writes rows of %s again", table)
			}
		}
		// A step that places sessions counts each that it looks at, also where no project is found for one.
		var placing []string
		for _, fill := range rowSecurityKeyFills() {
			if fill.places != "" {
				placing = append(placing, fill.progress)
			}
		}
		var again []string
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(table_name order by table_name), '{}') from key_fills
			where filled <> 0 and table_name <> all($1)`, placing).Scan(&again); err != nil {
			t.Fatal(err)
		}
		if len(again) != 0 {
			t.Errorf("a second key fill finds rows left in the steps %v", again)
		}
	})
}

func fillKeysInFewBatches(t *testing.T, database *Store) {
	t.Helper()
	fills := rowSecurityKeyFills()
	for index, fill := range fills {
		batches := 0
		fills[index].around = func(_ context.Context, batch func() (bool, error)) (bool, error) {
			if batches++; batches > keyFillBatches {
				return false, fmt.Errorf("the step %q has not ended after %d batches", fill.progress, keyFillBatches)
			}
			return batch()
		}
	}
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, fills); err != nil {
		t.Fatal(err)
	}
}

func keyFillRowVersions(t *testing.T, database *Store) map[string]string {
	t.Helper()
	var tables []string
	for _, fill := range rowSecurityKeyFills() {
		tables = append(tables, fill.table)
	}
	slices.Sort(tables)
	held := map[string]string{}
	for _, table := range slices.Compact(tables) {
		var versions string
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(string_agg(concat_ws(' ', tableoid, ctid, xmin), ',' order by tableoid, ctid), '')
			from `+pgx.Identifier{"public", table}.Sanitize()).Scan(&versions); err != nil {
			t.Fatalf("read the versions of the rows of %s: %v", table, err)
		}
		held[table] = versions
	}
	return held
}
