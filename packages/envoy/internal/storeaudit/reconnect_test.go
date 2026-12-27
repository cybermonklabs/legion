package storeaudit_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	audit "github.com/sjawhar/envoy/internal/storeaudit"
	"github.com/sjawhar/envoy/internal/testwait"
)

// reconnect drives the reconnect event: it drops each connection of l's process, as a broken link
// drops it (cluster.kick), and fails unless it dropped at least one and each comes back within
// kickSettle, as a line of the process's output that names it shows for each. In the storeaudit
// pass the kick waits behind the recorder's gate until every candidate has ended (gatedKick), so
// that it cuts off no store request. The watches the process makes again on the new connections
// fall in the start's window, which follows its events and the gate. It answers what it did, for the
// report, and the gate's interval.
func (c *cluster) reconnect(t testing.TB, acc *runAccount, r run, l *launch, s *started, recordPath string) (string, []audit.RecorderGate, error) {
	t.Helper()
	var kicked, missing []string
	kick := func() {
		seen := len(s.Output.String())
		kicked = c.kick(t, acc.name, l.id.user())
		missing = awaitReconnects(s, seen, kicked, kickSettle)
	}
	gated := ""
	var gates []audit.RecorderGate
	if r.build == storeaudit {
		gate, open := gatedKick(t, recordPath, kickSettle, kick)
		gate.Event = "reconnect"
		gates = append(gates, gate)
		if len(open) > 0 {
			return "no kick", gates, fmt.Errorf("%d candidates had no terminal line %s after the recorder's gate closed, so the rig did not kick: %s", len(open), kickSettle, describeCandidates(open))
		}
		gated = " once every candidate had ended, before the gate opened"
	} else {
		kick()
	}
	steps := fmt.Sprintf("%d connections dropped%s, %q", len(kicked), gated, kicked)
	switch {
	case len(kicked) == 0:
		return steps, gates, errors.New("the kick dropped no connection of the process")
	case len(missing) > 0:
		return steps, gates, fmt.Errorf("the output logged no reconnect of %q within %s", missing, kickSettle)
	}
	return fmt.Sprintf("%s; each reconnected within %s", steps, kickSettle), gates, nil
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
// It answers too when the gate closed, when the last open candidate had ended and when it opened.
func gatedKick(t testing.TB, path string, bound time.Duration, kick func()) (held audit.RecorderGate, open []siteRecord) {
	t.Helper()
	now := func() string { return time.Now().UTC().Format(time.RFC3339Nano) }
	gate := path + ".gate"
	held.Closed = now()
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Remove(gate); err != nil {
			t.Errorf("remove the recorder's gate: %v", err)
		}
		held.Opened = now()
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
	if !testwait.Holds(bound, 100*time.Millisecond, func() bool {
		open = openCandidates(t, path)
		return len(open) == 0
	}) {
		return held, open
	}
	held.Drained = now()
	kick()
	return held, nil
}

// awaitReconnects waits up to bound for s's output after its first seen bytes to log a reconnect of
// each connection a kick dropped, kicked by name, and answers the names it logged none of.
func awaitReconnects(s *started, seen int, kicked []string, bound time.Duration) []string {
	var missing []string
	testwait.Holds(bound, 100*time.Millisecond, func() bool {
		missing = unreconnected(kicked, s.Output.String()[seen:])
		return len(missing) == 0
	})
	return missing
}

func unreconnected(kicked []string, output string) []string {
	logged := map[string]int{}
	for line := range strings.Lines(output) {
		if name, ok := reconnectedName(line); ok {
			logged[name]++
		}
	}
	var missing []string
	for _, name := range kicked {
		if logged[name] == 0 {
			missing = append(missing, name)
			continue
		}
		logged[name]--
	}
	return missing
}

func reconnectedName(line string) (string, bool) {
	const message = "envoy nats reconnected"
	line = strings.TrimSpace(line)
	if strings.HasPrefix(line, "{") {
		var entry struct{ Msg, Name string }
		if json.Unmarshal([]byte(line), &entry) != nil || entry.Msg != message {
			return "", false
		}
		return entry.Name, true
	}
	_, attrs, found := strings.Cut(line, message)
	if !found {
		return "", false
	}
	_, value, found := strings.Cut(" "+attrs, " name=")
	if !found {
		return "", false
	}
	if !strings.HasPrefix(value, `"`) {
		name, _, _ := strings.Cut(value, " ")
		return name, true
	}
	quoted, err := strconv.QuotedPrefix(value)
	if err != nil {
		return "", false
	}
	name, err := strconv.Unquote(quoted)
	return name, err == nil
}
