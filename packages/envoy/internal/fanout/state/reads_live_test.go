//go:build natslive

package state

import (
	"context"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestEveryReadUsesTheBucketLeader(t *testing.T) {
	s, kv, _ := clusterState(t)
	ctx := context.Background()
	owner, answer, err := s.TakeOwner(ctx, 0, "owner", 0)
	if err != nil || answer.Outcome != Stored {
		t.Fatalf("owner: %+v, %v", answer, err)
	}
	if answer, err = s.WriteRow(ctx, 0, "session", native.FanoutRow{Copy: 1, MailboxID: "mailbox", LogID: "log", MessageID: "message"}, 0); err != nil || answer.Outcome != Stored {
		t.Fatalf("row: %+v, %v", answer, err)
	}
	if answer, err = s.WritePlace(ctx, 0, native.FanoutPlace{LogID: "log", LogSeq: 1, MailboxID: "mailbox"}, owner); err != nil || answer.Outcome != Stored {
		t.Fatalf("place: %+v, %v", answer, err)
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
	got := testnats.LeaderReadsBefore(t, kv.Conn(), requests, "envoy_fanout")
	want := []string{"newest.0.session", "place.0", "owner.0"}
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
	place := native.FanoutPlace{LogID: "log", LogSeq: 1, MailboxID: "mailbox"}
	s.js = &lostAnswer{JetStream: s.js}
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
