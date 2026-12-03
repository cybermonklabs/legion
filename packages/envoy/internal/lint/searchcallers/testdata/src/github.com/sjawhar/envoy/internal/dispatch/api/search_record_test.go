package api

import (
	"context"
	"testing"
)

// entryName is a name the census computes, which the rule cannot read.
func entryName() string { return "computed" }

var searchEntryPoints = map[string][]string{
	"searchAnswer":  {"v1_search"},
	"goingSearch":   {"answerer"},
	"valueSearch":   {"answerer"},
	"goneSearch":    {"v2_search"}, // want `^searchcallers: searchEntryPoints names goneSearch, which calls runSearch nowhere: drop the entry, or name the declaration that calls it now$`
	"commentSearch": {"v2_search"}, // want `^searchcallers: searchEntryPoints names commentSearch, which calls runSearch nowhere`
	entryName():     {"v1_search"}, // want `^searchcallers: an entry of searchEntryPoints whose key the rule cannot read as a string constant$`
}

// testSearch is a test file's caller of runSearch, which the rule does not read.
func testSearch(s *server) {
	_, _ = s.runSearch(context.Background(), "test", searchParameters{}) // allowed: a test file's call of runSearch
}

func TestEverySearchEntryPointWritesOneRecord(t *testing.T) {
	testSearch(&server{})
	if len(searchEntryPoints) == 0 {
		t.Fatal("no entry points")
	}
}
