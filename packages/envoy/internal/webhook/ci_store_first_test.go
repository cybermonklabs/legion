package webhook

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/topology"
)

func refusingRecorder() *mockRecorder {
	refused := errors.New("the CI record takes no write")
	return &mockRecorder{err: refused, suiteErr: refused, eventErr: refused, heldErr: refused, statusErr: refused}
}

func TestADeliveryWhoseRecordWasRefusedStoresOneCopyPerEpochAndAReceiptPairPerAttempt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, event string
		body        func(t *testing.T) []byte
		lane        int
		replaced    bool
	}{
		{"a pull request's workflow run", "workflow_run", pullRequestRun, 1, false},
		{"a pull request's workflow run, the copy stream replaced between the two", "workflow_run", pullRequestRun, 1, true},
		{"a pull request's check run", "check_run", func(t *testing.T) []byte { return githubFixtureBody(t, "recorded/check_run-completed.json") }, 0, false},
		{"a check run of no pull request", "check_run", func(t *testing.T) []byte { return githubFixtureBody(t, "check-run-actions-job-without-pr.json") }, 0, false},
		{"a commit status", "status", func(t *testing.T) []byte { return githubFixtureBody(t, "status-example.json") }, 0, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, url := testnats.Start(t)
			rig := newCILaneRigOn(t, url, smallStream)
			epoch := addCopyStream(t, rig.js, 12*time.Hour)
			recorder := refusingRecorder()
			handler := GitHubHandler("s", "@legion", "", rig.client, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
				WithCILane(rig.client, rig.registry.NewCounter("ci_lane_store_first", "test")), WithStatusApp(ciCopyStatusApp),
				WithCICopies(true, func() int64 { return epoch }, copyEpochRead(&epoch)), WithCISessionFollowers(alwaysFollowCI))
			body, delivery := row.body(t), uuid.NewString()
			post := func() *httptest.ResponseRecorder {
				return serveSigned(handler, row.event, delivery, body, "integration", ciCopyStatusApp)
			}
			held := func(stream string, want int, when string) []*nats.RawStreamMsg {
				t.Helper()
				messages := rig.streamMessages(t, stream)
				if len(messages) != want {
					t.Fatalf("%s, %s holds %d messages, want %d", when, stream, len(messages), want)
				}
				return messages
			}
			stored := func(want int, when string) {
				t.Helper()
				copy := held(cievidence.CopiesStream, 1, when)[0]
				receipts := held(cievidence.ReceiptsStream, want, when)
				for i, msg := range receipts[want-2:] {
					receipt, err := contracts.DecodeGitHubCIReceipt(msg.Subject, envelopeOf(t, msg))
					accepted := i == 1
					if err != nil || msg.Header.Get(nats.MsgIdHdr) != "" || !receipt.ReceiptFirst || receipt.CopyAccepted != accepted ||
						receipt.DeliveryGUID != delivery || receipt.RawEpoch != epoch || (accepted && receipt.RawSequence != copy.Sequence) {
						t.Fatalf("%s, receipt %d = %+v (%v), want attempt receipt for %s at epoch %d and accepted sequence %d", when, i, receipt, err, delivery, epoch, copy.Sequence)
					}
				}
				held(topology.CIEventsStream, row.lane, when)
			}

			if answer := post(); answer.Code != http.StatusServiceUnavailable {
				t.Fatalf("the delivery whose record was refused: status %d %q, want 503", answer.Code, answer.Body.String())
			}
			stored(2, "after the refusal")
			if told := rig.notificationSubjects(t); len(told) != 0 {
				t.Errorf("agents were told of %q before the record held the delivery, want nothing", told)
			}

			if row.replaced {
				if err := rig.js.DeleteStream(cievidence.CopiesStream); err != nil {
					t.Fatal(err)
				}
				before := epoch
				if epoch = addCopyStream(t, rig.js, 12*time.Hour); epoch == before {
					t.Fatalf("the copy stream kept its epoch %d", epoch)
				}
			}
			*recorder = mockRecorder{}
			var told []string
			for i, when := range []string{"after the redelivery", "after one more redelivery"} {
				if answer := post(); answer.Code != http.StatusOK {
					t.Fatalf("%s: status %d %q, want 200", when, answer.Code, answer.Body.String())
				}
				stored(4+2*i, when)
				now := rig.notificationSubjects(t)
				if len(now) == 0 || told != nil && !slices.Equal(now, told) {
					t.Errorf("%s agents were told of %q, want each notification once and as before, %q", when, now, told)
				}
				told = now
			}
		})
	}
}

