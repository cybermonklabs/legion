//go:build testhooks

package access_test

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/testwait"
)

func registerHeldSocket(t *testing.T, mux *http.ServeMux, deps core.Deps) func() int64 {
	t.Helper()
	served := api.RegisterForTest(mux, t.Context(), deps)
	t.Cleanup(api.ServerWaitBackgroundFuncForTest(served))
	return api.ServerHeartbeatChecksForTest(served).Load
}

const heldSocketAgentTokenPrefixLength = apiaccess.AgentTokenPrefixLengthForTest

func heldSocketAgentToken() (string, [sha256.Size]byte) {
	return apiaccess.NewAgentTokenForTest()
}

func checkHeldHeartbeatsAt(t testing.TB, rig *heldSocketRig, fake *clocktest.Fake, at, _ time.Time, sockets int) {
	t.Helper()
	awaitHeldArmedCountAt(t, fake, "the sockets' check", at, sockets)
	checked := rig.finishedChecks() + int64(sockets)
	fake.Set(at)
	awaitHeartbeatChecks(t, rig, checked, at)
}

func awaitHeartbeatChecks(t testing.TB, rig *heldSocketRig, checked int64, at time.Time) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("heartbeat %s to finish %d total checks", at.Format(time.RFC3339Nano), checked), func() (int64, bool) {
		completed := rig.finishedChecks()
		return completed, completed >= checked
	})
}
