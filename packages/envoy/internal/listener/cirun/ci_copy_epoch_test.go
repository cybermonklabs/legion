package cirun

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/listener/startup"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCICopyEpochFollowsStreamRecreation(t *testing.T) {
	t.Parallel()
	const stream = "ENVOY_CI_COPIES"
	_, uri := testnats.Start(t)
	broker := testnats.Connect(t, uri)
	t.Cleanup(broker.Close)
	listener := testnats.Connect(t, uri)
	t.Cleanup(listener.Close)
	js, err := broker.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	create := func() int64 {
		t.Helper()
		info, err := js.AddStream(&nats.StreamConfig{Name: stream, Subjects: []string{"envoy.ci.copies.>"}})
		if err != nil {
			t.Fatal(err)
		}
		return info.Created.UnixMicro()
	}
	first := create()
	identity := &CopyEpoch{logger: logging.New("test")}
	if err := identity.bind(testnats.Context(t), listener); err != nil {
		t.Fatal(err)
	}
	if got := identity.Load(); got != first || first <= 0 {
		t.Fatalf("startup epoch = %d; broker Created specifies %d", got, first)
	}
	if err := js.DeleteStream(stream); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the copy-stream deletion to clear the epoch", func() bool { return identity.Load() == 0 })
	second := create()
	if second <= 0 || second == first {
		t.Fatalf("recreated broker epoch %d did not differ from %d", second, first)
	}
	testwait.Eventually(t, "the copy-stream creation to install its new epoch", func() bool { return identity.Load() == second })
}

type epochAnswer struct {
	epoch int64
	sent  time.Time
}

func staleAnswersCounted(answers []epochAnswer) int64 {
	stale := metrics.New().NewCounter(StaleEpochMetric, "test")
	identity := &CopyEpoch{logger: logging.New("test"), stale: stale}
	for _, a := range answers {
		identity.reportStale(a.epoch, a.sent)
	}
	var counted int64
	for _, sample := range stale.Samples() {
		counted += sample.Value
	}
	return counted
}

// A server that still holds a deleted ENVOY_CI_COPIES and counts itself its leader can answer a
// read with the replaced stream's epoch. An epoch is a creation time, so an answer is stale when
// its request was sent more than staleAnswerSkew (200 ms) after a newer epoch's stream was created;
// the listener then logs a WARN line and counts it, whether the newer epoch was answered first or
// later. The skew rows ask the old epoch 100 ms and 300 ms after the newer stream's creation, in
// both orders, and so hold the allowance between them: with no allowance the 100 ms answer is
// counted, and with an allowance of 300 ms or more the 300 ms answer is not. A read that finds no
// stream is not counted, and the witness keeps the newer epoch across it.
func TestAReadOfAReplacedStreamsEpochIsReported(t *testing.T) {
	t.Parallel()
	old := time.Date(2026, 12, 28, 21, 36, 48, 123456000, time.UTC)
	replaced := old.Add(10 * time.Second)
	e1, e2 := old.UnixMicro(), replaced.UnixMicro()
	for _, tc := range []struct {
		name    string
		answers []epochAnswer
		stale   int64
	}{
		{name: "each answer names the stream that existed", answers: []epochAnswer{{e1, old.Add(time.Second)}, {e2, replaced.Add(time.Second)}}},
		{name: "the old epoch after the newer one, asked after the newer stream was created",
			answers: []epochAnswer{{e1, old.Add(time.Second)}, {e2, replaced.Add(time.Second)}, {e1, replaced.Add(2 * time.Second)}}, stale: 1},
		{name: "the old epoch before the newer one, asked after the newer stream was created",
			answers: []epochAnswer{{e1, replaced.Add(time.Second)}, {e2, replaced.Add(2 * time.Second)}}, stale: 1},
		{name: "the old epoch to a request sent before the newer stream was created",
			answers: []epochAnswer{{e2, replaced.Add(time.Second)}, {e1, replaced.Add(-time.Second)}}},
		{name: "the old epoch after the newer one, asked 100 ms after the newer stream was created, within the skew allowance",
			answers: []epochAnswer{{e2, replaced.Add(time.Second)}, {e1, replaced.Add(100 * time.Millisecond)}}},
		{name: "the old epoch after the newer one, asked 300 ms after the newer stream was created, past the skew allowance",
			answers: []epochAnswer{{e2, replaced.Add(time.Second)}, {e1, replaced.Add(300 * time.Millisecond)}}, stale: 1},
		{name: "the old epoch before the newer one, asked 100 ms after the newer stream was created, within the skew allowance",
			answers: []epochAnswer{{e1, replaced.Add(100 * time.Millisecond)}, {e2, replaced.Add(time.Second)}}},
		{name: "the old epoch before the newer one, asked 300 ms after the newer stream was created, past the skew allowance",
			answers: []epochAnswer{{e1, replaced.Add(300 * time.Millisecond)}, {e2, replaced.Add(time.Second)}}, stale: 1},
		{name: "no stream, then the old epoch asked after the newer stream was created",
			answers: []epochAnswer{{e2, replaced.Add(time.Second)}, {0, replaced.Add(2 * time.Second)}, {e1, replaced.Add(3 * time.Second)}}, stale: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if counted := staleAnswersCounted(tc.answers); counted != tc.stale {
				t.Fatalf("the answers %v counted %d stale answers; want %d", tc.answers, counted, tc.stale)
			}
		})
	}
}

