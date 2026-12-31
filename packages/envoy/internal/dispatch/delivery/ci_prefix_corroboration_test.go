package delivery

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestOrdinaryPrefixRequiresCorroboration(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"confirmed_gone", "durable_delivers", "second_read_fails"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			checkOrdinaryPrefix(t, path)
		})
	}
}

func TestAFetchedRangeNeedsBothStreamRepliesPastItsLastCopy(t *testing.T) {
	t.Parallel()
	checkOrdinaryPrefix(t, "fetched_range")
}

func checkOrdinaryPrefix(t *testing.T, path string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	url := testnats.URL(t)
	rig := newCIRigOn(t, url, cievents.Default(), ciRigOptions{noDurable: true})
	stream := cievidence.CopiesStream
	if _, err := rig.js.AddStream(&natsgo.StreamConfig{Name: stream, Subjects: []string{cievidence.CopiesSubjects}, Storage: natsgo.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.js.AddConsumer(stream, &natsgo.ConsumerConfig{Durable: bus.DispatchCIDurable,
		FilterSubject: cievidence.CopiesSubjects, AckPolicy: natsgo.AckExplicitPolicy}); err != nil {
		t.Fatal(err)
	}
	for seq := uint64(1); seq <= 4; seq++ {
		if ack, err := rig.js.Publish(cievidence.CopiesSubjectPrefix+"acme.widgets.check_run.completed", []byte("copy")); err != nil || ack.Sequence != seq {
			t.Fatalf("publish copy %d: %v, %v", seq, ack, err)
		}
	}
	reader, err := rig.js.PullSubscribe(cievidence.CopiesSubjects, "", natsgo.Bind(stream, bus.DispatchCIDurable))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Unsubscribe()
	first, err := reader.Fetch(1, natsgo.MaxWait(5*time.Second))
	if err != nil || len(first) != 1 {
		t.Fatalf("fetch first copy: %d, %v", len(first), err)
	}
	meta, err := first[0].Metadata()
	if err != nil || meta.Sequence.Stream != 1 {
		t.Fatalf("first copy: %v, %v", meta, err)
	}
	if err := first[0].AckSync(natsgo.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	info, err := rig.js.StreamInfo(stream)
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := rig.js.ConsumerInfo(stream, bus.DispatchCIDurable)
	if err != nil || consumer.AckFloor.Stream != 1 {
		t.Fatalf("prefix checkpoint: %v, %v", consumer, err)
	}
	if path != "durable_delivers" && path != "fetched_range" {
		if err := rig.js.PurgeStream(stream, &natsgo.StreamPurgeRequest{Sequence: 5}); err != nil {
			t.Fatal(err)
		}
	}

	subject := "$JS.API.STREAM.INFO." + stream
	relay := testnats.StartUnansweredRelayOn(t, url, subject)
	proxy := testnats.StartProxy(t, relay.URL())
	client, err := bus.Connect([]string{proxy.URL()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	control := testnats.Connect(t, url)
	t.Cleanup(control.Close)
	inbox := control.NewInbox()
	sub, err := control.Subscribe(inbox, func(msg *natsgo.Msg) {
		if path == "second_read_fails" {
			if err := msg.Respond([]byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":400,"err_code":10003,"description":"test second stream read failed"}}`)); err != nil {
				t.Error(err)
			}
			return
		}
		answer, err := control.RequestWithContext(ctx, subject, msg.Data)
		if err != nil {
			t.Error(err)
			return
		}
		var response map[string]json.RawMessage
		if err := json.Unmarshal(answer.Data, &response); err != nil {
			t.Error(err)
			return
		}
		var state map[string]json.RawMessage
		if err := json.Unmarshal(response["state"], &state); err != nil {
			t.Error(err)
			return
		}
		state["first_seq"] = json.RawMessage("5")
		state["messages"] = json.RawMessage("0")
		response["state"], err = json.Marshal(state)
		if err != nil {
			t.Error(err)
			return
		}
		body, err := json.Marshal(response)
		if err != nil {
			t.Error(err)
			return
		}
		if err := msg.Respond(body); err != nil {
			t.Error(err)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Unsubscribe()
	if err := control.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	switch path {
	case "durable_delivers", "fetched_range":
		relay.Misdirect(0, 1, inbox)
	case "second_read_fails":
		relay.Misdirect(1, 1, inbox)
	}
	intake := newCILane(rig.tuning, client, rig.pool, storetest.RawLeases(t, rig.pool), rig.registry, stream, bus.DispatchCIDurable, bus.DispatchCICopiesPosition)
	hold := intakeHoldName(intake.positionKey)
	laneWriterHold(t, ctx, rig.pool, hold, intake.holder)
	writer := cievents.CILaneWriter{Writer: cievents.CILaneIntake, Generation: cievents.CILaneGeneration, Holder: intake.holder, HoldName: hold}
	if _, err := laneWriterTake(ctx, rig.pool, writer); err != nil {
		t.Fatal(err)
	}
	epoch := bus.StreamEpoch(info.Created)
	applied := int64(1)
	if path == "fetched_range" {
		applied = 4
		if _, err := rig.pool.Exec(ctx, `insert into ci_event_gaps
			(stream_epoch, first_seq, last_seq, gap_from, gap_to, reason, durable_proved, unmeasured)
			values ($1, 2, 3, $2, $2, 'fetched_not_applied', true, false)`, epoch, meta.Timestamp); err != nil {
			t.Fatal(err)
		}
		if _, err := rig.pool.Exec(ctx, `insert into ci_loss_recovery
			(stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase, unknown_reason)
			values ($1, 2, 3, 3, $2, $3, 'unknown', 'receipt_window_incomplete')`,
			epoch, meta.Timestamp.Add(-time.Second), meta.Timestamp); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := rig.pool.Exec(ctx, `insert into ci_event_positions
		(durable, worker, last_applied_seq, last_applied_published_at, last_commit_at, fetched_seq, stream_epoch,
		 consumer_created, behind_since, last_applied_published_epoch, last_applied_published_bound)
		values ($1, 0, $5, $2, now(), $5, $3, $4, $2, $3, $2)`,
		bus.DispatchCICopiesPosition, meta.Timestamp, epoch, bus.StreamEpoch(consumer.Created), applied); err != nil {
		t.Fatal(err)
	}
	meters := metrics.New()
	intake.metrics = registerCIIntakeMetrics(meters, intake.heldCount, intake.replayer.Attempts)
	intake.windowFailures = ciIntakeWindowFailures(meters)
	watch := func() error {
		return intake.recordPosition(ctx, func(ctx context.Context, _ ciPosition) (ciStreamReading, bus.CIConsumerState, error) {
			return intake.readDedicatedCIStream(ctx, ciConsumerRead{}, nil)
		})
	}
	before := len(proxy.Traffic().APIRequests)
	err = watch()
	requests := proxy.Traffic().APIRequests[before:]
	var streamReads, consumerReads int
	for _, request := range requests {
		switch {
		case request.Subject == subject:
			streamReads++
		case strings.HasPrefix(request.Subject, "$JS.API.CONSUMER.INFO."):
			consumerReads++
		}
	}
	if streamReads != 2 || consumerReads != 1 || len(requests) != 3 {
		t.Fatalf("watch sent %v, want two stream-info requests and one consumer-info request", requests)
	}
	failed := err != nil
	if path == "second_read_fails" {
		if err == nil || !strings.Contains(err.Error(), "read the stream's clock") || !strings.Contains(err.Error(), "test second stream read failed") {
			t.Fatalf("second stream read returned %v, want the test failure before commit", err)
		}
	} else if err != nil {
		t.Fatal(err)
	}
	if path == "fetched_range" {
		requireGrant := func(want int64) {
			t.Helper()
			var watermark int64
			var cutoff *time.Time
			err := rig.pool.QueryRow(ctx, `select coalesce(request_retained_through, 0), request_earliest_at
				from ci_loss_recovery where stream_epoch=$1 and first_seq=2 and last_seq=3`, epoch).Scan(&watermark, &cutoff)
			if err != nil || watermark != want || want == 0 && cutoff != nil ||
				want != 0 && (cutoff == nil || !cutoff.Equal(meta.Timestamp.Truncate(time.Microsecond))) {
				t.Fatalf("the watch granted %d at %v (%v), want watermark %d with the fetch proof's cutoff if granted", watermark, cutoff, err, want)
			}
		}
		requireGrant(0)
		relay.Misdirect(1, 1, inbox)
		if err := watch(); err != nil {
			t.Fatal(err)
		}
		if got := relay.Sent(); got != 2 {
			t.Fatalf("the second-reply check sent %d stream-info requests, want 2", got)
		}
		requireGrant(0)
		for _, first := range []uint64{3, 4} {
			if err := rig.js.PurgeStream(stream, &natsgo.StreamPurgeRequest{Sequence: first}); err != nil {
				t.Fatal(err)
			}
			if err := watch(); err != nil {
				t.Fatal(err)
			}
			if first == 3 {
				requireGrant(0)
			} else {
				requireGrant(4)
			}
		}
		return
	}
	if path == "durable_delivers" {
		batch, err := reader.Fetch(3, natsgo.MaxWait(5*time.Second))
		if err != nil || len(batch) != 3 {
			t.Fatalf("fetch retained copies: %d, %v", len(batch), err)
		}
		for i, msg := range batch {
			m, err := msg.Metadata()
			if err != nil || m.Sequence.Stream != uint64(i+2) {
				t.Fatalf("retained copy %d: %v, %v", i+2, m, err)
			}
		}
	}
	var gaps, work, waiting int
	var firstSeq, lastSeq int64
	if err := rig.pool.QueryRow(ctx, `select (select count(*) from ci_event_gaps), count(*),
		count(*) filter (where phase = 'waiting'), coalesce(min(first_seq),0), coalesce(max(last_seq),0)
		from ci_loss_recovery`).Scan(&gaps, &work, &waiting, &firstSeq, &lastSeq); err != nil {
		t.Fatal(err)
	}
	t.Logf("PREFIX_WIRE path=%s nats=%d stream_info=%d consumer_info=%d github=0 gaps=%d work=%d waiting=%d range=%d..%d aborted=%t",
		path, len(requests), streamReads, consumerReads, gaps, work, waiting, firstSeq, lastSeq, failed)
	if path == "confirmed_gone" {
		var requestThrough int64
		if err := rig.pool.QueryRow(ctx, `select coalesce(max(request_retained_through), 0) from ci_loss_recovery`).Scan(&requestThrough); err != nil {
			t.Fatal(err)
		}
		if requestThrough != 4 {
			t.Fatalf("request watermark = %d, want same-pass ordinary request watermark at 4", requestThrough)
		}
		if work != 1 || waiting != 1 || firstSeq != 2 || lastSeq != 4 {
			t.Fatalf("the same pass wrote %d work rows (%d waiting), extent %d..%d; want one waiting row 2..4", work, waiting, firstSeq, lastSeq)
		}
	} else if gaps != 0 || work != 0 {
		t.Fatalf("%s wrote gaps=%d and work=%d, want neither", path, gaps, work)
	}
}
