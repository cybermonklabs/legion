package reader

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/backlog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/queue"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/queue/queuetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/verify"
	"golang.org/x/sync/semaphore"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type testQueue struct {
	ready chan queue.Taken
	put   func(context.Context, delivery.Message) error
	take  func(context.Context, int) ([]queue.Taken, error)
}

func (q *testQueue) Put(ctx context.Context, message delivery.Message) error {
	return q.put(ctx, message)
}

func (q *testQueue) Take(ctx context.Context, most int) ([]queue.Taken, error) {
	if q.take != nil {
		return q.take(ctx, most)
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case item := <-q.ready:
		batch := []queue.Taken{item}
		for len(batch) < most {
			select {
			case item := <-q.ready:
				batch = append(batch, item)
			default:
				return batch, nil
			}
		}
		return batch, nil
	}
}

type settlement struct {
	operation string
	pause     time.Duration
}

type testTaken struct {
	message  delivery.Message
	settled  chan settlement
	keep     func(context.Context) error
	returned <-chan struct{}
}

func (m *testTaken) Message() delivery.Message { return m.message }

func (m *testTaken) Keep(ctx context.Context) error {
	if m.keep != nil {
		return m.keep(ctx)
	}
	return ctx.Err()
}

func (m *testTaken) Confirm(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.settled <- settlement{operation: "confirm"}
	return nil
}

func (m *testTaken) GiveBack(ctx context.Context, pause time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.settled <- settlement{operation: "give back", pause: pause}
	if m.returned != nil {
		select {
		case <-m.returned:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func testMessage(id, event string, received time.Time) delivery.Message {
	return (delivery.Stored{
		Route: delivery.GitHub, Received: received, Body: []byte(`{"private":"payload-sentinel"}`),
		Header: http.Header{"X-Github-Delivery": {id}, "X-Github-Event": {event}, "Content-Type": {"application/json"}},
	}).Message()
}

func enqueued(messages ...delivery.Message) (*testQueue, []*testTaken) {
	q := &testQueue{ready: make(chan queue.Taken, len(messages))}
	items := make([]*testTaken, 0, len(messages))
	for _, message := range messages {
		item := &testTaken{message: message, settled: make(chan settlement, 2)}
		q.ready <- item
		items = append(items, item)
	}
	return q, items
}

func runReader(t *testing.T, cfg Config) (context.CancelFunc, <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	return runReaderContext(t, ctx, cancel, cfg)
}

func runReaderContext(t *testing.T, ctx context.Context, cancel context.CancelFunc, cfg Config) (context.CancelFunc, <-chan struct{}) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		New(cfg).Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "reader to stop", done)
	})
	return cancel, done
}

func checkSettlement(t *testing.T, item *testTaken, want settlement) {
	t.Helper()
	if got := testwait.Receive(t, "queue settlement", item.settled); got != want {
		t.Fatalf("got settlement %+v, want %+v", got, want)
	}
}

func checkUnsettled(t *testing.T, item *testTaken) {
	t.Helper()
	select {
	case got := <-item.settled:
		t.Fatalf("unexpected settlement %+v", got)
	default:
	}
}

func TestReaderLeavesRefusedPubSubAcknowledgmentWithCurrentHolder(t *testing.T) {
	t.Parallel()
	var acknowledgments, leaseChanges atomic.Int32
	fixture := queuetest.NewPubSub(t, func(_ context.Context, operation, _ string) error {
		switch operation {
		case "Acknowledge":
			if acknowledgments.Add(1) == 1 {
				return status.Error(codes.InvalidArgument, "acknowledgment ID is no longer valid")
			}
		case "ModifyAckDeadline":
			leaseChanges.Add(1)
		}
		return nil
	})
	put, pull := fixture.Queue(t, "work")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	take := func() queue.Taken {
		t.Helper()
		items, err := pull.Take(ctx, 1)
		if err != nil || len(items) != 1 {
			t.Fatalf("take returned %d messages, %v", len(items), err)
		}
		if got := items[0].Message().Attributes[delivery.AttrID]; got != "held-delivery" {
			t.Fatalf("received %q, want the original stored delivery", got)
		}
		return items[0]
	}
	if err := put.Put(ctx, testMessage("held-delivery", "push", time.Now())); err != nil {
		t.Fatal(err)
	}
	stale := take()
	if err := stale.GiveBack(ctx, 0); err != nil {
		t.Fatal(err)
	}
	current := take()
	before := leaseChanges.Load()
	var counts []backlog.Operation
	reader := New(Config{Backlog: func(op backlog.Operation, _ delivery.Lane, _ time.Time) {
		counts = append(counts, op)
	}})
	ending, end := context.WithCancel(ctx)
	defer end()
	if reader.confirm(ending, delivery.LaneOther, stopAfterAcknowledgment{Taken: stale, stop: end}, "held-delivery") {
		t.Fatal("the stale acknowledgment was refused")
	}
	if len(counts) != 0 {
		t.Fatalf("the refused acknowledgment emitted %v", counts)
	}
	if !reader.confirm(ctx, delivery.LaneOther, current, "held-delivery") {
		t.Fatal("the current holder's acknowledgment did not succeed")
	}
	if !slices.Equal(counts, []backlog.Operation{backlog.Acknowledged}) || acknowledgments.Load() != 2 {
		t.Fatalf("observed %v and %d wire acknowledgments, want one count after two attempts", counts, acknowledgments.Load())
	}
	if after := leaseChanges.Load(); after != before {
		t.Fatalf("the stale holder requested %d more lease changes after the refusal", after-before)
	}
}

type stopAfterAcknowledgment struct {
	queue.Taken
	stop context.CancelFunc
}

func (t stopAfterAcknowledgment) Confirm(ctx context.Context) error {
	err := t.Taken.Confirm(ctx)
	t.stop()
	return err
}

func TestReaderGivesBackLateShutdownAnswers(t *testing.T) {
	for _, status := range []int{204, 422} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			q, items := enqueued(testMessage("during-stop", "push", time.Now()))
			started := make(chan struct{})
			writes := make(chan delivery.Message, 1)
			cancel, done := runReader(t, Config{
				Other:  Lane{Queue: q, InHand: 1},
				Failed: &testQueue{put: func(_ context.Context, m delivery.Message) error { writes <- m; return nil }},
				Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					close(started)
					<-r.Context().Done()
					w.WriteHeader(status)
				}),
			})
			testwait.Receive(t, "handler to start", started)
			checkUnsettled(t, items[0])
			cancel()
			checkSettlement(t, items[0], settlement{operation: "give back"})
			testwait.Receive(t, "reader to stop", done)
			if len(writes) != 0 {
				t.Fatalf("late %d put an event in the failed queue", status)
			}
		})
	}
}

