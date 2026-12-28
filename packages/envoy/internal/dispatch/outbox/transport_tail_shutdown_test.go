package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

//nolint:paralleltest // HoldStalledWriteFrom and goroutinetest inspect all goroutine stacks to identify exact outbox body and transport leaf goroutines.
func TestOutboxShutdownRetainsAdmittedWriteKeepsEventOwedAndRetriesUnderSameMsgID(t *testing.T) {
	t.Run("stalled_admitted_write", func(t *testing.T) {
		testnats.RequireSocketQueues(t)
		_, url := testnats.Start(t)
		bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
		hold := testnats.StartHandshakeHold(t, url)
		ackClock := clocktest.New(time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC))
		client, err := bus.Connect(
			[]string{hold.URL()},
			bus.WithPublishAcknowledgementClock(ackClock),
			bus.WithStreamSubjectsRefresh(time.Hour),
		)
		if err != nil {
			t.Fatalf("connect the outbox publisher client: %v", err)
		}
		t.Cleanup(func() { bustest.Close(t, client) })

		database := storetest.Open(t)
		seedIssue(t, database, "T-1", nil)
		broker := events.NewBroker()
		recorder := &storetest.StatementRecorder{}
		tracedPool := storetest.Traced(t, database.Pool, recorder, nil)
		outboxStore := &store.Store{Pool: tracedPool}

		warmup := appendEvent(t, database, broker, model.Event{
			IssueKey: new("T-1"),
			Type:     "message.created",
			Actor:    model.Actor{Kind: "user", ID: "alice"},
			Payload: model.MessageEventPayload{Message: model.Message{
				ID: uuid.NewString(), IssueKey: new("T-1"), Body: "warm up JetStream async reply subscription",
			}},
		})

		first := New(Deps{
			Store:     outboxStore,
			Publisher: client,
			Broker:    broker,
			Listen:    database.Pool.Listener,
		})
		atRest := restReading(t, first)
		runCtx, cancelRun := context.WithCancel(context.Background())
		runID, runDone := startTracked(t, func() { first.Run(runCtx) })
		t.Cleanup(func() {
			cancelRun()
			testwait.ReceiveInCleanup(t, "the first outbox Run to return", runDone)
		})

		waitFor(t, "the warmup event marked published", func() bool {
			return publishedAt(t, database, warmup.ID) != nil
		})
		atRest("the first outbox resting after publishing the warmup event")

		reader := testnats.Connect(t, url)
		t.Cleanup(reader.Close)
		if got := len(streamMessages(t, reader)); got != 2 {
			t.Fatalf("stream holds %d messages after warmup, want 2", got)
		}

		body := strings.Repeat("x", 384<<10)
		sample, err := envelope(model.Event{
			ID:       999999,
			IssueKey: new("T-1"),
			Type:     "message.created",
			Actor:    model.Actor{Kind: "user", ID: "alice"},
			Payload: model.MessageEventPayload{Message: model.Message{
				ID: uuid.NewString(), IssueKey: new("T-1"), Body: body,
			}},
		}, "", nil)
		if err != nil {
			t.Fatalf("build sample envelope: %v", err)
		}
		sampleData, err := json.Marshal(sample)
		if err != nil {
			t.Fatalf("encode sample envelope: %v", err)
		}
		sampleSize := bus.MessageBytes(&natsgo.Msg{
			Subject: sample.Topic,
			Data:    sampleData,
			Header:  natsgo.Header{natsgo.MsgIdHdr: []string{bus.StoredMsgID(sample)}},
		})
		limit := client.PayloadLimit()
		if sampleSize < 256<<10 || int64(sampleSize) > limit {
			t.Fatalf("sample message size is %d bytes with payload limit %d, want [256 KiB, %d]", sampleSize, limit, limit)
		}

		conn := client.Connection()
		var event model.Event
		var batchID, leafID uint64
		thaw := hold.HoldStalledWriteFrom(t, conn, func() uint64 {
			event = appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"),
				Type:     "message.created",
				Actor:    model.Actor{Kind: "user", ID: "alice"},
				Payload: model.MessageEventPayload{Message: model.Message{
					ID: uuid.NewString(), IssueKey: new("T-1"), Body: body,
				}},
			})
			batchID = testwait.Until(t, "the outbox batch goroutine to wait inside window.retained", func() (uint64, bool) {
				return findOutboxBatchInRetained(runID)
			})
			leafID = testwait.Until(t, "the outbox leaf goroutine to enter (*Conn).publish", func() (uint64, bool) {
				return findOutboxLeafPublish(batchID)
			})
			return leafID
		})
		t.Cleanup(thaw)
		if t.Failed() {
			return
		}

		if !goroutinetest.Live(runID) || !goroutinetest.Live(batchID) {
			t.Fatalf("outbox body goroutines run=%d (%t) batch=%d (%t) must be live before cancellation",
				runID, goroutinetest.Live(runID), batchID, goroutinetest.Live(batchID))
		}
		requireOutboxOwnWrite(t, conn, leafID)

		cancelRun()
		testwait.Receive(t, "Outbox.Run to return while its admitted NATS write remains stalled", runDone)
		testwait.Eventually(t, "Outbox.Run goroutine to exit", func() bool { return !goroutinetest.Live(runID) })
		testwait.Eventually(t, "the outbox batch goroutine to exit", func() bool { return !goroutinetest.Live(batchID) })
		testwait.Eventually(t, "the stopped outbox pool to release every connection", func() bool {
			return tracedPool.Stat().AcquiredConns() == 0
		})
		requireNoPublisherHold(t, database)
		requireOutboxOwnWrite(t, conn, leafID)

		if got := publishedAt(t, database, event.ID); got != nil {
			t.Fatalf("uncertain event %d was marked published at %v", event.ID, *got)
		}
		owed, next, attempts, versionAfterStop := eventRecord(t, database, event.ID)
		if attempts != 0 || next != nil || !slices.Equal(owed, []string{model.OwedTopicFamily}) {
			t.Fatalf("uncertain event %d record = (owed=%v, next=%v, attempts=%d), want (owed=[%s], next=nil, attempts=0)",
				event.ID, owed, next, attempts, model.OwedTopicFamily)
		}
		if dests, _ := publishedDestinations(t, database, event.ID); len(dests) != 0 {
			t.Fatalf("uncertain event %d recorded published_destinations=%v before any ack, want empty", event.ID, dests)
		}
		statementsAfterStop := len(recorder.Statements())

		closeIt, release, joinTransport := client.CaptureClose()
		closerID, closed := startTracked(t, closeIt)
		joinerID, joined := startTracked(t, joinTransport)
		t.Cleanup(func() {
			release()
			thaw()
			testwait.ReceiveInCleanup(t, "captured Close to return", closed)
			testwait.ReceiveInCleanup(t, "captured transport join to return", joined)
		})
		awaitWaitingFrame(t, closerID, ".(*Client).closeOn(", closed)
		awaitWaitingFrame(t, joinerID, ".(*transportTails).join(", joined)
		requireOutboxOwnWrite(t, conn, leafID)

		release()
		testwait.Receive(t, "captured Close to return after raw socket release without thawing the proxy", closed)
		testwait.Receive(t, "joinTransport to return once the retained outbox write exits", joined)
		testwait.Eventually(t, "the retained outbox leaf goroutine to exit", func() bool { return !goroutinetest.Live(leafID) })
		if !conn.IsClosed() {
			t.Fatalf("captured connection status = %v after Close and release, want CLOSED", conn.Status())
		}
		if late := recorder.Statements()[statementsAfterStop:]; len(late) != 0 {
			t.Fatalf("stopped outbox executed %d late DB statement(s) after Run returned: %v", len(late), late)
		}
		_, _, _, versionAfterRelease := eventRecord(t, database, event.ID)
		if versionAfterRelease != versionAfterStop {
			t.Fatalf("event %d row version changed from %s to %s after Outbox.Run returned", event.ID, versionAfterStop, versionAfterRelease)
		}
		if leaked := messagesForEvent(t, reader, event.ID); len(leaked) != 0 {
			t.Fatalf("stream holds %d message(s) for event %d before retry, want 0", len(leaked), event.ID)
		}
		thaw()

		retryClient, err := bus.Connect([]string{url}, bus.WithStreamSubjectsRefresh(time.Hour))
		if err != nil {
			t.Fatalf("connect the retry outbox client: %v", err)
		}
		t.Cleanup(func() { bustest.Close(t, retryClient) })
		stopRetry := runOn(t, New(Deps{
			Store:     database,
			Publisher: retryClient,
			Broker:    events.NewBroker(),
			Listen:    database.Pool.Listener,
		}))
		defer stopRetry()

		waitFor(t, "the retry outbox to publish the owed event", func() bool {
			return publishedAt(t, database, event.ID) != nil
		})
		stopRetry()

		legacyTopic := "notifications.dispatch.issue.T-1.message.created"
		projectTopic := "notifications.dispatch.issue.TT.T-1.message.created"
		wantLegacyMsgID := fmt.Sprintf("dispatch-%d:%s", event.ID, legacyTopic)
		wantProjectMsgID := fmt.Sprintf("dispatch-%d:%s", event.ID, projectTopic)

		owed, next, attempts, _ = eventRecord(t, database, event.ID)
		if len(owed) != 0 || next != nil || attempts != 0 {
			t.Fatalf("retried event %d record = (owed=%v, next=%v, attempts=%d), want empty owed, nil next, 0 attempts",
				event.ID, owed, next, attempts)
		}
		dests, _ := publishedDestinations(t, database, event.ID)
		if !slices.Equal(dests, []string{legacyTopic, projectTopic}) {
			t.Fatalf("retried event %d published_destinations = %v, want [%s %s]", event.ID, dests, legacyTopic, projectTopic)
		}
		stored := messagesForEvent(t, reader, event.ID)
		if len(stored) != 2 {
			t.Fatalf("stream holds %d copies for retried event %d, want 2 (one per issue topic)", len(stored), event.ID)
		}
		requireOneCopyWithMsgID(t, stored, legacyTopic, wantLegacyMsgID)
		requireOneCopyWithMsgID(t, stored, projectTopic, wantProjectMsgID)
	})

	t.Run("late_ack_after_body_return", func(t *testing.T) {
		_, url := testnats.Start(t)
		bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
		proxy := testnats.StartProxy(t, url)
		ackClock := clocktest.New(time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC))
		client, err := bus.Connect(
			[]string{proxy.URL()},
			bus.WithPublishAcknowledgementClock(ackClock),
			bus.WithStreamSubjectsRefresh(time.Hour),
		)
		if err != nil {
			t.Fatalf("connect the outbox publisher client: %v", err)
		}
		t.Cleanup(func() { bustest.Close(t, client) })

		database := storetest.Open(t)
		seedIssue(t, database, "T-1", nil)
		if _, err := database.Pool.Exec(context.Background(), `
			insert into issues (key, project_key, number, title, route, created_by, rank)
			values ('T-2', 'TT', 2, 'Test issue 2', null, '{"kind":"user","id":"alice"}', 'V')
		`); err != nil {
			t.Fatalf("create second issue: %v", err)
		}
		broker := events.NewBroker()
		recorder := &storetest.StatementRecorder{}
		tracedPool := storetest.Traced(t, database.Pool, recorder, nil)
		outboxStore := &store.Store{Pool: tracedPool}

		seeded := appendEvents(t, database, broker,
			model.Event{
				IssueKey: new("T-1"),
				Type:     "message.created",
				Actor:    model.Actor{Kind: "user", ID: "alice"},
				Payload: model.MessageEventPayload{Message: model.Message{
					ID: uuid.NewString(), IssueKey: new("T-1"), Body: "late ack event 1",
				}},
			},
			model.Event{
				IssueKey: new("T-2"),
				Type:     "message.created",
				Actor:    model.Actor{Kind: "user", ID: "alice"},
				Payload: model.MessageEventPayload{Message: model.Message{
					ID: uuid.NewString(), IssueKey: new("T-2"), Body: "late ack event 2",
				}},
			},
		)
		event1, event2 := seeded[0], seeded[1]
		legacy1 := "notifications.dispatch.issue.T-1.message.created"
		project1 := "notifications.dispatch.issue.TT.T-1.message.created"
		legacy2 := "notifications.dispatch.issue.T-2.message.created"
		project2 := "notifications.dispatch.issue.TT.T-2.message.created"
		wantLegacy1MsgID := fmt.Sprintf("dispatch-%d:%s", event1.ID, legacy1)
		wantProject1MsgID := fmt.Sprintf("dispatch-%d:%s", event1.ID, project1)
		wantLegacy2MsgID := fmt.Sprintf("dispatch-%d:%s", event2.ID, legacy2)
		wantProject2MsgID := fmt.Sprintf("dispatch-%d:%s", event2.ID, project2)

		ack1 := proxy.WithholdPublishAck(bus.Stream, 1)
		t.Cleanup(ack1.Release)
		ack2 := proxy.WithholdPublishAck(bus.Stream, 2)
		t.Cleanup(ack2.Release)

		first := New(Deps{
			Store:     outboxStore,
			Publisher: client,
			Broker:    broker,
			Listen:    database.Pool.Listener,
		})
		runCtx, cancelRun := context.WithCancel(context.Background())
		runID, runDone := startTracked(t, func() { first.Run(runCtx) })
		t.Cleanup(func() {
			cancelRun()
			ack1.Release()
			ack2.Release()
			testwait.ReceiveInCleanup(t, "the first outbox Run to return", runDone)
		})

		testwait.Receive(t, "the proxy to withhold the stream acknowledgement for sequence 1", ack1.Held())
		testwait.Receive(t, "the proxy to withhold the stream acknowledgement for sequence 2", ack2.Held())

		reader := testnats.Connect(t, url)
		t.Cleanup(reader.Close)
		beforeStopMsgs := streamMessages(t, reader)
		if len(beforeStopMsgs) != 2 {
			t.Fatalf("stream holds %d messages while both first-destination acks are withheld, want 2", len(beforeStopMsgs))
		}
		requireOneCopyWithMsgID(t, beforeStopMsgs, legacy1, wantLegacy1MsgID)
		requireOneCopyWithMsgID(t, beforeStopMsgs, legacy2, wantLegacy2MsgID)

		batchID := testwait.Until(t, "the outbox batch goroutine to wait in sendChains", func() (uint64, bool) {
			return findOutboxBatchInSendChains(runID)
		})
		leaves := testwait.Until(t, "both retained acknowledgement leaf goroutines to wait in (*window).acknowledged", func() ([]uint64, bool) {
			ids := findOutboxAckLeaves(batchID)
			return ids, len(ids) == 2
		})

		cancelRun()
		testwait.Receive(t, "Outbox.Run to return while both acknowledgement leaves remain retained", runDone)
		testwait.Eventually(t, "Outbox.Run goroutine to exit", func() bool { return !goroutinetest.Live(runID) })
		testwait.Eventually(t, "the outbox batch goroutine to exit", func() bool { return !goroutinetest.Live(batchID) })
		testwait.Eventually(t, "the stopped outbox pool to release every connection", func() bool {
			return tracedPool.Stat().AcquiredConns() == 0
		})
		requireNoPublisherHold(t, database)

		for _, leaf := range leaves {
			trace, live := goroutinetest.Trace(leaf)
			if !live || !strings.Contains(trace, ".(*window).acknowledged(") {
				t.Fatalf("expected retained ack leaf %d to remain live in (*window).acknowledged after Outbox.Run returned:\n%s", leaf, trace)
			}
		}

		versionsAfterStop := make(map[int64]string, 2)
		for _, event := range []model.Event{event1, event2} {
			if got := publishedAt(t, database, event.ID); got != nil {
				t.Fatalf("unacknowledged event %d was marked published at %v", event.ID, *got)
			}
			owed, next, attempts, version := eventRecord(t, database, event.ID)
			if attempts != 0 || next != nil || !slices.Equal(owed, []string{model.OwedTopicFamily}) {
				t.Fatalf("unacknowledged event %d record = (owed=%v, next=%v, attempts=%d), want (owed=[%s], next=nil, attempts=0)",
					event.ID, owed, next, attempts, model.OwedTopicFamily)
			}
			if dests, _ := publishedDestinations(t, database, event.ID); len(dests) != 0 {
				t.Fatalf("unacknowledged event %d recorded published_destinations=%v, want empty", event.ID, dests)
			}
			versionsAfterStop[event.ID] = version
		}
		statementsAfterStop := len(recorder.Statements())

		ack1.Release()
		remainingLeaf := testwait.Until(t, "the late-acknowledged leaf to exit while the second ack leaf stays retained", func() (uint64, bool) {
			var live []uint64
			for _, id := range leaves {
				if goroutinetest.Live(id) {
					live = append(live, id)
				}
			}
			if len(live) != 1 {
				return 0, false
			}
			return live[0], true
		})
		if err := client.Connection().FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the open publisher connection after the late ack: %v", err)
		}

		if late := recorder.Statements()[statementsAfterStop:]; len(late) != 0 {
			t.Fatalf("late ack triggered %d DB statement(s) after Outbox.Run returned: %v", len(late), late)
		}
		for _, event := range []model.Event{event1, event2} {
			if got := publishedAt(t, database, event.ID); got != nil {
				t.Fatalf("late ack marked event %d published at %v", event.ID, *got)
			}
			owed, next, attempts, version := eventRecord(t, database, event.ID)
			if version != versionsAfterStop[event.ID] || attempts != 0 || next != nil || !slices.Equal(owed, []string{model.OwedTopicFamily}) {
				t.Fatalf("late ack mutated event %d: version %s->%s owed=%v next=%v attempts=%d",
					event.ID, versionsAfterStop[event.ID], version, owed, next, attempts)
			}
			if dests, _ := publishedDestinations(t, database, event.ID); len(dests) != 0 {
				t.Fatalf("late ack wrote published_destinations=%v for event %d, want empty", dests, event.ID)
			}
		}
		afterLateAckMsgs := streamMessages(t, reader)
		if len(afterLateAckMsgs) != 2 {
			t.Fatalf("late ack sent a next destination: stream holds %d messages, want only the original 2", len(afterLateAckMsgs))
		}
		requireOneCopyWithMsgID(t, afterLateAckMsgs, legacy1, wantLegacy1MsgID)
		requireOneCopyWithMsgID(t, afterLateAckMsgs, legacy2, wantLegacy2MsgID)

		closeIt, _, joinTransport := client.CaptureClose()
		joinerID, joined := startTracked(t, joinTransport)
		t.Cleanup(func() {
			ack2.Release()
			closeIt()
			testwait.ReceiveInCleanup(t, "captured transport join to return", joined)
		})
		awaitWaitingFrame(t, joinerID, ".(*transportTails).join(", joined)
		if trace, live := goroutinetest.Trace(remainingLeaf); !live || !strings.Contains(trace, ".(*window).acknowledged(") {
			t.Fatalf("second retained ack leaf %d exited before captured Close:\n%s", remainingLeaf, trace)
		}

		testwait.Returns(t, "captured graceful Close to end the retained ack leaf via connLife", closeIt)
		testwait.Receive(t, "joinTransport to return after Close ended the second ack leaf", joined)
		testwait.Eventually(t, "the second retained ack leaf goroutine to exit", func() bool {
			return !goroutinetest.Live(remainingLeaf)
		})
		if late := recorder.Statements()[statementsAfterStop:]; len(late) != 0 {
			t.Fatalf("captured Close triggered %d late DB statement(s): %v", len(late), late)
		}

		retryClient, err := bus.Connect([]string{url}, bus.WithStreamSubjectsRefresh(time.Hour))
		if err != nil {
			t.Fatalf("connect the retry outbox client: %v", err)
		}
		t.Cleanup(func() { bustest.Close(t, retryClient) })
		stopRetry := runOn(t, New(Deps{
			Store:     database,
			Publisher: retryClient,
			Broker:    events.NewBroker(),
			Listen:    database.Pool.Listener,
		}))
		defer stopRetry()

		waitFor(t, "the retry outbox to publish both owed events", func() bool {
			return publishedAt(t, database, event1.ID) != nil && publishedAt(t, database, event2.ID) != nil
		})
		stopRetry()

		for _, tc := range []struct {
			event        model.Event
			legacy       string
			project      string
			legacyMsgID  string
			projectMsgID string
		}{
			{event1, legacy1, project1, wantLegacy1MsgID, wantProject1MsgID},
			{event2, legacy2, project2, wantLegacy2MsgID, wantProject2MsgID},
		} {
			owed, next, attempts, _ := eventRecord(t, database, tc.event.ID)
			if len(owed) != 0 || next != nil || attempts != 0 {
				t.Fatalf("retried event %d record = (owed=%v, next=%v, attempts=%d), want empty owed, nil next, 0 attempts",
					tc.event.ID, owed, next, attempts)
			}
			dests, _ := publishedDestinations(t, database, tc.event.ID)
			if !slices.Equal(dests, []string{tc.legacy, tc.project}) {
				t.Fatalf("retried event %d published_destinations = %v, want [%s %s]", tc.event.ID, dests, tc.legacy, tc.project)
			}
			stored := messagesForEvent(t, reader, tc.event.ID)
			if len(stored) != 2 {
				t.Fatalf("stream holds %d copies for retried event %d, want 2 with same-MsgId deduplication", len(stored), tc.event.ID)
			}
			requireOneCopyWithMsgID(t, stored, tc.legacy, tc.legacyMsgID)
			requireOneCopyWithMsgID(t, stored, tc.project, tc.projectMsgID)
		}
		if total := len(streamMessages(t, reader)); total != 4 {
			t.Fatalf("stream holds %d total messages after same-MsgId retry, want 4", total)
		}
	})
}

