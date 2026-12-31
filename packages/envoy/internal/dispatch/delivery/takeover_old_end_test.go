package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const pastServerClocks = 10 * time.Second

type threeCopies struct {
	url string

	mu         sync.Mutex
	last       uint64
	answeredIn time.Duration
	laterFrom  uint64
	laterAt    time.Time
	handled    *uint64
	reading    func()
}

func startThreeCopies(t *testing.T, target string) *threeCopies {
	t.Helper()
	s := &threeCopies{url: target, laterFrom: math.MaxUint64}
	conn, ctx := testnats.Connect(t, target), testnats.Context(t)
	t.Cleanup(conn.Close)
	for _, question := range []struct {
		subject, asked string
		change         func(request []byte, answer map[string]any) error
	}{
		{"$JS.API.STREAM.INFO." + testnatsstream.NotificationsStream, "test.copies.state", s.state},
		{"$JS.API.STREAM.MSG.GET." + testnatsstream.NotificationsStream, "test.copies.message", s.message},
		{"$JS.API.CONSUMER.INFO." + testnatsstream.NotificationsStream + "." + consumernames.DispatchDeliveryDurable, "test.copies.consumer", s.consumer},
	} {
		if _, err := conn.Subscribe(question.asked, func(request *natsgo.Msg) {
			reply, err := conn.RequestWithContext(ctx, question.subject, request.Data)
			if err != nil {
				return
			}
			var answer map[string]any
			if err := json.Unmarshal(reply.Data, &answer); err != nil {
				t.Errorf("read the server's answer on %s: %v", question.subject, err)
				return
			}
			if err := question.change(request.Data, answer); err != nil {
				t.Errorf("change the server's answer on %s: %v", question.subject, err)
				return
			}
			data, err := json.Marshal(answer)
			if err != nil {
				t.Errorf("encode the answer on %s: %v", question.subject, err)
				return
			}
			_ = request.Respond(data)
		}); err != nil {
			t.Fatalf("subscribe the stand-in for %s: %v", question.subject, err)
		}
		relay := testnats.StartUnansweredRelayOn(t, s.url, question.subject)
		relay.Misdirect(0, math.MaxInt, question.asked)
		s.url = relay.URL()
	}
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatalf("flush the stand-in for the stream of three copies: %v", err)
	}
	return s
}

func (s *threeCopies) nameEnd(last uint64, answeredIn time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.last, s.answeredIn = last, answeredIn
}

func (s *threeCopies) nameTrueEnd() { s.nameEnd(0, pastServerClocks) }

func (s *threeCopies) storeLaterFrom(seq uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.laterFrom, s.laterAt = seq, time.Now().Add(pastServerClocks)
}

func (s *threeCopies) beforeEachMessageRead(hook func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reading = hook
}

func (s *threeCopies) nameHandled(last uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.handled = &last
}

func shifted(value any, by time.Duration) (string, error) {
	text, _ := value.(string)
	at, err := time.Parse(time.RFC3339Nano, text)
	return at.Add(by).Format(time.RFC3339Nano), err
}

