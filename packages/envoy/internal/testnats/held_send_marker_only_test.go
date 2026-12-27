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
	for member := range r.cluster.Servers {
		r.cluster.Servers[member].Stop(t)
		r.cluster.Servers[member].Start(t)
		r.cluster.AwaitReady(t)
	}
	r = dialHeldRig(t, r.cluster)
	ack, err := r.untilAnswered(ctx, bare(copyOf("late"), "late", "copy"))
	if err != nil || !ack.Duplicate {
		t.Fatalf("after the restart the late copy was answered %+v, %v; want the marker's duplicate", ack, err)
	}
	if held := r.copies(t)[copyOf("late")]; held != 0 {
		t.Fatalf("the stream holds %d copies beside the marker", held)
	}
}

// find answers whether the stream holds the key's copy, as its leader reads it. With a barrier, one
// message of its own is stored first, so every copy that a leader took in before is applied.
func (r heldRig) find(ctx context.Context, key string, barrier bool) (bool, error) {
	if barrier {
		if _, err := r.untilAnswered(ctx, &natsgo.Msg{Subject: fenceOf(key), Data: []byte("barrier"), Header: natsgo.Header{jetstream.MsgIDHeader: {key + ":barrier"}}}); err != nil {
			return false, err
		}
	}
	for {
		one, cancel := context.WithTimeout(ctx, readWait)
		_, err := r.stream.GetLastMsgForSubject(one, copyOf(key))
		cancel()
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, jetstream.ErrMsgNotFound):
			return false, nil
		case ctx.Err() != nil:
			return false, errors.Join(ctx.Err(), err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A leader that is cut off from the others takes a copy in and cannot commit it. The copy can land
// once the routes come back, after the process that sent it is gone. The search must not miss it.
func TestABarrierPutsACopyHeldAtTheLeaderBeforeTheSearch(t *testing.T) {
	for _, barrier := range []bool{true, false} {
		t.Run(fmt.Sprintf("barrier=%t", barrier), func(t *testing.T) {
			r := startHeldRig(t, time.Hour)
			ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
			defer cancel()
			var verdicts []verdict
			for round := range 24 {
				key := fmt.Sprintf("held%d", round)
				info, err := r.stream.Info(ctx)
				if err != nil {
					t.Fatal(err)
				}
				leader := testnats.Connect(t, r.cluster.URLs()[r.cluster.Member(info.Cluster.Leader)])
				thaw := r.cluster.FreezeRoutes(t)
				if err := errors.Join(sendBare(leader, key, 0), leader.FlushTimeout(5*time.Second)); err != nil {
					t.Fatal(err)
				}
				leader.Close()
				time.Sleep(time.Duration(round%6) * 100 * time.Millisecond)
				searched := make(chan verdict, 1)
				failed := make(chan error, 1)
				go func() {
					stored, err := r.find(ctx, key, barrier)
					failed <- err
					searched <- verdict{key: key, stored: stored, decided: true}
				}()
				time.Sleep(200 * time.Millisecond)
				thaw()
				if err := <-failed; err != nil {
					t.Fatal(err)
				}
				verdicts = append(verdicts, <-searched)
				time.Sleep(300 * time.Millisecond)
			}
			time.Sleep(3 * time.Second)
			wrong, stored, absent := judge(t, verdicts, r.copies(t))
			t.Logf("found %d and missed %d, %d wrong", stored, absent, wrong)
			if barrier && wrong != 0 {
				t.Fatalf("%d of %d searches behind a barrier are wrong", wrong, len(verdicts))
			}
			if !barrier && wrong == 0 {
				t.Fatal("no search without a barrier missed a held copy, so this does not show what the barrier is for")
			}
		})
	}
}
