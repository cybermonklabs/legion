package outbox

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func newReplicatedLaneScene(t *testing.T) (*testnats.Cluster, *laneScene, *clocktest.Fake) {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	envoybustest.ProvisionStream(t, cluster.URLs(), testnatsstream.Settings{Replicas: 3})
	conn := testnats.Connect(t, cluster.Servers[1].URL())
	t.Cleanup(conn.Close)
	envoybustest.SetStreamAllowsBatches(t, conn, true)
	url, acknowledgements := cluster.Servers[0].URL(), clocktest.New(time.Now())
	scene := laneSceneOn(t, url, conn, testnats.StartProxy(t, url), envoybustest.WithPublishAcknowledgementClock(acknowledgements))
	return cluster, scene, acknowledgements
}

func (s *laneScene) sendTheRest(t *testing.T) {
	t.Helper()
	waitFor(t, "the client's connection", s.client.Connected)
	waitFor(t, "every event marked published", func() bool {
		s.makeDue(t)
		s.scan(t).await(t)
		return unpublishedCount(t, s.database) == 0
	})
}

func (s *laneScene) assertStoredOnEachMember(t *testing.T, cluster *testnats.Cluster, written []model.Event) {
	t.Helper()
	var want []string
	for _, event := range written {
		for _, subject := range laneSubjects() {
			want = append(want, fmt.Sprintf("%d on %s", event.ID, subject))
		}
	}
	js, err := s.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	for member := range cluster.Servers {
		cluster.MoveStreamLeader(t, testnatsstream.NotificationsStream, member)
		messages, err := testnats.StoredMessages(js, testnatsstream.NotificationsStream)
		if err != nil {
			t.Fatalf("read what %s stores: %v", cluster.Name(member), err)
		}
		got := make([]string, len(messages))
		for index, message := range messages {
			got[index] = fmt.Sprintf("%d on %s", envelopeEventID(t, message.Data), message.Subject)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s stores the events %q, want each once on each subject in order: %q", cluster.Name(member), got, want)
		}
	}
}

// The server picks the member that a consumer reads. So each member's own copy is read with message
// gets, which only the stream's leader answers, once that member leads.
//
// When the outbox's connection stops with the leader, the batch may have covered from none to all
// of the messages that the stream holds. The server gives a fast batch the whole acknowledgement
// window that the client asks for only when no other fast batch is open on the leader. After the
// second row's leader stops, the member that does not take over keeps that row's batch open until
// it times out. When that member leads the third row while the batch is open, the server
// acknowledges the third row's batch at its 1st, 3rd and 7th message. Each add of the client
// returns the last acknowledgement that the client read, and the batch covers the highest that an
// add returned.
func TestABatchStoresEachEventOnceInOrderOnEachMemberWhenItsStreamChangesItsLeader(t *testing.T) {
	t.Parallel()
	const events, sends, copied = 10, 20, 9
	cluster, scene, _ := newReplicatedLaneScene(t)
	js, err := scene.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	var written []model.Event
	for _, row := range []struct {
		name   string
		leader int
		stops  bool
		least  int
		most   int
		want   error
	}{
		{"the leader steps down", 1, false, sends, sends, nil},
		{"the leader stops after a message was lost", 2, true, copied, copied, envoybustest.ErrBatchStopped},
		{"the leader stops with the outbox's connection", 0, true, 0, copied, envoybustest.ErrUnavailable},
	} {
		if !t.Run(row.name, func(t *testing.T) {
			cluster.MoveStreamLeader(t, testnatsstream.NotificationsStream, row.leader)
			first, before := len(written), scene.mark()
			stored := uint64(2*first + copied)
			written = append(written, scene.append(t, events, first, 0, 0)...)
			next := scene.proxy.Withhold(laneSubjects()[1], fmt.Sprintf("lane-event-%03d-only", first+5))
			defer next.Drop()
			behind := scene.proxy.WithholdFrom(laneSubjects()[0], fmt.Sprintf("lane-event-%03d-only", first+6))
			defer behind.Drop()
			run := scene.scan(t)
			waitFor(t, "the batch handed off, withheld from its 10th message on", func() bool { return next.Count()+behind.Count() == sends-copied })
			cluster.AwaitStreamStored(t, "$G", testnatsstream.NotificationsStream, 3, stored)
			if row.stops {
				next.Drop()
				cluster.Servers[row.leader].Stop(t)
				testnats.AwaitStreamLeader(t, js, testnatsstream.NotificationsStream, cluster.Name(row.leader))
				cluster.AwaitInterest(t, laneSubjects()[0])
			} else {
				cluster.MoveStreamLeader(t, testnatsstream.NotificationsStream, 2)
				next.Release()
			}
			behind.Release()
			call := testwait.Until(t, "the outcome of the batch", func() (laneBatchCall, bool) {
				info, err := js.StreamInfo(testnatsstream.NotificationsStream)
				if err != nil {
					t.Fatalf("read the stream under its new leader: %v", err)
				}
				calls, _ := scene.publisher.snapshot()
				call := calls[before.calls]
				if row.stops && !call.answered && info.State.LastSeq > stored {
					t.Fatalf("the stream stored %d messages of the batch behind its message %d, which was lost", info.State.LastSeq-stored, copied+1)
				}
				return call, call.answered
			})
			testwait.Receive(t, "the pass to return", run.done)
			if row.stops {
				cluster.Servers[row.leader].Start(t)
				cluster.AwaitReady(t)
			}
			scene.sendTheRest(t)
			scene.assertStored(t, written, "")
			if call.outcome.Sent != sends || call.outcome.Stored < row.least || call.outcome.Stored > row.most || !errors.Is(call.outcome.Err, row.want) {
				t.Fatalf("the batch ended %+v, want %d sent, %d to %d covered and %v", call.outcome, sends, row.least, row.most, row.want)
			}
		}) {
			return
		}
	}
	scene.assertStoredOnEachMember(t, cluster, written)
}

func TestABatchThatItsLeaderAloneHoldsMarksNoEvent(t *testing.T) {
	t.Parallel()
	cluster, scene, acknowledgements := newReplicatedLaneScene(t)
	cluster.MoveStreamLeader(t, testnatsstream.NotificationsStream, 0)
	written := scene.append(t, 10, 0, 0, 0)
	commit := scene.proxy.Withhold(laneSubjects()[1], "lane-event-010-only")
	defer commit.Drop()
	thaw := cluster.FreezeRoutes(t)
	defer thaw()
	run := scene.scan(t)
	testwait.Receive(t, "the batch's commit at the proxy", commit.Held())
	commit.Release()
	expireAcknowledgement(t, acknowledgements, "the commit's acknowledgement wait")
	run.await(t)
	scene.makeDue(t)
	again := scene.scan(t)
	if _, returned := testwait.Within(again.done, 10*time.Second); !returned {
		expireAcknowledgement(t, acknowledgements, "the wait for an answer that the leader does not give")
	}
	again.await(t)
	if left := unpublishedCount(t, scene.database); left != len(written) {
		t.Fatalf("%d of %d events are marked published while the leader alone holds them", len(written)-left, len(written))
	}
	const inProcess = "duplicate message id is in process"
	if answer := *readRefusedRow(t, scene.database, written[0].ID).failure; !strings.Contains(answer, inProcess) {
		t.Fatalf("the first event, sent again while the leader alone holds it, was answered %q, want %q", answer, inProcess)
	}
	thaw()
	scene.sendTheRest(t)
	scene.assertStored(t, written, "")
	scene.assertStoredOnEachMember(t, cluster, written)
}