func (s *threeCopies) state(_ []byte, answer map[string]any) (err error) {
	config, named := answer["config"].(map[string]any)
	state, held := answer["state"].(map[string]any)
	if !named || !held {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	config["num_replicas"] = 3
	if s.last != 0 {
		state["last_seq"] = s.last
	}
	answer["ts"], err = shifted(answer["ts"], s.answeredIn)
	return err
}

func (s *threeCopies) message(request []byte, answer map[string]any) error {
	message, held := answer["message"].(map[string]any)
	var asked struct {
		Seq uint64 `json:"seq"`
	}
	if !held || json.Unmarshal(request, &asked) != nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reading != nil {
		s.reading()
	}
	if asked.Seq >= s.laterFrom {
		message["time"] = s.laterAt.Format(time.RFC3339Nano)
	}
	return nil
}

func (s *threeCopies) consumer(_ []byte, answer map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, found := answer["delivered"]; found && s.handled != nil {
		for _, count := range []string{"delivered", "ack_floor"} {
			answer[count] = map[string]any{"consumer_seq": *s.handled, "stream_seq": *s.handled}
		}
	}
	return nil
}

func recordPosition(t *testing.T, ctx context.Context, pool *store.Pool, start uint64) {
	t.Helper()
	hold, err := duty.TryHold(ctx, deliveryTestLeases(t, pool), intakeHoldName(consumernames.DispatchDeliveryDurable), uuid.New(), duty.HoldOptions{
		TTL: intakeHoldTTL, Renew: intakeHoldRenew, Margin: intakeHoldMargin, Token: intakeHoldToken{subject: "former", start: start}.String(),
	})
	if err != nil || hold == nil {
		t.Fatalf("record the queue's position %d: hold %v, %v", start, hold, err)
	}
	if err := hold.Lapse(ctx); err != nil {
		t.Fatalf("let the queue's hold lapse: %v", err)
	}
}

func recordedStart(t *testing.T, ctx context.Context, pool *store.Pool) uint64 {
	t.Helper()
	token, _, err := duty.HoldToken(ctx, pool, intakeHoldName(consumernames.DispatchDeliveryDurable))
	if err != nil {
		t.Fatalf("read the hold's token: %v", err)
	}
	return parseIntakeHoldToken(token).start
}

func deliveryDurable(t *testing.T, client *envoybustest.Client) *natsgo.ConsumerInfo {
	t.Helper()
	info, err := client.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
	if errors.Is(err, natsgo.ErrConsumerNotFound) {
		return nil
	}
	if err != nil {
		t.Fatalf("read the delivery durable: %v", err)
	}
	return info
}

func errorLines(records []map[string]any, name string, fields map[string]uint64) int {
	return len(slices.DeleteFunc(slices.Clone(records), func(record map[string]any) bool {
		if record["level"] != "ERROR" || record["name"] != name && record["durable"] != name {
			return true
		}
		for field, want := range fields {
			if record[field] != float64(want) {
				return true
			}
		}
		return false
	}))
}

func TestATakeOverThatReadsAnOldEndOfTheStreamGoesOnAtItsPositionOnceTheTrueEndIsNamed(t *testing.T) {
	t.Parallel()
	for _, deleted := range []bool{false, true} {
		t.Run(fmt.Sprintf("consumer deleted=%t", deleted), func(t *testing.T) {
			t.Parallel()
			ackWaitPastTheRun(t)
			logs := captureIntakeLogs(t)
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			publisher := intakeTestClient(t)
			const acknowledged, waiting = 5, 4
			durablePartWayThrough(t, ctx, publisher, acknowledged, waiting)
			found := deliveryDurable(t, publisher)
			position, recorded := found.AckFloor.Stream+1, uint64(0)
			if deleted {
				recorded = position
				recordPosition(t, ctx, pool, position)
				if err := publisher.JS().DeleteConsumer(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable); err != nil {
					t.Fatalf("delete the durable: %v", err)
				}
			}
			copies := startThreeCopies(t, testnats.URL(t))
			process := newTakeOverProcess(t, pool, copies.url)

			for i, answeredIn := range []time.Duration{0, pastServerClocks} {
				copies.nameEnd(2, answeredIn)
				process.intake.attempt(ctx)
				if process.delivers() != "" {
					t.Fatalf("take-over %d on the old end 2 delivers from %s, want no delivery before the true end is named", i+1, consumerState(publisher))
				}
				if got := deliveryDurable(t, publisher); (got == nil) != deleted || got != nil && !got.Created.Equal(found.Created) {
					t.Fatalf("take-over %d on the old end 2 changed the consumer: %s", i+1, consumerState(publisher))
				}
				if got := recordedStart(t, ctx, pool); got != recorded {
					t.Fatalf("take-over %d on the old end 2 recorded the start %d, want %d as before it", i+1, got, recorded)
				}
			}
			if got := errorLines(logs(), consumernames.DispatchDeliveryDurable, map[string]uint64{"start_seq": position, "stream_last_seq": 2}); got != 1 {
				t.Errorf("two take-overs on an old end within %s wrote %d ERROR lines that name the position %d and the end 2, want 1: %v", standbyLogEvery, got, position, logs())
			}

			copies.nameTrueEnd()
			process.intake.attempt(ctx)
			created := deliveryDurable(t, publisher)
			if created == nil || !created.PushBound || created.Config.OptStartSeq != position {
				t.Fatalf("once the true end was named the take-over left the consumer %+v, want it bound from the position %d", created, position)
			}
			awaitEverythingAcknowledged(t, publisher)
			if got := deliveryDurable(t, publisher).Delivered.Consumer; got != waiting {
				t.Errorf("the consumer created at %d delivered %d messages, want the %d that were not handled", position, got, waiting)
			}
		})
	}
}

func TestATakeOverAfterARealLossStartsAtTheFirstMessageOfTheStream(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		copies int
		grows  bool
	}{
		{name: "one copy", copies: 1},
		{name: "three copies, whose end stays below the position", copies: 3},
		{name: "three copies, whose end passes the position before the next attempt", copies: 3, grows: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ackWaitPastTheRun(t)
			logs := captureIntakeLogs(t)
			pool, ctx := deliveryTestPool(t)
			publisher, position := streamCreatedAgain(t, ctx, pool)
			natsURL := testnats.URL(t)
			var copies *threeCopies
			if row.copies > 1 {
				copies = startThreeCopies(t, natsURL)
				natsURL = copies.url
			}
			process := newTakeOverProcess(t, pool, natsURL)
			process.intake.attempt(ctx)
			if row.copies > 1 {
				if process.delivers() != "" || recordedStart(t, ctx, pool) != position {
					t.Fatalf("the first take-over after the loss delivers from %q with the recorded start %d, want nothing changed before a second answer", process.delivers(), recordedStart(t, ctx, pool))
				}
				copies.storeLaterFrom(1)
				if row.grows {
					passPosition(t, publisher, position)
				}
				process.intake.attempt(ctx)
			}
			created := deliveryDurable(t, publisher)
			if created == nil || !created.PushBound || created.Config.OptStartSeq != 1 {
				t.Fatalf("after the loss the take-over left the consumer %+v, want it bound from the stream's first message: %v", created, logs())
			}
			awaitEverythingAcknowledged(t, publisher)
			if got, want := deliveryDurable(t, publisher).Delivered.Consumer, streamLastSeq(t, publisher); got != want {
				t.Errorf("the consumer delivered %d messages, want each of the %d stored since the loss", got, want)
			}
			if got := errorLines(logs(), consumernames.DispatchDeliveryDurable, map[string]uint64{"start_seq": position, "created_at": 1}); got != 1 {
				t.Errorf("the take-over wrote %d ERROR lines that name the position %d and the chosen start 1, want 1: %v", got, position, logs())
			}
		})
	}
}

