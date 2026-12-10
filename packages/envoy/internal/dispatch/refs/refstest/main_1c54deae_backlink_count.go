package refstest

import (
	"embed"
	"slices"
	"testing"
)

// main1c54deaeBacklinkCount holds the four statements emitted by the count builder at
// main 1c54deae78106efeaf7d9c8c061ff60b872ace9e, before the issue-only changes.
//
//go:embed main-1c54deae-backlink-count/issue-one.sql main-1c54deae-backlink-count/issue-many.sql main-1c54deae-backlink-count/ask-one.sql main-1c54deae-backlink-count/ask-many.sql
var main1c54deaeBacklinkCount embed.FS

// Main1c54deaeStatement replaces the current count with the frozen pre-change statement.
// It supports the issue read's issue and ask counts only. The statements bind the same
// arguments, including the acting credential, as the current builder; no binding is rewritten.
func Main1c54deaeStatement(t testing.TB) func(statement, toKind string, excludeKinds []string, one bool) string {
	t.Helper()
	return func(_ string, toKind string, excludeKinds []string, one bool) string {
		t.Helper()
		switch {
		case toKind == "issue" && len(excludeKinds) == 0:
		case toKind == "ask" && slices.Equal(excludeKinds, askExclusions):
		default:
			t.Errorf("no statement at main 1c54deae for a %s count excluding %v", toKind, excludeKinds)
			return ""
		}
		shape := "many"
		if one {
			shape = "one"
		}
		path := "main-1c54deae-backlink-count/" + toKind + "-" + shape + ".sql"
		statement, err := main1c54deaeBacklinkCount.ReadFile(path)
		if err != nil {
			t.Errorf("read frozen count statement %s: %v", path, err)
			return ""
		}
		return string(statement)
	}
}
