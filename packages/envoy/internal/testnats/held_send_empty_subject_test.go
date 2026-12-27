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

// The variant with no fence message: only a marker is ever written on a try's subject, and the copy
// expects that subject to be empty.
func TestAMarkerSettlesACopyThatExpectsAnEmptySubject(t *testing.T) {
	r := startHeldRig(t, time.Hour)
	r.empty = true
	verdicts := r.race(t, racedKeys, func(conn *natsgo.Conn, key string, fence uint64) error {
		msg := original(key, fence)
		msg.Reply = natsgo.NewInbox()
		return conn.PublishMsg(msg)
	}, r.settle)
	wrong, stored, absent := judge(t, verdicts, r.copies(t))
	t.Logf("settled %d as stored and %d as absent, %d wrong", stored, absent, wrong)
	if wrong != 0 || stored == 0 || absent == 0 || stored+absent != racedKeys {
		t.Fatalf("%d of %d verdicts are wrong (%d stored, %d absent), want every key decided, none wrong and both answers seen", wrong, len(verdicts), stored, absent)
	}
}

func TestAMarkerSettlesACopyCutOffWithItsLeaderOnAnEmptySubject(t *testing.T) {
	r := startHeldRig(t, time.Hour)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	var verdicts []verdict
	for round := range 8 {
		key := fmt.Sprintf("cut%d", round)
		info, err := r.stream.Info(ctx)
		if err != nil {
			t.Fatal(err)
		}
		leader := testnats.Connect(t, r.cluster.URLs()[r.cluster.Member(info.Cluster.Leader)])
		thaw := r.cluster.FreezeRoutes(t)
		msg := original(key, 0)
		msg.Reply = natsgo.NewInbox()
		if err := errors.Join(leader.PublishMsg(msg), leader.FlushTimeout(5*time.Second)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Duration(round) * 1500 * time.Millisecond)
		thaw()
		stored, err := r.settle(ctx, key, 0)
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

// What the variant gives up: once the marker has left the stream, nothing refuses a late copy.
func TestALateCopyIsStoredOnceItsMarkerHasExpired(t *testing.T) {
	const window = 6 * time.Second
	r := startHeldRig(t, window)
	ctx := testnats.Context(t)
	if stored, err := r.settle(ctx, "late", 0); err != nil || stored {
		t.Fatalf("the marker answered stored %v, %v, before any copy left", stored, err)
	}
	ack, err := r.untilAnswered(ctx, original("late", 0))
	if err != nil || !ack.Duplicate {
		t.Fatalf("inside the window the late copy was answered %+v, %v; want the marker's duplicate", ack, err)
	}
	if held := r.copies(t)[copyOf("late")]; held != 0 {
		t.Fatalf("the stream holds %d copies beside the marker", held)
	}
	time.Sleep(window + 2*time.Second)
	if ack, err := r.untilAnswered(ctx, original("late", 0)); err != nil || ack.Duplicate {
		t.Fatalf("after the window the late copy was answered %+v, %v; want it stored, or the variant gives nothing up", ack, err)
	}
}

// The server closes a connection whose pings go unanswered. So a copy that is held on its way for
// longer than that never reaches the server, although the way opens again.
func TestAHeldBackCopyDiesWithItsConnection(t *testing.T) {
	for _, held := range []struct {
		name  string
		back  time.Duration
		lands bool
	}{{"briefly", 300 * time.Millisecond, true}, {"past the ping limit", 8 * time.Second, false}} {
		t.Run(held.name, func(t *testing.T) {
			server, url := testnats.StartConfig(t, "jetstream {}\nping_interval: \"1s\"\nping_max: 2\n", []string{"-js"}, true)
			ctx := testnats.Context(t)
			watch := testnats.Connect(t, url)
			js, err := jetstream.New(watch)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: heldStream, Subjects: []string{"held.copy.>", "held.fence.>"}, Storage: jetstream.FileStorage}); err != nil {
				t.Fatal(err)
			}
			watch.Close()
			back := make(chan struct{}, 8)
			sender, err := natsgo.Connect(url, natsgo.ReconnectBufSize(-1), natsgo.MaxReconnects(-1), natsgo.ReconnectWait(100*time.Millisecond),
				natsgo.ReconnectHandler(func(*natsgo.Conn) { back <- struct{}{} }))
			if err != nil {
				t.Fatal(err)
			}
			defer sender.Close()
			thaw := server.Freeze(t)
			msg := original("held", 0)
			msg.Reply = natsgo.NewInbox()
			if err := sender.PublishMsg(msg); err != nil {
				t.Fatal(err)
			}
			time.Sleep(held.back)
			thaw()
			if !held.lands {
				select {
				case <-back:
				case <-time.After(20 * time.Second):
					t.Fatal("the sender's connection outlived the ping limit, so this shows nothing")
				}
			}
			if err := sender.FlushTimeout(10 * time.Second); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Second)
			if stored := server.StoredOn(t, ctx, heldStream, copyOf("held")); (stored == 1) != held.lands {
				t.Fatalf("the stream holds %d copies after the way was shut for %s, want it stored: %t", stored, held.back, held.lands)
			}
		})
	}
}