func streamCreatedAgain(t *testing.T, ctx context.Context, pool *store.Pool) (publisher *envoybustest.Client, position uint64) {
	t.Helper()
	seedDeliverySettings(t, ctx, pool)
	publisher = intakeTestClient(t)
	const handled, since = 12, 2
	for number := 1; number <= handled; number++ {
		position = publishMergedPullRequest(t, publisher, number) + 1
	}
	recordPosition(t, ctx, pool, position)
	if err := publisher.JS().DeleteStream(testnatsstream.NotificationsStream); err != nil {
		t.Fatalf("delete the stream: %v", err)
	}
	envoybustest.ProvisionStream(t, []string{testnats.URL(t)}, testnatsstream.Settings{})
	for number := 1; number <= since; number++ {
		publishMergedPullRequest(t, publisher, 100+number)
	}
	if last := streamLastSeq(t, publisher); last != since {
		t.Fatalf("control: the stream created again ends at %d, want %d", last, since)
	}
	return publisher, position
}

func passPosition(t *testing.T, publisher *envoybustest.Client, position uint64) {
	t.Helper()
	for number := 200; publishMergedPullRequest(t, publisher, number) <= position; number++ {
	}
}

func TestAStartChosenAfterARealLossOutlivesTheAttemptWhoseCreateFails(t *testing.T) {
	t.Parallel()
	ackWaitPastTheRun(t)
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	publisher, position := streamCreatedAgain(t, ctx, pool)
	copies := startThreeCopies(t, testnats.URL(t))
	var failing atomic.Bool
	failing.Store(true)
	failCreatesWhile(t, failing.Load)
	process := newTakeOverProcess(t, pool, copies.url)
	holdClock := fakeIntakeClock()
	process.intake.holdClock, process.intake.leases = holdClock, dayLongHoldRows{process.intake.leases}
	retrying := func(*heldDurable, time.Duration) { holdClock.Advance(takeOverFinishWithin) }
	tuningFor(t).retrying.Store(&retrying)

	process.intake.attempt(ctx)
	copies.storeLaterFrom(1)
	passPosition(t, publisher, position)
	process.intake.attempt(ctx)
	if !createGivenUp(logs) || deliveryDurable(t, publisher) != nil {
		t.Fatalf("control: the attempt that chose the start did not give its create up: %s, %v", consumerState(publisher), logs())
	}
	if got := errorLines(logs(), consumernames.DispatchDeliveryDurable, map[string]uint64{"start_seq": position, "created_at": 1}); got != 1 {
		t.Errorf("the failed attempt wrote %d ERROR lines that name the position %d and the chosen start 1, want 1: %v", got, position, logs())
	}
	failing.Store(false)
	process.intake.stop(testwait.Context(t))

	next := newTakeOverProcess(t, pool, testnats.URL(t))
	next.intake.attempt(ctx)
	created := deliveryDurable(t, publisher)
	if next.delivers() == "" || created == nil || created.Config.OptStartSeq != 1 {
		t.Fatalf("the next process left the consumer %+v, want it created at the start 1 that the failed attempt chose: %v", created, logs())
	}
	awaitEverythingAcknowledged(t, publisher)
	if got, want := deliveryDurable(t, publisher).Delivered.Consumer, streamLastSeq(t, publisher); got != want {
		t.Errorf("the next process was delivered %d messages, want each of the %d stored since the loss", got, want)
	}
}

func unboundDeliveryDurable(t *testing.T, publisher *envoybustest.Client, start uint64) *natsgo.ConsumerInfo {
	t.Helper()
	config := startingAt(deliveryConsumerConfig(tuningFor(t)), start)
	info, err := publisher.JS().AddConsumer(testnatsstream.NotificationsStream, &config)
	if err != nil {
		t.Fatalf("create the delivery durable at %d: %v", start, err)
	}
	return info
}

