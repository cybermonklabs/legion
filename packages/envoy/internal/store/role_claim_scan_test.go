package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A run of the role claim scan that spans a reconnect is not shown to have read the whole bucket,
// complete or not: after the reconnect either the idle bound (kvwatch.ScanIdleTimeout) fires first,
// or nats.go makes the ordered consumer again at the next stream sequence on whatever server the
// connection now reaches, where that sequence need not name the same entry. So such a run is made
// again (scanRoleClaims). The first case is a new server: the forwarder in front of the client
// points at server A and then at server B, whose buckets differ in three claims, and the claims
// Open keeps must be B's alone, never one only A holds that the first run read before the switch,
// though the run that spanned the switch ends complete on what it read. The second is a reconnect
// to the same server, the third a reconnect that has to wait for the server's port. The fourth is
// a reconnect whose handshake the server does not answer for a while: nats.go holds the
// connection's lock through that handshake, so every read of the connection's status or count waits
// for it, and the scan must notice the reconnect all the same, by the connection's own notice.
//
// The scan's timers run on a clocktest fake that each case moves (roleScanSeams.clock, scanCase):
// its deadline, its polls of the connection and each run's idle bound. A case moves the fake past
// one only once the scan has armed it, at the point of the case where that timer comes due. What
// the bucket's watch hands each run is a gate the case keeps (scanGate): the first run is held at an
// entry, the case acts on the connection, and then ends the run on its idle bound, as a run that
// spans a reconnect can end, or complete. nats.go makes each reconnect at once
// (forceReconnect) rather than after its reconnect wait, which no verdict reads.
func TestARoleClaimScanThatSpansAReconnectRunsAgain(t *testing.T) {
	t.Parallel()
	const heldAt = roleScanEntries / 2

	t.Run("the forwarder switches from server A to server B mid-scan", func(t *testing.T) {
		t.Parallel()
		a, b := twoRoleScanServers(t)
		forwarder := startScanForwarder(t, a.address)
		conn := connectForScan(t, forwarder.url())
		gate := &scanGate{held: heldAt, heldRuns: 1}
		scan := newScanCase()
		scan.open(t, conn, gate.watch)
		gate.awaitHeld(t, scan, 1)
		before := conn.Stats().Reconnects
		forwarder.switchTo(b.address)
		forceReconnect(t, conn)
		scan.awaitNoticed(t, 1)
		scan.awaitReconnected(t, conn, before)
		gate.end(1)
		scan.awaitAfter(t, 1)
		scan.pollUntilRun(t, 2)
		result := scan.pollUntilReturned(t)
		if result.err != nil {
			t.Fatalf("Open over a switch from A to B mid-scan failed after %d runs: %v", scan.probe.count(), result.err)
		}
		if runs := scan.probe.count(); runs < 2 {
			t.Fatalf("Open returned after %d run of the scan, which spanned the switch; want two or more", runs)
		}
		if revision, held := result.registry.restoredRoleRevisions["a-only"]; held {
			t.Fatalf("Open restored the claim only A holds at revision %d: a run that spanned the switch, or its result, reached the start", revision)
		}
		requireRevisions(t, result.registry.restoredRoleRevisions, b.revisions, "B's")
	})

	t.Run("a forced reconnect to the same server mid-scan", func(t *testing.T) {
		t.Parallel()
		server := startRoleScanServer(t, roleBucket(roleScanEntries))
		conn := connectForScan(t, server.uri)
		gate := &scanGate{held: heldAt, heldRuns: 1}
		scan := newScanCase()
		scan.open(t, conn, gate.watch)
		gate.awaitHeld(t, scan, 1)
		before := conn.Stats().Reconnects
		forceReconnect(t, conn)
		scan.awaitNoticed(t, 1)
		scan.awaitReconnected(t, conn, before)
		scan.stallRun(t, gate, 1)
		scan.pollUntilRun(t, 2)
		result := scan.pollUntilReturned(t)
		if result.err != nil {
			t.Fatalf("Open over a forced reconnect mid-scan failed after %d runs: %v", scan.probe.count(), result.err)
		}
		if runs := scan.probe.count(); runs != 2 {
			t.Fatalf("Open returned after %d runs of the scan; want 2: the one that spanned the reconnect and the one after it", runs)
		}
		requireRevisions(t, result.registry.restoredRoleRevisions, server.revisions, "the bucket's")
	})

	t.Run("the forwarder's port is closed for 15 s mid-scan", func(t *testing.T) {
		t.Parallel()
		server := startRoleScanServer(t, roleBucket(roleScanEntries))
		forwarder := startScanForwarder(t, server.address)
		conn := connectForScan(t, forwarder.url())
		gate := &scanGate{held: heldAt, heldRuns: 1}
		scan := newScanCase()
		scan.open(t, conn, gate.watch)
		gate.awaitHeld(t, scan, 1)
		const closedFor = 15 * time.Second
		before := conn.Stats().Reconnects
		forwarder.closePort()
		droppedAt := scan.clock.Now()
		scan.awaitNoticed(t, 1)
		scan.stallRun(t, gate, 1)
		scan.takeReading(t, "readConn's poll after the reading begun after the run's end, armed once the scan took that reading")
		scan.takeReading(t, "readConn's poll after a reading of the wait for the connection, armed once the scan took that reading")
		if runs := scan.probe.count(); runs != 1 {
			t.Fatalf("the scan made %d runs while the forwarder's port was closed; want 1: it runs again only once the connection is back", runs)
		}
		scan.clock.Set(droppedAt.Add(closedFor))
		if err := forwarder.openPort(); err != nil {
			t.Fatalf("the forwarder could not listen again: %v", err)
		}
		forceReconnect(t, conn)
		scan.awaitReconnected(t, conn, before)
		scan.pollUntilRun(t, 2)
		result := scan.pollUntilReturned(t)
		if result.err != nil {
			t.Fatalf("Open over a connection that was down for %s mid-scan failed after %d runs: %v", closedFor, scan.probe.count(), result.err)
		}
		if runs := scan.probe.count(); runs != 2 {
			t.Fatalf("Open returned after %d runs of the scan; want 2: the one that ended while disconnected and the one once connected", runs)
		}
		requireRevisions(t, result.registry.restoredRoleRevisions, server.revisions, "the bucket's")
	})

	t.Run("a reconnect whose handshake stalls mid-scan", func(t *testing.T) {
		t.Parallel()
		server := startRoleScanServer(t, roleBucket(roleScanEntries))
		hold := testnats.StartHandshakeHold(t, server.uri)
		conn := connectForScan(t, hold.URL())
		t.Cleanup(hold.Release)
		gate := &scanGate{held: heldAt, heldRuns: 1}
		scan := newScanCase()
		scan.open(t, conn, gate.watch)
		gate.awaitHeld(t, scan, 1)
		before, attempts := conn.Stats().Reconnects, hold.Attempts()
		hold.Hold()
		forceReconnect(t, conn)
		hold.AwaitAttempt(t, conn, attempts)
		scan.awaitNoticed(t, 1)
		testnats.RequireLockHeld(t, conn)
		hold.Release()
		scan.awaitReconnected(t, conn, before)
		scan.stallRun(t, gate, 1)
		scan.pollUntilRun(t, 2)
		result := scan.pollUntilReturned(t)
		if result.err != nil {
			t.Fatalf("Open over a reconnect whose handshake stalled mid-scan failed after %d runs: %v", scan.probe.count(), result.err)
		}
		if runs := scan.probe.count(); runs != 2 {
			t.Fatalf("Open returned after %d runs of the scan; want 2: the one the reconnect spanned and the one after it", runs)
		}
		requireRevisions(t, result.registry.restoredRoleRevisions, server.revisions, "the bucket's")
	})
}