func startTracked(t *testing.T, fn func()) (uint64, <-chan struct{}) {
	t.Helper()
	started := make(chan uint64, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		started <- goroutinetest.ID()
		fn()
	}()
	return testwait.Receive(t, "the tracked goroutine to start", started), done
}

func awaitWaitingFrame(t *testing.T, id uint64, frame string, done <-chan struct{}) {
	t.Helper()
	testwait.Until(t, "goroutine to wait in "+frame, func() (string, bool) {
		select {
		case <-done:
			t.Fatalf("tracked goroutine %d returned before waiting in %s", id, frame)
		default:
		}
		trace, live := goroutinetest.Trace(id)
		header, _, _ := strings.Cut(trace, "\n")
		waiting := !strings.Contains(header, "[running") && !strings.Contains(header, "[runnable")
		return trace, live && waiting && strings.Contains(trace, frame)
	})
}

func findOutboxBatchInRetained(runID uint64) (uint64, bool) {
	for _, id := range goroutinetest.Running(".(*window).retained(") {
		trace, live := goroutinetest.Trace(id)
		creator, parent, ok := traceCreatedBy(trace)
		if live && ok && parent == runID &&
			strings.Contains(creator, ".(*Outbox).scan") &&
			strings.Contains(trace, ".sendChains(") {
			return id, true
		}
	}
	return 0, false
}