func TestAStartChosenAfterARealLossOutlivesTheAttemptWhoseDeleteFails(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		ownStart uint64
		next     bool
	}{
		{name: "the same process tries again", ownStart: 1},
		{name: "the next process tries again", ownStart: 3, next: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ackWaitPastTheRun(t)
			logs := captureIntakeLogs(t)
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			publisher := intakeTestClient(t)
			const handled, since = 12, 3
			for number := 1; number <= since; number++ {
				publishMergedPullRequest(t, publisher, number)
			}
			found := unboundDeliveryDurable(t, publisher, row.ownStart)
			copies := startThreeCopies(t, testnats.URL(t))
			copies.nameHandled(handled)
			deletes := testnats.StartUnansweredRelayOn(t, copies.url, "$JS.API.CONSUMER.DELETE."+testnatsstream.NotificationsStream+"."+consumernames.DispatchDeliveryDurable)
			deletes.Misdirect(0, math.MaxInt, "test.copies.nobody")
			process := newTakeOverProcess(t, pool, deletes.URL())
			holdClock := fakeIntakeClock()
			process.intake.holdClock, process.intake.leases = holdClock, dayLongHoldRows{process.intake.leases}
			retrying := func(d *heldDurable, _ time.Duration) {
				if d == &process.intake.heldDurable {
					holdClock.Advance(takeOverFinishWithin)
				}
			}
			tuningFor(t).retrying.Store(&retrying)

			process.intake.attempt(ctx)
			copies.storeLaterFrom(1)
			process.intake.attempt(ctx)
			if got := deliveryDurable(t, publisher); got == nil || !got.Created.Equal(found.Created) || deletes.Sent() == 0 || recordedStart(t, ctx, pool) != 1 {
				t.Fatalf("control: the attempt that chose the start sent %d deletes, recorded the start %d and left %s; want its delete failed, the start 1 recorded and the consumer in place: %v",
					deletes.Sent(), recordedStart(t, ctx, pool), consumerState(publisher), logs())
			}
			deletes.Misdirect(0, 0, "")
			passPosition(t, publisher, handled+1)
			if row.next {
				process.intake.stop(testwait.Context(t))
				process = newTakeOverProcess(t, pool, copies.url)
			}
			process.intake.attempt(ctx)
			created := deliveryDurable(t, publisher)
			if process.delivers() == "" || created == nil || created.Created.Equal(found.Created) || created.Config.OptStartSeq != 1 {
				t.Fatalf("the attempt after the failed delete left the consumer %+v, want a new one at the chosen start 1: %v", created, logs())
			}
			awaitEverythingAcknowledged(t, publisher)
			if got, want := deliveryDurable(t, publisher).Delivered.Consumer, streamLastSeq(t, publisher); got != want {
				t.Errorf("the new consumer delivered %d messages, want each of the %d stored since the loss", got, want)
			}
			if row.next {
				return
			}
			letGo(t, ctx, publisher, process)
			process.intake.attempt(ctx)
			if again := deliveryDurable(t, publisher); process.delivers() == "" || again == nil || again.Config.OptStartSeq != handled+1 {
				t.Errorf("the process's later take-over, with the messages up to %d handled again, left the consumer %+v, want it created right after them: %v", handled, again, logs())
			}
		})
	}
}

func TestAStartAtTheStreamsEndOutlivesTheAttemptWhoseCreateFails(t *testing.T) {
	t.Parallel()
	ackWaitPastTheRun(t)
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	publisher := intakeTestClient(t)
	want := publishMergedPullRequest(t, publisher, 1) + 1
	var failing atomic.Bool
	failing.Store(true)
	failCreatesWhile(t, failing.Load)
	process := newTakeOverProcess(t, pool, testnats.URL(t))
	holdClock := fakeIntakeClock()
	process.intake.holdClock, process.intake.leases = holdClock, dayLongHoldRows{process.intake.leases}
	retrying := func(*heldDurable, time.Duration) { holdClock.Advance(takeOverFinishWithin) }
	tuningFor(t).retrying.Store(&retrying)
	process.intake.attempt(ctx)
	if !createGivenUp(logs) || deliveryDurable(t, publisher) != nil {
		t.Fatalf("control: the first attempt did not give its create up: %s, %v", consumerState(publisher), logs())
	}
	failing.Store(false)
	process.intake.stop(testwait.Context(t))
	publishMergedPullRequest(t, publisher, 2)

	next := newTakeOverProcess(t, pool, testnats.URL(t))
	next.intake.attempt(ctx)
	created := deliveryDurable(t, publisher)
	if next.delivers() == "" || created == nil || created.Config.OptStartSeq != want {
		t.Fatalf("the next process left the consumer %+v, want it created at %d, the stream's end at the failed attempt: %v", created, want, logs())
	}
	awaitEverythingAcknowledged(t, publisher)
	if got := deliveryDurable(t, publisher).Delivered.Consumer; got != 1 {
		t.Errorf("the next process was delivered %d messages, want the 1 published after the failed attempt", got)
	}
}

func TestATakeOverOfAConsumerWhoseAnswerShowsNoDeliveryStartsAtTheConsumersOwnStart(t *testing.T) {
	t.Parallel()
	ackWaitPastTheRun(t)
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	publisher := intakeTestClient(t)
	const owed = 2
	for number := 1; number <= 5; number++ {
		publishMergedPullRequest(t, publisher, number)
	}
	own := streamLastSeq(t, publisher) - owed + 1
	found := unboundDeliveryDurable(t, publisher, own)
	copies := startThreeCopies(t, testnats.URL(t))
	copies.nameHandled(0)
	process := newTakeOverProcess(t, pool, copies.url)
	process.intake.attempt(ctx)
	created := deliveryDurable(t, publisher)
	if process.delivers() == "" || created == nil || created.Created.Equal(found.Created) || created.Config.OptStartSeq != own {
		t.Fatalf("the take-over with no recorded start left the consumer %+v, want a new one at the start %d of the one it found: %v", created, own, logs())
	}
	awaitEverythingAcknowledged(t, publisher)
	if got := deliveryDurable(t, publisher).Delivered.Consumer; got != owed {
		t.Errorf("the new consumer delivered %d messages, want the %d from the start %d on", got, owed, own)
	}
}

func letGo(t *testing.T, ctx context.Context, publisher *envoybustest.Client, process *takeOverAttempt) {
	t.Helper()
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	process.intake.StopDelivering(stopped)
	process.intake.subject = ""
	waitFor(t, func() bool { return !deliveryDurable(t, publisher).PushBound }, func() string {
		return "the process never let its consumer go: " + consumerState(publisher)
	})
}

