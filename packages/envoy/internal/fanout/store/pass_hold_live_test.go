//go:build natslive

package store_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// A pass under way through a restore under a writer hold stores nothing of itself under the
// identity or the tips the restore replaced. Partition 0's owner runs on a storage connection that
// reconnects with no reconnect buffer, as a deployment's does, and on a fake clock that holds its
// retry interval. The restored stream is snapshotted right after the acquisition, so the restore
// keeps the owner's fence there, and pass 1 is stored after the snapshot, so the writer's tips name
// messages the restored stream lacks. During pass 2 the proxy cuts the connection, as the hold
// does, the stream is restored from the snapshot with the restore's recovery record and a new
// identity, and the connection comes back.
//
// Where the hold restores ENVOY_NOTIFICATIONS:
//   - with pass 2's write held in flight at the cut, the write is never answered: its outcome is
//     unknown, so the owner stops (store.ErrUnanswered) and writes nothing more;
//   - with that write let go first into a full ENVOY_NOTIFICATIONS, it is refused for room and
//     waits, the cut comes while it waits, and its next try, while the connection is down, stores
//     nothing and waits again. Once the connection is back, the writer reads ENVOY_NOTIFICATIONS'
//     recovery records and identity again before it sends the pass again and finds the restore,
//     with both fences and the owner key still the owner's, so the writer begins a new term of its
//     chains and discards the pass after its copy (store.ErrRestoredAfterCopy), with the owner
//     running; where the snapshot is taken before the acquisition instead, the restore takes the
//     copy fence's version away too, and the owner stops (store.ErrRestored);
//   - with the hold and the restore during pass 2's reads of Cipher, the writer reads them again
//     before pass 2's first write, a key record where pass 2 takes a repository out of the project
//     and its copy where it owes none, and discards pass 2 before its copy
//     (store.ErrComputedUnderEarlierIdentity), with the owner running.
//
// Where the hold restores ENVOY_CONTROL alone while pass 2's write waits after its copy, the writer
// reads ENVOY_CONTROL's identity again before it sends the pass again, takes the new identity in
// place, and discards pass 2, which names the earlier one (store.ErrRestoredAfterCopy).
//
// In each, the restored stream holds nothing written after its restored_through, ENVOY_NOTIFICATIONS
// holds no record of pass 2, and every record on either pass subject decodes as a link of its
// chain; where the owner goes on, its next pass names the new identity and is stored in both.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestAPassInFlightThroughARestoreUnderAHoldDoesNotLandWithItsStaleTips(t *testing.T) {
	restored := map[string]string{bus.Stream: "notifications-restored", topology.ControlStream: "control-restored"}
	for _, row := range []struct {
		name string
		// stream is the stream the hold's restore takes back.
		stream string
		// early takes the snapshot before the acquisition, so the restore takes the copy fence's
		// version away.
		early bool
		// reads has the hold and the restore come while pass 2's read of Cipher is held, and removes
		// has pass 2 take acme/two out of P01 so that it owes a key record before its copy.
		// Otherwise the proxy holds pass 2's ENVOY_NOTIFICATIONS write, and waits lets that write go
		// into a full ENVOY_NOTIFICATIONS before the cut, so the writer sends it again across the
		// hold.
		reads, removes, waits bool
		// stop is the cause of the owner's stop that pass 2 ends with; otherwise discard is the error
		// that discards pass 2 with the owner running.
		stop, discard error
	}{
		{name: "the write in flight at the cut", stream: bus.Stream, stop: store.ErrUnanswered},
		{name: "the write sent again across the hold", stream: bus.Stream, waits: true, discard: store.ErrRestoredAfterCopy},
		{name: "the write sent again across a hold whose restore took the copy fence", stream: bus.Stream, early: true, waits: true, stop: store.ErrRestored},
		{name: "a hold during the reads of Cipher, before a key record", stream: bus.Stream, reads: true, removes: true, discard: store.ErrComputedUnderEarlierIdentity},
		{name: "a hold during the reads of Cipher, before the copy", stream: bus.Stream, reads: true, discard: store.ErrComputedUnderEarlierIdentity},
		{name: "the write sent again across a hold that restored ENVOY_CONTROL alone", stream: topology.ControlStream, waits: true, discard: store.ErrRestoredAfterCopy},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := startWorldOf(t, fanouttest.Options{NotificationsMaxBytes: roomLimit, FileStore: fanouttest.FileStoreSnapshot})
			r := &restoreRig{world: w}
			cipher := startCipher(t, "P01")
			repositories := []string{"acme/pub"}
			if row.removes {
				repositories = append(repositories, "acme/two")
			}
			cipher.dispatch.answer("P01", repositories...)
			fake := clocktest.New(time.Now())
			cfg := config(0, holderA)
			cfg.Clock = fake
			var snap testnats.StreamSnapshot
			if row.early {
				snap = r.snapshot(t, row.stream)
			}
			// A deployment's storage connection keeps no reconnect buffer (bus.Connect), so nats.go
			// refuses a send made while it reconnects rather than sending it once it is back.
			conn, proxy := w.rig.ConnectFanout(t, 0, append(reconnecting(), natsgo.ReconnectBufSize(-1))...)
			owner, err := store.Acquire(testnats.Context(t), conn, cfg)
			if err != nil {
				t.Fatalf("acquire partition 0 as %s: %v", holderA, err)
			}
			if !row.early {
				snap = r.snapshot(t, row.stream)
			}
			a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01")
			pass(t, a)
			copies := len(fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}).Control.Passes())
			cipher.dispatch.answer("P01", "acme/pub")

			reconnects := conn.Stats().Reconnects
			cut := func() {
				proxy.Cut()
				testwait.Until(t, "the storage connection to drop", func() (natsgo.Status, bool) {
					status := conn.Status()
					return status, status != natsgo.CONNECTED
				})
			}
			restore := func() listenerwire.RecoveryLink {
				return r.restore(t, row.stream, snap, restored[row.stream], "restore-"+restored[row.stream])
			}
			back := func() {
				proxy.Restore()
				testwait.Until(t, "the storage connection to come back after the hold", func() (uint64, bool) {
					return conn.Stats().Reconnects, conn.Stats().Reconnects > reconnects && conn.IsConnected()
				})
			}
			ran := make(chan error, 1)
			var copied *listenerwire.CatchupPassRecord
			var link listenerwire.RecoveryLink
			if row.reads {
				held, release := cipher.dispatch.hold("P01")
				go func() { ran <- passUndeadlined(a) }()
				requireHeldBefore(t, "pass 2's read of Cipher", held, ran)
				cut()
				link = restore()
				back()
				release()
			} else {
				if row.waits {
					w.fillNotificationsLeaving(t, 32<<10)
				}
				// A pass record's body holds "projects"; a validation record's, empty, does not.
				withheld := proxy.Withhold(native.AuthorityPassSubject, `"projects"`)
				go func() { ran <- passUndeadlined(a) }()
				requireHeldBefore(t, "pass 2's ENVOY_NOTIFICATIONS write to leave the writer", withheld.Held(), ran)
				held := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}).Control.Passes()
				copied = &held[len(held)-1].Record
				var wait time.Time
				if row.waits {
					w.fillNotifications(t)
					withheld.Release()
					wait = fake.AwaitArmed(t, "pass 2's wait for room in "+bus.Stream, 1)[0]
				}
				cut()
				// Let go after the cut, a write held still is dropped with its connection.
				withheld.Release()
				if row.waits {
					fake.Set(wait)
					wait = fake.AwaitArmed(t, "pass 2's wait after its try while the connection is down", 1)[0]
				}
				link = restore()
				if row.waits && row.stream != bus.Stream {
					// No restore of ENVOY_NOTIFICATIONS gives it room again here.
					w.makeRoom(t)
				}
				back()
				if row.waits {
					fake.Set(wait)
				}
			}
			err = testwait.Receive(t, "pass 2 to end", ran)

			lead := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{Restored: true})
			if copied != nil {
				for _, p := range lead.Notifications.Passes() {
					if fanouttest.SameDecided(p.Record, *copied) {
						t.Fatalf("%s holds pass 2 at %d, naming %s and %s, want no record of it", bus.Stream, p.Seq, p.Record.ControlStreamID, p.Record.NotificationsStreamID)
					}
				}
			}
			if got := len(lead.Control.Passes()); row.reads && got != copies {
				t.Fatalf("%s holds %d copies after pass 2, want the %d before it", topology.ControlStream, got, copies)
			}
			if last := lastSeqOf(t, w, row.stream); last != link.RestoredThrough {
				t.Fatalf("pass 2 ended with %v and the restored %s's last sequence at %d, want nothing written after its restored_through %d", err, row.stream, last, link.RestoredThrough)
			}
			if row.stop != nil {
				requireStop(t, "pass 2", err, row.stop)
				return
			}
			if !errors.Is(err, row.discard) || owner.Err() != nil {
				t.Fatalf("pass 2 = %v, owner's stop %v; want it discarded (%v) with the owner running", err, owner.Err(), row.discard)
			}

			pass(t, a)
			lead = fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{Restored: true})
			passes := lead.Notifications.Passes()
			newest := passes[len(passes)-1].Record
			named := newest.NotificationsStreamID
			if row.stream == topology.ControlStream {
				named = newest.ControlStreamID
			}
			if lead.Ahead != 0 || named != restored[row.stream] {
				t.Fatalf("after the next pass ENVOY_CONTROL leads by %d and the newest pass names %s and %s; want it stored in both, naming %s", lead.Ahead, newest.ControlStreamID, newest.NotificationsStreamID, restored[row.stream])
			}
			if links := lead.Notifications.Links; row.stream == bus.Stream && (len(links) != 2 || !links[0].Validation) {
				t.Fatalf("after the next pass the restored pass subject holds %+v, want a validation record and then one pass", links)
			}
			if err := owner.Err(); err != nil {
				t.Fatalf("the owner stopped: %v; want it going on", err)
			}
		})
	}
}

