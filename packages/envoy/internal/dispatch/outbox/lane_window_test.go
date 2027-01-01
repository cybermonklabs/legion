package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roleresolution"
	"github.com/sjawhar/envoy/testnatsstream"
)

//nolint:paralleltest // its bounds are on time, so it runs alone (ALONE in BUILD.bazel).
func TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond(t *testing.T) {
	requireBurstWithinASecond(t, laneSubjects(), "", func(scene *laneScene, t *testing.T, count int) []model.Event {
		return scene.append(t, count, 0, 0, 0)
	})
}

//nolint:paralleltest // its bounds are on time, so it runs alone (ALONE in BUILD.bazel).
func TestACommitOfManyEventsThatEachWakeAParentReachesTheBusWithinASecond(t *testing.T) {
	requireBurstWithinASecond(t, laneSubjectsOf(laneWakingType), laneWakeSubject(), (*laneScene).appendWaking)
}

//nolint:paralleltest // its bounds are on time, so it runs alone (ALONE in BUILD.bazel).
func TestACommitOfManyEventsThatEachCopyASessionReachesTheBusWithinASecond(t *testing.T) {
	requireBurstWithinASecond(t, laneSubjects(), laneReaderSubject(), (*laneScene).appendCopied)
}

// requireBurstWithinASecond commits 1, 50 and 200 events behind a round trip of 10 ms and bounds the
// time to the last acknowledged send. Each event goes to topics and, where copies is set, to that
// subject too, whose sends wait for the topic's: how many of them go alone before the rest goes as a
// batch depends on when the topic's answers are read, so their round trips are bounded, not counted.
func requireBurstWithinASecond(t *testing.T, topics []string, copies string, write func(*laneScene, *testing.T, int) []model.Event) {
	t.Helper()
	subjects := slices.Clone(topics)
	if copies != "" {
		subjects = append(subjects, copies)
	}
	elapsed := map[int]time.Duration{}
	for _, count := range []int{1, 50, 200} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			scene := newLaneScene(t)
			scene.proxy.SetLatency(10 * time.Millisecond)
			atRest := restReading(t, scene.outbox)
			stop := runOn(t, scene.outbox)
			defer stop()
			atRest("the empty outbox listening and resting before the commit")
			written := write(scene, t, count)
			committed := time.Now()
			for _, event := range written {
				scene.broker.Publish(event)
			}
			type lastSends struct{ topic, copy time.Time }
			last := testwait.Until(t, "every send of every committed event acknowledged", func() (lastSends, bool) {
				scene.publisher.mu.Lock()
				defer scene.publisher.mu.Unlock()
				var latest lastSends
				for _, event := range written {
					for _, subject := range subjects {
						at, ok := scene.publisher.answered[subject+"\x00"+fmt.Sprint(event.ID)]
						if !ok {
							return latest, false
						}
						switch {
						case subject == copies && at.After(latest.copy):
							latest.copy = at
						case subject != copies && at.After(latest.topic):
							latest.topic = at
						}
					}
				}
				return latest, true
			})
			elapsed[count] = last.topic.Sub(committed)
			if copies != "" {
				elapsed[count] = max(elapsed[count], last.copy.Sub(committed))
				t.Logf("T(%d): the last topic send at %s, the last copy at %s", count, last.topic.Sub(committed), last.copy.Sub(committed))
			}
			t.Logf("T(%d)=%s lane_window=%d rtt=10ms", count, elapsed[count], scene.outbox.deps.LaneWindow)
			waitFor(t, "the burst's events marked published", func() bool { return unpublishedCount(t, scene.database) == 0 })
			scene.assertStoredOn(t, written, subjects...)
			calls, singles := scene.publisher.snapshot()
			trips := 0
			for _, call := range calls {
				t.Logf("batch: %s items=%d Sent=%d Stored=%d Err=%v", call.items[0].Topic, len(call.items), call.outcome.Sent, call.outcome.Stored, call.outcome.Err)
				if call.items[0].Topic == copies {
					trips += 2
				}
			}
			for _, single := range singles {
				if single.Topic == copies {
					trips++
				}
			}
			switch {
			case copies != "":
				t.Logf("round trips to %s: %d", copies, trips)
				if count == 200 && trips >= 100 {
					t.Errorf("the %d sends to %s took %d round trips one after the other, want fewer than 100", count, copies, trips)
				}
			case scene.outbox.deps.LaneWindow == 1 && len(calls) != 0:
				t.Fatalf("a window of 1 handed %d runs to a fast batch", len(calls))
			case scene.outbox.deps.LaneWindow == 1:
			case count == 50:
				scene.requireCovered(t, 100)
			case count == 200:
				scene.requireCovered(t, 200, 200)
			}
		})
	}
	t.Logf("T(1)=%s T(50)=%s T(200)=%s T(200)-T(50)=%s", elapsed[1], elapsed[50], elapsed[200], elapsed[200]-elapsed[50])
	if elapsed[200] > time.Second {
		t.Errorf("T(200) = %s, want at most 1s", elapsed[200])
	}
	if growth := elapsed[200] - elapsed[50]; growth >= 750*time.Millisecond {
		t.Errorf("T(200)-T(50) = %s, want less than 750ms, half of 150 round trips of 10ms", growth)
	}
}