// A run that meets a reconnect is made again, and the scan that never ends cleanly must still end
// the start: at most four runs (roleClaimScanRuns), and a deadline 70 s after the first run started
// (roleClaimScanDeadline) for the reconnect path alone. Each case holds one bound and the line it
// must not cross. Runs that each span a reconnect stop at four; a reconnect in a slow run, or a wait
// for a connection that does not come back, ends at the deadline; a reconnect after the deadline
// ends the run in progress at once. A run that meets no reconnect keeps main's bounds and no other:
// one that stalls fails on the idle bound after one run, and one that is merely slow, past the
// deadline, completes. A closed connection fails the start, and is not taken for a reconnect. The
// eighth case holds the deadline while a reconnect's handshake holds nats.go's connection lock,
// which the teardown of the run's watch needs: the start must fail at the deadline, not when the
// handshake lets the lock go. The ninth holds the reading that decides what follows a run to one
// begun after the run ended.
//
// The scan's timers run on a clocktest fake that each case moves, as in
// TestARoleClaimScanThatSpansAReconnectRunsAgain, so each bound is read on the scan's clock: the
// case moves the fake to the deadline, or past a run's idle bound, only once the scan has armed it,
// and waits at each step before it, failing at once should Open return early (scanCase.until).
func TestARoleClaimScanThatNeverCompletesFailsTheStart(t *testing.T) {
	t.Parallel()
	const paced = 8 * time.Second

	t.Run("every run spans a switch between two servers", func(t *testing.T) {
		t.Parallel()
		a := startRoleScanServer(t, claimsOnly(2))
		b := startRoleScanServer(t, claimsOnly(2))
		forwarder := startScanForwarder(t, a.address)
		conn := connectForScan(t, forwarder.url())
		gate := &scanGate{held: 1, heldRuns: roleClaimScanRuns}
		scan := newScanCase()
		scan.open(t, conn, gate.watch)
		servers := []string{a.address, b.address}
		for run := 1; run <= roleClaimScanRuns; run++ {
			gate.awaitHeld(t, scan, run)
			before := conn.Stats().Reconnects
			forwarder.switchTo(servers[run%2])
			forceReconnect(t, conn)
			scan.awaitNoticed(t, run)
			scan.awaitReconnected(t, conn, before)
			scan.stallRun(t, gate, run)
			if run < roleClaimScanRuns {
				scan.pollUntilRun(t, run+1)
			}
		}
		result := scan.pollUntilReturned(t)
		requireScanFailure(t, result.err)
		if runs := scan.probe.count(); runs != roleClaimScanRuns {
			t.Fatalf("Open failed after %d runs of the scan, each spanning a switch; want exactly %d: %v", runs, roleClaimScanRuns, result.err)
		}
	})

	t.Run("a reconnect in a run that no idle bound ends", func(t *testing.T) {
		t.Parallel()
		server := startRoleScanServer(t, claimsOnly(20))
		conn := connectForScan(t, server.uri)
		gate := &scanGate{stepped: true}
		scan := newScanCase()
		scan.open(t, conn, gate.watch)
		deadline := scan.deadline(t)
		gate.awaitRead(t, scan, 1)
		scan.awaitIdleArmed(t)
		scan.clock.Advance(2 * time.Second)
		before := conn.Stats().Reconnects
		forceReconnect(t, conn)
		scan.awaitNoticed(t, 1)
		scan.awaitReconnected(t, conn, before)
		scan.clock.Advance(paced - 2*time.Second)
		gate.step(1)
		scan.paceTo(t, gate, paced, deadline)
		result := scan.result(t)
		requireDeadline(t, result, scan.probe)
		if runs := scan.probe.count(); runs >= roleClaimScanRuns {
			t.Fatalf("Open failed after %d runs; the deadline should have ended the scan in fewer than %d", runs, roleClaimScanRuns)
		}
	})

	t.Run("a scan that stalls with no reconnect", func(t *testing.T) {
		t.Parallel()
		server := startRoleScanServer(t, claimsOnly(3000))
		conn := connectForScan(t, server.uri)
		stalled := func(kv bus.KeyValue) bus.KeyValue {
			return bus.NewKeyValue(kv.Legacy(), earlyEndKV{KeyValue: kv.WatchHandle(), after: 2000}, kv.Streams())
		}
		scan := newScanCase()
		scan.open(t, conn, stalled)
		scan.until(t, "the first run to be handed the 2,000 claims its watch delivers before it stalls", func() (string, bool) {
			claims := scan.probe.claimsHanded()
			return fmt.Sprintf("%d claims handed", claims), claims >= 2000
		})
		idle := scan.probe.lastClaimAt().Add(kvwatch.ScanIdleTimeout)
		scan.awaitArmedAt(t, "the stalled run's idle bound", idle)
		scan.clock.Set(idle)
		result := scan.pollUntilReturned(t)
		if !errors.Is(result.err, kvwatch.ErrScanTimedOut) {
			t.Fatalf("Open over a scan that stalled after 2,000 entries returned %v; want the scan's %v, as on main", result.err, kvwatch.ErrScanTimedOut)
		}
		requireScanFailure(t, result.err)
		if runs := scan.probe.count(); runs != 1 {
			t.Fatalf("Open made %d runs of a scan that met no reconnect; want 1", runs)
		}
		idled := result.at.Sub(scan.probe.lastClaimAt())
		if idled < kvwatch.ScanIdleTimeout-500*time.Millisecond || idled > kvwatch.ScanIdleTimeout+5*time.Second {
			t.Fatalf("Open failed %s after the scan's last entry on the scan's clock; want about the idle bound, %s", idled, kvwatch.ScanIdleTimeout)
		}
	})

	t.Run("a long healthy scan past the deadline", func(t *testing.T) {
		t.Parallel()
		server := startRoleScanServer(t, claimsOnly(11))
		conn := connectForScan(t, server.uri)
		gate := &scanGate{stepped: true}
		scan := newScanCase()
		scan.open(t, conn, gate.watch)
		scan.deadline(t)
		gate.awaitRead(t, scan, 1)
		for range len(server.revisions) {
			scan.awaitIdleArmed(t)
			scan.clock.Advance(paced)
			gate.step(1)
		}
		result := scan.pollUntilReturned(t)
		if result.err != nil {
			t.Fatalf("Open over a slow scan that met no reconnect failed after %d runs: %v", scan.probe.count(), result.err)
		}
		if runs := scan.probe.count(); runs != 1 {
			t.Fatalf("Open made %d runs of a scan that met no reconnect; want 1", runs)
		}
		if lasted := result.at.Sub(scan.probe.pace.started()); lasted <= roleClaimScanDeadline {
			t.Fatalf("the scan lasted %s on its clock, not past the deadline (%s): this case tests nothing", lasted, roleClaimScanDeadline)
		}
		requireRevisions(t, result.registry.restoredRoleRevisions, server.revisions, "the bucket's")
	})

	t.Run("a closed connection", func(t *testing.T) {
		t.Parallel()
		server := startRoleScanServer(t, claimsOnly(3000))
		client := scanClient(t, server.uri)
		conn := client.Connection()
		scan := newScanCase()
		closed := make(chan struct{}, 1)
		scan.probe.handed = func(run, claims int) {
			if run == 1 && claims == 2000 {
				closed <- struct{}{}
				client.Close()
			}
		}
		scan.open(t, conn, nil)
		result := scan.result(t)
		select {
		case <-closed:
		default:
			t.Fatalf("the test never closed the connection: the first run did not deliver 2,000 claims (Open: %v)", result.err)
		}
		if runs := scan.probe.count(); runs != 1 {
			t.Fatalf("Open made %d runs on a connection closed during the first; a closed connection is no reconnect, want 1: %v", runs, result.err)
		}
		requireScanFailure(t, result.err)
		if !errors.Is(result.err, natsgo.ErrConnectionClosed) || !strings.Contains(result.err.Error(), "closed NATS connection") {
			t.Fatalf("Open's error does not name the closed connection: %v", result.err)
		}
	})

	t.Run("a wait for the connection past the deadline", func(t *testing.T) {
		t.Parallel()
		server := startRoleScanServer(t, claimsOnly(2))
		forwarder := startScanForwarder(t, server.address)
		conn := connectForScan(t, forwarder.url())
		gate := &scanGate{held: 1, heldRuns: 1}
		scan := newScanCase()
		scan.open(t, conn, gate.watch)
		deadline := scan.deadline(t)
		gate.awaitHeld(t, scan, 1)
		forwarder.closePort()
		scan.awaitNoticed(t, 1)
		scan.stallRun(t, gate, 1)
		scan.takeReading(t, "readConn's poll after the reading begun after the run's end, armed once the scan took that reading")
		scan.takeReading(t, "readConn's poll after a reading of the wait for the connection, armed once the scan took that reading")
		scan.clock.Set(deadline)
		result := scan.result(t)
		requireDeadline(t, result, scan.probe)
		if runs := scan.probe.count(); runs != 1 {
			t.Fatalf("Open made %d runs while the connection never came back; want 1", runs)
		}
	})

	t.Run("a reconnect after the deadline", func(t *testing.T) {
		t.Parallel()
		server := startRoleScanServer(t, claimsOnly(11))
		conn := connectForScan(t, server.uri)
		gate := &scanGate{stepped: true}
		scan := newScanCase()
		scan.open(t, conn, gate.watch)
		scan.deadline(t)
		gate.awaitRead(t, scan, 1)
		const forceAt = 80 * time.Second
		force := scan.probe.pace.started().Add(forceAt)
		scan.paceTo(t, gate, paced, force)
		forceReconnect(t, conn)
		result := scan.result(t)
		requireScanFailure(t, result.err)
		if !errors.Is(result.err, errRoleClaimScanLateReconnect) || !strings.Contains(result.err.Error(), "reconnected") {
			t.Fatalf("Open's error does not name the reconnect after the deadline: %v", result.err)
		}
		if took := result.at.Sub(force); took != 0 {
			t.Fatalf("Open failed %s after the reconnect past the deadline on the scan's clock; want with no move of it", took)
		}
		if runs := scan.probe.count(); runs != 1 {
			t.Fatalf("Open made %d runs; want 1", runs)
		}
	})

	t.Run("a deadline while a reconnect's handshake holds the connection", func(t *testing.T) {
		t.Parallel()
		server := startRoleScanServer(t, claimsOnly(20))
		hold := testnats.StartHandshakeHold(t, server.uri)
		conn := connectForScan(t, hold.URL())
		t.Cleanup(hold.Release)
		gate := &scanGate{stepped: true}
		scan := newScanCase()
		scan.open(t, conn, gate.watch)
		deadline := scan.deadline(t)
		gate.awaitRead(t, scan, 1)
		const holdAt = roleClaimScanDeadline - 8*time.Second
		holdFrom := scan.probe.pace.started().Add(holdAt)
		scan.paceTo(t, gate, paced, holdFrom)
		attempts := hold.Attempts()
		hold.Hold()
		forceReconnect(t, conn)
		hold.AwaitAttempt(t, conn, attempts)
		scan.awaitNoticed(t, 1)
		gate.step(1)
		scan.awaitIdleArmed(t)
		scan.clock.Set(deadline)
		result := scan.result(t)
		requireDeadline(t, result, scan.probe)
		testnats.RequireLockHeld(t, conn)
		hold.Release()
		if runs := scan.probe.count(); runs != 1 {
			t.Fatalf("Open made %d runs; want 1", runs)
		}
	})

	t.Run("a reading begun before the run ended decides nothing after it", func(t *testing.T) {
		t.Parallel()
		server := startRoleScanServer(t, claimsOnly(20))
		hold := testnats.StartHandshakeHold(t, server.uri)
		client := scanClient(t, hold.URL())
		conn := client.Connection()
		t.Cleanup(hold.Release)
		gate := &scanGate{held: 10, heldRuns: 1}
		scan := newScanCase()
		var reads atomic.Int64
		scan.seamClock = clocktest.WithNow(scan.clock, func() time.Time {
			at := scan.clock.Now()
			reads.Add(1)
			return at
		})
		scan.open(t, conn, gate.watch)
		gate.awaitHeld(t, scan, 1)
		attempts := hold.Attempts()
		hold.Hold()
		forceReconnect(t, conn)
		hold.AwaitAttempt(t, conn, attempts)
		scan.awaitNoticed(t, 1)
		poll := scan.clock.Now().Add(roleClaimScanPoll)
		scan.awaitArmedAt(t, "readConn's next poll of the connection", poll)
		read := reads.Load()
		scan.clock.Set(poll)
		scan.until(t, "readConn to read the time its reading begins at", func() (string, bool) {
			n := reads.Load()
			return fmt.Sprintf("%d reads of the scan's clock, %d before the poll", n, read), n > read
		})
		scan.clock.Advance(time.Second)
		gate.close(1)
		scan.awaitAfter(t, 1)
		hold.Release()
		scan.awaitArmedAt(t, "readConn's poll after the reading begun before the run's end, armed once the scan took that reading", scan.clock.Now().Add(roleClaimScanPoll))
		bustest.Close(t, client)
		result := scan.result(t)
		if runs := scan.probe.count(); runs != 1 {
			t.Fatalf("Open made %d runs: the scan took the reading begun before run 1 ended, which the held handshake delivered after it, for the one that decides what follows the run (%v)", runs, result.err)
		}
		requireScanFailure(t, result.err)
		if !errors.Is(result.err, natsgo.ErrConnectionClosed) || !strings.Contains(result.err.Error(), "run 1 ended on a closed NATS connection") {
			t.Fatalf("Open's error does not name run 1's end on the closed connection: %v", result.err)
		}
	})
}

