package testnats_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
)

// The rule with the marker alone: the copy and the marker share a message id, and neither expects
// anything of a subject.
func bare(subject, key, data string) *natsgo.Msg {
	return &natsgo.Msg{Subject: subject, Data: []byte(data), Header: natsgo.Header{jetstream.MsgIDHeader: {tryOf(key)}}}
}

func (r heldRig) settleBare(ctx context.Context, key string, _ uint64) (stored bool, err error) {
	ack, err := r.untilAnswered(ctx, bare(fenceOf(key), key, "marker"))
	if err != nil || !ack.Duplicate {
		return false, err
	}
	for {
		one, cancel := context.WithTimeout(ctx, readWait)
		held, err := r.stream.GetMsg(one, ack.Sequence)
		cancel()
		if err == nil {
			return held.Subject == copyOf(key), nil
		}
		if ctx.Err() != nil {
			return false, errors.Join(ctx.Err(), err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func sendBare(conn *natsgo.Conn, key string, _ uint64) error {
	msg := bare(copyOf(key), key, "copy")
	msg.Reply = natsgo.NewInbox()
	return conn.PublishMsg(msg)
}

func TestTheMarkerAloneSettlesACopyWhileTheLeaderMoves(t *testing.T) {
	r := startHeldRig(t, time.Hour)
	r.empty = true
	verdicts := r.race(t, racedKeys, sendBare, r.settleBare)
	wrong, stored, absent := judge(t, verdicts, r.copies(t))
	t.Logf("settled %d as stored and %d as absent, %d wrong", stored, absent, wrong)
	if wrong != 0 || stored == 0 || absent == 0 || stored+absent != racedKeys {
		t.Fatalf("%d of %d verdicts are wrong (%d stored, %d absent), want every key decided, none wrong and both answers seen", wrong, len(verdicts), stored, absent)
	}
}

func TestTheMarkerAloneSettlesACopyCutOffWithItsLeader(t *testing.T) {
	r := startHeldRig(t, time.Hour)
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	var verdicts []verdict
	for round := range 16 {
		key := fmt.Sprintf("cut%d", round)
		info, err := r.stream.Info(ctx)
		if err != nil {
			t.Fatal(err)
		}
		leader := testnats.Connect(t, r.cluster.URLs()[r.cluster.Member(info.Cluster.Leader)])
		thaw := r.cluster.FreezeRoutes(t)
		if err := errors.Join(sendBare(leader, key, 0), leader.FlushTimeout(5*time.Second)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Duration(round%8) * 1500 * time.Millisecond)
		thaw()
		stored, err := r.settleBare(ctx, key, 0)
		if err != nil {
			t.Fatal(err)
		}
		verdicts = append(verdicts, verdict{key: key, stored: stored, decided: true})
	}
	time.Sleep(3 * time.Second)
	wrong, stored, absent := judge(t, verdicts, r.copies(t))
	t.Logf("settled %d as stored and %d as absent, %d wrong", stored, absent, wrong)
	if wrong != 0 {
		t.Fatalf("%d of %d verdicts are wrong", wrong, len(verdicts))
	}
}

// The stream remembers the marker's id through a restart of every server.
func TestALateCopyIsRefusedByTheMarkerAloneAfterARestart(t *testing.T) {
	r := startHeldRig(t, time.Hour)
	ctx := testnats.Context(t)
	if stored, err := r.settleBare(ctx, "late", 0); err != nil || stored {
		t.Fatalf("the marker answered stored %v, %v, before any copy left", stored, err)
	}
	for _, server := range r.cluster.Servers {
		server.Stop(t)
	}
	for _, server := range r.cluster.Servers {
		server.Start(t)
	}
	r.cluster.AwaitReady(t)
	r = dialHeldRig(t, r.cluster)
	ack, err := r.untilAnswered(ctx, bare(copyOf("late"), "late", "copy"))
	if err != nil || !ack.Duplicate {
		t.Fatalf("after the restart the late copy was answered %+v, %v; want the marker's duplicate", ack, err)
	}
	if held := r.copies(t)[copyOf("late")]; held != 0 {
		t.Fatalf("the stream holds %d copies beside the marker", held)
	}
}
