//go:build testhooks

package api

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

// TestHooks is the switch of the server's test hooks (Deps.TestHooks). Enabled mounts each hook
// at its two paths (testHookRoutesOf) and starts the hooks' fan-out (startTestHooks); a server
// built without it mounts none, which is how this package's tests read a hook's absence.
// dispatchd-test's main turns it on. The production build's TestHooks is empty.
type TestHooks struct {
	Enabled bool
	// Models are the models a request may name in its Dispatch-Test-Model header in place of
	// Rewrite's and Define's own model (testModel; cmd/dispatch: DISPATCH_TEST_MODELS), each with
	// its share of its deployment's pacer. Only a server with Enabled reads the header; nil names
	// none.
	Models map[string]reviewer.Model
	// BeforeWriteAttempt may refuse a write's attempt before its route handler runs
	// (beforeWriteAttempt): number is the attempt's number, from 1. Only a server with Enabled
	// calls it, and no HTTP request reaches it.
	BeforeWriteAttempt func(r *http.Request, number int) error
}

// serverHooks is the test hooks' state on one server (server.hooks). The production build's is
// empty.
type serverHooks struct {
	// fanout carries every test hook to every process serving the database
	// (test_hooks_fanout.go); nil without Deps.TestHooks.Enabled, and on a server with no Store,
	// which shares nothing with another process and runs a hook on itself.
	fanout *testHookFanout
	// slowWrites is the slow-write test hook's delay for each keyed method and path it was armed
	// for (POST /api/v1/writes/_test/slow and POST /api/v2/_test/writes/slow), by "METHOD path"; it
	// holds nothing on a server without Deps.TestHooks.Enabled, which mounts no hook.
	slowWrites sync.Map
	// slowWriteRuns is the slowWriteRecord of each route the slow-write test hook has delayed a
	// run of, by the same "METHOD path" slowWrites uses. A disarm takes the route out of
	// slowWrites and leaves its record here, so a test can disarm a route and still read what the
	// hook did before and since.
	slowWriteRuns sync.Map
	// newIssueOverride is what the new-issue test hook last set
	// (POST /api/v1/settings/new-issue/_test and POST /api/v2/_test/settings/new-issue), which GET
	// /api/v1/settings/new-issue and GET /api/v2/settings/new-issue answer in place of the two
	// settings Deps carries; nil until a hook call sets one, which is every server without
	// Deps.TestHooks.Enabled, since that mounts no hook.
	newIssueOverride atomic.Pointer[newIssueSettings]
	// conflictHook holds the write-conflict hook's armed fault cases and its traces of finished
	// write attempts (POST /api/v1/writes/_test/conflicts, GET /api/v1/writes/_test/attempts);
	// nil without Deps.TestHooks.Enabled (armConflictFaults).
	conflictHook *writeConflictHook
	// writeAttemptDelay replaces the random wait before a write's next attempt
	// (testWriteAttemptWait); only a test sets it, and nil leaves the wait random.
	writeAttemptDelay func() time.Duration
	// storedHeadsRead replaces the context the results read reads the stored pull request heads of
	// one commit of one repository under (storedHeadsReadContext); only a test sets it, and nil
	// leaves the request's own context.
	storedHeadsRead func(ctx context.Context, repo, sha string) context.Context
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
