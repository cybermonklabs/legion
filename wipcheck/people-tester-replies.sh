//go:build unix

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

const testerPings = "ping_interval: \"20s\"\nping_max: 2\n"

type testerStored struct {
	seq      uint64
	at       time.Time
	wakes    bool
	followed bool
}

type testerProc struct {
	*listenerProcess
	name string
}

type testerHub struct {
	t               *testing.T
	cluster         *testnats.Cluster
	stores, clients string
	conn            *natsgo.Conn
	js              natsgo.JetStreamContext
	machine, tag    string
	mu              sync.Mutex
	stored          map[int]testerStored
	retried         int
	stop            chan struct{}
	storing         sync.WaitGroup
	procs           []*testerProc
	frames          []map[uint64]int
	made            time.Time
	known           int
}

func (h *testerHub) seen(format string, args ...any) {
	h.t.Helper()
	h.t.Logf("SEEN | "+h.tag+": "+format, args...)
}

func (h *testerHub) unmet(format string, args ...any) {
	h.t.Helper()
	h.t.Errorf("UNMET | "+h.tag+": "+format, args...)
}

func testerAccounts(machine string) string {
	named := "_INBOX_envoy.listener." + machine + ".notifications.>"
	exports := []string{`{ service: "$JS.API.>", response_type: stream }`, fmt.Sprintf("{ stream: %q }", named)}
	imports := []string{`{ service: { account: STORES, subject: "$JS.API.>" } }`, fmt.Sprintf("{ stream: { account: STORES, subject: %q } }", named)}
	for _, service := range []string{"$JS.ACK.>", "$JS.FC.>", "$KV.>", "notifications.>"} {
		exports = append(exports, fmt.Sprintf("{ service: %q }", service))
		imports = append(imports, fmt.Sprintf("{ service: { account: STORES, subject: %q } }", service))
	}
	return fmt.Sprintf(`no_auth_user: STORES
accounts {
  STORES {
    jetstream: enabled
    users: [ { user: STORES, password: STORES } ]
    exports: [ %s ]
  }
  CLIENTS {
    users: [ { user: CLIENTS, password: CLIENTS } ]
    imports: [ %s ]
  }
}
`, strings.Join(exports, ", "), strings.Join(imports, ", "))
}

