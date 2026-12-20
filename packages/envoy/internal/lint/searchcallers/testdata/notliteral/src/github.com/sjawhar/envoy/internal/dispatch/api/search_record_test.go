package api

import "testing"

func entryPoints() map[string][]string {
	return map[string][]string{"searchAnswer": {"v1_search"}}
}

var searchEntryPoints = entryPoints() // want `^searchcallers: searchEntryPoints is no composite literal, so the rule cannot read the entry points it names$`

func TestEverySearchEntryPointWritesOneRecord(t *testing.T) {
	if len(searchEntryPoints) == 0 {
		t.Fatal("no entry points")
	}
}
