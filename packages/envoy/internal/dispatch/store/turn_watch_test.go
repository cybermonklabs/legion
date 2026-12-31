//go:build testhooks

package store

import "testing"

func TestTheWatchKnowsAStatementThatWaitsForARow(t *testing.T) {
	t.Parallel()
	for sql, want := range map[string]bool{
		"select 1 from issues where key = $1 for update":                                      true,
		"select 1 from issues i join artifacts a on true\n\tfor no key update of i, a":        true,
		"with held as (select 1 from docs for key share nowait) select 1 from docs for share": true,
		"select 1 from issues where key = $1 for update nowait":                               false,
		"select 1 from issues i for no key update of i skip locked":                           false,
		"select state from issues where note = 'ready for updates'":                           false,
	} {
		if got := waitsForRows(sql); got != want {
			t.Errorf("%q waits for a row: %t, want %t", sql, got, want)
		}
	}
}
