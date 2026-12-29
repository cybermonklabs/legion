package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
)

type recordedRequests struct {
	sent   []string
	answer func(subject string) string
}

func (r *recordedRequests) RequestWithContext(_ context.Context, subject string, _ []byte) (*nats.Msg, error) {
	r.sent = append(r.sent, subject)
	return &nats.Msg{Subject: subject, Data: []byte(r.answer(subject))}, nil
}

// A dedicated lane's requests reach the server only for its own stream's info, its durable's info,
// the create its topology row sends and its durable's reset. A stream's create is refused, so the
// lane cannot make a stream even when the stream is missing at its create.
func TestADedicatedLanesRequestsPassOnlyItsOwnCalls(t *testing.T) {
	t.Parallel()
	for _, lane := range dedicatedLaneCases() {
		t.Run(lane.name, func(t *testing.T) {
			t.Parallel()
			row, err := dedicatedCIRow(lane.stream, lane.durable)
			if err != nil {
				t.Fatal(err)
			}
			next := &recordedRequests{answer: func(string) string { return `{}` }}
			requests := newDedicatedCIRequests(next, lane.stream, row.Consumers[0].Config)
			durable := lane.stream + "." + lane.durable
			passed := []string{
				"$JS.API.STREAM.INFO." + lane.stream,
				"$JS.API.CONSUMER.INFO." + durable,
				"$JS.API.CONSUMER.CREATE." + durable + "." + lane.subjects,
				"$JS.API.CONSUMER.RESET." + durable,
			}
			for _, subject := range passed {
				if _, err := requests.RequestWithContext(t.Context(), subject, nil); err != nil {
					t.Errorf("%s: %v, want it passed", subject, err)
				}
			}
			other := cievidence.ReceiptsStream
			if lane.stream == other {
				other = cievidence.CopiesStream
			}
			for _, subject := range []string{
				"$JS.API.STREAM.CREATE." + lane.stream,
				"$JS.API.STREAM.UPDATE." + lane.stream,
				"$JS.API.STREAM.DELETE." + lane.stream,
				"$JS.API.CONSUMER.CREATE." + durable,
				"$JS.API.CONSUMER.DURABLE.CREATE." + durable,
				"$JS.API.CONSUMER.CREATE." + durable + ".other.>",
				"$JS.API.CONSUMER.DELETE." + durable,
				"$JS.API.CONSUMER.PAUSE." + durable,
				"$JS.API.CONSUMER.RESET." + lane.stream + ".other",
				"$JS.API.STREAM.INFO." + other,
			} {
				if _, err := requests.RequestWithContext(t.Context(), subject, nil); !errors.Is(err, errCIRequestRefused) {
					t.Errorf("%s: %v, want refused", subject, err)
				}
			}
			if !slices.Equal(next.sent, passed) {
				t.Errorf("sent %q, want only %q", next.sent, passed)
			}

			missing := &recordedRequests{answer: func(subject string) string {
				if strings.HasPrefix(subject, "$JS.API.STREAM.INFO.") {
					return `{"error":{"code":404,"err_code":10059,"description":"stream not found"}}`
				}
				return `{}`
			}}
			changes, _, err := reconcile.CreateOnly(t.Context(), newDedicatedCIRequests(missing, lane.stream, row.Consumers[0].Config), row)
			if !errors.Is(err, errCIRequestRefused) || len(changes) != 0 {
				t.Errorf("the create of %s with its stream missing made %+v and answered %v, want the stream's create refused", lane.durable, changes, err)
			}
			var unanswered *reconcile.UnansweredCreate
			if errors.As(err, &unanswered) || !errors.Is(err, bus.ErrPublishDenied) {
				t.Errorf("the refused stream create for %s answered %v, want a write never sent, not one that may have been applied", lane.durable, err)
			}
			if want := []string{"$JS.API.STREAM.INFO." + lane.stream}; !slices.Equal(missing.sent, want) {
				t.Errorf("with the stream missing sent %q, want only %q", missing.sent, want)
			}
		})
	}
}

func TestResetCIDurableRequiresAReplyForTheExpectedConsumer(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, reply, wantError string
	}{
		{"clustered", `{"type":"io.nats.jetstream.api.v1.consumer_reset_response","reset_seq":2,"created":"1970-01-01T00:00:10Z","cluster":{"leader":"one","replicas":[{"name":"two"},{"name":"three"}]}}`, ""},
		{"wrong reply type", `{"type":"io.nats.jetstream.api.v1.consumer_info_response","reset_seq":2,"created":"1970-01-01T00:00:10Z"}`, "answered with type"},
		{"wrong sequence", `{"type":"io.nats.jetstream.api.v1.consumer_reset_response","reset_seq":3,"created":"1970-01-01T00:00:10Z"}`, "answered sequence 3"},
		{"different consumer", `{"type":"io.nats.jetstream.api.v1.consumer_reset_response","reset_seq":2,"created":"1970-01-01T00:00:11Z"}`, "different generation"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			requests := &recordedRequests{answer: func(string) string { return test.reply }}
			err := resetCIDurable(t.Context(), requests, cievidence.ReceiptsStream, cievidence.ReceiptsDurable, 2, 10_000_000)
			if test.wantError == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("reset answered %v, want an error containing %q", err, test.wantError)
			}
		})
	}
}