type openQueue struct {
	publisher *envoybustest.Client
	copies    *threeCopies
	process   *takeOverAttempt
	position  uint64
	answer    func()
}

func queueWithAnOpenMessage(t *testing.T, ctx context.Context) *openQueue {
	t.Helper()
	pool, _ := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	q := &openQueue{publisher: intakeTestClient(t)}
	const acknowledged, open = 5, 6
	durablePartWayThrough(t, ctx, q.publisher, acknowledged, 1)
	q.position = deliveryDurable(t, q.publisher).AckFloor.Stream + 1
	q.copies = startThreeCopies(t, testnats.URL(t))
	q.process = newTakeOverProcess(t, pool, q.copies.url)
	fake := newFakeGitHub(t)
	held := make(chan struct{})
	q.answer = sync.OnceFunc(func() { close(held) })
	fake.handle("GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("number") == fmt.Sprint(open) {
			select {
			case <-held:
			case <-r.Context().Done():
			}
		}
		w.WriteHeader(http.StatusNotFound)
	})
	q.process.intake.github = fake.newHoldingClient()
	t.Cleanup(q.answer)
	return q
}

func (q *openQueue) handlePastTheOpenMessage(t *testing.T, ctx context.Context) (last *natsgo.ConsumerInfo) {
	t.Helper()
	var end uint64
	for number := 100; number < 100+3*intakeMaxAckPending; number++ {
		end = publishMergedPullRequest(t, q.publisher, number)
	}
	handled := func() bool {
		info := deliveryDurable(t, q.publisher)
		return info != nil && info.Delivered.Stream == end && info.NumAckPending == 1 && info.AckFloor.Stream == q.position-1
	}
	waitFor(t, handled, func() string {
		return fmt.Sprintf("the process has not handled each message past the open one at %d: %s", q.position, consumerState(q.publisher))
	})
	letGo(t, ctx, q.publisher, q.process)
	return deliveryDurable(t, q.publisher)
}

func TestAProcessThatWaitedOutAnOldEndKeepsItsConsumerAtTheNextOne(t *testing.T) {
	t.Parallel()
	ackWaitPastTheRun(t)
	logs, ctx := captureIntakeLogs(t), testwait.Context(t)
	q := queueWithAnOpenMessage(t, ctx)
	q.copies.nameEnd(2, 0)
	q.process.intake.attempt(ctx)
	q.copies.nameEnd(0, 0)
	q.process.intake.attempt(ctx)
	if kept := deliveryDurable(t, q.publisher); kept == nil || kept.Config.OptStartSeq != q.position {
		t.Fatalf("control: the process that waited out the old end left the consumer %+v, want it created at %d", kept, q.position)
	}
	q.copies.storeLaterFrom(q.position + 1)
	kept := q.handlePastTheOpenMessage(t, ctx)

	q.copies.nameEnd(q.position+2, pastServerClocks)
	q.process.intake.attempt(ctx)
	if q.process.delivers() != "" {
		t.Fatalf("the take-over on an old end among the handled messages delivers from %q, want nothing changed: %v", q.process.delivers(), logs())
	}
	q.copies.nameTrueEnd()
	q.process.intake.attempt(ctx)
	after := deliveryDurable(t, q.publisher)
	if q.process.delivers() == "" || after == nil || !after.PushBound || !after.Created.Equal(kept.Created) {
		t.Fatalf("the take-over left the consumer %+v, want the one created at %s kept: %v", after, kept.Created, logs())
	}
	if again := after.Delivered.Consumer - kept.Delivered.Consumer; again > 1 {
		t.Errorf("the take-over had %d messages delivered again, want the open one alone: %s", again, consumerState(q.publisher))
	}
}

func TestATakeOverAfterALossPastItsPositionHandsOutEachMessageStoredSince(t *testing.T) {
	t.Parallel()
	ackWaitPastTheRun(t)
	logs, ctx := captureIntakeLogs(t), testwait.Context(t)
	q := queueWithAnOpenMessage(t, ctx)
	q.process.intake.attempt(ctx)
	before := q.handlePastTheOpenMessage(t, ctx)
	handed, end := before.Delivered.Stream, q.position+2

	q.copies.nameEnd(end, 0)
	q.process.intake.attempt(ctx)
	if got := deliveryDurable(t, q.publisher); q.process.delivers() != "" || got == nil || !got.Created.Equal(before.Created) {
		t.Fatalf("the take-over on the end %d, before the last message %d that the consumer was handed, left %s, want nothing changed: %v", end, handed, consumerState(q.publisher), logs())
	}
	q.copies.storeLaterFrom(end + 1)
	q.copies.nameTrueEnd()
	q.process.intake.attempt(ctx)
	created := deliveryDurable(t, q.publisher)
	if created == nil || !created.PushBound || created.Created.Equal(before.Created) || created.Config.OptStartSeq != q.position {
		t.Fatalf("after the loss the take-over left the consumer %+v, want a new one at the position %d: %v", created, q.position, logs())
	}
	if got := errorLines(logs(), consumernames.DispatchDeliveryDurable, map[string]uint64{"handed_seq": handed, "created_at": q.position}); got != 1 {
		t.Errorf("the take-over wrote %d ERROR lines that name the last message %d it was handed and the chosen start %d, want 1: %v", got, handed, q.position, logs())
	}
	q.answer()
	awaitEverythingAcknowledged(t, q.publisher)
	if got, want := deliveryDurable(t, q.publisher).Delivered.Consumer, handed-q.position+1; got < want {
		t.Errorf("the new consumer delivered %d messages, want each of the %d from the position on, those stored since the loss among them", got, want)
	}
}

