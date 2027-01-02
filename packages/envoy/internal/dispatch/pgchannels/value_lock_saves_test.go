package pgchannels

import (
	"maps"
	"path"
	"regexp"
	"testing"
)

var storesAnIssueOrALink = regexp.MustCompile(`(?i)\binsert\s+into\s+(?:public\.)?(?:issues|issue_external_links)\b`)

// TestOnlyKnownStatementsStoreAnIssueOrALink counts the statements of each package that store an issue or a link. Each one
// of the server runs after store.LimitSaveLocks in its transaction, and a test in api/tests/issues holds its lock. A
// statement that this test finds beside them needs both. The other packages fill the database of a test and of an
// evaluation, where no other write holds a lock.
func TestOnlyKnownStatementsStoreAnIssueOrALink(t *testing.T) {
	t.Parallel()
	want := map[string]int{"packages/envoy/internal/dispatch/api/issues/issuekit": 3, "packages/envoy/going/eval": 1,
		"packages/envoy/internal/dispatch/store/storetest/listseed": 1}
	got := map[string]int{}
	for name, text := range serverSources(t) {
		if found := len(storesAnIssueOrALink.FindAll(text, -1)); found > 0 {
			got[path.Dir(name)] += found
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("the statements that store an issue or a link are %v, want %v", got, want)
	}
}
