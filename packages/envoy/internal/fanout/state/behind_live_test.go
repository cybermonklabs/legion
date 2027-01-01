//go:build natslive

package state

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestBehindMarkStandsUnderTheOwnersClaimUntilItsEnd(t *testing.T) {
	s, kv, js := clusterState(t)
	ctx := t.Context()
	owner, taken, err := s.TakeOwner(ctx, 3, "first", 0)
	if err != nil || taken.Outcome != Stored {
		t.Fatalf("take the slice: %+v, %v", taken, err)
	}
	mark := native.FanoutBehind{
		LogID: "log", LogSeq: 7, List: []byte(`{"session":"held"}`), ListLogSeq: 2, ListLogID: "log",
		ListWriteID: strings.Repeat("0a", 16), ListCountFrom: 2, Change: 1, Reason: native.FanoutBehindCopiesInLine,
	}
	if _, err := s.WriteBehind(ctx, 3, "held", mark, Owner{Process: "first"}); err == nil {
		t.Fatal("a mark without an answered claim was written")
	}
	if answer, err := s.WriteBehind(ctx, 3, "held", mark, owner); err != nil || answer.Outcome != Stored {
		t.Fatalf("write the mark: %+v, %v", answer, err)
	}
	key, err := native.FanoutBehindKey(3, "held")
	if err != nil {
		t.Fatal(err)
	}
	entry, err := kv.GetFromLeader(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if stored, err := native.DecodeFanoutBehind(entry.Value()); err != nil || !reflect.DeepEqual(stored, mark) {
		t.Fatalf("the stored mark: %+v, %v; want %+v", stored, err, mark)
	}
	if _, taken, err = s.TakeOwner(ctx, 3, "second", owner.Revision); err != nil || taken.Outcome != Stored {
		t.Fatalf("take the slice over: %+v, %v", taken, err)
	}
	if answer, err := s.EndBehind(ctx, 3, "held", owner); err != nil || answer.Outcome != Refused {
		t.Fatalf("the former owner's end: %+v, %v; want a refusal", answer, err)
	}
	if answer, err := s.EndBehind(ctx, 3, "held", Owner{Process: "second", Revision: taken.Seq}); err != nil || answer.Outcome != Stored {
		t.Fatalf("the owner's end: %+v, %v", answer, err)
	}
	if _, err := kv.GetFromLeader(ctx, key); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("an ended mark reads %v, want no key", err)
	}
	ended, err := js.GetLastMsg("KV_envoy_fanout", "$KV.envoy_fanout."+key)
	if err != nil || ended.Header.Get("Nats-TTL") != "1h" {
		t.Fatalf("the end's record: %+v, %v; want one that lives an hour", ended, err)
	}
}