// The witness keeps the latest send time of the requests answered with the newest epoch it has
// seen. A repeated answer of that epoch moves the time forward and never back. So when the old
// epoch answers a request sent more than staleAnswerSkew after the newer stream was created (here
// 10 s after the old one), and then a read answers the newer epoch, that stale answer is counted,
// whichever of the old epoch's answers came last.
func TestARepeatedEpochAnswerKeepsTheLatestSendTime(t *testing.T) {
	t.Parallel()
	old := time.Date(2026, 12, 28, 21, 36, 48, 123456000, time.UTC)
	replaced := old.Add(10 * time.Second)
	e1, e2 := old.UnixMicro(), replaced.UnixMicro()
	for _, tc := range []struct {
		name    string
		answers []epochAnswer
		stale   int64
	}{
		{name: "both old answers were asked before the newer stream was created",
			answers: []epochAnswer{{e1, old.Add(time.Second)}, {e1, old.Add(2 * time.Second)}, {e2, replaced.Add(time.Second)}}},
		{name: "the repeated old answer was asked later, after the newer stream was created",
			answers: []epochAnswer{{e1, old.Add(time.Second)}, {e1, replaced.Add(time.Second)}, {e2, replaced.Add(2 * time.Second)}}, stale: 1},
		{name: "the repeated old answer was asked earlier, before the newer stream was created",
			answers: []epochAnswer{{e1, replaced.Add(time.Second)}, {e1, old.Add(time.Second)}, {e2, replaced.Add(2 * time.Second)}}, stale: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if counted := staleAnswersCounted(tc.answers); counted != tc.stale {
				t.Fatalf("the answers %v counted %d stale answers; want %d", tc.answers, counted, tc.stale)
			}
		})
	}
}

// TestAStaleAnswerToARepeatedQuestionIsReported: the newer stream reaches the age of staleAnswerSkew between the first
// question, which a server without a leader answers, and the second one, which gets the old epoch.
func TestAStaleAnswerToARepeatedQuestionIsReported(t *testing.T) {
	t.Parallel()
	const asked = "test.ci-copies.asked"
	old := time.Date(2026, 12, 28, 21, 36, 48, 123456000, time.UTC)
	uri := testnats.URL(t)
	hub := testnats.Connect(t, uri)
	t.Cleanup(hub.Close)
	questions := 0
	var newer time.Time
	if _, err := hub.Subscribe(asked, func(question *nats.Msg) {
		questions++
		created, cluster := old, `{"leader":"n1"}`
		if questions == 1 {
			newer, cluster = time.Now().UTC().Add(-staleAnswerSkew), `{}`
		} else if questions > 2 {
			created = newer
		}
		_ = question.Respond([]byte(`{"created":"` + created.Format(time.RFC3339Nano) + `","config":{"name":"ENVOY_CI_COPIES"},"cluster":` + cluster + `}`))
	}); err != nil {
		t.Fatal(err)
	}
	if err := hub.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	relay := testnats.StartUnansweredRelayOn(t, uri, "$JS.API.STREAM.INFO.ENVOY_CI_COPIES")
	relay.Misdirect(0, 1<<10, asked)
	listener := testnats.Connect(t, relay.URL())
	t.Cleanup(listener.Close)
	stale := metrics.New().NewCounter(StaleEpochMetric, "test")
	identity := &CopyEpoch{logger: logging.New("test"), stale: stale}
	if err := identity.bind(testnats.Context(t), listener); err != nil || identity.Load() != old.UnixMicro() || relay.Sent() != 2 {
		t.Fatalf("the first read = epoch %d after %d questions (%v), want the old stream's %d after 2", identity.Load(), relay.Sent(), err, old.UnixMicro())
	}
	if epoch, err := identity.Read(testnats.Context(t)); err != nil || epoch <= old.UnixMicro() {
		t.Fatalf("the second read = epoch %d (%v), want the newer stream's", epoch, err)
	}
	var counted int64
	for _, sample := range stale.Samples() {
		counted += sample.Value
	}
	if counted != 1 {
		t.Fatalf("an old epoch answered to a question sent after the newer stream was created counted %d stale answers; want 1", counted)
	}
}

