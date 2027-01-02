package holdermail

import (
	"context"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/holdermail/holdermailtest"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type halfway struct {
	*holdermailtest.Service
	asked []native.RoleRefuseRequest
}

func (s *halfway) Refuse(ctx context.Context, by native.VerifiedDelegatedCaller, ask native.RoleRefuseRequest) (native.RoleEndAnswer, error) {
	s.asked = append(s.asked, ask)
	if len(s.asked) > 1 {
		return native.RoleEndAnswer{Result: native.RoleEndResultDone}, nil
	}
	s.Does(func() { s.Copies = nil })
	return native.RoleEndAnswer{Result: native.RoleEndResultUnavailable, RetryAfterMs: 1000}, nil
}

func TestARefusalThatStoppedHalfwayIsRepeatedWithItsNumber(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service, h := &halfway{Service: newService()}, newHost(holder)
		keep(service.Service, 4, "a", "not a message")
		r := New(service, h, Options{Clock: clock.Real(), Logger: slog.New(slog.DiscardHandler)})
		t.Cleanup(r.Stop)
		for range 3 {
			r.Push(push(7))
			synctest.Wait()
			time.Sleep(time.Minute)
			synctest.Wait()
		}
		require.Len(t, service.asked, 2)
		require.Equal(t, service.asked[0], service.asked[1])
	})
}