// A run whose watch cannot be made fails the start as a run that ended incomplete does, and its
// error names the role claim scan as every other failure of the scan does: on its own, the error
// of the watch's construction (a consumer create the server refused, say), which
// kvwatch.ScanExistingKeysOn returns as nats.go gave it, names nothing a reader of the listener's
// exit can trace to the scan.
func TestARoleClaimScanWhoseWatchCannotBeMadeNamesTheScan(t *testing.T) {
	t.Parallel()
	server := startRoleScanServer(t, claimsOnly(1))
	conn := connectForScan(t, server.uri)
	refused := errors.New("the consumer create was refused")
	unmade := func(kv bus.KeyValue) bus.KeyValue {
		return bus.NewKeyValue(kv.Legacy(), unmadeWatchKV{KeyValue: kv.WatchHandle(), err: refused}, kv.Streams())
	}
	scan := newScanCase()
	scan.open(t, conn, unmade)
	result := scan.pollUntilReturned(t)
	if !errors.Is(result.err, refused) {
		t.Fatalf("Open over a watch that could not be made returned %v; want the watch's own error, %v", result.err, refused)
	}
	requireScanFailure(t, result.err)
	if runs := scan.probe.count(); runs != 1 {
		t.Fatalf("Open made %d runs of a scan whose watch could not be made, with no reconnect; want 1", runs)
	}
}