func (r *ciRig) throughThreeCopies() *threeCopies {
	r.t.Helper()
	copies := startThreeCopies(r.t, r.url)
	r.url = copies.url
	return copies
}

func (r *ciRig) newLane(durable string) (*CIIntake, *envoybustest.Client) {
	r.t.Helper()
	client := r.connectIntake()
	r.t.Cleanup(client.Close)
	intake := newCILane(r.tuning, client, r.pool, deliveryTestLeases(r.t, r.pool), r.registry, testnatsstream.NotificationsStream, durable, durable)
	met := metrics.New()
	intake.metrics = registerCIIntakeMetrics(met, intake.heldCount, func() map[string]int { return nil })
	intake.windowFailures = ciIntakeWindowFailures(met)
	return intake, client
}

func (r *ciRig) lanePosition(durable string) ciPosition {
	r.t.Helper()
	position, err := readCIPosition(r.t.Context(), r.pool, durable, false)
	if err != nil {
		r.t.Fatalf("read the position %s: %v", durable, err)
	}
	return position
}

func (r *ciRig) moveNotificationsPosition(to uint64) {
	r.t.Helper()
	if _, err := r.pool.Exec(context.Background(), `update ci_event_positions set fetched_seq = $2, last_applied_seq = $2 where durable = $1`,
		cievidence.NotificationsDurable, int64(to)); err != nil {
		r.t.Errorf("move the position to %d: %v", to, err)
	}
}

func (r *ciRig) laneDurable(durable string) *natsgo.ConsumerInfo {
	r.t.Helper()
	info, err := r.js.ConsumerInfo(testnatsstream.NotificationsStream, durable)
	if errors.Is(err, natsgo.ErrConsumerNotFound) {
		return nil
	}
	if err != nil {
		r.t.Fatalf("read %s: %v", durable, err)
	}
	return info
}

const repairOfARead = `{"repair":true,"kind":"check_run","repo":"octo-org/octo-repo","reason":"read_failed","status":502}`

func notificationsLaneWithoutItsDurable(t *testing.T, calls *recordingCI) (r *ciRig, handled uint64) {
	t.Helper()
	r = newCIRig(t, recordingRegistry(calls), ciRigOptions{noDurable: true})
	r.standIn()
	for i := range 3 {
		handled = r.publishDelivery(contracts.GithubCIRepair, fmt.Sprintf("handled-%d", i), repairOfARead)
	}
	lane, stop := r.startLane(cievidence.NotificationsDurable)
	created := testwait.Until(t, "the lane to create its durable", func() (*natsgo.ConsumerInfo, bool) {
		info := r.laneDurable(cievidence.NotificationsDurable)
		return info, info != nil
	})
	r.awaitLane(lane, handled, created.Created)
	stop()
	if err := r.js.DeleteConsumer(testnatsstream.NotificationsStream, cievidence.NotificationsDurable); err != nil {
		t.Fatalf("delete the lane's durable: %v", err)
	}
	return r, handled
}

func TestACIIntakeThatReadsAnOldEndOfTheStreamGoesOnAtItsPositionOnceTheTrueEndIsNamed(t *testing.T) {
	t.Parallel()
	calls := &recordingCI{}
	r, handled := notificationsLaneWithoutItsDurable(t, calls)
	last := r.publishDelivery(contracts.GithubCIRepair, "waiting", repairOfARead)
	before := r.lanePosition(cievidence.NotificationsDurable)
	copies := r.throughThreeCopies()
	lane, client := r.newLane(cievidence.NotificationsDurable)
	for i, answeredIn := range []time.Duration{0, pastServerClocks} {
		copies.nameEnd(1, answeredIn)
		if err := lane.ensureCIDurable(t.Context()); !errors.Is(err, errOldEnd) {
			t.Fatalf("take-over %d of the CI intake on the old end 1 = %v, want %v", i+1, err, errOldEnd)
		}
		if info, position := r.laneDurable(cievidence.NotificationsDurable), r.lanePosition(cievidence.NotificationsDurable); info != nil || position != before {
			t.Fatalf("take-over %d on the old end 1 left the consumer %+v and the position %+v, want no consumer and %+v", i+1, info, position, before)
		}
	}
	if got := errorLines(loggedRecords(r.logs), cievidence.NotificationsDurable, map[string]uint64{"fetched_seq": handled, "stream_last_seq": 1}); got != 1 {
		t.Errorf("two take-overs on an old end within %s wrote %d ERROR lines that name the position %d and the end 1, want 1: %s", standbyLogEvery, got, handled, r.logs.String())
	}
	copies.nameTrueEnd()
	r.run(lane, client)
	created := testwait.Until(t, "the CI intake to create its durable again", func() (*natsgo.ConsumerInfo, bool) {
		info := r.laneDurable(cievidence.NotificationsDurable)
		return info, info != nil
	})
	if created.Config.OptStartSeq != handled+1 {
		t.Fatalf("the CI intake created its durable at %d, want %d, right after the last message it handled", created.Config.OptStartSeq, handled+1)
	}
	r.awaitLane(lane, last, created.Created)
	if got := calls.count(); got != 4 {
		t.Errorf("the CI intake applied %d messages, want the three before the durable was lost and the one that waited, each once", got)
	}
}

