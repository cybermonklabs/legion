package expectsreply_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/expectsreply"
)

// The rule of the parsing subtest of TestNoDispatchServerPathWritesExpectsReplyFalse: a
// non-test file under internal/dispatch that names contracts.ExpectsReplyNone (the plant in
// outbox, and one in api in parentheses) or listenerwire.ExpectsReplyNone is reported; the value
// that marshals to "optional", a field of that name on another value, a comment, a test file, and
// packages outside internal/dispatch (contracts and listenerwire themselves, a sibling whose path
// only starts like it, the listener) are not.
func TestANameOfTheFalseReplyIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), expectsreply.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/outbox",
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatchwire",
		"github.com/sjawhar/envoy/internal/contracts",
		"github.com/sjawhar/envoy/listenerwire",
		"github.com/sjawhar/envoy/cmd/listener")
}