func TestADeliveryStaysRecordedAndToldWhenOnlyItsStoresRefuse(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		copyErr error
		laneErr error
	}{
		{"the copy", errors.New("the test's bus stores no copy"), nil},
		{"the lane message", nil, errors.New("the test's bus stores no lane message")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			publisher := &copyFailingPublisher{copyErr: row.copyErr}
			recorder := &mockRecorder{}
			lane := &recordingLane{err: row.laneErr}
			handler := GitHubHandler("s", "@legion", "", publisher, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
				withFixtureCICopies(), WithCILane(lane, metrics.New().NewCounter("ci_lane_refusing", "test")))
			body, delivery := pullRequestRun(t), uuid.NewString()
			if answer := serveSigned(handler, "workflow_run", delivery, body, "", ""); answer.Code != http.StatusServiceUnavailable {
				t.Fatalf("status %d %q, want 503", answer.Code, answer.Body.String())
			}
			if len(lane.published) != 1 {
				t.Errorf("the lane was asked to store %d messages, want 1 whatever the copy's store answered", len(lane.published))
			}
			if len(recorder.eventCalls) != 1 {
				t.Errorf("the CI record took %d of the run's events, want 1", len(recorder.eventCalls))
			}
			for _, topic := range githubLaneTopics(t, delivery, body) {
				if !slices.ContainsFunc(publisher.published, func(item contracts.Envelope) bool { return item.Topic == topic }) {
					t.Errorf("no agent was told on %s", topic)
				}
			}
		})
	}
}

type stalledStores struct{ mockPublisher }

func (p *stalledStores) PublishStoredEachWithin(ctx context.Context, _ contracts.Envelope, _, _ string, _ func(string, bool, bool, int)) (uint64, error) {
	<-ctx.Done()
	return 0, ctx.Err()
}

func (p *stalledStores) PublishCICopyWithin(ctx context.Context, _ contracts.Envelope, _ string, _ int64, _ func(string, bool, bool, int)) (uint64, error) {
	<-ctx.Done()
	return 0, ctx.Err()
}

func (p *stalledStores) PublishCI(ctx context.Context, _ contracts.Envelope) (bus.StoredAck, error) {
	<-ctx.Done()
	return bus.StoredAck{}, ctx.Err()
}

type timedRecorder struct {
	mockRecorder
	left time.Duration
}

func (r *timedRecorder) RecordSuiteEvent(ctx context.Context, observation contracts.SuiteEventObservation) (cistore.Decision, error) {
	if deadline, ok := ctx.Deadline(); ok {
		r.left = time.Until(deadline)
	}
	return r.mockRecorder.RecordSuiteEvent(ctx, observation)
}

func TestStoresThatNeverAnswerLeaveTheRecordItsTime(t *testing.T) {
	t.Parallel()
	body := pullRequestRun(t)
	synctest.Test(t, func(t *testing.T) {
		stores, recorder := &stalledStores{}, &timedRecorder{}
		handler := GitHubHandler("s", "@legion", "", stores, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
			withFixtureCICopies(), WithCILane(stores, metrics.New().NewCounter("ci_lane_stalled", "test")))
		if answer := serveSigned(handler, "workflow_run", uuid.NewString(), body, "", ""); answer.Code != http.StatusServiceUnavailable {
			t.Errorf("status %d %q, want 503", answer.Code, answer.Body.String())
		}
		if len(recorder.eventCalls) != 1 || recorder.left != githubRecordReserve {
			t.Errorf("the CI record took %d of the run's events with %s left, want 1 with %s", len(recorder.eventCalls), recorder.left, githubRecordReserve)
		}
	})
}