func TestReaderSetsAsideOnlyAfterDurablePut(t *testing.T) {
	for _, mode := range []string{"stored", "refused", "stopped after write"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			q, items := enqueued(testMessage("unprocessable", "push", time.Now()))
			writes := make(chan delivery.Message, 1)
			commit := make(chan struct{})
			logs := &logtest.Buffer{}
			runReaderContext(t, ctx, cancel, Config{
				Logger: slog.New(slog.NewJSONHandler(logs, nil)),
				Other:  Lane{Queue: q, InHand: 1},
				Failed: &testQueue{put: func(ctx context.Context, m delivery.Message) error {
					writes <- m
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-commit:
					}
					switch mode {
					case "refused":
						return errors.New("payload-sentinel from provider")
					case "stopped after write":
						cancel()
					}
					return nil
				}},
				Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					http.Error(w, "payload-sentinel from handler", http.StatusUnprocessableEntity)
				}),
			})
			written := testwait.Receive(t, "failed-queue write", writes)
			checkUnsettled(t, items[0])
			if !bytes.Equal(written.Data, items[0].message.Data) || written.Attributes[delivery.AttrFailure] != "http_422" {
				t.Fatalf("failed queue got different bytes or reason %q", written.Attributes[delivery.AttrFailure])
			}
			close(commit)
			switch mode {
			case "stored":
				checkSettlement(t, items[0], settlement{operation: "confirm"})
			case "refused":
				checkSettlement(t, items[0], settlement{operation: "give back", pause: 10 * time.Second})
			case "stopped after write":
				checkSettlement(t, items[0], settlement{operation: "give back"})
			}
			if strings.Contains(logs.String(), "payload-sentinel") {
				t.Fatal("handler or cloud error payload appeared in reader logs")
			}
		})
	}
}

func TestReaderSetsAsideUnreadableMessagesWithoutChangingThem(t *testing.T) {
	bad := delivery.Message{Data: []byte("broken gzip without a parseable payload"), Attributes: map[string]string{
		"route": "github", "id": "bad-1", "unrecognized": "keep me",
	}}
	q, items := enqueued(bad)
	writes := make(chan delivery.Message, 1)
	runReader(t, Config{
		Other:   Lane{Queue: q, InHand: 1},
		Failed:  &testQueue{put: func(_ context.Context, m delivery.Message) error { writes <- m; return nil }},
		Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("malformed delivery reached handler") }),
	})
	got := testwait.Receive(t, "unreadable event in failed queue", writes)
	attrs := maps.Clone(bad.Attributes)
	attrs[delivery.AttrFailure] = "unreadable_delivery"
	if !reflect.DeepEqual(got.Attributes, attrs) || !bytes.Equal(got.Data, bad.Data) || bad.Attributes[delivery.AttrFailure] != "" {
		t.Fatal("setting aside malformed data changed the message beyond its added failure reason")
	}
	checkSettlement(t, items[0], settlement{operation: "confirm"})
}

func TestReaderKeepsGoingAfterPanicAndRequiresAnAnswer(t *testing.T) {
	now := time.Now()
	q, items := enqueued(testMessage("panics", "push", now), testMessage("no-answer", "push", now),
		testMessage("only-interim", "push", now), testMessage("succeeds", "push", now))
	logs := &logtest.Buffer{}
	runReader(t, Config{
		Logger: slog.New(slog.NewJSONHandler(logs, nil)),
		Other:  Lane{Queue: q, InHand: 1},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Header.Get("X-GitHub-Delivery") {
			case "panics":
				w.WriteHeader(204)
				panic("payload-sentinel from panic")
			case "no-answer":
			case "only-interim":
				w.WriteHeader(http.StatusEarlyHints)
			case "succeeds":
				_, _ = w.Write([]byte("payload-sentinel from response"))
			}
		}),
	})
	for _, item := range items[:3] {
		checkSettlement(t, item, settlement{operation: "give back", pause: 10 * time.Second})
	}
	checkSettlement(t, items[3], settlement{operation: "confirm"})
	if strings.Contains(logs.String(), "payload-sentinel") {
		t.Fatal("reader logged panic contents or a response body")
	}
}

func TestReaderUsesExactSetAsideIDAndCIReceivedAge(t *testing.T) {
	now := time.Now()
	oddID := strings.Repeat("long odd delivery id ", 100)
	loggedID := strings.Repeat("from the crash log ", 70)
	ci, items := enqueued(testMessage("too-old", "check_run", now.Add(-8*24*time.Hour)),
		testMessage(oddID, "check_run", now), testMessage(loggedID, "check_run", now),
		testMessage("recent", "check_run", now))
	writes := make(chan delivery.Message, 4)
	runReader(t, Config{
		CI: Lane{Queue: ci, InHand: 1}, SetAside: []string{oddID, delivery.LogID(loggedID)},
		Failed: &testQueue{put: func(_ context.Context, m delivery.Message) error { writes <- m; return nil }},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if got := r.Header.Get("X-GitHub-Delivery"); got != "recent" {
				t.Errorf("wrong event reached the handler, id length %d", len(got))
			}
			w.WriteHeader(http.StatusNoContent)
		}),
	})
	for _, reason := range []string{"ci_too_old", "operator_set_aside", "operator_set_aside"} {
		msg := testwait.Receive(t, "untried event in failed queue", writes)
		if got := msg.Attributes[delivery.AttrFailure]; got != reason {
			t.Fatalf("got failed-queue reason %q, want %q", got, reason)
		}
	}
	for _, item := range items {
		checkSettlement(t, item, settlement{operation: "confirm"})
	}
}

func TestReaderKeepsLeasesAndDiscardsAnswerAfterLeaseLoss(t *testing.T) {
	fake := clocktest.New(time.Now())
	q, items := enqueued(testMessage("lease-lost", "push", fake.Now()), testMessage("next", "push", fake.Now()))
	renewals := make(chan bool, 2)
	items[0].keep = func(ctx context.Context) error {
		_, bounded := ctx.Deadline()
		renewals <- bounded
		return errors.New("payload-sentinel: receipt no longer held")
	}
	started := make(chan struct{})
	failed := make(chan delivery.Message, 1)
	runReader(t, Config{
		Clock: fake, Other: Lane{Queue: q, InHand: 1},
		Failed: &testQueue{put: func(_ context.Context, m delivery.Message) error { failed <- m; return nil }},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-GitHub-Delivery") == "lease-lost" {
				close(started)
				<-r.Context().Done()
				w.WriteHeader(http.StatusUnprocessableEntity)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}),
	})
	testwait.Receive(t, "first handler to start", started)
	fake.Advance(queue.LeaseDuration / 3)
	if !testwait.Receive(t, "renewal while the handler runs", renewals) {
		t.Fatal("Keep did not get a bounded context")
	}
	checkSettlement(t, items[1], settlement{operation: "confirm"})
	checkUnsettled(t, items[0])
	if len(failed) != 0 {
		t.Fatal("a 422 after lease loss wrote to the failed queue")
	}
}

