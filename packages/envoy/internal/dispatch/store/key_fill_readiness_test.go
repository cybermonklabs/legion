package store

import (
	"testing"
)

func installStamps(t *testing.T, database *Store, tables ...string) {
	t.Helper()
	for _, table := range tables {
		stamp, err := RowSecurityClasses.stampSQL(table)
		if err != nil {
			t.Fatal(err)
		}
		changeRow(t, database, stamp)
	}
}