func TestALaneWindowKeepsItsOrderThroughAFailedSend(t *testing.T) {
	t.Parallel()
	t.Run("lost answer", func(t *testing.T) {
		t.Parallel()
		acknowledgements := clocktest.New(time.Now())
		scene := newLaneScene(t, envoybustest.WithPublishAcknowledgementClock(acknowledgements))
		written := scene.append(t, 20, 0, 0, 0)
		held := scene.proxy.WithholdPublishAck(testnatsstream.NotificationsStream, 40)
		defer held.Release()
		run := scene.scan(t)
		testwait.Receive(t, "the commit's answer withheld after the stream stored all 40", held.Held())
		expireAcknowledgement(t, acknowledgements, "the commit's acknowledgement wait")
		written = append(written, scene.append(t, 5, 20, 0, 0)...)
		first := scene.firstBatch(t, run)
		if !errors.Is(first.outcome.Err, envoybustest.ErrNotAcknowledged) || first.outcome.Sent != 40 {
			t.Fatalf("the batch whose commit answer was lost = %+v, want 40 sent and not acknowledged", first.outcome)
		}
		run.await(t)
		if row := readRefusedRow(t, scene.database, written[0].ID); row.attempts != 1 || row.publishedAt != nil || row.nextAttempt == nil {
			t.Fatalf("the first uncovered event has %+v, want it backed off once", row)
		}
		scene.assertStored(t, written[:20], "")
		held.Release()
		scene.makeDue(t)
		scene.scan(t).await(t)
		scene.assertStored(t, written, "")
		calls, singles := scene.publisher.snapshot()
		if len(calls) != 2 || len(calls[1].items) != 10 || calls[1].outcome.Err != nil || calls[1].outcome.Stored != 10 || len(singles) != 40 || scene.publisher.plainPeak != 1 {
			t.Fatalf("batches %+v and %d one-at-a-time sends, %d outstanding at once; want the 20 events the first attempt sent one at a time and the 5 new ones as one covered batch",
				calls, len(singles), scene.publisher.plainPeak)
		}
		for index, single := range singles {
			if single.SourceEventID != fmt.Sprint(written[index/2].ID) {
				t.Fatalf("one-at-a-time send %d is of event %s, want event %d", index, single.SourceEventID, written[index/2].ID)
			}
		}
		for index, item := range calls[1].items {
			if item.SourceEventID != fmt.Sprint(written[20+index/2].ID) {
				t.Fatalf("batch item %d is of event %s, want event %d", index, item.SourceEventID, written[20+index/2].ID)
			}
		}
	})
	t.Run("first stored", func(t *testing.T) {
		t.Parallel()
		scene := newLaneScene(t)
		written := scene.append(t, 20, 0, 0, 0)
		item, err := envelope(written[0], "", nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, subject := range laneSubjects() {
			item.Topic = subject
			if err := testwait.Receive(t, "the first event published first under its own id", scene.client.WindowUntil(nil).PublishAsync(item)); err != nil {
				t.Fatal(err)
			}
		}
		scene.scan(t).await(t)
		scene.requireCovered(t, 40)
		scene.requireCounted(t, 40, 20)
		scene.assertStored(t, written, "")
		scene.assertPublishedWithoutAttempts(t, written)
	})
	t.Run("past the max payload", func(t *testing.T) {
		t.Parallel()
		scene := newLaneScene(t, envoybustest.WithMaxPayloadCap(4096))
		written := scene.append(t, 20, 0, 5, 0)
		scene.scan(t).await(t)
		scene.requireCovered(t, 40)
		scene.assertStored(t, written, "")
		scene.assertPublishedWithoutAttempts(t, written)
		refusedOn := map[string]bool{}
		for _, preflight := range scene.publisher.preflights {
			for index, refusal := range preflight.refusals {
				if item := preflight.items[index]; item.SourceEventID == fmt.Sprint(written[4].ID) && errors.Is(refusal, envoybustest.ErrTooLarge) {
					refusedOn[item.Topic] = true
				}
			}
		}
		for _, subject := range laneSubjects() {
			if !refusedOn[subject] {
				t.Fatalf("the 5th event on %s was not refused ErrTooLarge before it was sent", subject)
			}
		}
		standIns := 0
		for _, stored := range streamMessages(t, scene.conn) {
			if envelopeEventID(t, stored.Data) != written[4].ID {
				continue
			}
			var item contracts.Envelope
			if err := json.Unmarshal(stored.Data, &item); err != nil {
				t.Fatal(err)
			}
			var event struct {
				Payload map[string]json.RawMessage `json:"payload"`
			}
			if err := json.Unmarshal([]byte(item.Payload), &event); err != nil || string(event.Payload["payload_omitted"]) != "true" {
				t.Fatalf("the 5th event stored is no stand-in: %s (%v)", item.Payload, err)
			}
			standIns++
		}
		if standIns != 2 {
			t.Fatalf("stand-ins stored = %d, want one on each of the issue's subjects", standIns)
		}
	})
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		scene := newLaneScene(t)
		written := scene.append(t, 20, 0, 5, 0)
		envoybustest.SetStreamMaxMsgSize(t, scene.conn, 4096)
		run := scene.scanHandingOff(t, 40)
		if call := scene.firstBatch(t, run); !errors.Is(call.outcome.Err, envoybustest.ErrBatchStopped) || call.outcome.Sent < 16 {
			t.Fatalf("the batch the stream refused part-way = %+v, want stopped with the 8th event handed off", call.outcome)
		}
		run.await(t)
		scene.assertStored(t, written[:4], "")
		if row := readRefusedRow(t, scene.database, written[4].ID); row.attempts != 1 || row.nextAttempt == nil || row.publishedAt != nil || len(row.refused) != 0 {
			t.Fatalf("the 5th event has %+v, want it backed off once and refused nowhere", row)
		}
		for _, event := range written[5:] {
			if row := readRefusedRow(t, scene.database, event.ID); row.attempts != 0 || row.publishedAt != nil {
				t.Fatalf("event %d has %+v, want it waiting unpublished behind the 5th with no attempt", event.ID, row)
			}
		}
		envoybustest.SetStreamMaxMsgSize(t, scene.conn, -1)
		scene.makeDue(t)
		scene.scan(t).await(t)
		scene.assertStored(t, written, "")
	})
	t.Run("role forward", func(t *testing.T) {
		t.Parallel()
		scene := newLaneScene(t)
		rig := newRoleRigOn(t, scene.url, scene.client, scene.conn)
		const role, holder = "lane-reviewer", "lane-holder"
		rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
		roleDeps := rig.deps()
		scene.outbox.deps.RoleClaims, scene.outbox.deps.Sessions = roleDeps.RoleClaims, roleDeps.Sessions
		if _, err := scene.database.Pool.Exec(t.Context(), `update issues set route = $1 where key = 'T-1'`, "role:"+role); err != nil {
			t.Fatal(err)
		}
		written := scene.append(t, 20, 0, 0, 10)
		scene.scan(t).await(t)
		scene.requireCovered(t, 40)
		scene.assertStored(t, written, holder)
		scene.publisher.mu.Lock()
		requests := slices.Clone(scene.publisher.requests)
		scene.publisher.mu.Unlock()
		forwards := scene.singlesOn(laneMark{}, contracts.LegacyAgentSubject(holder))
		if len(requests) != 0 || !slices.Equal(forwards, []string{fmt.Sprint(written[9].ID)}) {
			t.Fatalf("role forwards %v through admission and %+v by Request, want the 10th event's alone, through admission", forwards, requests)
		}
		var ninth, forward uint64
		for _, message := range streamMessages(t, scene.conn) {
			if envelopeEventID(t, message.Data) == written[8].ID && slices.Contains(laneSubjects(), message.Subject) {
				ninth = max(ninth, message.Sequence)
			}
			if message.Subject == contracts.LegacyAgentSubject(holder) {
				forward = message.Sequence
			}
		}
		if ninth == 0 || forward <= ninth {
			t.Fatalf("the forward is stored at %d and the 9th event's last topic send at %d, want the forward after it", forward, ninth)
		}
	})
}