func findOutboxBatchInSendChains(runID uint64) (uint64, bool) {
	for _, id := range goroutinetest.Running(".sendChains(") {
		trace, live := goroutinetest.Trace(id)
		creator, parent, ok := traceCreatedBy(trace)
		header, _, _ := strings.Cut(trace, "\n")
		waiting := !strings.Contains(header, "[running") && !strings.Contains(header, "[runnable")
		if live && ok && waiting && parent == runID && strings.Contains(creator, ".(*Outbox).scan") {
			return id, true
		}
	}
	return 0, false
}

func findOutboxLeafPublish(batchID uint64) (uint64, bool) {
	for _, id := range goroutinetest.Running("(*Conn).publish(") {
		trace, live := goroutinetest.Trace(id)
		creator, parent, ok := traceCreatedBy(trace)
		if live && ok && parent == batchID &&
			strings.Contains(creator, ".(*window).retained") &&
			strings.Contains(trace, ".(*window).sendJetStream(") {
			return id, true
		}
	}
	return 0, false
}

func findOutboxAckLeaves(batchID uint64) []uint64 {
	var ids []uint64
	for _, id := range goroutinetest.Running(".(*window).acknowledged(") {
		trace, live := goroutinetest.Trace(id)
		creator, parent, ok := traceCreatedBy(trace)
		header, _, _ := strings.Cut(trace, "\n")
		waiting := !strings.Contains(header, "[running") && !strings.Contains(header, "[runnable")
		if live && ok && waiting && parent == batchID && strings.Contains(creator, ".(*window).retained") {
			ids = append(ids, id)
		}
	}
	return ids
}