func TestReaderHandlesHealthyEventsBehindManyFailures(t *testing.T) {
	now := time.Now()
	messages := make([]delivery.Message, 0, 301)
	for i := range 300 {
		messages = append(messages, testMessage(strconv.Itoa(i), "check_run", now))
	}
	messages = append(messages, testMessage("healthy", "check_run", now))
	q, items := enqueued(messages...)
	runReader(t, Config{
		CI: Lane{Queue: q, InHand: 4},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-GitHub-Delivery") == "healthy" {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			w.WriteHeader(http.StatusServiceUnavailable)
		}),
	})
	checkSettlement(t, items[len(items)-1], settlement{operation: "confirm"})
	for _, item := range items[:len(items)-1] {
		checkSettlement(t, item, settlement{operation: "give back", pause: 10 * time.Second})
	}
}

func TestReaderLogsTheEventThatExitsTheProcess(t *testing.T) {
	const (
		culprit = "exits-process"
		peer    = "still-in-hand"
	)
	if address := os.Getenv("ENVOY_READER_TEST_EXIT"); address != "" {
		work, err := queue.Open(t.Context(), address)
		if err != nil {
			t.Fatal(err)
		}
		peerStarted := make(chan struct{})
		New(Config{
			Other: Lane{Queue: work, InHand: 2}, Logger: slog.New(slog.NewJSONHandler(os.Stderr, nil)),
			Handler: http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
				if req.Header.Get("X-GitHub-Delivery") == peer {
					close(peerStarted)
					<-req.Context().Done()
					return
				}
				<-peerStarted
				os.Exit(42)
			}),
		}).Run(t.Context())
		return
	}
	fake := clocktest.New(time.Now())
	fixture := queuetest.NewSQS(t, fake.Now, nil)
	_, address := fixture.Addresses(t, "other")
	put, work := fixture.Queue(t, "other")
	failedPut, failedTake := fixture.Queue(t, "failed")
	for _, id := range []string{culprit, peer} {
		if err := put.Put(testwait.Context(t), testMessage(id, "push", fake.Now())); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(testwait.Context(t), 15*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestReaderLogsTheEventThatExitsTheProcess$")
	command.Env = append(fixture.Env(), "ENVOY_READER_TEST_EXIT="+address)
	out, err := command.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 42 {
		t.Fatalf("child exit = %v, want 42\n%s", err, out)
	}
	for _, id := range []string{culprit, peer} {
		if !strings.Contains(string(out), `"msg":"intake handling started","lane":"other","id":"`+id+`"`) {
			t.Fatalf("the process exited without logging that %s was in hand:\n%s", id, out)
		}
	}
	if bytes.Contains(out, []byte("intake handling ended")) {
		t.Fatalf("an in-hand delivery ended before the process exited:\n%s", out)
	}

	fake.Advance(queue.LeaseDuration + time.Second)
	acknowledged := make(chan struct{}, 2)
	seen := make(chan string, 2)
	stop, done := runReader(t, Config{
		Other: Lane{Queue: confirmCountingQueue{work, acknowledged}, InHand: 2},
		Clock: fake, Failed: failedPut, SetAside: []string{culprit},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			seen <- req.Header.Get("X-GitHub-Delivery")
			w.WriteHeader(http.StatusNoContent)
		}),
	})
	for range 2 {
		testwait.Receive(t, "SQS to confirm redelivered messages", acknowledged)
	}
	stop()
	testwait.Receive(t, "the restarted reader to stop", done)
	if len(seen) != 1 || <-seen != peer {
		t.Fatal("the restarted reader must handle only the other delivery")
	}
	items, err := failedTake.Take(testwait.Context(t), 2)
	if err != nil || len(items) != 1 {
		t.Fatalf("failed queue returned %d deliveries, want one (error %v)", len(items), err)
	}
	attrs := items[0].Message().Attributes
	if attrs["id"] != culprit || attrs["failure"] != "operator_set_aside" {
		t.Fatalf("failed delivery attributes = %v, want the process-ending delivery set aside by the operator", attrs)
	}
}

func TestReaderResumesAfterAnHourWithoutDeliveries(t *testing.T) {
	fake := clocktest.New(time.Now())
	start := fake.Now()
	item := &testTaken{message: testMessage("after-idle", "push", start.Add(time.Hour)), settled: make(chan settlement, 1)}
	polls := make(chan struct{}, 1)
	batches := make(chan []queue.Taken, 1)
	warnings := make(chan delivery.Lane, 1)
	handled := make(chan string, 1)
	q := &testQueue{take: func(ctx context.Context, _ int) ([]queue.Taken, error) {
		polls <- struct{}{}
		select {
		case batch := <-batches:
			return batch, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}
	stop, done := runReader(t, Config{
		Clock: fake, Other: Lane{Queue: q, InHand: 1},
		OnHourFailed: func(lane delivery.Lane) { warnings <- lane },
		Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			handled <- req.Header.Get("X-GitHub-Delivery")
			w.WriteHeader(http.StatusNoContent)
		}),
	})
	testwait.Receive(t, "the empty queue to be polled", polls)
	batches <- nil
	fake.AwaitArmed(t, "the next empty-queue poll", 1)
	fake.Set(start.Add(time.Hour))
	testwait.Receive(t, "the queue to be polled after one hour", polls)
	batches <- []queue.Taken{item}
	checkSettlement(t, item, settlement{operation: "confirm"})
	stop()
	testwait.Receive(t, "the reader to stop", done)
	if id := testwait.Receive(t, "the delivery after the quiet hour", handled); id != "after-idle" || len(warnings) != 0 {
		t.Fatalf("handled %q after the quiet hour and warned %d times", id, len(warnings))
	}
}

func signedRequestMatches(req *http.Request, route delivery.Route, now time.Time, expectedBody []byte) bool {
	body, err := io.ReadAll(req.Body)
	if err != nil || req.Method != http.MethodPost || !bytes.Equal(body, expectedBody) || req.ContentLength != int64(len(expectedBody)) {
		return false
	}
	if route == delivery.GitHub {
		return req.URL.Path == "/webhook/github" &&
			verify.Github("new-github", body, req.Header.Get("X-Hub-Signature-256")) &&
			!verify.Github("old-github", body, req.Header.Get("X-Hub-Signature-256"))
	}
	return req.URL.Path == "/webhook/slack" &&
		req.Header.Get("X-Slack-Request-Timestamp") == strconv.FormatInt(now.Unix(), 10) &&
		verify.Slack("new-slack", body, req.Header.Get("X-Slack-Request-Timestamp"), req.Header.Get("X-Slack-Signature"), now)
}

