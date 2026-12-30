package webhook

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

type timedLane struct {
	CILane
	asked int
	left  time.Duration
}

func (l *timedLane) PublishCI(ctx context.Context, item contracts.Envelope) (bus.StoredAck, error) {
	l.asked++
	if deadline, ok := ctx.Deadline(); ok {
		l.left = time.Until(deadline)
	}
	return l.CILane.PublishCI(ctx, item)
}

func newCopyStepRig(t *testing.T, url string, fake *clocktest.Fake, lane *timedLane) *ciLaneRig {
	t.Helper()
	client, err := connectOwningStream(t, []string{url}, bus.WithReplicas(1), bus.WithClock(fake), bus.WithPublishAcknowledgementClock(fake),
		bus.WithKeepInterval(time.Hour), bus.WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		t.Fatalf("connect the bus: %v", err)
	}
	js := client.JS()
	if _, err := js.AddStream(&nats.StreamConfig{
		Name: cievidence.ReceiptsStream, Subjects: []string{"envoy.ci.receipts.>"}, MaxAge: 72 * time.Hour,
		Duplicates: 72 * time.Hour, Retention: nats.LimitsPolicy, Discard: nats.DiscardNew, DenyDelete: true,
	}, testnats.MaxWait(t)); err != nil {
		t.Fatalf("make %s: %v", cievidence.ReceiptsStream, err)
	}
	config := ciEventsRow(t).Config()
	config.Replicas = 1
	smallStream(&config)
	if _, err := js.AddStream(&config, testnats.MaxWait(t)); err != nil {
		t.Fatalf("make %s: %v", config.Name, err)
	}
	epoch := addCopyStream(t, js, 12*time.Hour)
	lane.CILane = client
	registry := metrics.New()
	handler := GitHubHandler("s", "@legion", "", client, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
		WithCILane(lane, registry.NewCounter(ciLaneCounter, "test")), WithCICopies(true, func() int64 { return epoch }, copyEpochAt(epoch)))
	return &ciLaneRig{client: client, js: js, handler: handler, registry: registry}
}

func TestAnUnansweredStepOfTheCICopyLeavesTheCILaneWhatOneBoundedStepLeaves(t *testing.T) {
	t.Parallel()
	body := pullRequestRun(t)
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("read the run's body: %v", err)
	}
	copied, ok := contracts.GithubCICopy(contracts.GithubEnvelopeInput{Event: "workflow_run", Delivery: "copy-subject", Body: payload, EventID: "e", TraceID: "t"}, body)
	if !ok {
		t.Fatal("the run's delivery has no CI copy")
	}
	streamInfo := "$JS.API.STREAM.INFO." + cievidence.CopiesStream
	for _, row := range []struct {
		name        string
		subject     string
		pass, drops int
		asksAgain   bool
	}{
		{name: "the copy stream's state before the first receipt", subject: streamInfo, drops: 2, asksAgain: true},
		{name: "the confirmation of the copy's fence", subject: streamInfo, pass: 1, drops: 2, asksAgain: true},
		{name: "the copy's publish", subject: contracts.GitHubCICopyReferenceStreamSubject(copied.Topic), drops: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), row.subject)
			fake := bustest.MovedAtTheGiveUp(t, clocktest.New(time.Now()))
			lane := &timedLane{}
			rig := newCopyStepRig(t, relay.URL(), fake, lane)
			relay.PassThenDrop(row.pass, row.drops)
			began := fake.Now()
			again, bound := began.Add(bus.PublishBound/2), began.Add(bus.PublishBound)
			answered := make(chan int, 1)
			go func() { answered <- serveSigned(rig.handler, "workflow_run", uuid.NewString(), body, "", "").Code }()
			sent := func(want int, what string) {
				t.Helper()
				testwait.UntilBeforeAnswer(t, what, "the delivery", answered, func() (int, bool) {
					n := relay.Sent()
					return n, n == want
				})
			}
			standJustBefore := func(at time.Time, what string) {
				t.Helper()
				testwait.UntilBeforeAnswer(t, what+" to be armed", "the delivery", answered, func() ([]time.Time, bool) {
					armed := fake.Armed()
					return armed, slices.ContainsFunc(armed, at.Equal)
				})
				fake.Set(at.Add(-time.Nanosecond))
				if len(answered) > 0 {
					t.Fatalf("the delivery was answered a nanosecond before %s", what)
				}
			}
			sent(row.pass+1, "the unanswered send to reach the relay")
			if row.asksAgain {
				standJustBefore(again, "the copy step's wait before it sends its STREAM.INFO again")
				if n := relay.Sent(); n != row.pass+1 {
					t.Fatalf("a nanosecond before half of PublishBound the relay had seen %d sends on %s, want %d", n, row.subject, row.pass+1)
				}
				fake.Set(again)
				sent(row.pass+2, "the copy step's second STREAM.INFO to reach the relay")
			}
			standJustBefore(bound, "the copy step's PublishBound")
			fake.Set(bound)
			if code := testwait.Receive(t, "the delivery's answer once the copy step reached its PublishBound", answered); code != http.StatusServiceUnavailable {
				t.Errorf("the delivery whose copy step got no answer was answered %d, want 503", code)
			}
			if n := relay.Sent(); n != row.pass+row.drops {
				t.Errorf("the relay saw %d sends on %s, want %d", n, row.subject, row.pass+row.drops)
			}
			window := githubHandleDeadline - githubRecordReserve
			if lane.asked != 1 || lane.left < window-bus.PublishBound {
				t.Errorf("the CI lane was asked %d times, last with %s left, want once with at least %s: the store's %s less the %s that one unanswered step may take",
					lane.asked, lane.left, window-bus.PublishBound, window, bus.PublishBound)
			}
			if stored := rig.streamMessages(t, topology.CIEventsStream); len(stored) != 1 {
				t.Errorf("%s holds %d messages, want the run's lane message", topology.CIEventsStream, len(stored))
			}
		})
	}
}
