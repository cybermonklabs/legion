package refstest

import (
	"embed"
	"testing"
)

// main1c54deaeBacklinkCount holds the four statements emitted by the count builder at
// main 1c54deae78106efeaf7d9c8c061ff60b872ace9e, before the issue-only changes.
//
//go:embed main-1c54deae-backlink-count/*.sql
var main1c54deaeBacklinkCount embed.FS

// Main1c54deaeStatement replaces the current count with the frozen pre-change statement.
// It supports the issue read's issue and ask counts only. The statements bind the same
// arguments, including the acting credential, as the current builder; no binding is rewritten.
func Main1c54deaeStatement(t testing.TB) func(statement, toKind string, excludeKinds []string, one bool) string {
	t.Helper()
	return func(statement, toKind string, excludeKinds []string, one bool) string {
		t.Helper()
		atMain, err := frozenBacklinkCountSQL(main1c54deaeBacklinkCount, "main-1c54deae-backlink-count", toKind, excludeKinds, one)
		if err != nil {
			t.Errorf("main 1c54deae: %v; the count's own statement is sent", err)
			return statement
		}
		return atMain
	}
}
