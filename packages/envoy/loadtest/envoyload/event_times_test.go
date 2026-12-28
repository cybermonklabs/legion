package envoyload

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/harnessdrop"
)

// A busy machine can pause a run. So a time that a hold does not name may move by machinePause, half of
// a hold, and a time that it names by machinePause more than the hold really lasted. A pause that begins inside
// the hold makes the hold longer and the last message before its end no later.
const (
	slowedBy     = 2 * time.Second
	slowedSlack  = 300 * time.Millisecond
	machinePause = slowedBy / 2
	timedTries   = 3
)

type heldTimes struct {
	mu    sync.Mutex
	times []time.Duration
}

func (h *heldTimes) since(start time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.times = append(h.times, time.Since(start))
}

func (h *heldTimes) sleep(ctx context.Context, d time.Duration) error {
	start := time.Now()
	err := workloadSleep(ctx, d)
	if h != nil && d > 0 && err == nil {
		h.since(start)
	}
	return err
}

type lateCut struct {
	target string
	mu     sync.Mutex
	auth   *AuthClusterSpec
}

func (c *lateCut) refuseAllBut(auth AuthClusterSpec) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.auth = &auth
}

func (c *lateCut) refuses(connect string) bool {
	var user struct {
		Name string `json:"user"`
	}
	if json.Unmarshal([]byte(strings.TrimPrefix(connect, "CONNECT ")), &user) != nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.auth == nil {
		return false
	}
	_, known := c.auth.User(user.Name)
	return !known
}

func (c *lateCut) serve(listener net.Listener) {
	for {
		client, err := listener.Accept()
		if err != nil {
			return
		}
		go c.join(client)
	}
}

func (c *lateCut) join(client net.Conn) {
	defer client.Close()
	server, err := net.Dial("tcp4", c.target)
	if err != nil {
		return
	}
	defer server.Close()
	go func() {
		_, _ = io.Copy(client, server)
		_ = client.Close()
	}()
	sent := bufio.NewReader(client)
	connect, err := sent.ReadString('\n')
	if err != nil {
		return
	}
	if c.refuses(connect) {
		_, _ = io.WriteString(client, "-ERR 'Authorization Violation'\r\n")
		return
	}
	if _, err := io.WriteString(server, connect); err == nil {
		_, _ = io.Copy(server, sent)
	}
}

type slowStream struct {
	*workloadTestNodes
	run     *workloadTestRun
	refuses time.Duration
	held    *heldTimes
}

func (n slowStream) KillServer(ctx context.Context, name string) error {
	if n.refuses > 0 {
		stream, err := n.run.work.js.Stream(ctx, bus.Stream)
		if err != nil {
			return err
		}
		info, err := stream.Info(ctx)
		if err != nil {
			return err
		}
		full := info.Config
		full.Discard, full.MaxMsgs = jetstream.DiscardNew, int64(info.State.Msgs)
		start := time.Now()
		if _, err := n.run.work.js.UpdateStream(ctx, full); err != nil {
			return err
		}
		time.AfterFunc(n.refuses, func() {
			_, _ = n.run.work.js.UpdateStream(ctx, info.Config)
			n.held.since(start)
		})
	}
	return n.workloadTestNodes.KillServer(ctx, name)
}

func (n slowStream) WaitStreamAccepts(ctx context.Context) (StreamAcceptance, error) {
	return (workloadNodes{n.run.work}).WaitStreamAccepts(ctx)
}

type slowed struct {
	relay  func(text string) bool
	answer func(path, body string) bool
	ack    func(text string) bool
	stream bool
	cut    bool
}

type slowAcks struct {
	jetstream.JetStream
	slow func(text string) bool
	by   time.Duration
	held *heldTimes
}

func (s slowAcks) Publish(ctx context.Context, subject string, data []byte, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	ack, err := s.JetStream.Publish(ctx, subject, data, opts...)
	if err == nil && s.slow(string(data)) {
		err = s.held.sleep(ctx, s.by)
	}
	return ack, err
}

func fromProfile(text string) bool { return !strings.Contains(text, harnessdrop.ControlMarker) }

func ofEvent(name string) func(string) bool {
	return func(text string) bool { return strings.Contains(text, name) }
}

func answersOf(path string, role bool) func(path, body string) bool {
	return func(asked, body string) bool {
		return strings.HasPrefix(asked, path) && fromProfile(body) && strings.Contains(body, "notifications.role.") == role
	}
}