func TestCICopyEpochReadNamesARefusedLeaderRequest(t *testing.T) {
	t.Parallel()
	const subject = "$JS.API.STREAM.INFO.ENVOY_CI_COPIES"
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, ">")
	client, err := bus.Connect([]string{grant.URL}, bus.WithEnvironment(testnats.SeedOnly(seed)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	js, err := client.Connection().JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.AddStream(&nats.StreamConfig{Name: "ENVOY_CI_COPIES", Subjects: []string{"envoy.ci.copies.>"}})
	if err != nil {
		t.Fatal(err)
	}
	logger := logging.New("test")
	identity := OpenCopyEpoch(t.Context(), CopyEpochConfig{Start: startup.New(startup.Config{Logger: logger}), Client: client, Logger: logger})
	grant.Grant(t, "$JS.API.INFO")
	for _, held := range []bool{false, true} {
		t.Run(map[bool]string{false: "cache lock available", true: "another read holds the cache lock"}[held], func(t *testing.T) {
			if held {
				identity.mu.Lock()
				defer identity.mu.Unlock()
			}
			epoch, err := identity.Read(testnats.Context(t))
			if epoch != 0 || !errors.Is(err, bus.ErrPublishDenied) || !errors.Is(err, nats.ErrPermissionViolation) {
				t.Fatalf("the refused per-copy read = epoch %d, error %v; want no epoch and the publish refusal", epoch, err)
			}
			if named, ok := bus.RefusedPublishSubject(err); !ok || named != subject {
				t.Fatalf("the refused per-copy read = %v, want the refused subject %s", err, subject)
			}
			if cached := identity.Load(); cached != info.Created.UnixMicro() {
				t.Fatalf("the refused per-copy read replaced the cached epoch with %d", cached)
			}
		})
	}
	grant.Grant(t, ">")
	if epoch, err := identity.Read(testnats.Context(t)); err != nil || epoch != info.Created.UnixMicro() {
		t.Fatalf("the per-copy read after the grant allows it = epoch %d, error %v; want %d", epoch, err, info.Created.UnixMicro())
	}
}

func TestCICopyEpochStartKeepsStaleAnswerReporting(t *testing.T) {
	t.Parallel()
	client, err := bus.Connect([]string{testnats.URL(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	logs := &cmdtest.LockedBuffer{}
	stale := metrics.New().NewCounter(StaleEpochMetric, "test")
	logger := logging.NewWithWriter("test", logs)
	identity := OpenCopyEpoch(t.Context(), CopyEpochConfig{Start: startup.New(startup.Config{Logger: logger}), Client: client, Logger: logger, Stale: stale})
	const old, newer = int64(1798493808123456), int64(1798493818123456)
	identity.reportStale(newer, time.UnixMicro(newer).Add(time.Second))
	identity.reportStale(old, time.UnixMicro(newer).Add(2*time.Second))
	var counted int64
	for _, sample := range stale.Samples() {
		counted += sample.Value
	}
	if counted != 1 {
		t.Fatalf("the epoch opened at startup counted %d stale answers, want 1", counted)
	}
	if found := parttest.Lines(logs.String(), "CI copy stream identity: a read answered the epoch of a replaced stream", map[string]any{
		"level": "WARN", "stale_epoch": float64(old), "newer_epoch": float64(newer),
	}); len(found) != 1 {
		t.Fatalf("the epoch opened at startup did not log the replaced stream's epochs:\n%s", logs.String())
	}
}

func TestCICopyEpochStartWaitsForTheLeadersAnswer(t *testing.T) {
	t.Parallel()
	const (
		notLeader = "test.ci-copies.not-the-leader"
		leader    = "test.ci-copies.leader"
		current   = int64(1798493818123456)
	)
	info := func(created, cluster string) string {
		return `{"type":"io.nats.jetstream.api.v1.stream_info_response","created":"` + created + `","config":{"name":"ENVOY_CI_COPIES"},"cluster":` + cluster + `}`
	}
	for _, row := range []struct{ name, cluster string }{
		{name: "the first answer names no leader",
			cluster: `{"name":"envoy-nats","replicas":[{"name":"n1","current":true},{"name":"n2","current":true},{"name":"n3","current":true}]}`},
		{name: "the first answer names another peer as the leader",
			cluster: `{"name":"envoy-nats","leader":"n1","replicas":[{"name":"n1","current":true},{"name":"n3","current":true}]}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			member := testnats.Connect(t, uri)
			t.Cleanup(member.Close)
			testnats.RespondOn(t, member, notLeader, info("2026-12-28T21:36:48.123456Z", row.cluster))
			testnats.RespondOn(t, member, leader, info("2026-12-28T21:36:58.123456Z",
				`{"name":"envoy-nats","leader":"n1","replicas":[{"name":"n2","current":true},{"name":"n3","current":true}]}`))
			relay := testnats.StartUnansweredRelayOn(t, uri, "$JS.API.STREAM.INFO.ENVOY_CI_COPIES")
			relay.Misdirect(0, 1<<10, notLeader)

			logs := &cmdtest.LockedBuffer{}
			logger := logging.NewWithWriter("test", logs)
			client := parttest.ConnectOn(t, relay.URL(), logger)
			identity := &CopyEpoch{logger: logger}
			began := time.Date(2026, 12, 28, 21, 37, 0, 0, time.UTC)
			fake := clocktest.New(began)
			done := make(chan error, 1)
			step := ciCopyEpochStep(startup.New(startup.Config{Logger: logger, Fatal: func(v ...any) {
				done <- errors.New(fmt.Sprint(v...))
				runtime.Goexit()
			}}))
			step.Clock = fake
			var refused error
			go func() {
				startup.Run(step, func() (struct{}, error) {
					err := identity.bind(t.Context(), client.Connection())
					if err != nil {
						refused = err
					}
					return struct{}{}, err
				})
				done <- nil
			}()

			next := began.Add(2 * time.Second)
			testwait.UntilBeforeAnswer(t, "its wait for the next read", "the start", done, func() ([]time.Time, bool) {
				armed := fake.Armed()
				return armed, len(armed) == 1 && armed[0].Equal(next)
			})
			flush := func() {
				t.Helper()
				if err := client.Connection().FlushWithContext(testnats.Context(t)); err != nil {
					t.Fatalf("flush the start's requests through the relay: %v", err)
				}
			}
			flush()
			asked := relay.Sent()
			fake.Set(next.Add(-time.Nanosecond))
			flush()
			if epoch, sent := identity.Load(), relay.Sent(); epoch != 0 || asked == 0 || sent != asked || len(done) != 0 {
				t.Fatalf("before its next read the start holds epoch %d after %d requests, %d of them in its first read, ended %t; want no epoch, no request since its first read and a start that waits", epoch, sent, asked, len(done) != 0)
			}
			waits := parttest.Lines(logs.String(), "CI copies stream read failed; retrying", nil)
			if len(waits) != 1 || waits[0]["level"] != "WARN" || waits[0]["stream"] != "ENVOY_CI_COPIES" || waits[0]["retry_in"] != "2s" {
				t.Fatalf("the start logged %v for the refused answer, want one WARN that names ENVOY_CI_COPIES and retry_in 2s:\n%s", waits, logs.String())
			}
			if !errors.Is(refused, bus.ErrNotFromLeader) {
				t.Fatalf("the start waits on %v, want the refusal of an answer that is not the leader's", refused)
			}

			relay.Misdirect(0, 1<<10, leader)
			fake.MoveAtEachArm(t)
			if err := testwait.Receive(t, "the start to go on after the leader's answer", done); err != nil {
				t.Fatalf("the start ended on %v, want it to go on after the leader's answer", err)
			}
			if epoch := identity.Load(); epoch != current {
				t.Fatalf("the start read epoch %d, want the leader's %d", epoch, current)
			}
		})
	}
}

func TestACICopiesIdentityReadTheGrantRefusesIsNamedAndTriedAgain(t *testing.T) {
	t.Parallel()
	const subject = "$JS.API.STREAM.INFO.ENVOY_CI_COPIES"
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, ">")
	logs := &cmdtest.LockedBuffer{}
	logger := logging.NewWithWriter("test-machine", logs)
	client, err := bus.Connect([]string{grant.URL}, bus.WithEnvironment(testnats.SeedOnly(seed)), bus.WithLogger(logger.Slog()))
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	grant.Grant(t, "$JS.API.INFO")

	done := make(chan *CopyEpoch, 1)
	go func() {
		done <- OpenCopyEpoch(t.Context(), CopyEpochConfig{Start: startup.New(startup.Config{Logger: logger}), Client: client, Logger: logger})
	}()
	refusals := testwait.Until(t, "the start to name the refused read twice", func() ([]map[string]any, bool) {
		found := parttest.Lines(logs.String(), "CI copies stream refused by the NATS grant; retrying", map[string]any{
			"level": "ERROR", "stream": "ENVOY_CI_COPIES", "subject": subject, "grant": startup.WebhookListenerGrant,
		})
		return found, len(found) >= 2
	})
	for i, wait := range []string{"1s", "2s"} {
		if record := refusals[i]; record["retry_in"] != wait || !strings.Contains(fmt.Sprint(record["error"]), "Permissions Violation") {
			t.Fatalf("refusal %d = %v, want retry_in %s and the server's violation", i+1, record, wait)
		}
	}
	grant.Grant(t, subject)
	if _, ok := testwait.Within(done, 30*time.Second); !ok {
		t.Fatalf("the start did not go on within 30 s of the grant that allows its read:\n%s", logs.String())
	}
}
