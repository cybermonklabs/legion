package testnats_test

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
)

// claim writes what becomes of the key's copy on its fence's subject, over the record at fence. It
// answers false where another writer's claim is already there.
func (r heldRig) claim(ctx context.Context, key, outcome string, fence uint64) (won bool, err error) {
	header := natsgo.Header{jetstream.MsgIDHeader: {key + ":" + outcome}}
	if fence != 0 {
		header[expectSeq] = []string{strconv.FormatUint(fence, 10)}
	}
	_, err = r.untilAnswered(ctx, &natsgo.Msg{Subject: fenceOf(key), Data: []byte(outcome), Header: header})
	var api *jetstream.APIError
	if errors.As(err, &api) && api.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence {
		return false, nil
	}
	return err == nil, err
}

// claimBoth runs an offer and a withdrawal of each key at one time while the leader moves, and
// counts the keys that neither, one or both of them won.
func (r heldRig) claimBoth(t *testing.T, keys int, fenced bool) (won [3]int) {
	t.Helper()
	stop := make(chan struct{})
	moved, done := r.moveLeaders(t, stop)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	var mu sync.Mutex
	var work sync.WaitGroup
	slots := make(chan struct{}, 8)
	for i := range keys {
		slots <- struct{}{}
		work.Go(func() {
			defer func() { <-slots }()
			key := fmt.Sprintf("claim%d", i)
			fence, err := r.openFence(ctx, key)
			if err != nil {
				t.Errorf("%s: open the fence: %v", key, err)
				return
			}
			if !fenced {
				fence = 0
			}
			var pair sync.WaitGroup
			wins := make([]bool, 2)
			for n, outcome := range []string{"offered", "withdrawn"} {
				pair.Go(func() {
					var err error
					if wins[n], err = r.claim(ctx, key, outcome, fence); err != nil {
						t.Errorf("%s: %s: %v", key, outcome, err)
					}
				})
			}
			pair.Wait()
			count := 0
			for _, win := range wins {
				if win {
					count++
				}
			}
			mu.Lock()
			won[count]++
			mu.Unlock()
		})
	}
	work.Wait()
	close(stop)
	<-done
	t.Logf("%d keys, %d leader step-downs: neither won %d, one won %d, both won %d", keys, moved.Load(), won[0], won[1], won[2])
	return won
}

func TestAnOfferAndAWithdrawalNeverBothWin(t *testing.T) {
	const keys = 1500
	if won := startHeldRig(t, time.Hour).claimBoth(t, keys, true); won[1] != keys {
		t.Fatalf("one claim won for %d of %d keys; neither for %d, both for %d", won[1], keys, won[0], won[2])
	}
}

// The control: with no expected sequence both claims are stored.
func TestUnfencedClaimsBothWin(t *testing.T) {
	if won := startHeldRig(t, time.Hour).claimBoth(t, 100, false); won[2] == 0 {
		t.Fatal("no key's claims both won without the fence")
	}
}

// Why the claims exist: once an unread copy expires, its consumer's floor has passed it, as if the
// agent had acknowledged it.
func TestAnExpiredUnreadCopyLooksAcknowledged(t *testing.T) {
	const window = 4 * time.Second
	r := startHeldRig(t, window)
	ctx := testnats.Context(t)
	fence, err := r.openFence(ctx, "unread")
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := r.stream.CreateConsumer(ctx, jetstream.ConsumerConfig{
		Durable: "agent", FilterSubject: copyOf("unread"), AckPolicy: jetstream.AckExplicitPolicy, AckWait: time.Second, Replicas: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	ack, err := r.untilAnswered(ctx, original("unread", fence))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := consumer.Next(jetstream.FetchMaxWait(2 * time.Second)); err != nil {
		t.Fatalf("the consumer was not given the copy: %v", err)
	}
	before, err := consumer.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if before.AckFloor.Stream >= ack.Sequence || before.NumAckPending != 1 {
		t.Fatalf("while the copy is stored the floor is %d and %d are pending, want a floor below %d and one pending", before.AckFloor.Stream, before.NumAckPending, ack.Sequence)
	}
	deadline := time.Now().Add(window + 20*time.Second)
	for {
		after, err := consumer.Info(ctx)
		if err == nil && after.NumAckPending == 0 && after.AckFloor.Stream >= ack.Sequence {
			t.Logf("copy %d expired unacknowledged; the floor went from %d to %d", ack.Sequence, before.AckFloor.Stream, after.AckFloor.Stream)
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the floor never passed the expired copy %d: %+v, %v", ack.Sequence, after, err)
		}
		time.Sleep(250 * time.Millisecond)
	}
}
