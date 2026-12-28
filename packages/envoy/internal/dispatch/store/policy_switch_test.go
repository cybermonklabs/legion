package store

import (
	"testing"
)

// turnRowSecurityOnForTest turns row security on whether or not its conditions hold, as storetest.TurnRowSecurityOn
// does for the packages that can import it.
func turnRowSecurityOnForTest(t *testing.T, database *Store) {
	t.Helper()
	changeRow(t, database, `update row_security_switch set turned_on_at = clock_timestamp(), seen_at = null`)
	changeRow(t, database, `update row_security_switch set seen_at = clock_timestamp()`)
}
