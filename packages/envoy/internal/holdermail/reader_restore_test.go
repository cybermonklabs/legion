package holdermail

import (
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"
)

func TestACopyThatOutlivesARestoreIsStoredAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service, h := newService(), newHost(holder)
		keep(service, 1, "a", bodyOf("a", ""))
		r := startReader(t, service, h)
		r.Push(push(7))
		synctest.Wait()
		require.Equal(t, stored(7, "a"), h.heard())
		service.Does(func() { service.GapAt = 1000 })
		keep(service, 2, "b", bodyOf("b", ""))
		r.Push(push(7))
		synctest.Wait()
		gap := holder + " ACME/reviewer gap 1000"
		require.Equal(t, append(append(stored(7, "a"), gap), stored(7, "a", "b")...), h.heard())
	})
}