type unmadeWatchKV struct {
	jetstream.KeyValue

	err error
}

func (k unmadeWatchKV) Watch(context.Context, string, ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	return nil, k.err
}

func withRoleScanSeams(seams roleScanSeams) OpenOption {
	return func(o *openOpts) { o.roleScan = seams }
}

const roleScanEntries = 1000

type roleEntry struct {
	key    string
	marker bool
}

func roleBucket(n int) []roleEntry {
	entries := make([]roleEntry, n)
	for i := range entries {
		entries[i] = roleEntry{key: fmt.Sprintf("role-%05d", i+1), marker: i%2 == 1}
	}
	return entries
}

func claimsOnly(n int) []roleEntry {
	entries := make([]roleEntry, n)
	for i := range entries {
		entries[i] = roleEntry{key: fmt.Sprintf("role-%05d", i+1)}
	}
	return entries
}

type roleScanServer struct {
	uri       string
	address   string
	revisions map[string]uint64
}

func startRoleScanServer(t *testing.T, entries []roleEntry) roleScanServer {
	t.Helper()
	_, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	defer conn.Close()
	js, err := conn.JetStream(natsgo.PublishAsyncMaxPending(1024), testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	for _, bucket := range []string{bus.InterestBucket, bus.RoleClaimBucket} {
		if _, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bucket, Storage: natsgo.FileStorage}); err != nil {
			t.Fatalf("create the %s bucket: %v", bucket, err)
		}
	}
	stallWait := natsgo.StallWait(untilGiveUp(t))
	futures := make([]natsgo.PubAckFuture, len(entries))
	for i, entry := range entries {
		msg := natsgo.NewMsg("$KV." + bus.RoleClaimBucket + "." + entry.key)
		if entry.marker {
			msg.Header.Set("KV-Operation", "DEL")
		} else {
			msg.Data = []byte(`{"holder_session_id":"ses_` + entry.key + `"}`)
		}
		if futures[i], err = js.PublishMsgAsync(msg, stallWait); err != nil {
			t.Fatalf("write entry %d of the role claim bucket: %v", i+1, err)
		}
	}
	testwait.Receive(t, "the server to answer every write to the role claim bucket", js.PublishAsyncComplete())
	revisions := map[string]uint64{}
	for i, future := range futures {
		select {
		case ack := <-future.Ok():
			if entries[i].marker {
				delete(revisions, entries[i].key)
			} else {
				revisions[entries[i].key] = ack.Sequence
			}
		case err := <-future.Err():
			t.Fatalf("write entry %d of the role claim bucket: %v", i+1, err)
		default:
			t.Fatalf("write entry %d of the role claim bucket has no answer, though nats.go reported every write answered", i+1)
		}
	}
	server, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("read the server's URL: %v", err)
	}
	return roleScanServer{uri: uri, address: server.Host, revisions: revisions}
}

