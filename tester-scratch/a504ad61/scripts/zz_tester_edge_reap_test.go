package store

import (
	"errors"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestZZAnEdgeSweepKeepsEachLiveClaimTheHubCouldWrite(t *testing.T) {
	t.Parallel()
	const live = "ses_live"
	for _, machine := range []struct{ name, id string }{
		{"a short machine id", "m1"},
		{"a 63 character machine id", strings.Repeat("h", 63)},
		{"a 200 character machine id", strings.Repeat("h", 200)},
	} {
		t.Run(machine.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			hub := bustest.HeldClient(t, url)
			t.Cleanup(func() { bustest.Close(t, hub) })
			hubReg, _ := coldRegistry(t, bustest.Fixture(hub.Connection()))
			hubRoles := hubReg.roles()

			longest := 0
			for size := 4100; size > 0; size-- {
				_, err := hubRoles.PutWithin(testwait.Context(t), strings.Repeat("w", size), []byte("{}"))
				if err == nil {
					longest = size
					break
				}
				if !errors.Is(err, bus.ErrTooLarge) {
					t.Fatalf("the hub's write of a %d-byte role: %v", size, err)
				}
			}
			if err := hubRoles.Delete(strings.Repeat("w", longest)); err != nil {
				t.Fatalf("clear the probe: %v", err)
			}
			sizes := []int{20, longest}
			for size := longest - 240; size < longest; size += 8 {
				sizes = append(sizes, size)
			}
			for _, size := range sizes {
				putRenewedRoleClaim(t, hubRoles.Legacy(), strings.Repeat("w", size), live, "one", registryClockStart)
			}
			_, unreadable := testnats.LegacyKeys(bus.RoleClaimBucket, "u")
			putRenewedRoleClaim(t, hubRoles.Legacy(), unreadable, live, "one", registryClockStart)

			prefix := natsgrant.EdgeInboxPrefix(machine.id)
			edge := bustest.HeldClient(t, url, bus.WithInboxPrefix(prefix), bus.WithStreamMessageReads())
			t.Cleanup(func() { bustest.Close(t, edge) })
			conn := edge.Connection()
			if conn.Opts.InboxPrefix != prefix {
				t.Fatalf("the edge's prefix is %q, want %q", conn.Opts.InboxPrefix, prefix)
			}
			edgeReg, err := openOnScanClock(t, t.Context(), conn, WithReplicas(1))
			if err != nil {
				t.Fatalf("open the edge's registry: %v", err)
			}
			var refused, lost []int
			for _, size := range sizes {
				holder, err := edgeReg.RoleHolder(strings.Repeat("w", size))
				if err != nil {
					refused = append(refused, size)
				}
				if err == nil && holder != live {
					t.Errorf("the edge reads a %d-byte role's holder as %q, want %q or an error", size, holder, live)
				}
				if err != nil && !errors.Is(err, bus.ErrRefused) {
					t.Errorf("the edge's read of a %d-byte role failed with %v, want a refusal that names it or an answer", size, err)
				}
			}
			sweep, err := edgeReg.ReapRoleClaims(testwait.Context(t), func(id string) bool { return id == live }, time.Hour, time.Minute)
			if err != nil {
				t.Fatalf("the edge's sweep: %v", err)
			}
			for _, size := range sizes {
				if _, err := hubRoles.Get(strings.Repeat("w", size)); err != nil {
					lost = append(lost, size)
				}
			}
			if len(lost) != 0 {
				t.Errorf("the edge's sweep deleted the live claims of roles of %v bytes, which the hub wrote (longest %d)", lost, longest)
			}
			if _, err := hubRoles.Legacy().Get(unreadable); !errors.Is(err, natsgo.ErrKeyNotFound) {
				t.Logf("a %d-byte role no build reads stays after the edge's sweep: %v", len(unreadable), err)
			}
			if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
				t.Errorf("the edge's connection after the reads: %v", err)
			}
			if now := edge.Connection(); now != conn || now.Stats().Reconnects != 0 || now.LastError() != nil {
				t.Errorf("the reads cost the edge its connection: replaced %t, %d reconnects, last error %v", now != conn, now.Stats().Reconnects, now.LastError())
			}
			t.Logf("prefix %d bytes: longest writable %d, the edge refuses to read %v, sweep %+v", len(prefix), longest, refused, sweep)
		})
	}
}

func TestZZALongKeyReadByDirectGetOnALongPrefixKeepsTheConnection(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	hub := bustest.HeldClient(t, url)
	t.Cleanup(func() { bustest.Close(t, hub) })
	hubReg, _ := coldRegistry(t, bustest.Fixture(hub.Connection()))
	for size := 3728; size <= 3968; size += 8 {
		putRenewedRoleClaim(t, hubReg.roles().Legacy(), strings.Repeat("w", size), "ses_live", "one", registryClockStart)
	}
	for _, id := range []string{"m1", strings.Repeat("h", 63), strings.Repeat("h", 200)} {
		prefix := natsgrant.DispatchOutboxInbox(id)
		reader := bustest.HeldClient(t, url, bus.WithInboxPrefix(prefix))
		t.Cleanup(func() { bustest.Close(t, reader) })
		reg, err := openOnScanClock(t, t.Context(), reader.Connection(), WithReplicas(1))
		if err != nil {
			t.Fatalf("open a registry on the prefix of %d bytes: %v", len(prefix), err)
		}
		conn := reader.Connection()
		var read, refused, failed []int
		var last error
		for size := 3728; size <= 3968; size += 8 {
			holder, err := reg.RoleHolder(strings.Repeat("w", size))
			switch {
			case err == nil && holder == "ses_live":
				read = append(read, size)
			case errors.Is(err, bus.ErrTooLarge):
				refused = append(refused, size)
			default:
				failed, last = append(failed, size), err
			}
		}
		t.Logf("prefix %d bytes: read %d sizes, refused %v", len(prefix), len(read), refused)
		if len(failed) != 0 || conn.Stats().Reconnects != 0 || conn.LastError() != nil {
			t.Errorf("prefix %d bytes: reads of %v bytes failed (last %v), %d reconnects, last connection error %v", len(prefix), failed, last, conn.Stats().Reconnects, conn.LastError())
		}
	}
}