func testerHubOf(t *testing.T, tag, machine string, accounts bool) *testerHub {
	t.Helper()
	h := &testerHub{t: t, tag: tag, machine: machine, stored: map[int]testerStored{}, stop: make(chan struct{})}
	config := testerPings
	if accounts {
		config += testerAccounts(machine)
	}
	h.cluster = testnats.StartClusterConfig(t, 3, config)
	as := func(user string) string {
		urls := slices.Clone(h.cluster.URLs())
		if accounts {
			for i := range urls {
				u, err := url.Parse(urls[i])
				if err != nil {
					t.Fatal(err)
				}
				u.User = url.UserPassword(user, user)
				urls[i] = u.String()
			}
		}
		return strings.Join(urls, ",")
	}
	h.stores, h.clients = as("STORES"), as("CLIENTS")
	bustest.ProvisionURL(t, h.stores, 3)
	conn, err := natsgo.Connect(h.stores, natsgo.MaxReconnects(-1), natsgo.ReconnectWait(100*time.Millisecond), natsgo.RetryOnFailedConnect(true))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	if h.js, err = conn.JetStream(natsgo.MaxWait(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	h.conn = conn
	return h
}

func (h *testerHub) session(n int) string { return fmt.Sprintf("ses_t_%d", n) }

const testerFollower = "ses_t_follower"

func (h *testerHub) follow(at *testerProc) {
	h.t.Helper()
	places := []string{h.stores}
	if h.clients != h.stores {
		places = append(places, h.clients)
	}
	all := []map[uint64]int{}
	for _, place := range places {
		frames := map[uint64]int{}
		all = append(all, frames)
		conn, err := natsgo.Connect(place, natsgo.MaxReconnects(-1), natsgo.ReconnectWait(100*time.Millisecond))
		if err != nil {
			h.t.Fatal(err)
		}
		session := startSessionStandInOn(h.t, conn, testerFollower, answerDone)
		go func() {
			for {
				select {
				case frame := <-session.frames:
					h.mu.Lock()
					frames[frame.seq]++
					h.mu.Unlock()
				case <-h.t.Context().Done():
					return
				}
			}
		}()
	}
	registerAsTheClientDoes(h.t, at.port, consumerRegistration(testerFollower, "e", testerFollowed))
	h.mu.Lock()
	h.frames = all
	h.mu.Unlock()
}

const testerFollowed = "notifications.team.followed"

func (h *testerHub) storeAlways() {
	h.storing.Go(func() {
		for n := 0; ; n++ {
			subject, wakes := fmt.Sprintf("notifications.team.turn-%d", n), n%25 == 0
			if wakes {
				subject = contracts.LegacyAgentSubject(h.session(n))
			}
			h.mu.Lock()
			followed := h.frames != nil && n%10 == 5 && !wakes
			h.mu.Unlock()
			if followed {
				subject = testerFollowed
			}
			body := marshalListenerEnvelope(h.t, listenerTestEnvelope(subject, fmt.Sprintf("t-%d", n)))
			for try := 0; ; try++ {
				ack, err := h.js.Publish(subject, body, natsgo.MsgId(fmt.Sprintf("t-%d", n)), natsgo.AckWait(2*time.Second))
				if err == nil {
					h.mu.Lock()
					h.stored[n] = testerStored{seq: ack.Sequence, at: time.Now(), wakes: wakes, followed: followed}
					h.mu.Unlock()
					break
				}
				h.mu.Lock()
				h.retried++
				h.mu.Unlock()
				if try > 200 {
					h.t.Errorf("UNKNOWN %s: message %d is not stored: %v", h.tag, n, err)
					return
				}
				time.Sleep(100 * time.Millisecond)
			}
			select {
			case <-h.stop:
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	})
}

func (h *testerHub) last() uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.stored[len(h.stored)-1].seq
}

func (h *testerHub) start(name, side, uri string) *testerProc {
	h.t.Helper()
	p := &testerProc{listenerProcess: startListenerProcessAsIs(h.t, testerProgram(h.t, side), uri, h.machine, bus.ReplicasEnvVar+"=3"), name: name}
	h.procs = append(h.procs, p)
	return p
}

func testerProgram(t *testing.T, side string) string {
	t.Helper()
	binary := os.Getenv("THIS_LISTENER")
	if side == "older" {
		binary = os.Getenv("OLDER_LISTENER")
	}
	if binary == "" {
		t.Fatalf("UNKNOWN: no program for %s", side)
	}
	return binary
}

func (h *testerHub) until(what string, within time.Duration, ok func() (string, bool)) (time.Duration, bool) {
	h.t.Helper()
	began := time.Now()
	for {
		last, done := ok()
		if done {
			return time.Since(began), true
		}
		if time.Since(began) > within {
			h.unmet("not within %s: %s (%s)", within, what, last)
			return time.Since(began), false
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (h *testerHub) role(p *testerProc, role string) bool {
	h.t.Helper()
	_, ok := h.until(p.name+" to be "+role, 90*time.Second, func() (string, bool) {
		response, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/healthz", p.port))
		if err != nil {
			return err.Error(), false
		}
		defer response.Body.Close()
		var health map[string]any
		_ = json.NewDecoder(response.Body).Decode(&health)
		return fmt.Sprint(response.StatusCode, health), response.StatusCode == http.StatusOK && health["role"] == role
	})
	return ok
}

func (h *testerHub) durable() (*natsgo.ConsumerInfo, error) {
	return h.js.ConsumerInfo(bus.Stream, bus.ListenerDurable(h.machine), natsgo.MaxWait(2*time.Second))
}

func (h *testerHub) named(subject string) bool {
	return strings.HasPrefix(subject, "_INBOX_envoy.listener."+h.machine+".notifications.")
}

func (h *testerHub) receives(p *testerProc, what string, within time.Duration, named bool) {
	h.t.Helper()
	want := h.last()
	var info *natsgo.ConsumerInfo
	took, ok := h.until(what+" acknowledges what is stored from now on", within, func() (string, bool) {
		var err error
		if info, err = h.durable(); err != nil {
			return err.Error(), false
		}
		newest := uint64(0)
		for seq, acks := range h.acksOf(p) {
			if slices.ContainsFunc(acks, func(ack testerAck) bool { return ack.outcome == "ack" }) {
				newest = max(newest, seq)
			}
		}
		return fmt.Sprintf("bound %t at %s, its newest acknowledgement %d of %d", info.PushBound, info.Config.DeliverSubject, newest, want), info.PushBound && newest > want
	})
	if !ok {
		return
	}
	if h.made.IsZero() {
		h.made = info.Created
	}
	if !info.Created.Equal(h.made) {
		h.unmet("%s: the durable was made anew at %s", what, info.Created)
	}
	h.seen("%s: receives after %s, at %s, made %s", what, took.Round(10*time.Millisecond), info.Config.DeliverSubject, info.Created.Format("15:04:05.000"))
	if named && !h.named(info.Config.DeliverSubject) {
		h.unmet("%s: the durable delivers to %s, an address that names no account", what, info.Config.DeliverSubject)
	}
}

func (h *testerHub) learns(at, from *testerProc, what string) {
	h.t.Helper()
	h.known++
	session := fmt.Sprintf("ses_known_%d", h.known)
	registerAsTheClientDoes(h.t, from.port, fmt.Sprintf(`{"session_id":%q,"topics":["notifications.team.%s"],"self_subscribed":true,"delivery":{"consumer":true,"epoch":"e"}}`, session, session))
	took, ok := h.until(fmt.Sprintf("%s: %s lists the session that registered at %s", what, at.name, from.name), 15*time.Second, func() (string, bool) {
		status, body := callListener(h.t, at.port, http.MethodGet, "/v1/sessions", "")
		return fmt.Sprint(status), status == http.StatusOK && strings.Contains(body, `"`+session+`"`)
	})
	if ok {
		h.seen("%s: %s lists after %s the session that registered at %s", what, at.name, took.Round(time.Millisecond), from.name)
	}
}

type testerAck struct {
	proc    string
	outcome string
	count   int
	at      time.Time
}

func (h *testerHub) acks() map[uint64][]testerAck { return h.acksOf(h.procs...) }

func (h *testerHub) acksOf(procs ...*testerProc) map[uint64][]testerAck {
	acks := map[uint64][]testerAck{}
	for _, p := range procs {
		for line := range strings.SplitSeq(p.Output.String(), "\n") {
			if !strings.Contains(line, "envoy.durable_ack") {
				continue
			}
			var entry struct {
				Durable string    `json:"durable"`
				Seq     uint64    `json:"stream_seq"`
				Count   int       `json:"delivery_count"`
				Outcome string    `json:"outcome"`
				Time    time.Time `json:"time"`
			}
			if at := strings.Index(line, "{"); at < 0 || json.Unmarshal([]byte(line[at:]), &entry) != nil || entry.Durable != bus.ListenerDurable(h.machine) {
				continue
			}
			acks[entry.Seq] = append(acks[entry.Seq], testerAck{p.name, entry.Outcome, entry.Count, entry.Time})
		}
	}
	return acks
}

func (h *testerHub) wakes() map[string][]time.Time {
	h.t.Helper()
	sub, err := h.js.SubscribeSync(bus.LegionWakeTopic, natsgo.BindStream(bus.Stream), natsgo.OrderedConsumer(), natsgo.DeliverAll())
	if err != nil {
		h.t.Fatalf("UNKNOWN: read the wakes: %v", err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	wakes := map[string][]time.Time{}
	for {
		msg, err := sub.NextMsg(15 * time.Second)
		if err != nil {
			h.t.Fatalf("UNKNOWN: read the wakes: %v after %d", err, len(wakes))
		}
		meta, err := msg.Metadata()
		if err != nil {
			h.t.Fatal(err)
		}
		var item contracts.Envelope
		var report wakeReport
		if json.Unmarshal(msg.Data, &item) == nil && json.Unmarshal([]byte(item.Payload), &report) == nil {
			wakes[report.Session] = append(wakes[report.Session], meta.Timestamp)
		}
		if meta.NumPending == 0 {
			return wakes
		}
	}
}

const testerUnknownWait = time.Minute

func (h *testerHub) end(maxDelay time.Duration) {
	h.t.Helper()
	close(h.stop)
	h.storing.Wait()
	last := h.last()
	h.until("everything stored is acknowledged", 3*time.Minute, func() (string, bool) {
		info, err := h.durable()
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("floor %d of %d, %d waiting, %d outstanding, at %s", info.AckFloor.Stream, last, info.NumPending, info.NumAckPending, info.Config.DeliverSubject),
			info.AckFloor.Stream >= last && info.NumPending == 0 && info.NumAckPending == 0
	})
	wakes, acks := h.wakes(), h.acks()
	var missing, doubled, unacked, twice []int
	var slowest, slowestWake time.Duration
	longest, woken := -1, 0
	byProc := map[string]int{}
	for n := range len(h.stored) {
		message := h.stored[n]
		if message.wakes {
			woken++
			switch copies := wakes[h.session(n)]; {
			case len(copies) == 0:
				missing = append(missing, n)
			case len(copies) > 1:
				doubled = append(doubled, n)
			default:
				slowestWake = max(slowestWake, copies[0].Sub(message.at))
			}
		}
		done := 0
		for _, ack := range acks[message.seq] {
			if ack.outcome == "ack" {
				done++
				byProc[ack.proc]++
				if delay := ack.at.Sub(message.at); !message.wakes && done == 1 && delay > slowest {
					slowest, longest = delay, n
				}
			}
		}
		if done == 0 {
			unacked = append(unacked, n)
		}
		if done > 1 {
			twice = append(twice, n)
		}
	}
	short := func(list []int) string {
		if len(list) > 6 {
			return fmt.Sprintf("%d (%v …)", len(list), list[:6])
		}
		return fmt.Sprintf("%d %v", len(list), list)
	}
	h.seen("%d messages stored (%d tries again), %d of them to unknown sessions; acknowledged by %v; by no log line %s; twice %s; the slowest %s after it was stored (number %d)",
		len(h.stored), h.retried, woken, byProc, short(unacked), short(twice), slowest.Round(10*time.Millisecond), longest)
	h.seen("of the messages to unknown sessions: without a report %s; with two %s; the slowest report after %s", short(missing), short(doubled), slowestWake.Round(10*time.Millisecond))
	if h.frames != nil {
		followed := 0
		var unheard, repeated []int
		count := func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			followed, unheard, repeated = 0, nil, nil
			for n := range len(h.stored) {
				if !h.stored[n].followed {
					continue
				}
				followed++
				heard, most := 0, 0
				for _, place := range h.frames {
					heard += place[h.stored[n].seq]
					most = max(most, place[h.stored[n].seq])
				}
				if heard == 0 {
					unheard = append(unheard, n)
				}
				if most > 1 {
					repeated = append(repeated, n)
				}
			}
		}
		for began := time.Now(); ; time.Sleep(100 * time.Millisecond) {
			if count(); len(unheard) == 0 || time.Since(began) > time.Minute {
				break
			}
		}
		h.seen("the connected session follows a topic with %d messages; it did not receive %s; it received twice in one account %s", followed, short(unheard), short(repeated))
		if followed < 20 {
			h.t.Errorf("UNKNOWN %s: only %d messages for the connected session", h.tag, followed)
		}
		if len(unheard) > 0 {
			h.unmet("the connected session did not receive %s", short(unheard))
		}
	}
	if len(h.stored) < 100 {
		h.t.Errorf("UNKNOWN %s: only %d messages", h.tag, len(h.stored))
	}
	if len(missing) > 0 {
		h.unmet("%d messages had no effect: %s", len(missing), short(missing))
	}
	if len(doubled) > 0 {
		h.unmet("%d messages had their effect twice: %s", len(doubled), short(doubled))
	}
	if len(twice) > 0 {
		h.unmet("%d messages were acknowledged twice: %s", len(twice), short(twice))
	}
	if len(unacked) > 0 {
		h.unmet("%d messages were acknowledged by no program: %s", len(unacked), short(unacked))
	}
	if slowest > maxDelay {
		h.unmet("a message waited %s, more than %s", slowest, maxDelay)
	}
	if slowestWake > testerUnknownWait+maxDelay {
		h.unmet("a report on an unknown session took %s, more than %s", slowestWake, testerUnknownWait+maxDelay)
	}
}

func (h *testerHub) endProc(p *testerProc) {
	h.t.Helper()
	p.Terminate(h.t)
	p.WaitExit(h.t, "SIGTERM")
}

func TestTesterVersionsInTurnOnThreeServers(t *testing.T) {
	for _, row := range []struct {
		name     string
		sides    []string
		accounts bool
	}{
		{"mainAlone", []string{"older", "older", "older", "older"}, false},
		{"forwardBackForward", []string{"older", "this", "older", "this"}, false},
		{"accounts", []string{"older", "this", "older", "this"}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := testerHubOf(t, "IN TURN "+row.name, "turn-"+strings.ToLower(row.name), row.accounts)
			place := func(side string) string {
				if side == "this" {
					return h.clients
				}
				return h.stores
			}
			now := h.start("1-"+row.sides[0], row.sides[0], place(row.sides[0]))
			h.role(now, "active")
			h.follow(now)
			h.storeAlways()
			time.Sleep(time.Second)
			h.receives(now, now.name+" alone", time.Minute, now.name == "1-this")
			for i, side := range row.sides[1:] {
				next := h.start(fmt.Sprintf("%d-%s", i+2, side), side, place(side))
				h.role(next, "standby")
				h.learns(next, now, "beside")
				h.learns(now, next, "beside")
				time.Sleep(2 * time.Second)
				h.receives(now, now.name+" beside "+next.name, 30*time.Second, strings.HasSuffix(now.name, "this"))
				h.endProc(now)
				h.role(next, "active")
				h.receives(next, next.name+" after "+now.name+" ended", 30*time.Second, side == "this")
				now = next
			}
			h.end(20 * time.Second)
		})
	}
}

func TestTesterAServerOfTheHubStartsAgainWhileTheDurableMoves(t *testing.T) {
	for _, row := range []struct {
		name  string
		sides []string
		early time.Duration
	}{
		{"mainAlone", []string{"older", "older", "older"}, 0},
		{"atTheMove", []string{"older", "this", "older"}, 0},
		{"beforeTheMove", []string{"older", "this", "older"}, 700 * time.Millisecond},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := testerHubOf(t, "SERVER AWAY "+row.name, "away-"+strings.ToLower(row.name), false)
			now := h.start("1-"+row.sides[0], row.sides[0], h.stores)
			h.role(now, "active")
			h.follow(now)
			h.storeAlways()
			time.Sleep(time.Second)
			h.receives(now, now.name+" alone", time.Minute, false)
			for i, side := range row.sides[1:] {
				next := h.start(fmt.Sprintf("%d-%s", i+2, side), side, h.stores)
				h.role(next, "standby")
				time.Sleep(2 * time.Second)
				info, err := h.durable()
				if err != nil {
					t.Fatalf("UNKNOWN: %v", err)
				}
				leader := h.cluster.Member(info.Cluster.Leader)
				if leader < 0 {
					t.Fatalf("UNKNOWN: the durable has no leader: %+v", info.Cluster)
				}
				var away sync.WaitGroup
				away.Go(func() { h.cluster.Servers[leader].Stop(t) })
				time.Sleep(row.early)
				h.endProc(now)
				away.Wait()
				h.seen("the server %s that leads the durable is away while %s ends", info.Cluster.Leader, now.name)
				h.receives(next, next.name+" after "+now.name+" ended, "+info.Cluster.Leader+" away", time.Minute, side == "this")
				h.cluster.Servers[leader].Start(t)
				h.cluster.AwaitReady(t)
				h.role(next, "active")
				h.receives(next, next.name+" with "+info.Cluster.Leader+" back", 30*time.Second, side == "this")
				h.learns(next, next, "after the server came back")
				now = next
			}
			h.end(40 * time.Second)
		})
	}
}

func TestTesterAStoppedHolderWakesAfterTheMove(t *testing.T) {
	for _, row := range []struct{ from, to string }{{"older", "older"}, {"older", "this"}, {"this", "older"}, {"this", "this"}} {
		t.Run(row.from+"-"+row.to, func(t *testing.T) {
			h := testerHubOf(t, "STOOD STILL "+row.from+" to "+row.to, "still-"+row.from+"-"+row.to, false)
			first := h.start("1-"+row.from, row.from, h.stores)
			h.role(first, "active")
			h.follow(first)
			h.storeAlways()
			time.Sleep(time.Second)
			h.receives(first, first.name+" alone", time.Minute, row.from == "this")
			next := h.start("2-"+row.to, row.to, h.stores)
			h.role(next, "standby")
			time.Sleep(3 * time.Second)
			if err := first.Cmd.Process.Signal(syscall.SIGSTOP); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = first.Cmd.Process.Signal(syscall.SIGCONT) })
			h.receives(next, next.name+" while "+first.name+" stands still", 3*time.Minute, row.to == "this")
			before := len(h.acks())
			if err := first.Cmd.Process.Signal(syscall.SIGCONT); err != nil {
				t.Fatal(err)
			}
			woke := time.Now()
			time.Sleep(25 * time.Second)
			h.receives(next, next.name+" after "+first.name+" woke", 30*time.Second, row.to == "this")
			info, err := h.durable()
			if err != nil {
				t.Fatalf("UNKNOWN: %v", err)
			}
			if row.to == "this" && !h.named(info.Config.DeliverSubject) {
				h.unmet("the program that woke took the durable to %s", info.Config.DeliverSubject)
			}
			h.role(next, "active")
			h.role(first, "standby")
			h.seen("%s after it woke: %d messages acknowledged before, %d now, the durable still at %s", time.Since(woke).Round(time.Second), before, len(h.acks()), info.Config.DeliverSubject)
			h.end(3 * time.Minute)
		})
	}
}
