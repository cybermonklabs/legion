//go:build testhooks

package api

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
)

// TestHooks is the switch of the server's test hooks (Deps.TestHooks). Enabled mounts each hook
// at its two paths (testHookRoutesOf) and starts the hooks' fan-out (startTestHooks); a server
// built without it mounts none, which is how this package's tests read a hook's absence.
// dispatchd-test's main turns it on. The production build's TestHooks is empty.
type TestHooks struct {
	Enabled bool
	// Models are the models a request may name in its Dispatch-Test-Model header in place of
	// Rewrite's and Define's own model (test_model.go; cmd/dispatch: DISPATCH_TEST_MODELS), each
	// with its share of its deployment's pacer. Only a server with Enabled reads the header; nil
	// names none.
	Models map[string]reviewer.Model
	// SafeDelete are the test switches shared with the document service.
	SafeDelete *safedeletehooks.Switches
	// FrozenSearch gives the card's seeding search production's recorded answer to a question in
	// place of the local search (cmd/dispatch: DISPATCH_TEST_GOING_FROZEN_SEARCH_FILE). nil searches
	// the server's own store.
	FrozenSearch *GoingFrozenSearch
	// BeforeDeliveryCommit is what a test process runs inside the transaction of every write
	// that makes a delivery, after its write batch and before its commit, with the kind and the
	// id of the post it writes; its error rolls that write back. nil runs nothing; only a test
	// process sets it (cmd/dispatch: DISPATCH_TEST_DELIVERY_COMMIT, in dispatchd-test), so an
	// end-to-end run can hold a write open at that point and kill the process there, or end it in
	// a rollback. register wires it into the server's own seam (server.beforeDeliveryCommit),
	// which a test of this package sets directly and with the transaction beside it.
	BeforeDeliveryCommit func(ctx context.Context, postKind, postID string) error
}

func everyRouteDeps() Deps { return Deps{TestHooks: TestHooks{Enabled: true}} }

type serverHooks struct {
	fanout           *testHookFanout
	slowWrites       sync.Map
	slowWritesArming sync.Mutex
	newIssueOverride atomic.Pointer[newIssueSettings]
}

// A test process's hold or rollback of every delivery write (TestHooks.BeforeDeliveryCommit) is
// the server's own seam, with the write's transaction dropped: the setting that sets it names
// the post alone, and the seam's other callers are this package's tests, which read the
// transaction.
func (s *server) wireDeliveryCommitHook() {
	if hook := s.deps.TestHooks.BeforeDeliveryCommit; hook != nil {
		s.beforeDeliveryCommit = func(ctx context.Context, _ pgx.Tx, write deliveryWrite) error {
			return hook(ctx, write.PostKind, write.PostID)
		}
	}
}

// decodeJSONTestHook is decodeJSON for a route this tree alone calls: the test hooks, mounted only
// under Deps.TestHooks.Enabled. No page or command of another build reaches one, so a member the
// hook does not declare is a mistake in the test that sent it, and is refused by name rather than
// ignored.
func decodeJSONTestHook(r *http.Request, value any) error {
	body, err := readJSONBody(r, value, maxJSONRequestBytes, errJSONTooLarge)
	if err != nil {
		return err
	}
	return refuseUndeclaredMembers(value, body)
}

// refuseUndeclaredMembers is decodeJSONTestHook's refusal on its own, for a test hook that reads
// its body itself and decodes it after: it answers the error naming the top-level members of body
// that value's type does not declare, and nil when it declares them all.
func refuseUndeclaredMembers(value any, body []byte) error {
	if undeclared := undeclaredMembers(value, body); len(undeclared) > 0 {
		return errorf(apicode.InvalidJSON, "the hook does not take: %s", strings.Join(undeclared, ", "))
	}
	return nil
}