func twoRoleScanServers(t *testing.T) (a, b roleScanServer) {
	t.Helper()
	entries := roleBucket(roleScanEntries)
	onA, onB := slices.Clone(entries), slices.Clone(entries)
	onA[roleScanEntries/4] = roleEntry{key: "a-only"}
	onB[roleScanEntries/4] = roleEntry{key: "b-only"}
	onB = append(onB, entries[0])
	a, b = startRoleScanServer(t, onA), startRoleScanServer(t, onB)
	if _, held := a.revisions["a-only"]; !held {
		t.Fatalf("A's bucket holds no a-only claim")
	}
	if a.revisions[entries[0].key] == b.revisions[entries[0].key] {
		t.Fatalf("%s is at revision %d on both servers; B's write of it again did not land", entries[0].key, a.revisions[entries[0].key])
	}
	return a, b
}

func connectForScan(t *testing.T, uri string) *natsgo.Conn {
	t.Helper()
	return scanClient(t, uri).Connection()
}

func scanClient(t *testing.T, uri string) *bus.Client {
	t.Helper()
	client := bustest.HeldClient(t, uri)
	testnats.OwnConnectTimeout(t, client.Connection())
	return client
}

func untilGiveUp(t testing.TB) time.Duration {
	if end, bounded := testwait.GiveUpAt(t); bounded {
		return max(time.Until(end), time.Millisecond)
	}
	return time.Duration(math.MaxInt64)
}

func forceReconnect(t *testing.T, conn *natsgo.Conn) {
	t.Helper()
	if err := conn.ForceReconnect(); err != nil {
		t.Fatalf("force a reconnect: %v", err)
	}
}

type scanCase struct {
	clock     *clocktest.Fake
	seamClock clock.Clock
	probe     *scanProbe
	done      chan struct{}
	outcome   openResult
}

func newScanCase() *scanCase {
	fake := clocktest.New(registryClockStart)
	return &scanCase{clock: fake, seamClock: fake, probe: &scanProbe{clock: fake}, done: make(chan struct{})}
}

func (c *scanCase) open(t *testing.T, conn *natsgo.Conn, watch func(bus.KeyValue) bus.KeyValue) {
	t.Helper()
	seams := c.probe.seams(c.seamClock, watch)
	ctx := testwait.Context(t)
	wait := untilGiveUp(t)
	go func() {
		registry, err := Open(ctx, conn, WithReplicas(1), WithRequestWait(wait), withRoleScanSeams(seams))
		c.outcome = openResult{registry: registry, err: err, at: c.clock.Now()}
		close(c.done)
	}()
	t.Cleanup(func() {
		select {
		case <-c.done:
			if c.outcome.registry != nil {
				c.outcome.registry.StopWatch()
			}
		default:
			go func() {
				<-c.done
				if c.outcome.registry != nil {
					c.outcome.registry.StopWatch()
				}
			}()
		}
	})
}

func (c *scanCase) returned() (openResult, bool) {
	select {
	case <-c.done:
		return c.outcome, true
	default:
		return openResult{}, false
	}
}

func (c *scanCase) result(t *testing.T) openResult {
	t.Helper()
	testwait.Receive(t, "Open to return", c.done)
	return c.outcome
}

func (c *scanCase) until(t *testing.T, what string, read func() (string, bool)) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		if result, returned := c.returned(); returned {
			t.Fatalf("Open returned after %d runs of the scan, before %s: %v", c.probe.count(), what, result.err)
		}
		return read()
	})
}