func TestRemadeReceiptDurableKeepsFetchedButUnacknowledgedReceipts(t *testing.T) {
	t.Parallel()
	r, lane, pending := receiptDurableRecoveryRig(t)
	intake := receiptDurableRecoveryIntake(t, r, lane, r.url)
	if err := intake.ensureCIDurable(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := intake.watch(t.Context()); err != nil {
		t.Fatal(err)
	}
	position, err := readCIPosition(t.Context(), r.pool, lane.durable, false)
	if err != nil || position.lastAppliedSeq != pending-1 || position.fetchedSeq != pending {
		t.Fatalf("receipt position %+v (%v), want fetched %d and applied %d", position, err, pending, pending-1)
	}
	messages, err := intake.nats.FetchCIFrom(t.Context(), lane.stream, lane.durable, 1, r.tuning.fetchWait)
	if err != nil || len(messages) != 1 || messages[0].StreamSeq != pending {
		t.Fatalf("fetched %+v (%v), want the unapplied receipt at %d", messages, err, pending)
	}
	if gaps := r.gapRows(); len(gaps) != 0 {
		t.Fatalf("receipt recovery recorded gaps %+v", gaps)
	}
}

func TestLostCreateReplyIsReconciledBeforeBindingTheReceiptDurable(t *testing.T) {
	t.Parallel()
	r, lane, pending := receiptDurableRecoveryRig(t)
	relay := testnats.StartReplyHold(t, r.url)
	held := relay.Hold("$JS.API.CONSUMER.CREATE." + lane.stream + "." + lane.durable + "." + lane.subjects)
	intake := receiptDurableRecoveryIntake(t, r, lane, relay.URL())
	err := intake.ensureCIDurable(t.Context())
	select {
	case <-held.Withheld():
	default:
		t.Fatal("the relay never withheld the create reply")
	}
	if err != nil {
		t.Fatalf("bind after a lost create reply: %v", err)
	}
	info, err := r.js.ConsumerInfo(lane.stream, lane.durable)
	if err != nil || info.AckFloor.Stream != pending-1 {
		t.Fatalf("receipt durable after a lost create reply: %+v, %v", info, err)
	}
	if records := r.logged(ciDurableMadeAgainLine); len(records) != 0 {
		t.Fatalf("the lane claimed to have created the durable with no reply: %+v", records)
	}
	if records := r.logged("dispatch ci intake: found the durable after its create went unanswered"); len(records) != 1 ||
		records[0]["start_seq"] != float64(pending) || records[0]["at_stored_position"] != true {
		t.Fatalf("the recovered bind logged %+v, want one record confirming the resume at %d", records, pending)
	}
}

func TestAcceptedReceiptDurableCreateCanReturnAnotherCreatorsConsumer(t *testing.T) {
	t.Parallel()
	r, lane, pending := receiptDurableRecoveryRig(t)
	createSubject := "$JS.API.CONSUMER.CREATE." + lane.stream + "." + lane.durable + "." + lane.subjects
	earlierReply := make(chan []byte, 1)
	relay := testnats.StartPublishRewriteRelayOn(t, r.url, createSubject, func(data []byte) ([]byte, error) {
		msg, err := r.admin.RequestWithContext(t.Context(), createSubject, data)
		if err != nil {
			return nil, err
		}
		earlierReply <- msg.Data
		return data, nil
	})
	intake := receiptDurableRecoveryIntake(t, r, lane, relay.URL())
	if err := intake.ensureCIDurable(t.Context()); err != nil {
		t.Fatal(err)
	}
	reply := testwait.Receive(t, "the other creator's earlier response", earlierReply)
	var first nats.ConsumerInfo
	if err := json.Unmarshal(reply, &first); err != nil || first.Created.IsZero() {
		t.Fatalf("the earlier create did not succeed: %s (%v)", reply, err)
	}
	info, err := r.js.ConsumerInfo(lane.stream, lane.durable)
	if err != nil || !info.Created.Equal(first.Created) || info.AckFloor.Stream != pending-1 {
		t.Fatalf("receipt durable after the create race: %+v (%v), want the earlier creator's consumer at acknowledgment floor %d", info, err, pending-1)
	}
	if records := r.logged(ciDurableMadeAgainLine); len(records) != 1 {
		t.Fatalf("the accepted create logged %+v, want one line", records)
	}
}

func TestReceiptDurableCreateIsLoggedWhenItsResetFails(t *testing.T) {
	t.Parallel()
	r, lane, pending := receiptDurableRecoveryRig(t)
	resetSubject := "$JS.API.CONSUMER.RESET." + lane.stream + "." + lane.durable
	relay := testnats.StartPublishRewriteRelayOn(t, r.url, resetSubject, func([]byte) ([]byte, error) {
		return []byte(`{"seq":"invalid"}`), nil
	})
	intake := receiptDurableRecoveryIntake(t, r, lane, relay.URL())
	var apiErr *reconcile.APIError
	if err := intake.ensureCIDurable(t.Context()); !errors.As(err, &apiErr) {
		t.Fatalf("bind with a rejected reset answered %v, want a JetStream error", err)
	}
	if logs := r.logged(ciDurableMadeAgainLine); len(logs) != 1 || logs[0]["start_seq"] != nil {
		t.Fatalf("the accepted create logged %+v, want one record without a confirmed start", logs)
	}
	second := receiptDurableRecoveryIntake(t, r, lane, r.url)
	if err := second.ensureCIDurable(t.Context()); err != nil {
		t.Fatalf("retry bind after the failed reset: %v", err)
	}
	info, err := r.js.ConsumerInfo(lane.stream, lane.durable)
	if err != nil || info.AckFloor.Stream != pending-1 {
		t.Fatalf("receipt durable after retrying the reset: %+v, %v", info, err)
	}
	if logs := r.logged(ciDurableMovedLine); len(logs) != 1 || logs[0]["start_seq"] != float64(pending) {
		t.Fatalf("retry logged %+v, want one reset to %d", logs, pending)
	}
}

func TestReceiptDurableRecoveryDoesNotResetAReplacementStream(t *testing.T) {
	t.Parallel()
	r, lane, _ := receiptDurableRecoveryRig(t)
	before, err := r.js.StreamInfo(lane.stream)
	if err != nil {
		t.Fatal(err)
	}
	createSubject := "$JS.API.CONSUMER.CREATE." + lane.stream + "." + lane.durable + "." + lane.subjects
	relay := testnats.StartUnansweredRelayOn(t, r.url, createSubject)
	release := make(chan struct{}, 1)
	defer close(release)
	relay.HoldNext(release)
	intake := receiptDurableRecoveryIntake(t, r, lane, relay.URL())
	bound := make(chan error, 1)
	go func() { bound <- intake.ensureCIDurable(t.Context()) }()
	testwait.Until(t, "the consumer create request to reach the relay", func() (int, bool) {
		sent := relay.Sent()
		return sent, sent == 1
	})
	if err := r.js.DeleteStream(lane.stream); err != nil {
		t.Fatal(err)
	}
	makeDedicatedTestStream(t, r.js, lane.stream, lane.subjects)
	after, err := r.js.StreamInfo(lane.stream)
	if err != nil {
		t.Fatal(err)
	}
	if bus.StreamEpoch(after.Created) == bus.StreamEpoch(before.Created) {
		t.Fatal("the fixture recreated the stream without changing its epoch")
	}
	for i := 3; i <= 5; i++ {
		r.publish(lane.message(i))
	}
	release <- struct{}{}
	if err := testwait.Receive(t, "the bind to finish after stream replacement", bound); err == nil || !strings.Contains(err.Error(), "changed during durable recovery") {
		t.Fatalf("bind across stream replacement answered %v, want an epoch change", err)
	}
	second := receiptDurableRecoveryIntake(t, r, lane, r.url)
	if err := second.ensureCIDurable(t.Context()); err != nil {
		t.Fatal(err)
	}
	info, err := r.js.ConsumerInfo(lane.stream, lane.durable)
	if err != nil || info.AckFloor.Stream != 0 {
		t.Fatalf("receipt durable on replacement stream created at %s has state %+v (%v), want no skip before sequence 1", after.Created, info, err)
	}
}

func receiptDurableRecoveryRig(t *testing.T) (*ciRig, dedicatedLaneCase, uint64) {
	t.Helper()
	r := newCIRig(t, cievents.Default(), ciRigOptions{noDurable: true})
	lane := dedicatedLaneCases()[1]
	makeDedicatedTestStream(t, r.js, lane.stream, lane.subjects)
	initial := provisionFromRow(t, r.js, lane.stream)
	first, stop := r.startLane(lane.durable)
	r.awaitLane(first, r.publish(lane.message(1)), initial.Created)
	stop()
	pending := r.publish(lane.message(2))
	stream, err := r.js.StreamInfo(lane.stream)
	if err != nil {
		t.Fatal(err)
	}
	if err := recordCIFetch(t.Context(), r.pool, lane.durable, bus.StreamEpoch(stream.Created), pending, stream.State.LastTime, stream.State.LastTime); err != nil {
		t.Fatal(err)
	}
	if err := r.js.DeleteConsumer(lane.stream, lane.durable); err != nil {
		t.Fatal(err)
	}
	return r, lane, pending
}

func receiptDurableRecoveryIntake(t *testing.T, r *ciRig, lane dedicatedLaneCase, url string) *CIIntake {
	t.Helper()
	client, err := bus.Connect([]string{url}, bus.WithName(ciIntakeConnectionName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return newCILane(r.tuning, client, r.pool, nil, r.registry, lane.stream, lane.durable, lane.durable)
}