func requireOutboxOwnWrite(t *testing.T, conn *natsgo.Conn, leafID uint64) {
	t.Helper()
	trace, live := goroutinetest.Trace(leafID)
	header, _, _ := strings.Cut(trace, "\n")
	if !live ||
		!strings.Contains(header, "[IO wait") ||
		!strings.Contains(trace, "internal/poll.(*FD).Write(") ||
		!strings.Contains(trace, "(*Conn).publish(") ||
		!strings.Contains(trace, ".(*window).sendJetStream(") ||
		!strings.Contains(trace, ".(*window).retained.func") {
		t.Fatalf("outbox leaf goroutine %d is not parked in its own socket write:\n%s", leafID, trace)
	}
	if writers := goroutinetest.Running("/testnats.publishUntil("); len(writers) != 0 {
		t.Fatalf("found standalone fixture publish goroutines %v, want only the outbox leaf write", writers)
	}
	testnats.RequireLockHeld(t, conn)
}

func traceCreatedBy(trace string) (creator string, parent uint64, ok bool) {
	_, rest, found := strings.Cut(trace, "\ncreated by ")
	if !found {
		return "", 0, false
	}
	line, _, _ := strings.Cut(rest, "\n")
	creator, id, found := strings.Cut(line, " in goroutine ")
	if !found {
		return "", 0, false
	}
	parent, err := strconv.ParseUint(id, 10, 64)
	return creator, parent, err == nil
}