func (c *scanCase) awaitArmedAt(t *testing.T, what string, at time.Time) {
	t.Helper()
	c.until(t, what+" armed for "+at.Format(time.RFC3339Nano), func() (string, bool) {
		armed := c.clock.Armed()
		return fmt.Sprintf("armed %v, the clock at %v", armed, c.clock.Now()), slices.ContainsFunc(armed, at.Equal)
	})
}

func (c *scanCase) awaitRun(t *testing.T, n int) {
	t.Helper()
	c.until(t, fmt.Sprintf("the scan to begin run %d", n), func() (string, bool) {
		runs := c.probe.count()
		return fmt.Sprintf("%d runs begun", runs), runs >= n
	})
}

func (c *scanCase) deadline(t *testing.T) time.Time {
	t.Helper()
	c.awaitRun(t, 1)
	deadline := c.probe.pace.started().Add(roleClaimScanDeadline)
	c.awaitArmedAt(t, "the first run's deadline", deadline)
	return deadline
}

func (c *scanCase) awaitIdleArmed(t *testing.T) time.Time {
	t.Helper()
	idle := c.clock.Now().Add(kvwatch.ScanIdleTimeout)
	c.awaitArmedAt(t, "the idle bound of the run in progress", idle)
	return idle
}

func (c *scanCase) endRunOnIdle(t *testing.T) {
	t.Helper()
	idle := c.awaitIdleArmed(t)
	short := idle.Add(-time.Millisecond)
	c.clock.Set(short)
	c.awaitArmedAt(t, "readConn's poll after the reading the move short of the idle bound brought, armed once the run took that reading", short.Add(roleClaimScanPoll))
	c.clock.Set(idle)
}

func (c *scanCase) stallRun(t *testing.T, gate *scanGate, run int) {
	t.Helper()
	gate.stall(run)
	c.endRunOnIdle(t)
	c.awaitAfter(t, run)
}

func (c *scanCase) paceTo(t *testing.T, gate *scanGate, paced time.Duration, at time.Time) {
	t.Helper()
	for c.clock.Now().Add(paced).Before(at) {
		c.awaitIdleArmed(t)
		c.clock.Advance(paced)
		gate.step(1)
	}
	c.awaitIdleArmed(t)
	c.clock.Set(at)
}

func (c *scanCase) awaitNoticed(t *testing.T, run int) {
	t.Helper()
	c.until(t, fmt.Sprintf("the scan to notice, while run %d was in progress, that the connection left its server", run), func() (string, bool) {
		_, seen := c.probe.noticedAt(run)
		return fmt.Sprintf("noticed %t", seen), seen
	})
}

func (c *scanCase) awaitReconnected(t *testing.T, conn *natsgo.Conn, before uint64) {
	t.Helper()
	c.until(t, fmt.Sprintf("nats.go to reconnect the connection, after %d reconnects", before), func() (string, bool) {
		status, reconnects := conn.Status(), conn.Stats().Reconnects
		return fmt.Sprintf("%s after %d reconnects", status, reconnects), status == natsgo.CONNECTED && reconnects > before
	})
}

func (c *scanCase) awaitAfter(t *testing.T, run int) {
	t.Helper()
	deadline := c.probe.pace.started().Add(roleClaimScanDeadline)
	c.until(t, fmt.Sprintf("run %d to end, and the scan to wait, held to its deadline, for a reading of the connection begun after it", run), func() (string, bool) {
		armed := c.clock.Armed()
		at := len(slices.DeleteFunc(slices.Clone(armed), func(due time.Time) bool { return !due.Equal(deadline) }))
		return fmt.Sprintf("%d timers armed at the deadline, of %v", at, armed), at >= 2
	})
}

func (c *scanCase) awaitPoll(t *testing.T) time.Time {
	t.Helper()
	deadline := c.probe.pace.started().Add(roleClaimScanDeadline)
	var poll time.Time
	c.until(t, "readConn's next poll of the connection", func() (string, bool) {
		armed, _ := c.clock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			if due, found := scanPollDue(now, armed, deadline, time.Time{}); found {
				poll = due
			}
			return now, false
		})
		return fmt.Sprintf("armed %v", armed), !poll.IsZero()
	})
	return poll
}

func (c *scanCase) takeReading(t *testing.T, what string) {
	t.Helper()
	poll := c.awaitPoll(t)
	c.clock.Set(poll)
	c.awaitArmedAt(t, what, poll.Add(roleClaimScanPoll))
}

func (c *scanCase) pollUntilRun(t *testing.T, n int) {
	t.Helper()
	c.until(t, fmt.Sprintf("the scan to begin run %d, the clock moved past each poll of the connection it waits for", n), func() (string, bool) {
		if runs := c.probe.count(); runs >= n {
			return fmt.Sprintf("%d runs begun", runs), true
		}
		armed, moved := c.clock.SetWhen(c.probe.pace.anyPoll)
		return c.probe.pace.reading(armed, moved), false
	})
}

func (c *scanCase) pollUntilReturned(t *testing.T) openResult {
	t.Helper()
	testwait.Until(t, "Open to return, the clock moved past each poll of the connection the scan waits for", func() (string, bool) {
		if _, returned := c.returned(); returned {
			return "Open returned", true
		}
		armed, moved := c.clock.SetWhen(c.probe.pace.anyPoll)
		return c.probe.pace.reading(armed, moved), false
	})
	return c.outcome
}

type scanProbe struct {
	clock  *clocktest.Fake
	handed func(run, claims int)
	pace   scanPace

	mu        sync.Mutex
	lastClaim time.Time
	claims    int
	noticed   map[int]time.Time
}