func timedEvents(t *testing.T, name string, slow slowed, by time.Duration) (map[string]float64, []time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	var events []ScheduledEvent
	for i, event := range []ScheduledEvent{
		{Name: "reconnect_all"},
		{Name: "kill_nats_server", Params: map[string]any{"server": "stub-peer", "down_for": "0s"}},
		{Name: "rolling_restart", Params: map[string]any{"machine_id": "machine-0", "new_instance_id": "listener-0-b", "messages_after_move": 2}},
		{Name: "kill_delivering_replica", Params: map[string]any{"machine_id": "machine-1"}},
		{Name: "revoke_credential", Params: map[string]any{"sessions": 1}},
	} {
		event.Phase, event.At = "steady", 1200*time.Millisecond+time.Duration(i)*time.Millisecond
		events = append(events, event)
	}
	run := newWorkloadTestRun(ctx, t, events)
	// The schedule and the watch each last longer by the hold, so that what is held back ends inside them.
	run.effective.Settle, run.options.RevokedWatch = 10*time.Second, run.options.RevokedWatch+by
	held := &heldTimes{}
	run.rig.held = held
	successor := run.rig.listener(t)
	listener := &run.effective.Run.Programs[0]
	listener.Generations = append(listener.Generations, RunGeneration{InstanceID: "listener-0-b", Address: strings.TrimPrefix(successor.URL, "http://"), InboxPrefix: "_INBOX.listener-0-b", NATSUser: "listener-listener-0-b"})

	schedule := run.options.Schedule
	run.options.Schedule = func(profile ResolvedProfile, seed int64, length time.Duration) (Schedule, error) {
		base, err := schedule(profile, seed, length)
		if err != nil {
			return base, err
		}
		return resolvePhysicalSchedule(Schedule{Seed: seed, Duration: 2*time.Second + by, Sessions: base.Sessions, Roles: base.Roles,
			Messages: []ProfileMessage{
				{At: 20 * time.Millisecond, Family: "agent", Recipients: []ProfileRecipients{{Kind: RecipientSession, IDs: []int{0}}}},
				{At: 30 * time.Millisecond, Family: "agent", Recipients: []ProfileRecipients{{Kind: RecipientSession, IDs: []int{1}}}},
				{At: 40 * time.Millisecond, Family: "agent", Recipients: []ProfileRecipients{{Kind: RecipientRole, IDs: []int{0}}}},
				{At: 60 * time.Millisecond, Family: "other"},
			},
			Webhooks: []ProfileWebhook{{At: 80 * time.Millisecond, Route: "github", Event: "push"}},
		})
	}

	run.rig.holdMoves(ctx, func(text string) time.Duration {
		if slow.relay != nil && slow.relay(text) {
			return by
		}
		return 0
	})
	run.rig.answerAfter = func(path, body string) time.Duration {
		if slow.answer != nil && slow.answer(path, body) {
			return by
		}
		return 0
	}
	if slow.ack != nil {
		run.options.SetupHooks = append(run.options.SetupHooks, NamedSetupHook{Name: "slow-acks", Hook: func(_ context.Context, setup *SetupContext) error {
			run.work.js = slowAcks{setup.JetStream, slow.ack, by, held}
			return nil
		}})
	}
	nodes := slowStream{workloadTestNodes: run.options.NATSController.(*workloadTestNodes), run: run, held: held}
	if slow.stream {
		nodes.refuses = by
	}
	run.options.NATSController = nodes

	public, behind := run.options.Servers[0].ClientPort, workloadTestPorts(t)[0]
	cut := &lateCut{target: fmt.Sprintf("127.0.0.1:%d", behind)}
	start, reload := run.options.StartCluster, run.options.ReloadAuth
	run.options.StartCluster = func(ctx context.Context, auth AuthClusterSpec, configs []string) error {
		conf, err := os.ReadFile(configs[0])
		if err != nil {
			return err
		}
		moved := bytes.Replace(conf, fmt.Appendf(nil, `"port": %d`, public), fmt.Appendf(nil, `"port": %d`, behind), 1)
		if bytes.Equal(moved, conf) {
			return errors.New("the server's configuration names no client port")
		}
		if err := os.WriteFile(configs[0], moved, 0o600); err != nil {
			return err
		}
		front, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", public))
		if err != nil {
			return err
		}
		t.Cleanup(func() { _ = front.Close() })
		go cut.serve(front)
		return start(ctx, auth, configs)
	}
	run.options.ReloadAuth = func(ctx context.Context, auth AuthClusterSpec) error {
		if !slow.cut || by == 0 {
			return reload(ctx, auth)
		}
		cut.refuseAllBut(auth)
		start := time.Now()
		time.AfterFunc(by, func() {
			_ = reload(ctx, auth)
			held.since(start)
		})
		return nil
	}

	end := run.run(ctx, t, "load-times-"+name)
	if end.Status != StatusComplete {
		t.Fatalf("the run is %s: %s", end.Status, workloadRaw(end.Failures))
	}
	summary, err := SummarizeR3(end)
	if err != nil {
		t.Fatal(err)
	}
	var made map[string][]struct {
		NextDelivery LatencySummary `json:"next_delivery"`
	}
	if err := json.Unmarshal(end.Events, &made); err != nil {
		t.Fatal(err)
	}
	if len(summary.Phases) != 1 || len(summary.ReconnectAll) != 1 || len(summary.KillNATSServer) != 1 || len(summary.KillDeliveringReplica) != 1 ||
		len(summary.RevokeCredential) != 1 || len(summary.RevokeCredential[0].Sessions) != 1 || len(made["rolling_restart"]) != 1 {
		t.Fatalf("the run's events are not each in its record once: %s", end.Events)
	}
	phase, revoked := summary.Phases[0], summary.RevokeCredential[0].Sessions[0]
	times := map[string]*float64{
		"storage_to_receipt":                    phase.Counts.StorageToReceipt.P50MS,
		"send_direct":                           phase.Answers.SendDirect.P50MS,
		"send_role":                             phase.Answers.SendRole.P50MS,
		"publish":                               phase.Answers.Publish.P50MS,
		"webhook":                               phase.Answers.Webhook.P50MS,
		"current_again":                         summary.ReconnectAll[0].CurrentAgain.P50MS,
		"kill_delivering_replica next_delivery": summary.KillDeliveringReplica[0].NextDelivery.P50MS,
		"rolling_restart next_delivery":         made["rolling_restart"][0].NextDelivery.P50MS,
		"kill_nats_server stream_accepts_again_ms":      summary.KillNATSServer[0].StreamAcceptsAgainMS,
		"kill_nats_server server_serves_again_ms":       summary.KillNATSServer[0].ServerServesAgainMS,
		"revoke_credential last_message_by_path direct": sinceRevoked(revoked, revoked.LastMessageByPath.Direct),
		"revoke_credential last_message_by_path role":   sinceRevoked(revoked, revoked.LastMessageByPath.Role),
		"revoke_credential last_message_by_path topic":  sinceRevoked(revoked, revoked.LastMessageByPath.Topic),
	}
	read := map[string]float64{}
	for key, ms := range times {
		if ms == nil {
			t.Fatalf("the record holds no %s: %s", key, end.Events)
		}
		read[key] = *ms
	}
	held.mu.Lock()
	defer held.mu.Unlock()
	return read, slices.Clone(held.times)
}