// A write of a pass that meets a writer hold delays partition 0's passes and stops none. The owner
// runs its passes on a fake clock (store.AuthorityWriter.Run), on a storage connection that
// reconnects with no reconnect buffer, as a deployment's does. Pass 1 is stored at once. Pass 2's
// reads of Cipher are held at its tick, one pass interval in; the proxy cuts the connection, as the
// hold does, and the reads are let go. Pass 2's copy, its first write, reads the stores' identities
// again first, and that read, made while the connection is down, decides nothing, so pass 2 is
// discarded with nothing written and the owner running, and the next tick is armed one pass interval
// after pass 2's. The connection comes back, and at that tick pass 3 is stored in both streams.
func TestAPassDiscardedUnderAHoldIsFollowedByAStoredPassOneIntervalLater(t *testing.T) {
	w := startWorld(t)
	cipher := startCipher(t, "P01")
	cipher.dispatch.answer("P01", "acme/pub")
	start := time.Now()
	fake := clocktest.New(start)
	cfg := config(0, holderA)
	cfg.Clock = fake
	// A deployment's storage connection keeps no reconnect buffer (bus.Connect), so nats.go refuses
	// a send made while it reconnects rather than sending it once it is back.
	conn, proxy := w.rig.ConnectFanout(t, 0, append(reconnecting(), natsgo.ReconnectBufSize(-1))...)
	owner, err := store.Acquire(testnats.Context(t), conn, cfg)
	if err != nil {
		t.Fatalf("acquire partition 0 as %s: %v", holderA, err)
	}
	a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01")
	// Run's context, as a replica's, names no deadline, so each request bounds itself.
	ctx, cancel := context.WithCancel(context.Background())
	ran, ended := make(chan error, 1), make(chan struct{})
	go func() {
		ran <- a.Run(ctx)
		close(ended)
	}()
	t.Cleanup(func() {
		cancel()
		<-ended
	})
	awaitPasses(t, w, 1)

	due := start.Add(store.AuthorityPassEvery)
	fake.AwaitArmedAt(t, "pass 2's tick", due)
	held, release := cipher.dispatch.hold("P01")
	fake.Set(due)
	requireHeldBefore(t, "pass 2's read of Cipher", held, ran)
	reconnects := conn.Stats().Reconnects
	proxy.Cut()
	testwait.Until(t, "the storage connection to drop", func() (natsgo.Status, bool) {
		status := conn.Status()
		return status, status != natsgo.CONNECTED
	})
	release()
	next := due.Add(store.AuthorityPassEvery)
	testwait.UntilBeforeAnswer(t, "the tick after pass 2 armed for "+next.Format(time.RFC3339Nano), "the authority writer's Run", ran, func() ([]time.Time, bool) {
		armed := fake.Armed()
		return armed, slices.ContainsFunc(armed, next.Equal)
	})
	lead := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{})
	if copies, passes := len(lead.Control.Passes()), len(lead.Notifications.Passes()); copies != 1 || passes != 1 || owner.Err() != nil {
		t.Fatalf("after pass 2 under the hold %s holds %d copies and %s %d passes, the owner's stop %v; want pass 1 alone in each and the owner running", topology.ControlStream, copies, bus.Stream, passes, owner.Err())
	}

	proxy.Restore()
	testwait.Until(t, "the storage connection to come back after the hold", func() (uint64, bool) {
		return conn.Stats().Reconnects, conn.Stats().Reconnects > reconnects && conn.IsConnected()
	})
	fake.Set(next)
	awaitPasses(t, w, 2)
	lead = fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{})
	if lead.Ahead != 0 || len(lead.Control.Passes()) != 2 || owner.Err() != nil {
		t.Fatalf("at the tick after pass 2 %s holds the copies %+v, leading by %d, and the owner's stop is %v; want pass 3 stored in both and the owner running", topology.ControlStream, lead.Control.Passes(), lead.Ahead, owner.Err())
	}
}

