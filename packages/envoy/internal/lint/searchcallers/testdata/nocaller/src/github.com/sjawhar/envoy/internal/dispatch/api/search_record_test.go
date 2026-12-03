package api

import "testing"

var searchEntryPoints = map[string][]string{
	"searchAnswer": {"v1_search"}, // want `^searchcallers: searchEntryPoints names searchAnswer, which calls runSearch nowhere`
}

func TestEverySearchEntryPointWritesOneRecord(t *testing.T) {
	if len(searchEntryPoints) == 0 {
		t.Fatal("no entry points")
	}
}