func sinceRevoked(session R3RevokedSession, last *time.Time) *float64 {
	if last == nil {
		return nil
	}
	return new(float64(last.Sub(session.RevokedAt)) / float64(time.Millisecond))
}

// A longer pause than machinePause moves a time in one run, and a time that names the wrong thing moves
// in each. So a row fails only when timedTries pairs of runs in turn each have a time that moved wrongly.
func TestEachTimeOfR3MovesWithTheThingItNames(t *testing.T) {
	t.Parallel()
	steady := sync.OnceValue(func() map[string]float64 {
		read, _ := timedEvents(t, "steady", slowed{}, 0)
		return read
	})
	steady()
	for _, row := range []struct {
		name  string
		slow  slowed
		moves []string
	}{
		{"the relay of the profile's messages", slowed{relay: fromProfile}, []string{"storage_to_receipt"}},
		{"the answer to a direct send", slowed{answer: answersOf("/v1/messages/send", false)}, []string{"send_direct"}},
		{"the answer to a role send", slowed{answer: answersOf("/v1/messages/publish", true)}, []string{"send_role"}},
		{"the answer to a topic publish", slowed{ack: fromProfile}, []string{"publish"}},
		{"the answer to a webhook", slowed{answer: answersOf("/webhook/", false)}, []string{"webhook"}},
		{"the relay of what waited for a reconnect", slowed{relay: ofEvent("reconnect_all")}, []string{"current_again"}},
		{"the relay of what waited for a killed replica's session", slowed{relay: ofEvent("kill_delivering_replica")}, []string{"kill_delivering_replica next_delivery"}},
		{"the new process's relay in a rolling restart", slowed{relay: ofEvent("rolling_restart")}, []string{"rolling_restart next_delivery"}},
		{"the stream's return after a server's kill", slowed{stream: true}, []string{"kill_nats_server stream_accepts_again_ms"}},
		{"the end of a revoked session's connection", slowed{cut: true}, []string{
			"revoke_credential last_message_by_path direct", "revoke_credential last_message_by_path role", "revoke_credential last_message_by_path topic"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			was := steady()
			for try := 1; ; try++ {
				run := fmt.Sprintf("%s-%d", strings.ReplaceAll(row.name, " ", "-"), try)
				is, held := timedEvents(t, run, row.slow, slowedBy)
				if len(held) == 0 {
					t.Fatal("the run held nothing back")
				}
				var wrong []string
				for _, name := range slices.Sorted(maps.Keys(was)) {
					least, most := -machinePause, machinePause
					if slices.Contains(row.moves, name) {
						least, most = slowedBy-slowedSlack, slices.Max(held)+machinePause
					}
					if moved := time.Duration((is[name] - was[name]) * float64(time.Millisecond)); moved < least || moved > most {
						wrong = append(wrong, fmt.Sprintf("%s moved by %s, from %g ms to %g ms, want %s to %s", name, moved, was[name], is[name], least, most))
					}
				}
				if len(wrong) == 0 {
					return
				}
				t.Logf("try %d:\n%s", try, strings.Join(wrong, "\n"))
				if try == timedTries {
					t.Fatalf("each of %d tries has a time that moved wrongly", timedTries)
				}
				was, _ = timedEvents(t, run+"-steady", slowed{}, 0)
			}
		})
	}
}