// A copy whose send nats.go refuses while it reconnects the storage connection stored nothing, so
// it discards its pass with the owner running, as the re-read before it does where it finds the
// connection down, and the next pass is stored in both streams once the connection is back. The
// connection drops between pass 2's re-read before its copy (readNamesAfterHold), which finds it
// connected and unheld, and the copy's send: a fence refresh whose read of the control fence the
// proxy holds keeps the owner's fence lock, and the copy waits for that lock in fencedWrite, past
// its re-read. The proxy cuts the connection; the refresh's read, with no answer, has the refresh
// let its locks go and wait a retry interval on the owner's clock, and the copy goes on to a
// connection nats.go is reconnecting, with no reconnect buffer. Once the connection is back the
// refresh reads the fence again and ends.
func TestACopyRefusedWhileTheConnectionReconnectsDiscardsThePassWithTheOwnerRunning(t *testing.T) {
	w := startWorld(t)
	cipher := startCipher(t, "P01")
	cipher.dispatch.answer("P01", "acme/pub")
	fake := clocktest.New(time.Now())
	cfg := config(0, holderA)
	cfg.Clock = fake
	// A deployment's storage connection keeps no reconnect buffer (bus.Connect), so nats.go refuses
	// a send made while it reconnects rather than sending it once it is back.
	conn, proxy := w.rig.ConnectFanout(t, 0, append(reconnecting(), natsgo.ReconnectBufSize(-1))...)
	owner, err := store.Acquire(testnats.Context(t), conn, cfg)
	if err != nil {
		t.Fatalf("acquire partition 0 as %s: %v", holderA, err)
	}
	a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01")
	pass(t, a)

	withheld := proxy.Withhold(fanouttest.MessageGet(topology.ControlStream), fanouttest.LastRead(store.ControlFenceSubject))
	refreshed := make(chan error, 1)
	go func() { refreshed <- owner.RefreshFences(noDeadline(t)) }()
	requireHeldBefore(t, "the refresh's read of the control fence, under the owner's fence lock", withheld.Held(), refreshed)
	ran, passing := make(chan error, 1), make(chan uint64, 1)
	go func() {
		passing <- goroutinetest.ID()
		ran <- passUndeadlined(a)
	}()
	id := testwait.Receive(t, "pass 2 to start", passing)
	testwait.UntilBeforeAnswer(t, "pass 2's copy past its re-read, waiting for the owner's fence lock", "pass 2", ran, func() (string, bool) {
		trace, _ := goroutinetest.Trace(id)
		return trace, strings.Contains(trace, "store.(*AuthorityWriter).writeCopy(") && strings.Contains(trace, "store.(*Owner).fencedWrite(")
	})
	reconnects := conn.Stats().Reconnects
	proxy.Cut()
	testwait.Until(t, "the storage connection to drop", func() (natsgo.Status, bool) {
		status := conn.Status()
		return status, status != natsgo.CONNECTED
	})
	// Let go after the cut, the read held still is dropped with its connection.
	withheld.Release()
	err = testwait.Receive(t, "pass 2 to end", ran)
	if !errors.Is(err, bus.ErrReconnecting) || owner.Err() != nil {
		t.Fatalf("pass 2 = %v, owner's stop %v; want it discarded, its copy refused while the connection reconnects (bus.ErrReconnecting), with the owner running", err, owner.Err())
	}

	proxy.Restore()
	testwait.Until(t, "the storage connection to come back", func() (uint64, bool) {
		return conn.Stats().Reconnects, conn.Stats().Reconnects > reconnects && conn.IsConnected()
	})
	fake.Set(awaitRefreshWait(t, fake, refreshed))
	if err := testwait.Receive(t, "the refresh", refreshed); err != nil || owner.Err() != nil {
		t.Fatalf("the refresh whose read got no answer = %v, owner's stop %v; want it done once the connection is back, with the owner running", err, owner.Err())
	}
	lead := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{})
	if copies, passes := len(lead.Control.Passes()), len(lead.Notifications.Passes()); copies != 1 || passes != 1 {
		t.Fatalf("after pass 2 %s holds %d copies and %s %d passes; want pass 1 alone in each", topology.ControlStream, copies, bus.Stream, passes)
	}
	pass(t, a)
	lead = fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{})
	if lead.Ahead != 0 || len(lead.Control.Passes()) != 2 || owner.Err() != nil {
		t.Fatalf("after the next pass %s holds the copies %+v, leading by %d, and the owner's stop is %v; want it stored in both and the owner running", topology.ControlStream, lead.Control.Passes(), lead.Ahead, owner.Err())
	}
}

