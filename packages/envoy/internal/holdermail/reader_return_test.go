package holdermail

import (
	"context"
	"log/slog"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
)

type hostWithAFastRelay struct {
	*host
	judges     func()
	passedOver []uint64
}

func (h *hostWithAFastRelay) Store(ctx context.Context, m Message) error {
	h.passedOver = append(h.passedOver, m.PassedOver)
	err := h.host.Store(ctx, m)
	if judges := h.judges; judges != nil {
		h.judges = nil
		judges()
	}
	return err
}

func TestACopyPassedOverBeforeItsStoreIsAnsweredIsStoredAgainOnceTheProjectIsBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service, h := newService(), &hostWithAFastRelay{host: newHost(holder)}
		service.Hidden = "a"
		h.names("OTHER")
		keep(service, 1, "a", bodyOf("a", ""))
		r := New(service, h, Options{Clock: clock.Real(), Logger: slog.New(slog.DiscardHandler)})
		t.Cleanup(r.Stop)
		h.judges = func() {
			h.names()
			require.Equal(t, PassOver, r.Judge(t.Context(), holder, reviewer, "a", 5))
		}
		r.Push(push(7))
		synctest.Wait()
		require.Equal(t, stored(7, "a"), h.heard())

		h.names("OTHER")
		r.Push(push(7))
		synctest.Wait()
		require.Equal(t, stored(7, "a", "a"), h.heard())
		require.Equal(t, []uint64{0, 5}, h.passedOver)
		r.Push(push(7))
		synctest.Wait()
		require.Equal(t, stored(7, "a", "a"), h.heard(), "a copy that waits in the log is stored again")
	})
}
