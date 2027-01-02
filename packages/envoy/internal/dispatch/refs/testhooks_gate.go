//go:build testhooks

package refs

import (
	"os"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// GateKeepsKindsEnvForTest names node kinds, with a space between them, that the gate (gateKeeps)
// keeps the predicate of, as if the store admitted `author` on them too. Statements are rendered
// once for a process, so a test sets it for a child process.
const GateKeepsKindsEnvForTest = "DISPATCH_TEST_GATE_KEEPS_KINDS"

func init() {
	named := strings.Fields(os.Getenv(GateKeepsKindsEnvForTest))
	if len(named) == 0 {
		return
	}
	storeAdmitsAuthor = sync.OnceValues(func() ([]string, string) {
		kinds := append(graphstore.AuthorOnlyKinds(), named...)
		return kinds, store.QuoteLiterals(kinds)
	})
}