func TestAStoppedLaneRunReplaysItsSuffixBeforeTheNextRunBatches(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		window, ofRuns int
	}{
		{"the lane in one run", 200, 1},
		{"the lane in two runs", 20, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			scene := newLaneScene(t)
			scene.outbox.deps.LaneWindow = row.window
			scene.publisher.firstGate = make(chan struct{})
			written := scene.append(t, 20, 0, 0, 0)
			held := scene.proxy.Withhold(laneSubjects()[0], "lane-event-005-only")
			defer held.Drop()
			run := scene.scanHandingOff(t, min(row.window, 40), held)
			testwait.Receive(t, "the 5th event's legacy send withheld", held.Held())
			call := scene.firstBatch(t, run)
			scene.assertStored(t, written[:4], "")
			if !errors.Is(call.outcome.Err, envoybustest.ErrBatchStopped) || call.outcome.Stored > 8 || call.outcome.Sent < 16 {
				t.Fatalf("the batch that lost the 5th = %+v, want stopped, the 8th event handed off and at most 8 covered", call.outcome)
			}
			held.Drop()
			scene.publisher.releaseFirst()
			run.await(t)
			scene.assertStored(t, written, "")
			scene.assertPublishedWithoutAttempts(t, written)
			scene.requireWindowCount(t, "stopped", 1)
			scene.requireCounted(t, 40, 20)
			calls, singles := scene.publisher.snapshot()
			if len(calls) != row.ofRuns || len(singles) != len(call.items)-call.outcome.Stored {
				t.Fatalf("the pass made %d batches and %d one-at-a-time sends, want %d and %d: %+v",
					len(calls), len(singles), row.ofRuns, len(call.items)-call.outcome.Stored, calls)
			}
			if scene.publisher.plainPeak != 1 {
				t.Fatalf("the stopped batch's rest had %d sends outstanding at once, want 1", scene.publisher.plainPeak)
			}
			for index, later := range calls[1:] {
				if later.overlapped || later.outcome.Err != nil || later.outcome.Stored != len(later.items) {
					t.Fatalf("run %d = %+v, want it covered and sent only once the stopped batch's rest was answered", index+1, later)
				}
			}
			t.Logf("stopped batch: Sent=%d Stored=%d, sent again one at a time %d, later batches %d",
				call.outcome.Sent, call.outcome.Stored, len(singles), len(calls)-1)
		})
	}
}