func TestReaderRenewsPastInitialLeaseBeforeConfirming(t *testing.T) {
	fake := clocktest.New(time.Now())
	q, items := enqueued(testMessage("slow", "push", fake.Now()))
	started := make(chan struct{})
	finish := make(chan struct{})
	renewed := make(chan struct{}, 4)
	items[0].keep = func(context.Context) error { renewed <- struct{}{}; return nil }
	runReader(t, Config{
		Clock: fake, Other: Lane{Queue: q, InHand: 1},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			close(started)
			select {
			case <-finish:
			case <-req.Context().Done():
			}
			w.WriteHeader(http.StatusOK)
		}),
	})
	testwait.Receive(t, "slow handler to start", started)
	for range 4 {
		fake.Advance(queue.LeaseDuration / 3)
		testwait.Receive(t, "next lease renewal while handler runs", renewed)
		checkUnsettled(t, items[0])
	}
	close(finish)
	checkSettlement(t, items[0], settlement{operation: "confirm"})
}

func TestReaderCountsAndLogsOneWarningForTheSameDelivery(t *testing.T) {
	fake := clocktest.New(time.Now())
	start := fake.Now()
	q := &testQueue{ready: make(chan queue.Taken, 1)}
	enqueue := func(message delivery.Message) *testTaken {
		item := &testTaken{message: message, settled: make(chan settlement, 1)}
		q.ready <- item
		return item
	}
	bad := testMessage("failing", "push", start)
	warnings := make(chan delivery.Lane, 16)
	failed := make(chan delivery.Message, 1)
	logs := &logtest.Buffer{}
	runReader(t, Config{
		Clock: fake, Other: Lane{Queue: q, InHand: 1},
		FailureLimit: 90 * time.Minute,
		Failed:       &testQueue{put: func(_ context.Context, m delivery.Message) error { failed <- m; return nil }},
		Logger:       slog.New(slog.NewJSONHandler(logs, nil)),
		OnHourFailed: func(lane delivery.Lane) { warnings <- lane },
		Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Header.Get("X-GitHub-Delivery") == "failing" {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusOK)
		}),
	})
	checkSettlement(t, enqueue(bad), settlement{operation: "give back", pause: 10 * time.Second})
	pass := func(step int) {
		item := enqueue(testMessage("healthy-"+strconv.Itoa(step), "push", fake.Now()))
		checkSettlement(t, item, settlement{operation: "confirm"})
	}
	pass(0)
	for step := 1; step < 18; step++ {
		fake.Advance(5 * time.Minute)
		pass(step)
		got := testwait.Receive(t, "failing delivery to be paused", enqueue(bad).settled)
		if got.operation != "give back" || got.pause > 10*time.Minute {
			t.Fatalf("elapsed %dm got settlement %+v", 5*step, got)
		}
		if step < 12 && len(warnings) != 0 {
			t.Fatalf("warning at %dm, before the delivery had failed for an hour", 5*step)
		}
		if step == 12 && (len(warnings) != 1 || <-warnings != delivery.LaneOther) {
			t.Fatal("expected the other lane warning at one hour")
		}
	}
	fake.Set(start.Add(90*time.Minute - time.Nanosecond))
	pass(18)
	if got := testwait.Receive(t, "failing delivery just before the limit", enqueue(bad).settled); got.operation != "give back" || len(failed) != 0 {
		t.Fatalf("before the limit: settlement %+v, failed writes %d", got, len(failed))
	}
	fake.Set(start.Add(90 * time.Minute))
	pass(19)
	checkSettlement(t, enqueue(bad), settlement{operation: "confirm"})
	written := testwait.Receive(t, "failed queue write", failed)
	if written.Attributes[delivery.AttrID] != "failing" || written.Attributes[delivery.AttrFailure] != "retry_time_exceeded" {
		t.Fatalf("failed-queue delivery: %v", written.Attributes)
	}
	if len(warnings) != 0 || strings.Count(logs.String(), `"msg":"intake delivery failing for an hour"`) != 1 {
		t.Fatal("a persistent failure must warn and count only once for its lane")
	}
}

func TestReaderDistinguishesSparseSuccessFromLaneOutage(t *testing.T) {
	const recovery = 13 * time.Hour
	for _, tc := range []struct {
		name      string
		cadence   time.Duration
		limit     time.Duration
		expiresAt time.Duration
		outage    bool
	}{
		{"peer every ten minutes with default limit", 10 * time.Minute, 0, 12 * time.Hour, false},
		{"peer every fifteen minutes with default limit", 15 * time.Minute, 0, 12 * time.Hour, false},
		{"peer every thirty minutes with default limit", 30 * time.Minute, 0, 12 * time.Hour, false},
		{"peer every ten minutes with ninety-minute limit", 10 * time.Minute, 90 * time.Minute, 90 * time.Minute, false},
		{"peer every thirty minutes with ninety-minute limit", 30 * time.Minute, 90 * time.Minute, 90 * time.Minute, false},
		{"same-lane outage and one recovery success", 15 * time.Minute, 0, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			until := tc.expiresAt + 2*tc.cadence
			if tc.outage {
				until = recovery + tc.cadence
			}
			fake := clocktest.New(time.Now())
			start := fake.Now()
			q := &testQueue{ready: make(chan queue.Taken, 1)}
			retry := testMessage("retry", "push", start)
			warnings := make(chan time.Duration, 2)
			failed := make(chan delivery.Message, 2)
			recoveredRetry := make(chan struct{})
			runReader(t, Config{
				Clock: fake, Other: Lane{Queue: q, InHand: 1}, FailureLimit: tc.limit,
				Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
				OnHourFailed: func(delivery.Lane) { warnings <- fake.Now().Sub(start) },
				Failed:       &testQueue{put: func(_ context.Context, m delivery.Message) error { failed <- m; return nil }},
				Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					if req.Header.Get("X-GitHub-Delivery") != "retry" {
						if !tc.outage || fake.Now().Equal(start) || fake.Now().Equal(start.Add(recovery)) {
							w.WriteHeader(http.StatusNoContent)
							return
						}
					}
					select {
					case <-recoveredRetry:
						w.WriteHeader(http.StatusNoContent)
					default:
						w.WriteHeader(http.StatusServiceUnavailable)
					}
				}),
			})
			attempt := func(elapsed time.Duration, message delivery.Message) settlement {
				fake.Set(start.Add(elapsed))
				item := &testTaken{message: message, settled: make(chan settlement, 1)}
				q.ready <- item
				return testwait.Receive(t, "the delivery's settlement", item.settled)
			}
			var retryAt, peerAt time.Duration
			var triedAfterRecovery bool
			for min(retryAt, peerAt) <= until {
				if peerAt <= retryAt {
					got := attempt(peerAt, testMessage("peer-"+peerAt.String(), "push", start.Add(peerAt)))
					want := settlement{operation: "confirm"}
					if tc.outage && peerAt != 0 && peerAt != recovery {
						want = settlement{operation: "give back", pause: 10 * time.Second}
					}
					if got != want {
						t.Fatalf("peer attempt at %s: got %+v, want %+v", peerAt, got, want)
					}
					peerAt += tc.cadence
					continue
				}
				got := attempt(retryAt, retry)
				if got.operation == "confirm" {
					if tc.outage {
						if !triedAfterRecovery || len(warnings) != 1 || len(failed) != 0 {
							t.Fatalf("outage counted toward expiry at %s: recovery retry=%v warnings=%d failed writes=%d", retryAt, triedAfterRecovery, len(warnings), len(failed))
						}
					} else {
						if retryAt < tc.expiresAt || retryAt > until || len(failed) != 1 {
							t.Fatalf("set aside at %s with %d failed writes, want one write near %s", retryAt, len(failed), tc.expiresAt)
						}
						written := <-failed
						if written.Attributes[delivery.AttrID] != "retry" || written.Attributes[delivery.AttrFailure] != "retry_time_exceeded" {
							t.Fatalf("wrong failed-queue delivery: %v", written.Attributes)
						}
						if len(warnings) != 1 {
							t.Fatalf("warnings = %d, want one", len(warnings))
						}
						if warned := <-warnings; warned < time.Hour || warned > time.Hour+tc.cadence+10*time.Minute {
							t.Fatalf("warned at %s, want near one hour", warned)
						}
					}
					return
				}
				if got.operation != "give back" || got.pause <= 0 {
					t.Fatalf("retry at %s: unexpected settlement %+v", retryAt, got)
				}
				if tc.outage && !triedAfterRecovery && retryAt >= recovery {
					triedAfterRecovery = true
					close(recoveredRetry)
				}
				retryAt += got.pause
			}
			t.Fatalf("delivery still retrying after %s: warnings=%d failed writes=%d", until, len(warnings), len(failed))
		})
	}
}