func requireNoPublisherHold(t *testing.T, database *store.Store) {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from duty_holds where name = $1`, publisherHold).Scan(&count); err != nil {
		t.Fatalf("count publisher hold rows: %v", err)
	}
	if count != 0 {
		t.Fatalf("duty_holds still holds %d row(s) for %q after Outbox.Run returned, want 0", count, publisherHold)
	}
}

func messagesForEvent(t *testing.T, conn *natsgo.Conn, eventID int64) []*natsgo.RawStreamMsg {
	t.Helper()
	var matched []*natsgo.RawStreamMsg
	for _, msg := range streamMessages(t, conn) {
		if envelopeEventID(t, msg.Data) == eventID {
			matched = append(matched, msg)
		}
	}
	return matched
}

func requireOneCopyWithMsgID(t *testing.T, messages []*natsgo.RawStreamMsg, subject, wantMsgID string) {
	t.Helper()
	var matched []*natsgo.RawStreamMsg
	for _, msg := range messages {
		if msg.Subject == subject {
			matched = append(matched, msg)
		}
	}
	if len(matched) != 1 {
		t.Fatalf("subject %q holds %d copies in stream, want 1", subject, len(matched))
	}
	if got := matched[0].Header.Get(natsgo.MsgIdHdr); got != wantMsgID {
		t.Fatalf("subject %q stored under Nats-Msg-Id %q, want %q", subject, got, wantMsgID)
	}
}