func TestALaneWindowOfOneKeepsTheSerialControl(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	scene.outbox.deps.LaneWindow = 1
	written := scene.append(t, 20, 0, 0, 0)
	scene.scan(t).await(t)
	scene.assertStored(t, written, "")
	scene.assertPublishedWithoutAttempts(t, written)
	calls, singles := scene.publisher.snapshot()
	if len(calls) != 0 || len(singles) != 40 || scene.publisher.plainPeak != 1 {
		t.Fatalf("a window of 1 made %d batches and %d sends, %d outstanding at once; want 0, 40 and 1",
			len(calls), len(singles), scene.publisher.plainPeak)
	}
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestALaneSendsOneAtATimeWhileTheStreamRefusesBatchesAndBatchesOnceItTakesThem(t *testing.T) {
	var logs logtest.Recorder
	logtest.SetDefault(t, &logs)
	scene := newLaneScene(t)
	envoybustest.SetStreamAllowsBatches(t, scene.conn, false)
	written := scene.append(t, 20, 0, 0, 0)
	scene.scan(t).await(t)
	scene.assertStored(t, written, "")
	scene.assertPublishedWithoutAttempts(t, written)
	calls, singles := scene.publisher.snapshot()
	if len(calls) != 1 || calls[0].outcome.Sent != 0 || !errors.Is(calls[0].outcome.Err, envoybustest.ErrBatchStopped) || len(singles) != 40 {
		t.Fatalf("on a stream that refuses batches: batches %+v and %d one-at-a-time sends, want one stop with nothing sent and 40", calls, len(singles))
	}
	scene.requireWindowCount(t, "one_at_a_time", 1)
	envoybustest.SetStreamAllowsBatches(t, scene.conn, true)
	written = append(written, scene.append(t, 20, 20, 0, 0)...)
	scene.scan(t).await(t)
	scene.assertStored(t, written, "")
	scene.assertPublishedWithoutAttempts(t, written)
	calls, singles = scene.publisher.snapshot()
	if len(calls) != 2 || calls[1].outcome.Err != nil || calls[1].outcome.Stored != 40 || len(singles) != 40 {
		t.Fatalf("once the stream takes batches: batches %+v and %d one-at-a-time sends, want the next 20 events one covered batch", calls, len(singles))
	}
	scene.requireWindowCount(t, "batch", 1)
	want := map[string]int{
		"dispatch outbox: the stream takes no fast batch, so each lane sends one publish at a time": 1,
		"dispatch outbox: the stream takes fast batches again":                                      1,
	}
	got := map[string]int{}
	for _, record := range logs.Records() {
		if _, match := want[record.Message]; match {
			if record.Level != slog.LevelWarn {
				t.Errorf("%q is at %s, want WARN", record.Message, record.Level)
			}
			got[record.Message]++
		}
	}
	for message, count := range want {
		if got[message] != count {
			t.Errorf("logged %q %d times, want %d", message, got[message], count)
		}
	}
}

func TestAnOldServerGetsNoFastBatch(t *testing.T) {
	t.Parallel()
	scene, acknowledgements := newOldServerScene(t)
	laneOldServer(t, scene, acknowledgements)
}

func TestAnOldServerWhoseStreamReportsNoAllowBatchedGetsNoFastBatch(t *testing.T) {
	t.Parallel()
	scene, acknowledgements := newOldServerScene(t)
	envoybustest.SetStreamAllowsBatches(t, scene.conn, false)
	message, err := scene.conn.RequestWithContext(testwait.Context(t), "$JS.API.STREAM.INFO."+testnatsstream.NotificationsStream, nil)
	if err != nil {
		t.Fatal(err)
	}
	var info struct {
		Config map[string]json.RawMessage `json:"config"`
	}
	if err := json.Unmarshal(message.Data, &info); err != nil || info.Config == nil {
		t.Fatalf("read the stream's served configuration: %s (%v)", message.Data, err)
	}
	if _, present := info.Config["allow_batched"]; present {
		t.Fatalf("the row is not arranged: the stream reports allow_batched: %s", message.Data)
	}
	laneOldServer(t, scene, acknowledgements)
}

func TestASinglePublishTimingOutAfterTheStopIsReleasedNotBackedOff(t *testing.T) {
	t.Parallel()
	acknowledgements := clocktest.New(time.Now())
	scene := newLaneScene(t, envoybustest.WithPublishAcknowledgementClock(acknowledgements))
	scene.publisher.stopped = make(chan struct{})
	if _, err := scene.database.Pool.Exec(t.Context(), `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('T-2', 'TT', 2, 'Another issue', '{"kind":"user","id":"alice"}', 'V')
	`); err != nil {
		t.Fatalf("create the other owner's issue: %v", err)
	}
	written := scene.append(t, 2, 0, 0, 0)
	other := appendEvent(t, scene.database, scene.broker, model.Event{
		IssueKey: new("T-2"), Type: "message.created", Actor: model.Actor{Kind: "session", ID: "lane-writer"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: "lane-message-single", IssueKey: new("T-2"), Body: "lane-single-only"}},
	})
	otherSubjects := []string{
		contracts.LegacyDispatchIssueSubject("T-2", "message.created"),
		contracts.DispatchIssueSubject("TT", "T-2", "message.created"),
	}
	commit := scene.proxy.Withhold(laneSubjects()[1], "lane-event-002-only")
	defer commit.Drop()
	single := scene.proxy.Withhold(otherSubjects[0], "lane-single-only")
	defer single.Drop()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	run := scene.scanUntil(ctx)
	testwait.Receive(t, "the batch's commit withheld", commit.Held())
	testwait.Receive(t, "the other owner's single publish withheld", single.Held())
	acknowledgements.AwaitArmed(t, "the commit's and the single publish's acknowledgement waits", 2)
	stop()
	testwait.Receive(t, "the pass's window stopped", scene.publisher.stopped)
	expireAcknowledgement(t, acknowledgements, "the single publish's acknowledgement wait")
	testwait.Receive(t, "the stopped pass to return", run.done)
	if row := readRefusedRow(t, scene.database, other.ID); row.attempts != 0 || row.nextAttempt != nil || row.publishedAt != nil {
		t.Fatalf("event %d, whose single publish timed out after the stop, has %+v, want it released: unpublished, no attempt, no back-off",
			other.ID, row)
	}
	if body := failureReasons(t, scene.registry); strings.Contains(body, "envoy_dispatch_outbox_publish_failures_total{") {
		t.Fatalf("the stopped pass counted a publish failure:\n%s", body)
	}
	commit.Drop()
	single.Drop()
	scene.scan(t).await(t)
	bySubject, _ := streamOrder(t, scene.conn)
	for _, subject := range laneSubjects() {
		if got := bySubject[subject]; !slices.Equal(got, []int64{written[0].ID, written[1].ID}) {
			t.Fatalf("%s holds events %v, want each of %d and %d once, in order", subject, got, written[0].ID, written[1].ID)
		}
	}
	for _, subject := range otherSubjects {
		if got := bySubject[subject]; !slices.Equal(got, []int64{other.ID}) {
			t.Fatalf("%s holds events %v, want event %d once", subject, got, other.ID)
		}
	}
	scene.assertPublishedWithoutAttempts(t, append(slices.Clone(written), other))
}