func TestReaderGivesBackActiveRepeatsWithoutThrottling(t *testing.T) {
	for _, tc := range []struct {
		name  string
		mark  bool
		limit int
	}{
		{"an active repeat", true, 4},
		{"an ordinary busy response", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := clocktest.New(time.Now())
			reader := New(Config{
				Clock:  fake,
				Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
				Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					if mark, ok := w.(interface{ MarkWebhookUncounted(int) }); tc.mark && ok {
						mark.MarkWebhookUncounted(http.StatusServiceUnavailable)
					}
					w.WriteHeader(http.StatusServiceUnavailable)
				}),
			})
			retries := newRetryState(4, 0)
			for i := range 3 {
				item := &testTaken{
					message: testMessage("held-"+strconv.Itoa(i), "push", fake.Now()),
					settled: make(chan settlement, 1),
				}
				reader.handle(t.Context(), delivery.LaneOther, retries, item, fake.Now(), true)
				checkSettlement(t, item, settlement{operation: "give back", pause: 10 * time.Second})
			}
			if got := retries.limit(); got != tc.limit {
				t.Fatalf("lane delivery limit = %d, want %d", got, tc.limit)
			}
		})
	}
}

func TestReaderConfirmsCompletedRepeatsWithoutCountingProgress(t *testing.T) {
	fake := clocktest.New(time.Now())
	start := fake.Now()
	var warnings []time.Duration
	reader := New(Config{
		Clock:  fake,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Failed: &testQueue{put: func(context.Context, delivery.Message) error {
			t.Error("a completed repeat caused another delivery to be set aside")
			return nil
		}},
		OnHourFailed: func(delivery.Lane) {
			warnings = append(warnings, fake.Now().Sub(start))
		},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			switch req.Header.Get("X-GitHub-Delivery") {
			case "failing":
				w.WriteHeader(http.StatusServiceUnavailable)
			case "completed":
				if mark, ok := w.(interface{ MarkWebhookUncounted(int) }); ok {
					mark.MarkWebhookUncounted(http.StatusOK)
				}
				w.WriteHeader(http.StatusOK)
			default:
				w.WriteHeader(http.StatusNoContent)
			}
		}),
	})
	retries := newRetryState(4, 0)
	deliver := func(message delivery.Message) settlement {
		item := &testTaken{message: message, settled: make(chan settlement, 1)}
		reader.handle(t.Context(), delivery.LaneOther, retries, item, fake.Now(), true)
		return testwait.Receive(t, "the delivery settlement", item.settled)
	}
	deliver(testMessage("peer", "push", start))
	failure := testMessage("failing", "push", start.Add(-4*24*time.Hour))
	failure.EnqueuedAt = start.Add(-4 * 24 * time.Hour)
	for step := range 6 {
		fake.Set(start.Add(time.Duration(step) * 15 * time.Minute))
		if got := deliver(testMessage("completed", "push", start)); got.operation != "confirm" {
			t.Fatalf("completed repeat was not confirmed: %+v", got)
		}
		if got := deliver(failure); got.operation != "give back" {
			t.Fatalf("failing delivery was not returned: %+v", got)
		}
	}
	if !slices.Equal(warnings, []time.Duration{time.Hour}) {
		t.Fatalf("warnings at %v, want one after the failing delivery's first hour", warnings)
	}
}

func TestReaderResendStartsFreshOnAListenerWithOldRetryState(t *testing.T) {
	fake := clocktest.New(time.Now())
	start := fake.Now()
	failed := make(chan delivery.Message, 2)
	reader := New(Config{
		Clock:  fake,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Failed: &testQueue{put: func(_ context.Context, message delivery.Message) error {
			failed <- message
			return nil
		}},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Header.Get("X-GitHub-Delivery") == "stalled" {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}),
	})
	first, second := newRetryState(4, 90*time.Minute), newRetryState(4, 90*time.Minute)
	original := testMessage("stalled", "push", start)
	deliver := func(state *retryState, message delivery.Message, want settlement) {
		t.Helper()
		item := &testTaken{message: message, settled: make(chan settlement, 1)}
		reader.handle(t.Context(), delivery.LaneOther, state, item, fake.Now(), true)
		checkSettlement(t, item, want)
	}
	for _, state := range []*retryState{first, second} {
		deliver(state, original, settlement{operation: "give back", pause: 10 * time.Second})
		deliver(state, testMessage("peer", "push", start), settlement{operation: "confirm"})
	}
	for range 6 {
		fake.Advance(15 * time.Minute)
		for _, state := range []*retryState{first, second} {
			deliver(state, testMessage("peer", "push", fake.Now()), settlement{operation: "confirm"})
		}
	}
	deliver(first, original, settlement{operation: "confirm"})
	written := testwait.Receive(t, "the first listener to set aside the original", failed)
	if written.Attributes[delivery.AttrFailure] != "retry_time_exceeded" {
		t.Fatalf("failed queue reason = %q, want retry_time_exceeded", written.Attributes[delivery.AttrFailure])
	}
	resent := testMessage("stalled", "push", start)
	resent.Attributes["retry_generation"] = "trial-resend-generation"
	deliver(second, resent, settlement{operation: "give back", pause: 10 * time.Second})
	if len(failed) != 0 {
		t.Fatal("the second listener set aside a resend on its first retry")
	}
}

