//go:build testhooks

package api

import (
	"crypto/sha256"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/testwait"
)

const verificationAgentTokenPrefixLength = apiaccess.AgentTokenPrefixLengthForTest

func verificationAgentToken() (string, [sha256.Size]byte) {
	return apiaccess.NewAgentTokenForTest()
}

func checkHeartbeatsAt(t testing.TB, served *server, fake *clocktest.Fake, at, _ time.Time, sockets int) {
	t.Helper()
	awaitArmedCountAt(t, fake, "the sockets' check", at, sockets)
	checked := ServerHeartbeatChecksForTest(served).Load() + int64(sockets)
	fake.Set(at)
	awaitHeartbeatChecks(t, served, checked, at)
}

func awaitHeartbeatChecks(t testing.TB, served *server, checked int64, at time.Time) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("heartbeat %s to finish %d total checks", at.Format(time.RFC3339Nano), checked), func() (int64, bool) {
		completed := ServerHeartbeatChecksForTest(served).Load()
		return completed, completed >= checked
	})
}