func TestARunCutsBeforeASubjectOnlyASinglePublishTakes(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	longType := "message." + strings.Repeat("x", 3983)
	long := []string{
		contracts.LegacyDispatchIssueSubject("T-1", longType),
		contracts.DispatchIssueSubject("TT", "T-1", longType),
	}
	written := make([]model.Event, 5)
	for index := range written {
		number := index + 1
		written[index] = model.Event{
			IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "session", ID: "lane-writer"},
			Payload: model.MessageEventPayload{Message: model.Message{ID: fmt.Sprintf("lane-message-%03d", number), IssueKey: new("T-1"), Body: fmt.Sprintf("lane-event-%03d-only", number)}},
		}
	}
	written = appendEvents(t, scene.database, scene.broker, written...)
	if _, err := scene.database.Pool.Exec(t.Context(), `update events set type = $2 where id = $1`, written[2].ID, longType); err != nil {
		t.Fatal(err)
	}
	scene.scan(t).await(t)
	asked := false
	for _, preflight := range scene.publisher.preflights {
		for index, item := range preflight.items {
			if !slices.Contains(long, item.Topic) {
				continue
			}
			asked = true
			if refusal := preflight.refusals[index]; !errors.Is(refusal, envoybustest.ErrBatchSubjectTooLong) {
				t.Fatalf("the window answered %v for a batch message on %d bytes of subject, want %v", refusal, len(item.Topic), envoybustest.ErrBatchSubjectTooLong)
			}
		}
	}
	if !asked {
		t.Fatal("no run asked the window about the long subjects")
	}
	scene.requireCovered(t, 4, 4)
	calls, singles := scene.publisher.snapshot()
	for index, call := range calls {
		first := []int{0, 3}[index]
		for item, sent := range call.items {
			if want := fmt.Sprint(written[first+item/2].ID); sent.SourceEventID != want {
				t.Fatalf("batch %d's item %d is of event %s, want %s: the run cuts before the third event", index, item, sent.SourceEventID, want)
			}
		}
	}
	if len(singles) != 2 || singles[0].Topic != long[0] || singles[1].Topic != long[1] ||
		singles[0].SourceEventID != fmt.Sprint(written[2].ID) || singles[1].SourceEventID != fmt.Sprint(written[2].ID) {
		t.Fatalf("the single publishes are %d, want the third event's two sends alone, in order", len(singles))
	}
	for _, single := range singles {
		if strings.Contains(single.Payload, `"payload_omitted":true`) {
			t.Fatalf("the third event went alone as a stand-in on %d bytes of subject, want its own envelope", len(single.Topic))
		}
	}
	bySubject, all := streamOrder(t, scene.conn)
	for _, subject := range laneSubjects() {
		if got, want := bySubject[subject], []int64{written[0].ID, written[1].ID, written[3].ID, written[4].ID}; !slices.Equal(got, want) {
			t.Fatalf("%s holds events %v, want each once in order %v", subject, got, want)
		}
	}
	for _, subject := range long {
		if got := bySubject[subject]; !slices.Equal(got, []int64{written[2].ID}) {
			t.Fatalf("the long subject of %d bytes holds events %v, want the third event %d once", len(subject), got, written[2].ID)
		}
	}
	if at := firstDescent(all); at >= 0 || len(all) != 2*len(written) {
		t.Fatalf("the stream holds the lane's events %v, want each event's two sends once, in id order", all)
	}
	scene.assertPublishedWithoutAttempts(t, written)
}