func TestReaderMakesParallelTakesWithinLaneCapacity(t *testing.T) {
	requests := make(chan int, 8)
	q := &testQueue{take: func(ctx context.Context, most int) ([]queue.Taken, error) {
		requests <- most
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, done := runReaderContext(t, ctx, cancel, Config{CI: Lane{Queue: q, InHand: 23}})
	first := testwait.Receive(t, "the first receive for 23 free slots", requests)
	if first > 10 {
		t.Fatalf("first receive asked for %d items, exceeding the cloud batch size of 10", first)
	}
	batches := []int{first, testwait.Receive(t, "second receive while the first is held", requests),
		testwait.Receive(t, "third receive while both earlier ones are held", requests)}
	slices.Sort(batches)
	if !slices.Equal(batches, []int{3, 10, 10}) {
		t.Fatalf("23 free slots reserved as %v, want [3 10 10]", batches)
	}
	cancel()
	testwait.Receive(t, "reader to stop while the receives are held", done)
	if len(requests) != 0 {
		t.Fatalf("extra receives exceeded the lane's in-hand limit: %d", len(requests))
	}
}

type heldConfirmation struct {
	*testTaken
	started chan<- struct{}
}

func (item heldConfirmation) Confirm(ctx context.Context) error {
	item.started <- struct{}{}
	<-ctx.Done()
	return ctx.Err()
}

func TestReaderReleasesDecodedBodyCapacityBeforeConfirmation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entered := make(chan string, 2)
		confirming := make(chan struct{}, 1)
		finish := make(chan struct{})
		ci := &testQueue{ready: make(chan queue.Taken, 1)}
		other := &testQueue{ready: make(chan queue.Taken, 1)}
		item := func(id, event string) *testTaken {
			stored := delivery.Stored{
				Route: delivery.GitHub, Received: time.Now(), Body: bytes.Repeat([]byte("x"), 1024),
				Header: http.Header{"X-Github-Delivery": {id}, "X-Github-Event": {event}},
			}
			return &testTaken{message: stored.Message(), settled: make(chan settlement, 2)}
		}
		first, second := item("first", "check_run"), item("second", "push")
		var renewals atomic.Int32
		second.keep = func(context.Context) error {
			renewals.Add(1)
			return nil
		}
		r := New(Config{
			CI:    Lane{Queue: ci, InHand: 1},
			Other: Lane{Queue: other, InHand: 1},
			Failed: &testQueue{put: func(_ context.Context, message delivery.Message) error {
				t.Errorf("sent %s to the failed queue due to %s", message.Attributes[delivery.AttrID], message.Attributes[delivery.AttrFailure])
				return nil
			}},
			Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				id := req.Header.Get("X-GitHub-Delivery")
				entered <- id
				if id == "first" {
					select {
					case <-finish:
					case <-req.Context().Done():
						return
					}
				}
				w.WriteHeader(http.StatusOK)
			}),
		})
		r.bodies = semaphore.NewWeighted(1024)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			r.Run(ctx)
		}()
		defer func() {
			cancel()
			<-done
		}()

		ci.ready <- heldConfirmation{testTaken: first, started: confirming}
		synctest.Wait()
		select {
		case id := <-entered:
			if id != "first" {
				t.Fatalf("first handler entered with id %q", id)
			}
		default:
			t.Fatal("first delivery did not enter the handler")
		}
		other.ready <- second
		time.Sleep(renewEvery)
		synctest.Wait()
		select {
		case got := <-second.settled:
			t.Fatalf("the delivery waiting for decode room settled as %+v", got)
		default:
		}
		if len(entered) != 0 {
			t.Fatal("the second delivery entered a handler while the first held the decode budget")
		}
		if renewals.Load() == 0 {
			t.Fatal("the reader did not renew the second delivery's lease while it waited for decode room")
		}

		close(finish)
		synctest.Wait()
		if len(confirming) != 1 {
			t.Fatal("the first provider confirmation did not start")
		}
		select {
		case got := <-second.settled:
			if got.operation != "confirm" {
				t.Fatalf("the second delivery settled as %+v while the first confirmation was held", got)
			}
		default:
			t.Fatal("the second delivery did not handle and confirm while the first confirmation was held")
		}
	})
}

func TestReaderRejectsInvalidReceiptWhileTheBodyBudgetIsFull(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const size = 1024
		message := delivery.Stored{
			Route: delivery.GitHub, Received: time.Now(), Body: bytes.Repeat([]byte("x"), size),
		}.Message()
		delete(message.Attributes, delivery.AttrReceived)
		item := &testTaken{message: message, settled: make(chan settlement, 1)}
		writes := make(chan struct{}, 1)
		r := New(Config{
			Failed: &testQueue{put: func(_ context.Context, message delivery.Message) error {
				if got := message.Attributes[delivery.AttrFailure]; got != delivery.FailureUnreadable {
					t.Errorf("failed delivery has reason %q, want %q", got, delivery.FailureUnreadable)
				}
				writes <- struct{}{}
				return nil
			}},
			Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				t.Error("a delivery with no receipt time reached the handler")
			}),
		})
		r.bodies = semaphore.NewWeighted(size)
		if !r.bodies.TryAcquire(size) {
			t.Fatal("could not occupy the body budget for the test")
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			r.handle(t.Context(), delivery.LaneCI, newRetryState(1, 0), item, time.Now(), true)
		}()
		defer func() {
			r.bodies.Release(size)
			<-done
		}()
		synctest.Wait()
		select {
		case got := <-item.settled:
			if got.operation != "confirm" {
				t.Errorf("invalid receipt settled as %+v, want confirmation after moving it", got)
			}
		default:
			t.Error("the invalid receipt waited for decoded body capacity")
		}
		if len(writes) != 1 {
			t.Error("the invalid receipt did not produce one failed-queue write")
		}
	})
}

func TestReaderReleasesDecodedBodyCapacityBeforeMovingFailedDelivery(t *testing.T) {
	for _, reason := range []string{delivery.FailureUnreadable, delivery.FailureUnprocessable} {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			const size = 1024
			message := delivery.Stored{
				Route: delivery.GitHub, Received: time.Now(), Body: bytes.Repeat([]byte("x"), size),
			}.Message()
			if reason == delivery.FailureUnreadable {
				message.Data[len(message.Data)-8] ^= 1
			}
			item := &testTaken{message: message, settled: make(chan settlement, 1)}
			bodies := semaphore.NewWeighted(size)
			r := New(Config{
				Failed: &testQueue{put: func(_ context.Context, message delivery.Message) error {
					if got := message.Attributes[delivery.AttrFailure]; got != reason {
						t.Errorf("failed delivery has reason %q, want %q", got, reason)
					}
					if bodies.TryAcquire(size) {
						bodies.Release(size)
					} else {
						t.Error("the failed-queue write still holds the decoded body reservation")
					}
					return nil
				}},
				Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					if reason == delivery.FailureUnreadable {
						t.Error("an unreadable delivery reached the handler")
					}
					w.WriteHeader(http.StatusUnprocessableEntity)
				}),
			})
			r.bodies = bodies
			r.handle(t.Context(), delivery.LaneCI, newRetryState(1, 0), item, time.Now(), true)
			select {
			case got := <-item.settled:
				if got.operation != "confirm" {
					t.Errorf("failed delivery settled as %+v after the failed-queue write", got)
				}
			default:
				t.Error("failed delivery was not settled")
			}
		})
	}
}

