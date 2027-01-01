//go:build testhooks

package events

import (
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestEventStreamRelayLogsItsLagBehindTheHead(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	relay, logs := newLoggedRelay(t, database)
	relay.lagEvery = time.Nanosecond
	subscribeRelay(t, relay)

	before := len(relayLagLines(logs))
	holdStart := time.Now()
	low, high, commitLow := appendOutOfOrder(t, database)
	held, heldAt := waitForRelayLine(t, logs, before, "a held writer below the head makes the relay's lag positive", func(line relayLagLine) bool {
		return line.lagIDs > 0
	})
	since := time.Since(holdStart).Milliseconds()
	if held.cursor >= low || held.newest < high || held.lagMs > since {
		t.Fatalf("with id %d held open and the head at %d, the relay logged cursor=%d newest=%d lag_ms=%d; want cursor below %d, newest at least %d and lag_ms at most the %d ms since the hold began",
			low, high, held.cursor, held.newest, held.lagMs, low, high, since)
	}
	t.Logf("with id %d held open and the head at %d, the relay logged lag_ids=%d lag_ms=%d cursor=%d", low, high, held.lagIDs, held.lagMs, held.cursor)

	commitLow()
	waitForRelayLine(t, logs, heldAt+1, "the relay's lag returns to zero once the held id commits", func(line relayLagLine) bool {
		return line.lagIDs == 0 && line.lagMs == 0
	})
}

// If this test fails because it is brittle, delete it.
func TestEventStreamRelayLogsHowLongASlowReadTook(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	relay, logs := newLoggedRelay(t, database)
	relay.lagEvery = time.Nanosecond
	var armed atomic.Bool
	entered, release := make(chan time.Time, 1), make(chan struct{})
	relay.hooks.aroundPage = func() func() {
		if armed.CompareAndSwap(true, false) {
			entered <- time.Now()
			<-release
		}
		return nil
	}
	subscribeRelay(t, relay)

	before := len(relayLagLines(logs))
	armed.Store(true)
	commitCadenceEvent(t, database)
	start := testwait.Receive(t, "the relay's page of the committed event", entered)
	for range 10 {
		commitCadenceEvent(t, database)
	}
	hold := time.Since(start).Milliseconds()
	close(release)
	if hold < 1 {
		t.Fatalf("the hold lasted %d ms, too short to tell a measured read from none", hold)
	}
	line, _ := waitForRelayLine(t, logs, before, fmt.Sprintf("a line whose read_ms covers the %d ms hold", hold), func(line relayLagLine) bool {
		return line.readMs >= hold
	})
	t.Logf("a page held %d ms logged read_ms=%d", hold, line.readMs)
}

func TestEventStreamRelayLagIsLoggedAtMostOnceASecond(t *testing.T) {
	t.Parallel()
	relay, logs := newLoggedRelay(t, storetest.Open(t))
	g := &relayGeneration{}
	now := time.Now()
	for _, move := range []time.Duration{0, 0, 999 * time.Millisecond, time.Millisecond} {
		now = now.Add(move)
		relay.measureLag(g, now, 0)
	}
	if got := strings.Count(logs.String(), RelayLagMeasurement); got != 2 {
		t.Fatalf("four measurements at +0, +0, +999 ms and +1 s logged %d lag lines, want 2:\n%s", got, logs.String())
	}
}

func newLoggedRelay(t *testing.T, database *store.Store) (*EventStreamRelay, *storetest.LockedLog) {
	t.Helper()
	logged := &storetest.LockedLog{}
	logger := slog.New(slog.NewTextHandler(logged, nil))
	deps := newRelayDeps(t, database)
	deps.Log = func() *slog.Logger { return logger }
	relay := NewEventStreamRelay(deps, t.Context())
	wakeOnCommits(t, relay)
	return relay, logged
}

type relayLagLine struct{ lagMs, lagIDs, readMs, cursor, newest int64 }

var relayLagField = regexp.MustCompile(`\b(lag_ms|lag_ids|read_ms|cursor|newest)=(-?\d+)`)

func relayLagLines(logged *storetest.LockedLog) []relayLagLine {
	var lines []relayLagLine
	for _, text := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
		if !strings.Contains(text, RelayLagMeasurement) {
			continue
		}
		var line relayLagLine
		for _, m := range relayLagField.FindAllStringSubmatch(text, -1) {
			value, _ := strconv.ParseInt(m[2], 10, 64)
			switch m[1] {
			case "lag_ms":
				line.lagMs = value
			case "lag_ids":
				line.lagIDs = value
			case "read_ms":
				line.readMs = value
			case "cursor":
				line.cursor = value
			case "newest":
				line.newest = value
			}
		}
		lines = append(lines, line)
	}
	return lines
}

func waitForRelayLine(t *testing.T, logged *storetest.LockedLog, after int, what string, accept func(relayLagLine) bool) (relayLagLine, int) {
	t.Helper()
	var found relayLagLine
	at := -1
	testwait.Until(t, what, func() (string, bool) {
		lines := relayLagLines(logged)
		for i := len(lines) - 1; i >= after; i-- {
			if accept(lines[i]) {
				found, at = lines[i], i
				return "found", true
			}
		}
		return fmt.Sprintf("%d relay lag lines, %d after the mark, none accepted", len(lines), max(0, len(lines)-after)), false
	})
	return found, at
}