func (p *scanProbe) seams(c clock.Clock, watch func(bus.KeyValue) bus.KeyValue) roleScanSeams {
	return roleScanSeams{
		clock: c,
		watch: func(kv bus.KeyValue) bus.KeyValue {
			if watch != nil {
				kv = watch(kv)
			}
			return p.pace.counted(kv)
		},
		run: p.pace.began,
		handed: func(run, claims int) {
			at := p.clock.Now()
			p.mu.Lock()
			p.lastClaim, p.claims = at, claims
			p.mu.Unlock()
			if p.handed != nil {
				p.handed(run, claims)
			}
		},
		noticed: func(run int) {
			at := p.clock.Now()
			p.mu.Lock()
			defer p.mu.Unlock()
			if p.noticed == nil {
				p.noticed = map[int]time.Time{}
			}
			if _, seen := p.noticed[run]; !seen {
				p.noticed[run] = at
			}
		},
	}
}

func (p *scanProbe) noticedAt(run int) (time.Time, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	at, seen := p.noticed[run]
	return at, seen
}

func (p *scanProbe) count() int { return p.pace.count() }

func (p *scanProbe) lastClaimAt() time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lastClaim
}

func (p *scanProbe) claimsHanded() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.claims
}

type openResult struct {
	registry *Registry
	err      error
	at       time.Time
}

func requireScanFailure(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("Open returned no error")
	}
	if !strings.Contains(err.Error(), "role claim scan") {
		t.Fatalf("Open's error does not name the role claim scan: %v", err)
	}
}

func requireDeadline(t *testing.T, result openResult, probe *scanProbe) {
	t.Helper()
	requireScanFailure(t, result.err)
	if !errors.Is(result.err, errRoleClaimScanDeadline) || !strings.Contains(result.err.Error(), "deadline") {
		t.Fatalf("Open's error does not name the scan's deadline: %v", result.err)
	}
	if took := result.at.Sub(probe.pace.started()); took != roleClaimScanDeadline {
		t.Fatalf("Open failed %s after the first run started on the scan's clock; want at the deadline, %s", took, roleClaimScanDeadline)
	}
}

func requireRevisions(t *testing.T, got, want map[string]uint64, whose string) {
	t.Helper()
	if maps.Equal(got, want) {
		return
	}
	var wrong []string
	for key, revision := range got {
		if want[key] != revision {
			wrong = append(wrong, fmt.Sprintf("%s at %d, want %d", key, revision, want[key]))
		}
	}
	for key, revision := range want {
		if _, held := got[key]; !held {
			wrong = append(wrong, fmt.Sprintf("%s missing, want %d", key, revision))
		}
	}
	slices.Sort(wrong)
	if len(wrong) > 10 {
		wrong = append(wrong[:10], fmt.Sprintf("and %d more", len(wrong)-10))
	}
	t.Fatalf("Open restored %d claims, not %s %d:\n%s", len(got), whose, len(want), strings.Join(wrong, "\n"))
}

type scanForwarder struct {
	address string
	dials   context.Context

	mu         sync.Mutex
	listener   net.Listener
	target     string
	generation int
	relayed    map[net.Conn]struct{}
	ended      bool
}

func startScanForwarder(t *testing.T, target string) *scanForwarder {
	t.Helper()
	ip := testport.LoopbackIP().To4()
	address := &syscall.SockaddrInet4{}
	copy(address.Addr[:], ip)
	reservation, port, err := testport.Reserve(address)
	if err != nil {
		t.Fatalf("reserve the forwarder's port: %v", err)
	}
	t.Cleanup(func() { _ = syscall.Close(reservation) })
	f := &scanForwarder{address: net.JoinHostPort(ip.String(), strconv.Itoa(port)), dials: testwait.Context(t), target: target, relayed: map[net.Conn]struct{}{}}
	if err := f.openPort(); err != nil {
		t.Fatalf("start the forwarder: %v", err)
	}
	t.Cleanup(f.end)
	return f
}

func (f *scanForwarder) url() string { return "nats://" + f.address }

func (f *scanForwarder) openPort() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ended || f.listener != nil {
		return nil
	}
	listener, err := net.Listen("tcp", f.address)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", f.address, err)
	}
	f.listener = listener
	go f.serve(listener)
	return nil
}

func (f *scanForwarder) closePort() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listener != nil {
		_ = f.listener.Close()
		f.listener = nil
	}
	f.dropLocked()
}

func (f *scanForwarder) switchTo(target string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.target = target
	f.dropLocked()
}

func (f *scanForwarder) end() {
	f.closePort()
	f.mu.Lock()
	f.ended = true
	f.mu.Unlock()
}

func (f *scanForwarder) dropLocked() {
	f.generation++
	for conn := range f.relayed {
		_ = conn.Close()
		delete(f.relayed, conn)
	}
}

func (f *scanForwarder) serve(listener net.Listener) {
	for {
		client, err := listener.Accept()
		if err != nil {
			return
		}
		f.mu.Lock()
		target, generation := f.target, f.generation
		f.mu.Unlock()
		go f.join(client, target, generation)
	}
}

func (f *scanForwarder) join(client net.Conn, target string, generation int) {
	server, err := (&net.Dialer{}).DialContext(f.dials, "tcp", target)
	if err != nil {
		_ = client.Close()
		return
	}
	f.mu.Lock()
	if f.generation != generation {
		f.mu.Unlock()
		_ = client.Close()
		_ = server.Close()
		return
	}
	f.relayed[client] = struct{}{}
	f.relayed[server] = struct{}{}
	f.mu.Unlock()
	go f.relay(server, client)
	go f.relay(client, server)
}

func (f *scanForwarder) relay(dst, src net.Conn) {
	_, _ = io.Copy(dst, src)
	_ = dst.Close()
	_ = src.Close()
	f.mu.Lock()
	delete(f.relayed, dst)
	delete(f.relayed, src)
	f.mu.Unlock()
}

