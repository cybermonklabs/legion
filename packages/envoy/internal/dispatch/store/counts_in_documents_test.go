package store

//ci:reads docs/site/src/content/docs/dispatch/running-dispatch.md internal/dispatch/store/counts_in_documents_test.go reads it: the connection count it states of this package's one pool, the shared pool's, must equal SharedPoolSize
//ci:reads packages/envoy/cmd/dispatch/README.md TestTheDocumentsStateTheCountsThisPackageHolds docnumbers.Check under ../../../../..: the shared pool's row of the pool table must equal SharedPoolSize

import (
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/docnumbers"
)

// Every count the documents of the connection-count check state of this package's one pool, the
// shared pool, held to the constant that decides it. Three rounds of dispatch://INFRA-558 went to
// one class: a constant is raised, every test of both sides stays green because no test reads a
// sentence, and the number a person reads is left behind. These entries read those sentences, so
// the next raise fails here instead of in a person's reading.
//
// The reader is internal/docnumbers, which internal/dispatch/delivery, internal/dispatch/processes
// and internal/dispatch/testlimits register their own constants and documents with in the same
// shape; what is here is the registration, and nothing else. Each entry names one sentence: the
// file, a pattern over docnumbers.Number, the constant that number must equal, and what the number
// is of. A word reads as readily as digits, a pattern that matches nothing fails too, and a match
// that reads the tail of a longer token is no match at all.
//
// Keep it to the counts these documents state of this package. Every purpose pool is declared by
// the package that uses it, and the documents' counts of those pools, of the listeners and of the
// sum, are internal/dispatch/testlimits' registration, beside the sum it holds
// (testlimits.ConnectionsPerProcess).
func TestTheDocumentsStateTheCountsThisPackageHolds(t *testing.T) {
	t.Parallel()
	const (
		site   = "docs/site/src/content/docs/dispatch/running-dispatch.md"
		readme = "packages/envoy/cmd/dispatch/README.md"
	)
	number := docnumbers.Number
	docnumbers.Check(t, filepath.Join("..", "..", "..", "..", ".."), []docnumbers.Stated{
		{File: readme, Pattern: `\| Shared \(` + "`store.SharedPoolSize`" + `\) \| ` + number + ` \|`,
			Number: SharedPoolSize, Says: "the shared pool's row of the pool table"},
		{File: site, Pattern: `up\s+to ` + number + ` connections for requests`,
			Number: SharedPoolSize, Says: "the connections one server opens for requests"},
	})
}
