package itemwriters

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

func TestPackageCensus(t *testing.T) {
	const envoy = "github.com/sjawhar/envoy/"
	dir := analysistest.TestData()
	analysistest.Run(t, dir, Analyzer, envoy+"internal/dispatch/missing", envoy+"internal/dispatch/omitted")
	got := linttest.Reported(t, dir, Analyzer, linttest.Unmatched, envoy+"internal/dispatch/listed", envoy+"internal/dispatch/malformed")
	const table = "internal/dispatch/listed: internal/dispatch/listed/itemwriters_exemptions.go:"
	const writes = "internal/dispatch/listed: internal/dispatch/listed/writes.go:"
	linttest.Expect(t, got,
		table+"10: itemwriters: an itemwriters exemption must name a non-test .go basename, not \"writes_test.go\"",
		table+"11: itemwriters: an itemwriters exemption must name a Go identifier, not \"first.same\"",
		table+"4: itemwriters: duplicate itemwriters exemption for writes.go listed",
		table+"7: itemwriters: itemwriters exemption for before_move.go moved names no production file in this package",
		table+"8: itemwriters: itemwriters exemption for writes.go same is ambiguous",
		table+"9: itemwriters: an itemwriters exemption must name a non-test .go basename, not \"../missing/writes.go\"",
		writes+"12: itemwriters: internal/dispatch/listed/writes.go same writes an item row",
		writes+"1: itemwriters: internal/dispatch/listed/writes.go deleted is an entry of itemwriters_exemptions.go that answers no writer",
		writes+"5: itemwriters: internal/dispatch/listed/writes.go stale is an entry of itemwriters_exemptions.go that answers no writer",
		writes+"7: itemwriters: internal/dispatch/listed/writes.go unlisted writes an item row",
		"internal/dispatch/malformed: internal/dispatch/malformed/itemwriters_exemptions.go:4: itemwriters: //itemwriters:exempt row must be a JSON array",
		"internal/dispatch/malformed: internal/dispatch/malformed/writes.go:3: itemwriters: internal/dispatch/malformed/writes.go unlisted writes an item row",
	)
}
