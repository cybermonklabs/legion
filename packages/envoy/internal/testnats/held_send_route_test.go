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

// An item's publish expects the item's own subject to be empty, whatever its try. Only a seal goes there.
func sealed(key string, try int) *natsgo.Msg {
	return &natsgo.Msg{Subject: copyOf(key), Data: []byte("copy"), Header: natsgo.Header{
		jetstream.MsgIDHeader: {fmt.Sprintf("%s:try-%d", key, try)},
		expectSeq:             {"0"}, expectOnSub: {fenceOf(key)},
	}}
}

func (r heldRig) seal(ctx context.Context, key string) error {
	_, err := r.untilAnswered(ctx, &natsgo.Msg{Subject: fenceOf(key), Data: []byte("seal"), Header: natsgo.Header{jetstream.MsgIDHeader: {key + ":seal"}}})
	return err
}

func (r heldRig) through(t *testing.T, member int) heldRig {
	t.Helper()
	conn := testnats.Connect(t, r.cluster.URLs()[member])
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	// A stream with no leader yet answers nothing, so one request must not wait for the test's end.
	var stream jetstream.Stream
	for began := time.Now(); ; {
		one, cancel := context.WithTimeout(testnats.Context(t), 2*time.Second)
		stream, err = js.Stream(one, heldStream)
		cancel()
		if err == nil {
			break
		}
		if time.Since(began) > 2*time.Minute {
			t.Fatalf("no answer about the stream through member %d: %v", member, err)
		}
	}
	return heldRig{cluster: r.cluster, conn: conn, js: js, stream: stream}
}

// An old process publishes through one server and is gone, and that server has not passed the publish
// to the leader yet. A new process works through another server: it stores a barrier, or it seals the
// item, and then looks for the copy. It does not know which try was the last.
func TestASealRefusesAPublishHeldBetweenTwoServers(t *testing.T) {
	const rounds = 24
	for _, seals := range []bool{true, false} {
		t.Run(fmt.Sprintf("seal=%t", seals), func(t *testing.T) {
			r := startHeldRig(t, time.Hour)
			ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
			defer cancel()
			var verdicts []verdict
			for round := range rounds {
				key := fmt.Sprintf("route%d", round)
				info, err := r.stream.Info(ctx)
				if err != nil {
					t.Fatal(err)
				}
				leader := r.cluster.Member(info.Cluster.Leader)
				first, second := (leader+1+round%2)%3, (leader+2-round%2)%3
				old, next := testnats.Connect(t, r.cluster.URLs()[first]), r.through(t, second)
				release := r.cluster.HoldRoute(t, first, leader)
				late := sealed(key, 1+round%4)
				late.Reply = natsgo.NewInbox()
				if err := errors.Join(old.PublishMsg(late), old.FlushTimeout(5*time.Second)); err != nil {
					t.Fatal(err)
				}
				old.Close()
				time.Sleep(time.Duration(round%6) * 200 * time.Millisecond)
				if seals {
					err = next.seal(ctx, key)
				} else {
					err = next.seal(ctx, "barrier-"+key)
				}
				if err != nil {
					t.Fatal(err)
				}
				stored, err := next.find(ctx, key, false)
				if err != nil {
					t.Fatal(err)
				}
				release()
				verdicts = append(verdicts, verdict{key: key, stored: stored, decided: true})
				time.Sleep(200 * time.Millisecond)
			}
			time.Sleep(3 * time.Second)
			copies := r.copies(t)
			wrong, stored, absent := judge(t, verdicts, copies)
			t.Logf("found %d and missed %d, %d landed after the search", stored, absent, wrong)
			if seals && wrong != 0 {
				t.Fatalf("%d of %d publishes landed after their item was sealed", wrong, rounds)
			}
			if !seals && wrong == 0 {
				t.Fatal("no publish landed after a search behind a barrier, so this does not show what the seal is for")
			}
		})
	}
}

// The seal replaces the barrier: a publish that a cut-off leader took in lands before the seal, or never.
func TestASealPutsACopyHeldAtTheLeaderBeforeTheSearch(t *testing.T) {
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
		if err := errors.Join(leader.PublishMsg(sealed(key, 1)), leader.FlushTimeout(5*time.Second)); err != nil {
			t.Fatal(err)
		}
		leader.Close()
		time.Sleep(time.Duration(round%8) * 1200 * time.Millisecond)
		searched := make(chan verdict, 1)
		failed := make(chan error, 1)
		go func() {
			stored := false
			err := r.seal(ctx, key)
			if err == nil {
				stored, err = r.find(ctx, key, false)
			}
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
	if wrong != 0 {
		t.Fatalf("%d of %d searches behind a seal are wrong", wrong, len(verdicts))
	}
}
