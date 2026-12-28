package store

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestZZAFailedCreateOfALongKeyOnALongPrefixKeepsTheConnection(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	hub := bustest.HeldClient(t, url)
	t.Cleanup(func() { bustest.Close(t, hub) })
	hubReg, _ := coldRegistry(t, bustest.Fixture(hub.Connection()))
	for _, bytes := range []int{40, 48, 81} {
		reader := bustest.HeldClient(t, url, bus.WithInboxPrefix("_INBOX_"+strings.Repeat("p", bytes-7)))
		t.Cleanup(func() { bustest.Close(t, reader) })
		reg, err := openOnScanClock(t, t.Context(), reader.Connection(), WithReplicas(1))
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		conn, roles := reader.Connection(), reg.roles()
		var refused, taken, other []int
		var last string
		for size := 3920; size <= 3968; size += 2 {
			key := strings.Repeat("k", size)
			if _, err := hubReg.roles().PutWithin(testwait.Context(t), key, []byte("{}")); err != nil {
				t.Fatalf("the hub's put of %d bytes: %v", size, err)
			}
			_, err := roles.Create(key, []byte("{}"))
			switch {
			case errors.Is(err, bus.ErrTooLarge):
				refused = append(refused, size)
			case bus.IsCASConflict(err):
				taken = append(taken, size)
			default:
				other = append(other, size)
				if err != nil {
					last = strings.ReplaceAll(err.Error(), key, "<key>")
				}
			}
		}
		t.Logf("prefix %d bytes: exists %d, refused %v, other %v (%s)", bytes, len(taken), refused, other, last)
		if conn.Stats().Reconnects != 0 || conn.LastError() != nil {
			t.Errorf("prefix %d bytes: %d reconnects, last error %v", bytes, conn.Stats().Reconnects, conn.LastError())
		}
	}
}
