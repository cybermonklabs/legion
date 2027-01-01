package pgchannels

import (
	"maps"
	"regexp"
	"testing"
)

var storesAnIssueOrALink = regexp.MustCompile(`(?i)\binsert\s+into\s+(?:public\.)?(?:issues|issue_external_links)\b`)

// TestOnlyKnownStatementsStoreAnIssueOrALink counts the statements that store an issue or a link. Each one of the server
// runs after store.LimitSaveLocks in its transaction, and a test in api/tests/issues holds its lock. A statement that this
// test finds beside them needs both. The other files fill the database of a test, of an evaluation and of the program that
// counts writes, where no other write holds a lock.
func TestOnlyKnownStatementsStoreAnIssueOrALink(t *testing.T) {
	t.Parallel()
	const saves, seed = "packages/envoy/internal/dispatch/api/issues/issuekit/", "packages/envoy/internal/dispatch/delivery/deliveryseed/deliveryseed.go"
	want := map[string]int{saves + "issue_create.go": 2, saves + "issue_patch.go": 1, seed: 1, "packages/envoy/going/eval/write.go": 1,
		"packages/envoy/cmd/dispatch-write-counts-test/cases.go": 1, "packages/envoy/internal/dispatch/store/storetest/listseed/listseed.go": 1}
	got := map[string]int{}
	for name, text := range serverSources(t) {
		if found := len(storesAnIssueOrALink.FindAll(text, -1)); found > 0 {
			got[name] = found
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("the statements that store an issue or a link are %v, want %v", got, want)
	}
}
