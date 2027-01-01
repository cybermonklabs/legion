//go:build !testhooks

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
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/testwait"
)

func registerHeldSocket(t *testing.T, mux *http.ServeMux, deps core.Deps) func() int64 {
	t.Helper()
	background := api.Register(mux, t.Context(), deps)
	t.Cleanup(background.Wait)
	return nil
}

const heldSocketAgentTokenPrefixLength = 8 // access.agentTokenPrefixLength

func heldSocketAgentToken() (string, [sha256.Size]byte) {
	plaintext := auth.RandomToken(apiaccess.PersonalAgentTokenPrefix, 32)
	return plaintext, sha256.Sum256([]byte(plaintext))
}

func checkHeldHeartbeatsAt(t testing.TB, _ *heldSocketRig, fake *clocktest.Fake, at, next time.Time, sockets int) {
	t.Helper()
	awaitHeldArmedCountAt(t, fake, "the sockets' check", at, sockets)
	if count := heldArmedCountAt(fake.ArmedChannelTimers(), next); count != 0 {
		t.Fatalf("before the checks at %s, %d timers are already armed for %s; want none", at, count, next)
	}
	fake.Set(at)
	// WhileCallerResolves consumes the timer's tick once. A successful answer re-arms
	// that timer for the next deadline, and a refusal closes the socket instead.
	got := testwait.Until(t, fmt.Sprintf("%d successful checks at %s to arm the next timers", sockets, at), func() (int, bool) {
		count := heldArmedCountAt(fake.ArmedChannelTimers(), next)
		return count, count >= sockets
	})
	if got != sockets {
		t.Fatalf("after the checks at %s, %d timers are armed for %s; want %d", at, got, next, sockets)
	}
}