func TestReaderBusyLaneTakesOneUntilAnEventPasses(t *testing.T) {
	type take struct {
		most  int
		batch chan []queue.Taken
	}
	read := make(chan take, 4)
	q := &testQueue{take: func(ctx context.Context, most int) ([]queue.Taken, error) {
		current := take{most: most, batch: make(chan []queue.Taken, 1)}
		read <- current
		select {
		case batch := <-current.batch:
			return batch, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}
	runReader(t, Config{
		CI:     Lane{Queue: q, InHand: 4},
		Logger: slog.New(slog.DiscardHandler),
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-GitHub-Delivery") == "recovered" {
				w.WriteHeader(http.StatusOK)
				return
			}
			w.WriteHeader(http.StatusServiceUnavailable)
		}),
	})
	busy := testwait.Receive(t, "initial CI take", read)
	if busy.most != 4 {
		t.Fatalf("initial CI take asked for %d, want 4", busy.most)
	}
	finish := make(chan struct{})
	batch := make([]queue.Taken, 0, 4)
	for i := range 4 {
		batch = append(batch, &testTaken{message: testMessage(strconv.Itoa(i), "check_run", time.Now()),
			settled: make(chan settlement, 1), returned: finish})
	}
	busy.batch <- batch
	for _, item := range batch {
		checkSettlement(t, item.(*testTaken), settlement{operation: "give back", pause: 10 * time.Second})
	}
	close(finish)
	probe := testwait.Receive(t, "single-message CI take while busy", read)
	if probe.most != 1 {
		t.Fatalf("CI take during the outage asked for %d, want 1", probe.most)
	}
	recovered := &testTaken{message: testMessage("recovered", "check_run", time.Now()), settled: make(chan settlement, 1)}
	probe.batch <- []queue.Taken{recovered}
	checkSettlement(t, recovered, settlement{operation: "confirm"})
	restored := testwait.Receive(t, "CI take after an event passed", read)
	if restored.most != 4 {
		t.Fatalf("CI take after recovery asked for %d, want 4", restored.most)
	}
}

func TestReaderKeepsDistinctRetriesForTargetAppWork(t *testing.T) {
	for _, event := range []string{"status", "check_run", "repository_ruleset"} {
		t.Run(event, func(t *testing.T) {
			now := time.Now()
			message := func(app, result string) delivery.Message {
				headers := make(http.Header)
				headers.Set("X-GitHub-Delivery", "same-guid")
				headers.Set("X-GitHub-Event", event)
				headers.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
				headers.Set("X-GitHub-Hook-Installation-Target-ID", app)
				return (delivery.Stored{Route: delivery.GitHub, Header: headers, Body: []byte(result), Received: now}).Message()
			}
			q, items := enqueued(message("202", `{"fails":true}`), message("303", `{"fails":true}`),
				message("303", `{"fails":false}`), message("202", `{"fails":true}`))
			runReader(t, Config{
				CI:     Lane{Queue: q, InHand: 1},
				Logger: slog.New(slog.DiscardHandler),
				Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					app := r.Header.Get("X-GitHub-Hook-Installation-Target-ID")
					if (app != "202" && app != "303") || r.Header.Get("X-GitHub-Hook-Installation-Target-Type") != "integration" {
						t.Error("the handler did not receive the original App target headers")
					}
					body, err := io.ReadAll(r.Body)
					if err != nil {
						t.Error(err)
					}
					if bytes.Equal(body, []byte(`{"fails":false}`)) {
						w.WriteHeader(http.StatusOK)
						return
					}
					w.WriteHeader(http.StatusServiceUnavailable)
				}),
			})
			for i, want := range []settlement{
				{operation: "give back", pause: 10 * time.Second},
				{operation: "give back", pause: 10 * time.Second},
				{operation: "confirm"},
				{operation: "give back", pause: 20 * time.Second},
			} {
				t.Logf("attempt %d", i+1)
				checkSettlement(t, items[i], want)
			}
		})
	}
}

