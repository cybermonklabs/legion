//go:build testhooks

package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// TestHooks is the switch of the server's test hooks (Deps.TestHooks). Enabled mounts each hook
// at its two paths (testHookRoutesOf) and starts the hooks' fan-out (startTestHooks); a server
// built without it mounts none, which is how this package's tests read a hook's absence.
// dispatchd-test's main turns it on. The production build's TestHooks is empty.
type TestHooks struct {
	Enabled bool
	// Resetters is the registry of the components with state in memory that the test reset hook
	// resets once its transaction has committed (TestResetters.ResetEach); nil holds none.
	// dispatchd-test's main makes it before the API's deps and registers each component in it as
	// it builds that component, every one before the listener serves, so the deps carry the
	// registry whole by the first request although some components are built after the API.
	Resetters *TestResetters
}

// TestResetter is a component with state in memory that a reset of the database leaves wrong:
// ResetForTest puts that state back as a process that has just started holds it. The test reset
// hook calls it while the test gate is closed (testgate), so it never waits for a goroutine the
// gate may hold: it writes under the component's own lock, or leaves a signal that the
// component's goroutine reads once the gate opens.
type TestResetter interface {
	ResetForTest(ctx context.Context) error
}

// TestResetters is the registry of a process's TestResetter components (TestHooks.Resetters),
// each under the name the test reset hook reports it by, in the order they were registered. mu
// guards entries, so a registration and a reset never race, though main registers every
// component before the listener serves.
type TestResetters struct {
	mu      sync.Mutex
	entries []namedTestResetter
}

// namedTestResetter is one component of TestResetters, with its name.
type namedTestResetter struct {
	name      string
	component TestResetter
}

// Register adds component under name, after every component registered before it.
func (r *TestResetters) Register(name string, component TestResetter) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.entries = append(r.entries, namedTestResetter{name: name, component: component})
}

// ResetEach calls every registered component's ResetForTest once, in the order they were
// registered, and answers the first error, naming its component. A component that fails keeps
// none after it from being reset. A nil registry resets nothing.
func (r *TestResetters) ResetEach(ctx context.Context) error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	entries := r.entries
	r.mu.Unlock()
	var first error
	for _, entry := range entries {
		if err := entry.component.ResetForTest(ctx); err != nil && first == nil {
			first = fmt.Errorf("reset %s: %w", entry.name, err)
		}
	}
	return first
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
	// afterRelayStartRead, when a test sets it, holds each start of an event stream relay
	// generation once the start has read the log, before it awaits the horizon
	// (eventStreamRelay.afterStartRead): it is called on the goroutine of the subscription running
	// the start, with that subscription's context, and the start goes on once it returns. A test
	// resets the event log across a start held there. A test sets it before the server's first
	// subscription; nil, which every server dispatchd-test's main builds leaves it, holds nothing.
	afterRelayStartRead func(ctx context.Context)
	// resetFailAfter, when a test sets it on the server it built, makes the test reset hook's
	// transaction (resetDatabaseForTest) fail right after its sequence statements, before it
	// writes the harness's people, so a test reads what a reset that aborts there leaves. False,
	// which every server dispatchd-test's main builds leaves it, fails nothing.
	resetFailAfter atomic.Bool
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