// An unsubscribe request that may have been sent before goes alone on its topics and to the session it
// names, although the outbox reads its type anew: in a batch the stream could count the resend as
// stored. The lane's other requests go in batches on both, the session's behind the topic's.
func TestAnUnsubscribeRequestThatMayHaveBeenSentGoesAloneBesideTheLanesBatches(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	requests := make([]model.Event, 20)
	for index := range requests {
		actor := model.Actor{Kind: "session", ID: "planner"}
		requests[index] = unsubscribeEvent(model.SubscriptionRemoveRequested, actor)
		requests[index].IssueKey = new("T-1")
	}
	written := appendEvents(t, scene.database, scene.broker, requests...)
	scene.outbox.deps.prior.startTurn(written[4].ID)
	scene.scan(t).await(t)

	topics := []string{
		contracts.LegacyDispatchIssueSubject("T-1", "subscription.removed"),
		contracts.DispatchIssueSubject("TT", "T-1", "subscription.removed"),
	}
	session := contracts.LegacyAgentSubject("planner")
	alone, batched := map[string][]string{}, map[string][]string{}
	calls, singles := scene.publisher.snapshot()
	for _, call := range calls {
		for _, item := range call.items {
			batched[item.Topic] = append(batched[item.Topic], item.SourceEventID)
		}
	}
	for _, item := range singles {
		alone[item.Topic] = append(alone[item.Topic], item.SourceEventID)
	}
	ids := make([]string, len(written))
	for index, event := range written {
		ids[index] = fmt.Sprint(event.ID)
	}
	if len(alone[session]) < 5 || !slices.Equal(alone[session][:5], ids[:5]) || len(batched[session]) == 0 ||
		slices.ContainsFunc(ids[:5], func(id string) bool { return slices.Contains(batched[session], id) }) {
		t.Errorf("the session's requests went alone as %q and in a batch as %q, want %q alone and most of the rest in a batch", alone[session], batched[session], ids[:5])
	}
	for _, topic := range topics {
		if !slices.Equal(alone[topic], ids[:5]) || !slices.Equal(batched[topic], ids[5:]) {
			t.Errorf("%s got %q alone and %q in a batch, want the five that may have been sent before alone and the rest in a batch", topic, alone[topic], batched[topic])
		}
	}
	stored := map[string][]string{}
	for _, message := range streamMessages(t, scene.conn) {
		stored[message.Subject] = append(stored[message.Subject], fmt.Sprint(envelopeEventID(t, message.Data)))
	}
	for _, subject := range append(topics, session) {
		if !slices.Equal(stored[subject], ids) {
			t.Errorf("the stream holds %q on %s, want each request once in order: %q", stored[subject], subject, ids)
		}
	}
}