func TestReaderRetryCadencesAcrossRestartsAndRetention(t *testing.T) {
	const day = 24 * time.Hour
	const hour = time.Hour
	const tick = 10 * time.Minute
	for _, row := range []struct {
		name                               string
		queueAge, originalAge              time.Duration
		restartEvery, peerEvery, peerFirst time.Duration
		last, succeedsAt                   time.Duration
		limit                              time.Duration
		peerMode, failedReason             string
		warnings                           int
		ci, resent                         bool
	}{
		{name: "young with sparse peers", peerEvery: 30 * time.Minute, last: 12 * hour, failedReason: "retry_time_exceeded", warnings: 1},
		{name: "old after six-hour restarts and four-hour peers", restartEvery: 6 * hour, peerEvery: 4 * hour, peerFirst: 90 * time.Minute,
			last: 73*hour + 40*time.Minute, failedReason: "retry_time_exceeded", warnings: 13},
		{name: "three-day boundary", queueAge: 71 * hour, originalAge: 71 * hour, peerFirst: 30 * time.Minute,
			last: hour + tick, failedReason: "retry_time_exceeded", warnings: 1},
		{name: "old with a short configured limit still gets an hour", queueAge: 4 * day, originalAge: 4 * day,
			peerEvery: tick, last: hour, limit: 30 * time.Minute, failedReason: "retry_time_exceeded", warnings: 1},
		{name: "old recovery peer after a fully credited hour", queueAge: 4 * day, originalAge: 4 * day,
			peerFirst: hour, peerMode: "first", last: hour + tick, succeedsAt: hour + tick, warnings: 1},
		{name: "young total outage and recovery", peerFirst: 13 * hour, last: 13*hour + tick, succeedsAt: 13*hour + tick, warnings: 1},
		{name: "old total outage and transient recovery failure", queueAge: 4 * day, originalAge: 4 * day,
			peerFirst: 13 * hour, last: 13*hour + tick, succeedsAt: 13*hour + tick, warnings: 1},
		{name: "old total outage and persistent recovery failure", queueAge: 4 * day, originalAge: 4 * day,
			peerFirst: 13 * hour, last: 13*hour + tick, failedReason: "retry_time_exceeded", warnings: 1},
		{name: "old only other-lane progress", queueAge: 4 * day, originalAge: 4 * day, peerEvery: 30 * time.Minute,
			last: 13 * hour, peerMode: "other lane", warnings: 1},
		{name: "old accepted no-ops and completed repeats", queueAge: 4 * day, originalAge: 4 * day, peerEvery: 30 * time.Minute,
			last: 13 * hour, peerMode: "uncounted", warnings: 1},
		{name: "old only a peer before first failure", queueAge: 4 * day, originalAge: 4 * day, peerMode: "first",
			last: 2 * hour, warnings: 1},
		{name: "two failing deliveries share an outage warning", peerMode: "failing", peerEvery: tick, last: 2 * hour, warnings: 1},
		{name: "after seven days without a peer", queueAge: 7*day - tick, originalAge: 7*day - tick,
			last: 2 * tick, failedReason: "retry_time_exceeded"},
		{name: "first failure of a long-enqueued delivery receives one retry", queueAge: 8 * day, originalAge: 8 * day,
			last: tick, failedReason: "retry_time_exceeded"},
		{name: "old receipt freshly resent", originalAge: 14 * day, last: 12 * hour, peerEvery: 30 * time.Minute,
			failedReason: "retry_time_exceeded", warnings: 1, resent: true},
		{name: "old CI before handler despite fresh enqueue", originalAge: 8 * day, failedReason: "ci_too_old", ci: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			start := time.Unix(1_900_000_000, 0)
			fake := clocktest.New(start)
			event := "push"
			lane := delivery.LaneOther
			if row.ci {
				event, lane = "check_run", delivery.LaneCI
			}
			target := testMessage("retry", event, start.Add(-row.originalAge))
			if row.resent {
				target = target.ForResend()
			}
			target.EnqueuedAt = start.Add(-row.queueAge)
			var failures []delivery.Message
			var warnings []time.Duration
			var targetCalls int
			reader := New(Config{
				Clock:  fake,
				Logger: slog.New(slog.DiscardHandler),
				Failed: &testQueue{put: func(_ context.Context, message delivery.Message) error {
					failures = append(failures, message)
					return nil
				}},
				OnHourFailed: func(_ delivery.Lane) { warnings = append(warnings, fake.Now().Sub(start)) },
				Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					if req.Header.Get("X-GitHub-Delivery") == "retry" {
						targetCalls++
						if row.succeedsAt == 0 || fake.Now().Before(start.Add(row.succeedsAt)) {
							w.WriteHeader(http.StatusServiceUnavailable)
							return
						}
					} else if row.peerMode == "failing" {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					} else if row.peerMode == "uncounted" {
						if mark, ok := w.(interface{ MarkWebhookUncounted(int) }); ok {
							mark.MarkWebhookUncounted(http.StatusOK)
						}
						w.WriteHeader(http.StatusOK)
						return
					}
					w.WriteHeader(http.StatusNoContent)
				}),
			})
			state, otherState := newRetryState(4, row.limit), newRetryState(4, row.limit)
			settle := func(deliveryLane delivery.Lane, state *retryState, message delivery.Message) settlement {
				t.Helper()
				item := &testTaken{message: message, settled: make(chan settlement, 1)}
				reader.handle(t.Context(), deliveryLane, state, item, fake.Now(), true)
				return testwait.Receive(t, "queue settlement", item.settled)
			}
			for elapsed := time.Duration(0); elapsed <= row.last; elapsed += tick {
				fake.Set(start.Add(elapsed))
				if row.restartEvery != 0 && elapsed != 0 && elapsed%row.restartEvery == 0 {
					state = newRetryState(4, row.limit)
				}
				isPeer := elapsed == row.peerFirst && row.peerFirst != 0 ||
					row.peerEvery != 0 && elapsed >= row.peerFirst && (elapsed-row.peerFirst)%row.peerEvery == 0 ||
					elapsed == 0 && row.peerMode == "first"
				if isPeer {
					peerID := "peer-" + elapsed.String()
					peerSettlement := "confirm"
					if row.peerMode == "failing" {
						peerID, peerSettlement = "failing-peer", "give back"
					}
					peer := testMessage(peerID, "push", fake.Now())
					peerLane, peerState := lane, state
					if row.peerMode == "other lane" {
						peerLane, peerState = delivery.LaneCI, otherState
					}
					if got := settle(peerLane, peerState, peer); got.operation != peerSettlement {
						t.Fatalf("peer at %s settled as %+v", elapsed, got)
					}
				}
				got := settle(lane, state, target)
				want := "give back"
				if elapsed == row.last && (row.failedReason != "" || row.succeedsAt != 0) {
					want = "confirm"
				}
				if got.operation != want {
					t.Fatalf("at %s got %s, want %s, with %d failed writes and %d warnings", elapsed, got.operation, want, len(failures), len(warnings))
				}
			}
			if row.failedReason == "" && len(failures) != 0 ||
				row.failedReason != "" && (len(failures) != 1 || failures[0].Attributes[delivery.AttrFailure] != row.failedReason) {
				t.Fatalf("failed writes %d, want %q", len(failures), row.failedReason)
			}
			if len(warnings) != row.warnings || row.warnings != 0 && warnings[0] != hour {
				t.Fatalf("warnings at %v, want %d warnings starting at one hour", warnings, row.warnings)
			}
			if row.ci && targetCalls != 0 {
				t.Fatalf("old CI ran the handler %d times", targetCalls)
			}
		})
	}
}

func TestReaderRetriesAnUnansweredPollWithoutWarning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		var logs bytes.Buffer
		item := &testTaken{message: testMessage("recovered", "push", time.Now()), settled: make(chan settlement, 1)}
		work := &testQueue{take: func(ctx context.Context, _ int) ([]queue.Taken, error) {
			switch calls.Add(1) {
			case 1:
				return nil, queue.ErrUnanswered
			case 2:
				return nil, fmt.Errorf("pull Pub/Sub messages: %w", status.Error(codes.PermissionDenied, "subscription denied"))
			case 3:
				return []queue.Taken{item}, nil
			default:
				<-ctx.Done()
				return nil, ctx.Err()
			}
		}}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			New(Config{
				Other:   Lane{Queue: work, InHand: 1},
				Logger:  slog.New(slog.NewTextHandler(&logs, nil)),
				Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }),
			}).Run(ctx)
		}()
		defer func() {
			cancel()
			<-done
		}()
		select {
		case got := <-item.settled:
			if got.operation != "confirm" {
				t.Fatalf("settlement = %+v, want confirmation after recovery", got)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no delivery after the two unsuccessful polls")
		}
		synctest.Wait()
		logText := logs.String()
		if got := strings.Count(logText, "intake take failed"); got != 1 {
			t.Fatalf("poll warnings = %d, want one for permission denial\n%s", got, logText)
		}
		_, warning, _ := strings.Cut(logText, "intake take failed")
		warning, _, _ = strings.Cut(warning, "\n")
		if !strings.Contains(warning, "lane=other") || !strings.Contains(warning, "pull Pub/Sub messages:") ||
			!strings.Contains(warning, "subscription denied") {
			t.Fatalf("poll warning lost its lane or wrapped provider error: %s", warning)
		}
	})
}