type gatedKV struct {
	jetstream.KeyValue

	gate *scanGate
}

func (k gatedKV) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	watcher, err := k.KeyValue.Watch(ctx, keys, opts...)
	if err != nil {
		return nil, err
	}
	return k.gate.add(watcher), nil
}

type scanGate struct {
	held     int
	heldRuns int
	stepped  bool

	mu       sync.Mutex
	watchers []*gatedWatcher
}

func (g *scanGate) watch(kv bus.KeyValue) bus.KeyValue {
	return bus.NewKeyValue(kv.Legacy(), gatedKV{KeyValue: kv.WatchHandle(), gate: g}, kv.Streams())
}

func (g *scanGate) add(watcher jetstream.KeyWatcher) *gatedWatcher {
	g.mu.Lock()
	defer g.mu.Unlock()
	w := &gatedWatcher{KeyWatcher: watcher, updates: make(chan jetstream.KeyValueEntry), stop: make(chan struct{}), changed: make(chan struct{}, 1), budget: -1}
	switch {
	case g.stepped:
		w.budget = 0
	case len(g.watchers) < g.heldRuns:
		w.budget = g.held
	}
	g.watchers = append(g.watchers, w)
	go w.hand(watcher.Updates())
	return w
}

func (g *scanGate) watcher(run int) *gatedWatcher {
	g.mu.Lock()
	defer g.mu.Unlock()
	if run > len(g.watchers) {
		return nil
	}
	return g.watchers[run-1]
}

func (g *scanGate) awaitHeld(t *testing.T, scan *scanCase, run int) {
	t.Helper()
	scan.until(t, fmt.Sprintf("run %d's watch to hand on %d entries and hold the rest", run, g.held), func() (string, bool) {
		w := g.watcher(run)
		if w == nil {
			return "no watch made", false
		}
		handed, _ := w.state()
		return fmt.Sprintf("%d entries handed on", handed), handed >= g.held
	})
}

func (g *scanGate) awaitRead(t *testing.T, scan *scanCase, run int) {
	t.Helper()
	scan.until(t, fmt.Sprintf("run %d's watch to take the bucket's every existing key from the real watch", run), func() (string, bool) {
		w := g.watcher(run)
		if w == nil {
			return "no watch made", false
		}
		_, read := w.state()
		return fmt.Sprintf("read %t", read), read
	})
}

func (g *scanGate) step(run int) { g.watcher(run).change(func(w *gatedWatcher) { w.budget++ }) }

func (g *scanGate) stall(run int) { g.watcher(run).change(func(w *gatedWatcher) { w.stalled = true }) }

func (g *scanGate) end(run int) { g.watcher(run).change(func(w *gatedWatcher) { w.ending = true }) }

func (g *scanGate) close(run int) { g.watcher(run).change(func(w *gatedWatcher) { w.closing = true }) }

type gatedWatcher struct {
	jetstream.KeyWatcher

	updates  chan jetstream.KeyValueEntry
	stop     chan struct{}
	stopping sync.Once
	changed  chan struct{}

	mu                                 sync.Mutex
	queue                              []jetstream.KeyValueEntry
	read                               bool
	closed                             bool
	budget                             int
	handed                             int
	stalled, ending, closing, finished bool
}

func (w *gatedWatcher) Updates() <-chan jetstream.KeyValueEntry { return w.updates }

// Stop stops the watch. A watch the case stalled stops its real watcher on a goroutine of its own:
// nats.go's stop deletes the watch's consumer by a request (natsgo.Subscription.Unsubscribe), which
// waits out nats.go's request timeout when the connection cannot reach the server, and a stalled
// run is one whose end on its idle bound the case reads, not that teardown. Every other watch's
// stop waits for it, as a scan's does.
func (w *gatedWatcher) Stop() error {
	w.stopping.Do(func() { close(w.stop) })
	w.mu.Lock()
	aside := w.stalled
	w.mu.Unlock()
	if aside {
		go func() { _ = w.KeyWatcher.Stop() }()
		return nil
	}
	return w.KeyWatcher.Stop()
}

func (w *gatedWatcher) change(apply func(*gatedWatcher)) {
	w.mu.Lock()
	apply(w)
	w.mu.Unlock()
	select {
	case w.changed <- struct{}{}:
	default:
	}
}

func (w *gatedWatcher) state() (handed int, read bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.handed, w.read
}

func (w *gatedWatcher) hand(real <-chan jetstream.KeyValueEntry) {
	defer close(w.updates)
	defer func() {
		if real != nil {
			go bus.DrainWatcher(w.KeyWatcher)
		}
	}()
	for {
		next, queued, send, done := w.next()
		if done {
			return
		}
		var out chan<- jetstream.KeyValueEntry
		if send {
			out = w.updates
		}
		select {
		case entry, open := <-real:
			w.mu.Lock()
			if open {
				w.queue = append(w.queue, entry)
				w.read = w.read || entry == nil
			} else {
				w.closed = true
			}
			w.mu.Unlock()
			if !open {
				real = nil
			}
		case out <- next:
			w.took(next, queued)
		case <-w.changed:
		case <-w.stop:
			return
		}
	}
}

func (w *gatedWatcher) next() (entry jetstream.KeyValueEntry, queued, send, done bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case w.closing:
		return nil, false, false, true
	case w.finished || w.stalled:
		return nil, false, false, false
	case w.ending:
		return nil, false, true, false
	case len(w.queue) == 0:
		return nil, false, false, w.closed
	case w.queue[0] == nil, w.budget != 0:
		return w.queue[0], true, true, false
	}
	return nil, false, false, false
}

func (w *gatedWatcher) took(entry jetstream.KeyValueEntry, queued bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if queued {
		w.queue = w.queue[1:]
	}
	if entry == nil {
		w.finished = true
		return
	}
	w.handed++
	if w.budget > 0 {
		w.budget--
	}
}
