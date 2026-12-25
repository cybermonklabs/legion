package storeaudit_test

import (
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// reconnect drives the reconnect event: it drops each connection of l's process, as a broken link
// drops it (cluster.kick), and fails t unless it dropped at least one and each comes back within
// kickSettle, as one line of the process's output for each shows. In the storeaudit pass the kick
// waits behind the recorder's gate until every candidate has ended (gatedKick), so that it cuts off
// no store request. The watches the process makes again on the new connections fall in the start's
// window, which follows its events. It answers what it did, for the report.
func (c *cluster) reconnect(t testing.TB, acc *runAccount, r run, l *launch, s *started, recordPath string) string {
	t.Helper()
	var n int
	var reconnected bool
	kick := func() {
		seen := len(s.Output.String())
		n = c.kick(t, acc.name, l.id.user())
		reconnected = awaitReconnects(s, seen, n, kickSettle)
	}
	gated := ""
	if r.build == storeaudit {
		if open := gatedKick(t, recordPath, kickSettle, kick); len(open) > 0 {
			t.Errorf("%s %s on %s: %d candidates had no terminal line %s after the recorder's gate closed, so the rig did not kick: %s",
				r.process.Name, r.build, acc.name, len(open), kickSettle, describeCandidates(open))
			return "not driven, candidates open at the bound"
		}
		gated = " once every candidate had ended, before the gate opened"
	} else {
		kick()
	}
	switch {
	case n == 0:
		t.Errorf("%s %s on %s: the kick dropped no connection of the process, so the reconnect event was not driven", r.process.Name, r.build, acc.name)
	case !reconnected:
		t.Errorf("%s %s on %s: the kick dropped %d connections, and the output logged no reconnect of each within %s", r.process.Name, r.build, acc.name, n, kickSettle)
	}
	return fmt.Sprintf("%d connections dropped%s; each reconnected within %s: %t", n, gated, kickSettle, reconnected)
}

// kickSettle bounds a storeaudit run's wait, before its kick, for every candidate of the process to
// end, and then, in either pass, for its connections to come back: a candidate ends within the
// recorder's fence timeout, and a connection comes back within a second or two.
const kickSettle = 30 * time.Second

// gatedKick runs kick once every candidate the record file at path holds has its terminal line, so
// the kick cuts off no store request: it makes the gate file the recorder holds each new request at
// (siterecord's gated), takes the recorder's lock exclusively, so that each request that found no
// gate has its candidate line, waits up to bound for the open candidates to end, kicks, and removes
// the gate. At the bound it removes the gate without kicking and answers the candidates still open.
func gatedKick(t testing.TB, path string, bound time.Duration, kick func()) []siteRecord {
	t.Helper()
	gate := path + ".gate"
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Remove(gate); err != nil {
			t.Errorf("remove the recorder's gate: %v", err)
		}
	}()
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	var open []siteRecord
	if !testwait.Holds(bound, 100*time.Millisecond, func() bool {
		open = openCandidates(t, path)
		return len(open) == 0
	}) {
		return open
	}
	kick()
	return nil
}

// awaitReconnects waits up to bound for s's output after its first seen bytes to log n
// reconnects, one for each connection a kick dropped, and answers whether it did.
func awaitReconnects(s *started, seen, n int, bound time.Duration) bool {
	return testwait.Holds(bound, 100*time.Millisecond, func() bool {
		return strings.Count(s.Output.String()[seen:], "envoy nats reconnected") >= n
	})
}