func TestACIIntakeAfterARealLossStartsAtTheFirstMessageOfTheStream(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		grows, fails bool
	}{
		{name: "whose end stays below the position"},
		{name: "whose end passes the position before the next attempt", grows: true},
		{name: "whose create fails once the start is chosen", grows: true, fails: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			calls := &recordingCI{}
			r, held := notificationsLaneWithoutItsDurable(t, calls)
			const fetched = 9
			r.moveNotificationsPosition(fetched)
			direct, copies := r.url, r.throughThreeCopies()
			lane, client := r.newLane(cievidence.NotificationsDurable)
			if err := lane.ensureCIDurable(t.Context()); !errors.Is(err, errOldEnd) || r.laneDurable(cievidence.NotificationsDurable) != nil {
				t.Fatalf("the first take-over after the loss = %v, want %v and nothing changed before a second answer: %s", err, errOldEnd, r.logs.String())
			}
			copies.storeLaterFrom(1)
			last := held
			for i := 0; i == 0 || row.grows && last <= fetched; i++ {
				last = r.publishDelivery(contracts.GithubCIRepair, fmt.Sprintf("since-%d", i), repairOfARead)
			}
			if row.fails {
				refused := errors.New("the test refuses the create: the server answered 503")
				refuse := func() error { return refused }
				r.tuning.beforeCreate.Store(&refuse)
				ctx := t.Context()
				hold, err := duty.TryHold(ctx, lane.leases, intakeHoldName(lane.positionKey), lane.holder, duty.HoldOptions{
					TTL: intakeHoldTTL, Renew: intakeHoldRenew, Margin: intakeHoldMargin,
				})
				if err != nil || hold == nil {
					t.Fatalf("take the intake's hold before the refused create: hold %v, error %v", hold, err)
				}
				takeoverErr := lane.ensureCIDurable(ctx)
				if err := hold.Release(ctx); err != nil {
					t.Fatalf("release the intake's hold after the refused create: %v", err)
				}
				if !errors.Is(takeoverErr, refused) {
					t.Fatalf("control: the take-over whose create is refused = %v, want %v", takeoverErr, refused)
				}
			}
			said := func() int {
				return errorLines(loggedRecords(r.logs), cievidence.NotificationsDurable, map[string]uint64{"fetched_seq": fetched, "start_seq": 1})
			}
			if row.fails {
				if got := said(); got != 1 {
					t.Errorf("the failed attempt wrote %d ERROR lines that name the position %d and the chosen start 1, want 1: %s", got, fetched, r.logs.String())
				}
				r.tuning.beforeCreate.Store(nil)
				r.url = direct
				lane, client = r.newLane(cievidence.NotificationsDurable)
			}
			applied := calls.count()
			r.run(lane, client)
			created := testwait.Until(t, "the CI intake to create its durable again", func() (*natsgo.ConsumerInfo, bool) {
				info := r.laneDurable(cievidence.NotificationsDurable)
				return info, info != nil
			})
			if created.Config.OptStartSeq != 1 {
				t.Fatalf("after the loss the CI intake created its durable at %d, want the stream's first message", created.Config.OptStartSeq)
			}
			r.awaitLane(lane, last, created.Created)
			if got := calls.count() - applied; got != int(last-held) {
				t.Errorf("the CI intake applied %d messages, want each of the %d stored since the loss", got, last-held)
			}
			if got := said(); got != 1 {
				t.Errorf("the CI intake wrote %d ERROR lines that name the position %d and the chosen start 1, want 1: %s", got, fetched, r.logs.String())
			}
		})
	}
}

func TestACIIntakeKeepsItsHoldUntilItKnowsWhetherTheStreamLostMessages(t *testing.T) {
	t.Parallel()
	calls := &recordingCI{}
	r, held := notificationsLaneWithoutItsDurable(t, calls)
	const fetched = 9
	r.moveNotificationsPosition(fetched)
	copies := r.throughThreeCopies()
	quick, slow := r.tuning, newCIIntakeTuning()
	slow.fetchWait, slow.bindEvery, slow.log = quick.fetchWait, 2*time.Second, quick.log
	r.tuning = slow
	first, firstClient := r.newLane(cievidence.NotificationsDurable)
	r.tuning = quick
	applied := calls.count()
	r.run(first, firstClient)
	testwait.Until(t, "the first process to read the end before its position", func() (int, bool) {
		said := errorLines(loggedRecords(r.logs), cievidence.NotificationsDurable, map[string]uint64{"fetched_seq": fetched, "stream_last_seq": held})
		return said, said == 1
	})
	copies.storeLaterFrom(1)
	last := held
	for i := 0; last <= fetched; i++ {
		last = r.publishDelivery(contracts.GithubCIRepair, fmt.Sprintf("since-%d", i), repairOfARead)
	}
	second, secondClient := r.newLane(cievidence.NotificationsDurable)
	r.run(second, secondClient)
	created := testwait.Until(t, "one of the two processes to create the durable", func() (*natsgo.ConsumerInfo, bool) {
		info := r.laneDurable(cievidence.NotificationsDurable)
		return info, info != nil
	})
	if created.Config.OptStartSeq != 1 {
		t.Fatalf("with a second process that saw no end before the position, the durable was created at %d, want the stream's first message: %s", created.Config.OptStartSeq, r.logs.String())
	}
	r.awaitLane(first, last, created.Created)
	if got := calls.count() - applied; got != int(last-held) {
		t.Errorf("the two processes applied %d messages, want each of the %d stored since the loss", got, last-held)
	}
}

