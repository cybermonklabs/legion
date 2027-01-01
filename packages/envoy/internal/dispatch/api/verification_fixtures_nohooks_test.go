//go:build !testhooks

package api

import (
	"crypto/sha256"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/testwait"
)

const verificationAgentTokenPrefixLength = 8 // access.agentTokenPrefixLength

func verificationAgentToken() (string, [sha256.Size]byte) {
	plaintext := auth.RandomToken(apiaccess.PersonalAgentTokenPrefix, 32)
	return plaintext, sha256.Sum256([]byte(plaintext))
}

func checkHeartbeatsAt(t testing.TB, _ *server, fake *clocktest.Fake, at, next time.Time, sockets int) {
	t.Helper()
	awaitArmedCountAt(t, fake, "the sockets' check", at, sockets)
	if count := armedCountAt(fake.ArmedChannelTimers(), next); count != 0 {
		t.Fatalf("before the checks at %s, %d timers are already armed for %s; want none", at, count, next)
	}
	fake.Set(at)
	// WhileCallerResolves consumes the timer's tick once. A successful answer re-arms
	// that timer for the next deadline, and a refusal closes the socket instead.
	got := testwait.Until(t, fmt.Sprintf("%d successful checks at %s to arm the next timers", sockets, at), func() (int, bool) {
		count := armedCountAt(fake.ArmedChannelTimers(), next)
		return count, count >= sockets
	})
	if got != sockets {
		t.Fatalf("after the checks at %s, %d timers are armed for %s; want %d", at, got, next, sockets)
	}
}
