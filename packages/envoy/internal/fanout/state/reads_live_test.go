//go:build natslive

package state

import (
	"context"
	"reflect"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestEveryReadUsesTheBucketLeader(t *testing.T) {
	s, kv, _ := clusterState(t)
	ctx := context.Background()
	owner, answer, err := s.TakeOwner(ctx, 0, "owner", 0)
	if err != nil || answer.Outcome != Stored {
		t.Fatalf("owner: %+v, %v", answer, err)
	}
	if answer, err = s.WriteRow(ctx, 0, "session", copyRow(), 0); err != nil || answer.Outcome != Stored {
		t.Fatalf("row: %+v, %v", answer, err)
	}
	if answer, err = s.WritePlace(ctx, 0, placeAt(1), owner); err != nil || answer.Outcome != Stored {
		t.Fatalf("place: %+v, %v", answer, err)
	}
	if answer, err = s.WriteBehind(ctx, 0, "session", behindAt(1), owner); err != nil || answer.Outcome != Stored {
		t.Fatalf("mark: %+v, %v", answer, err)
	}
	if answer, err = s.WriteSign(ctx, 0, signAt(1), owner); err != nil || answer.Outcome != Stored {
		t.Fatalf("sign: %+v, %v", answer, err)
	}
	if answer, err = s.WriteLoss(ctx, native.FanoutLossStoreLog, lossValue("a"), 0); err != nil || answer.Outcome != Stored {
		t.Fatalf("loss: %+v, %v", answer, err)
	}
	requests, err := kv.Conn().SubscribeSync("$JS.API.STREAM.MSG.GET.KV_envoy_fanout")
	if err != nil {
		t.Fatal(err)
	}
	defer requests.Unsubscribe()
	if err = kv.Conn().Flush(); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.ReadRow(ctx, 0, "session"); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.ReadPlace(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReadOwner(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.ReadBehind(ctx, 0, "session"); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.ReadSign(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.ReadLoss(ctx, native.FanoutLossStoreLog); err != nil {
		t.Fatal(err)
	}
	got := testnats.LeaderReadsBefore(t, kv.Conn(), requests, "envoy_fanout")
	want := []string{"newest.0.session", "place.0", "owner.0", "behind.0.session", "sign.0", "loss.log"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("reads did not use the bucket leader: %v, want %v", got, want)
	}
}

func TestSameValueAtAnotherConditionIsNotOwnWrite(t *testing.T) {
	s, kv, _ := clusterState(t)
	ctx := context.Background()
	owner, answer, err := s.TakeOwner(ctx, 0, "owner", 0)
	if err != nil || answer.Outcome != Stored {
		t.Fatalf("owner: %+v, %v", answer, err)
	}
	place := placeAt(1)
	s.js = &lostAnswer{JetStream: s.js, lose: nats.ErrTimeout}
	answer, err = s.WritePlace(ctx, 0, place, owner)
	if err == nil || answer.Outcome != Unknown {
		t.Fatalf("lost place: %+v, %v", answer, err)
	}
	newOwner, answer, err := s.TakeOwner(ctx, 0, "other", owner.Revision)
	if err != nil || answer.Outcome != Stored {
		t.Fatalf("new owner: %+v, %v", answer, err)
	}
	body, err := place.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = kv.Put("place.0", body); err != nil {
		t.Fatal(err)
	}
	answer, err = s.WritePlace(ctx, 0, place, owner)
	if err != nil || answer.Outcome != Refused || answer.Seq != newOwner.Revision {
		t.Fatalf("different condition counted as own write: %+v, %v", answer, err)
	}
}
