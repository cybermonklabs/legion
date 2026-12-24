//go:build testhooks

package api

import (
	"net/http"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

// TestHooks is the switch of the server's test hooks (Deps.TestHooks). Enabled mounts each hook
// at its two paths (testHookRoutesOf) and starts the hooks' fan-out (startTestHooks); a server
// built without it mounts none, which is how this package's tests read a hook's absence.
// dispatchd-test's main turns it on. The production build's TestHooks is empty.
type TestHooks struct {
	Enabled bool
	Models  map[string]reviewer.Model
}

func everyRouteDeps() Deps { return Deps{TestHooks: TestHooks{Enabled: true}} }

type serverHooks struct {
	fanout           *testHookFanout
	slowWrites       sync.Map
	slowWritesArming sync.Mutex
	slowWriteRuns    sync.Map
	newIssueOverride atomic.Pointer[newIssueSettings]
}

func decodeJSONTestHook(r *http.Request, value any) error {
	body, err := readJSONBody(r, value, maxJSONRequestBytes, errJSONTooLarge)
	if err != nil {
		return err
	}
	return refuseUndeclaredMembers(value, body)
}

// refuseUndeclaredMembers is decodeJSONTestHook's refusal on its own, for a test hook that reads
func refuseUndeclaredMembers(value any, body []byte) error {
	if undeclared := undeclaredMembers(value, body); len(undeclared) > 0 {
		return errorf(apicode.InvalidJSON, "the hook does not take: %s", strings.Join(undeclared, ", "))
	}
	return nil
}