// A pass that waits to be stored in ENVOY_NOTIFICATIONS waits across a reconnect of its storage
// connection, and stops its owner once Close has ended that connection. Partition 0's owner runs on
// a storage connection that reconnects with no reconnect buffer, as a deployment's does, and on a
// fake clock that holds its retry interval. Pass 2's ENVOY_NOTIFICATIONS write is let go into a
// full stream, so it is refused for room and waits, its copy stored in ENVOY_CONTROL.
//   - Where the proxy cuts the connection, pass 2's next try, while the connection is down, stores
//     nothing and waits again rather than end; once there is room and the connection is back, it
//     is stored, with the owner running.
//   - Where Close ends the connection, pass 2's next try arms no other wait: no try on that
//     connection can store it, and its copy is stored already, so the owner stops as at a write
//     whose outcome is unknown (store.ErrUnanswered), and the writer counts no discard.
func TestAPassWaitingToBeStoredWaitsAcrossAReconnectAndStopsItsOwnerOnAClosedConnection(t *testing.T) {
	for _, row := range []struct {
		name   string
		closed bool
	}{
		{"the connection reconnects", false},
		{"Close ends the connection", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := startWorldOf(t, fanouttest.Options{NotificationsMaxBytes: roomLimit})
			cipher := startCipher(t, "P01")
			cipher.dispatch.answer("P01", "acme/pub")
			fake := clocktest.New(time.Now())
			cfg := config(0, holderA)
			cfg.Clock = fake
			conn, proxy := w.rig.ConnectFanout(t, 0, append(reconnecting(), natsgo.ReconnectBufSize(-1))...)
			owner, err := store.Acquire(testnats.Context(t), conn, cfg)
			if err != nil {
				t.Fatalf("acquire partition 0 as %s: %v", holderA, err)
			}
			registry := metrics.New()
			discarded := registry.NewCounter(passesDiscarded, "partition 0's passes discarded before their copy")
			a := authorityWriter(t, owner, cipher, store.AuthorityConfig{Discarded: discarded}, "P01")
			pass(t, a)
			reconnects := conn.Stats().Reconnects
			w.fillNotificationsLeaving(t, 32<<10)
			// A pass record's body holds "projects"; a validation record's, empty, does not.
			withheld := proxy.Withhold(native.AuthorityPassSubject, `"projects"`)
			ran := make(chan error, 1)
			go func() { ran <- passUndeadlined(a) }()
			requireHeldBefore(t, "pass 2's ENVOY_NOTIFICATIONS write to leave the writer", withheld.Held(), ran)
			w.fillNotifications(t)
			withheld.Release()
			wait := fake.AwaitArmed(t, "pass 2's wait for room in "+bus.Stream, 1)[0]
			// nextTry lets pass 2's wait end and answers the wait its next try arms, or, where the
			// pass ends instead, true and its error.
			nextTry := func() (time.Time, bool, error) {
				fake.Set(wait)
				var ended error
				armed := testwait.Until(t, "pass 2 to end, or to wait to store again", func() ([]time.Time, bool) {
					select {
					case ended = <-ran:
						return nil, true
					default:
					}
					armed := fake.Armed()
					return armed, len(armed) > 0
				})
				if len(armed) == 0 {
					return time.Time{}, true, ended
				}
				return armed[0], false, nil
			}
			if row.closed {
				conn.Close()
				again, done, ended := nextTry()
				if !done {
					t.Fatalf("pass 2 armed a wait at %v to store again on a connection Close ended", again)
				}
				requireStop(t, "pass 2 on a connection Close ended", ended, store.ErrUnanswered)
				if n := discardedCount(t, registry); n != 0 {
					t.Fatalf("the writer counted %d discards for a pass whose copy was stored, want none", n)
				}
				return
			}
			proxy.Cut()
			testwait.Until(t, "the storage connection to drop", func() (natsgo.Status, bool) {
				status := conn.Status()
				return status, status != natsgo.CONNECTED
			})
			again, done, ended := nextTry()
			if done {
				t.Fatalf("pass 2 = %v at its try while the connection reconnects, want it to wait and store again once the connection is back", ended)
			}
			wait = again
			w.makeRoom(t)
			proxy.Restore()
			testwait.Until(t, "the storage connection to come back", func() (uint64, bool) {
				return conn.Stats().Reconnects, conn.Stats().Reconnects > reconnects && conn.IsConnected()
			})
			fake.Set(wait)
			if err := testwait.Receive(t, "pass 2 to end", ran); err != nil || owner.Err() != nil {
				t.Fatalf("pass 2 = %v, owner's stop %v; want it stored across the reconnect, with the owner running", err, owner.Err())
			}
			lead := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{})
			if lead.Ahead != 0 || len(lead.Notifications.Passes()) != 2 {
				t.Fatalf("after pass 2 %s leads by %d and %s holds %d passes; want both passes stored in both streams", topology.ControlStream, lead.Ahead, bus.Stream, len(lead.Notifications.Passes()))
			}
		})
	}
}