func TestACIIntakeWhosePositionMovedSinceItsReadChangesNothing(t *testing.T) {
	t.Parallel()
	r, _ := notificationsLaneWithoutItsDurable(t, &recordingCI{})
	const fetched, next = 9, 12
	r.moveNotificationsPosition(fetched)
	copies := r.throughThreeCopies()
	lane, _ := r.newLane(cievidence.NotificationsDurable)
	if err := lane.ensureCIDurable(t.Context()); !errors.Is(err, errOldEnd) {
		t.Fatalf("control: the first take-over after the loss = %v, want %v", err, errOldEnd)
	}
	copies.storeLaterFrom(1)
	copies.beforeEachMessageRead(func() { r.moveNotificationsPosition(next) })
	err := lane.ensureCIDurable(t.Context())
	if info, position := r.laneDurable(cievidence.NotificationsDurable), r.lanePosition(cievidence.NotificationsDurable); err == nil || info != nil || position.fetchedSeq != next || position.lastAppliedSeq != next {
		t.Fatalf("the take-over whose position the next holder moved to %d = %v, and left the consumer %+v and the position %+v; want an error, no consumer and the position as it is", next, err, info, position)
	}
}

func TestAWatchOfTheCIIntakeRecordsNothingOnAnOldAnswerAboutTheStream(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, recordingRegistry(&recordingCI{}), ciRigOptions{})
	ctx := t.Context()
	_, stop := r.start()
	var last uint64
	for i := range 3 {
		last = r.publishDelivery(ciTestKind, fmt.Sprintf("handled-%d", i), `{}`)
	}
	r.awaitApplied(last)
	stop()
	issue := seedHeadIssue(t, ctx, r.pool, 44)
	at := time.Now()
	if err := UpsertPullRequestHead(ctx, r.pool, nil, PullRequestHead{
		Repo: "octo-org/octo-repo", Number: 44, HeadSHA: strings.Repeat("cd", 20), HeadRef: "legion/" + issue, BaseRef: "main", State: "open",
		IssueKey: &issue, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
		URL: "https://github.com/octo-org/octo-repo/pull/44", EventAt: &at, CheckedAt: &at,
	}); err != nil {
		t.Fatalf("store octo-org/octo-repo#44: %v", err)
	}
	copies := r.throughThreeCopies()
	copies.nameTrueEnd()
	intake, _ := r.newLane(ciRigDurable)
	hold, err := duty.TryHold(ctx, intake.leases, intakeHoldName(intake.positionKey), intake.holder, duty.HoldOptions{
		TTL: intakeHoldTTL, Renew: intakeHoldRenew, Margin: intakeHoldMargin,
	})
	if err != nil || hold == nil {
		t.Fatalf("take the intake's hold on the true end: hold %v, error %v", hold, err)
	}
	defer intake.releaseNow(hold)
	if err := intake.watch(ctx, intake.seen); err != nil {
		t.Fatalf("control: the watch on the true end: %v", err)
	}
	if _, err := r.pool.Exec(ctx, `delete from check_states_owed`); err != nil {
		t.Fatal(err)
	}
	before := r.lanePosition(ciRigDurable)
	owed := func() (n int) {
		if err := r.pool.QueryRow(ctx, `select count(*) from check_states_owed where issue_key = $1`, issue).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	copies.nameEnd(1, 0)
	if err := intake.watch(ctx, intake.seen); err != nil {
		t.Fatalf("the watch on the old end 1: %v", err)
	}
	if got, gaps := r.lanePosition(ciRigDurable), r.gapRows(); got != before || len(gaps) != 0 || owed() != 0 {
		t.Errorf("the watch on the old end 1 left the position %+v, the gaps %+v and %d owed heads, want %+v and neither", got, gaps, owed(), before)
	}
	if got := errorLines(loggedRecords(r.logs), ciRigDurable, map[string]uint64{"fetched_seq": last, "stream_last_seq": 1}); got != 1 {
		t.Errorf("the watch wrote %d ERROR lines that name the position %d and the end 1, want 1: %s", got, last, r.logs.String())
	}
	copies.nameTrueEnd()
	if err := intake.watch(ctx, intake.seen); err != nil {
		t.Fatalf("the watch once the true end is named: %v", err)
	}
	if got, gaps := r.lanePosition(ciRigDurable), r.gapRows(); got.fetchedSeq != last || got.lastAppliedSeq != last || len(gaps) != 0 || owed() != 0 {
		t.Errorf("once the true end was named the watch left the position %+v, the gaps %+v and %d owed heads, want %d and neither", got, gaps, owed(), last)
	}
}
