//go:build natslive

package state

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/unanswered"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

var rowMessageID = strings.Repeat("7c", 32)

func copyRow() native.FanoutRow {
	return native.FanoutRow{Copy: 1, StoredAt: 1798000000000000000, MailboxID: "mailbox", MessageID: rowMessageID, LogID: "log", LogSeq: 1, LogTime: 1797999999000000000}
}

func placeAt(logSeq uint64) native.FanoutPlace {
	return native.FanoutPlace{LogID: "log", LogSeq: logSeq, LogAt: 1798000000000000000, Began: &native.FanoutBegan{LogID: "log", LogSeq: logSeq}, MailboxID: "mailbox"}
}

func clusterState(t *testing.T) (*State, bus.KeyValue, nats.JetStreamContext) {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(nats.MaxWait(3 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	kv, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: "envoy_fanout", Replicas: 3, Storage: nats.FileStorage, History: 1})
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo("KV_envoy_fanout")
	if err != nil {
		t.Fatal(err)
	}
	info.Config.AllowMsgTTL = true
	if _, err = js.UpdateStream(&info.Config); err != nil {
		t.Fatal(err)
	}
	wrapped, err := bus.WrapKeyValue(conn, kv)
	if err != nil {
		t.Fatal(err)
	}
	return New(wrapped), wrapped, js
}

func TestRowConditionAndLeaderRead(t *testing.T) {
	t.Parallel()
	s, _, _ := clusterState(t)
	ctx := context.Background()
	first := native.FanoutRow{LogID: "log"}
	stored, err := s.WriteRow(ctx, 0, "session", first, 0)
	if err != nil || stored.Outcome != Stored || stored.Seq == 0 {
		t.Fatalf("first row: %+v, %v", stored, err)
	}
	_, revision, err := s.ReadRow(ctx, 0, "session")
	if err != nil || revision != stored.Seq {
		t.Fatalf("read row revision %d: %v", revision, err)
	}
	stale, err := s.WriteRow(ctx, 0, "session", first, 0)
	if err != nil || stale.Outcome != Refused || stale.Seq != stored.Seq {
		t.Fatalf("stale row: %+v, %v", stale, err)
	}
	updated, err := s.WriteRow(ctx, 0, "session", copyRow(), revision)
	if err != nil || updated.Outcome != Stored || updated.Seq <= revision {
		t.Fatalf("updated row: %+v, %v", updated, err)
	}
}

func TestOwnerConditionAndLeaderRead(t *testing.T) {
	t.Parallel()
	s, _, _ := clusterState(t)
	ctx := context.Background()
	owner, answer, err := s.TakeOwner(ctx, 0, "first", 0)
	if err != nil || answer.Outcome != Stored || owner.Revision != answer.Seq {
		t.Fatalf("first owner: %+v, %+v, %v", owner, answer, err)
	}
	read, err := s.ReadOwner(ctx, 0)
	if err != nil || read != owner {
		t.Fatalf("leader owner: %+v, %v", read, err)
	}
	_, stale, err := s.TakeOwner(ctx, 0, "second", 0)
	if err != nil || stale.Outcome != Refused || stale.Seq != owner.Revision {
		t.Fatalf("stale owner: %+v, %v", stale, err)
	}
}

func TestPlaceConditionFencesFormerOwner(t *testing.T) {
	t.Parallel()
	s, kv, js := clusterState(t)
	ctx := context.Background()
	old, answer, err := s.TakeOwner(ctx, 0, "old", 0)
	if err != nil || answer.Outcome != Stored {
		t.Fatalf("old owner: %+v, %v", answer, err)
	}
	place := placeAt(10)
	stored, err := s.WritePlace(ctx, 0, place, old)
	if err != nil || stored.Outcome != Stored {
		t.Fatalf("place under owner condition: %+v, %v", stored, err)
	}
	got, revision, err := s.ReadPlace(ctx, 0)
	if err != nil || got.LogSeq != 10 || revision != stored.Seq {
		t.Fatalf("leader place: %+v at %d, %v", got, revision, err)
	}
	_, answer, err = s.TakeOwner(ctx, 0, "new", old.Revision)
	if err != nil || answer.Outcome != Stored {
		t.Fatalf("new owner: %+v, %v", answer, err)
	}
	place.LogSeq = 20
	stale, err := s.WritePlace(ctx, 0, place, old)
	if err != nil || stale.Outcome != Refused || stale.Seq != answer.Seq {
		t.Fatalf("former owner's place: %+v, %v", stale, err)
	}
	got, _, err = s.ReadPlace(ctx, 0)
	if err != nil || got.LogSeq != 10 {
		t.Fatalf("former owner overwrote place: %+v, %v", got, err)
	}
	latest, err := kv.GetFromLeader(ctx, "place.0")
	if err != nil {
		t.Fatal(err)
	}
	storedMsg, err := js.GetMsg("KV_envoy_fanout", latest.Revision())
	if err != nil {
		t.Fatal(err)
	}
	if storedMsg.Header.Get(jetstream.ExpectedLastSubjSeqSubjHeader) != "$KV.envoy_fanout.owner.0" {
		t.Fatalf("place uses wrong condition: %v", storedMsg.Header)
	}
}

func TestLaterPlaceKeepsTheFirstBegan(t *testing.T) {
	t.Parallel()
	s, kv, _ := clusterState(t)
	ctx := context.Background()
	owner, answer, err := s.TakeOwner(ctx, 0, "first", 0)
	if err != nil || answer.Outcome != Stored {
		t.Fatalf("first owner: %+v, %v", answer, err)
	}
	first := placeAt(10)
	if answer, err := s.WritePlace(ctx, 0, first, owner); err != nil || answer.Outcome != Stored {
		t.Fatalf("first place: %+v, %v", answer, err)
	}
	s = New(kv)
	owner, answer, err = s.TakeOwner(ctx, 0, "second", owner.Revision)
	if err != nil || answer.Outcome != Stored {
		t.Fatalf("second owner: %+v, %v", answer, err)
	}
	second := placeAt(20)
	second.LogID = "another-log"
	second.Began = &native.FanoutBegan{LogID: second.LogID, LogSeq: second.LogSeq}
	if answer, err := s.WritePlace(ctx, 0, second, owner); err != nil || answer.Outcome != Stored {
		t.Fatalf("second place: %+v, %v", answer, err)
	}
	got, _, err := s.ReadPlace(ctx, 0)
	if err != nil || got.LogID != second.LogID || got.LogSeq != 20 || got.Began == nil || *got.Began != *first.Began {
		t.Fatalf("later place changed began: began=%+v want=%+v place=%+v err=%v", got.Began, first.Began, got, err)
	}
}

func TestAPlaceWithoutAReadableBeganStartsAtNumberZero(t *testing.T) {
	t.Parallel()
	s, kv, _ := clusterState(t)
	ctx := context.Background()
	owner, answer, err := s.TakeOwner(ctx, 0, "first", 0)
	if err != nil || answer.Outcome != Stored {
		t.Fatalf("owner: %+v, %v", answer, err)
	}
	stored, err := placeAt(10).Encode()
	if err != nil {
		t.Fatal(err)
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(stored, &members); err != nil {
		t.Fatal(err)
	}
	delete(members, "began")
	withoutBegan, err := json.Marshal(members)
	if err != nil {
		t.Fatal(err)
	}
	key, err := native.FanoutPlaceKey(0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.Put(key, withoutBegan); err != nil {
		t.Fatal(err)
	}
	for _, seq := range []uint64{20, 30} {
		if answer, err := s.WritePlace(ctx, 0, placeAt(seq), owner); err != nil || answer.Outcome != Stored {
			t.Fatalf("place %d: %+v, %v", seq, answer, err)
		}
		got, _, err := s.ReadPlace(ctx, 0)
		if err != nil || got.LogSeq != seq || got.Began == nil || *got.Began != (native.FanoutBegan{LogID: "log"}) {
			t.Fatalf("began after an unknown one: began=%+v want number 0 of log; place=%+v err=%v", got.Began, got, err)
		}
	}
}

type lostAnswer struct {
	jetstream.JetStream
	instead *jetstream.PubAck
	lost    bool
}

func (j *lostAnswer) PublishMsg(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	ack, err := j.JetStream.PublishMsg(ctx, msg, opts...)
	if err == nil && !j.lost {
		j.lost = true
		if j.instead != nil {
			return j.instead, nil
		}
		return nil, nats.ErrTimeout
	}
	return ack, err
}

func TestUnknownKeyWriteSettledBeforeNextWrite(t *testing.T) {
	t.Parallel()
	for name, instead := range map[string]*jetstream.PubAck{"no answer": nil, "the answer of a write to another stream": {Stream: "ENVOY_MAILBOXES", Sequence: 77}} {
		t.Run(name, func(t *testing.T) { unknownWriteIsSettled(t, instead) })
	}
}

func unknownWriteIsSettled(t *testing.T, instead *jetstream.PubAck) {
	s, kv, _ := clusterState(t)
	ctx := context.Background()
	s.js = &lostAnswer{JetStream: s.js, instead: instead}
	lost, err := s.WriteRow(ctx, 0, "session", copyRow(), 0)
	if !unanswered.Is(err) || lost.Outcome != Unknown {
		t.Fatalf("a write that got %+v for its answer: %+v, %v; want an unknown one", instead, lost, err)
	}
	stored, err := kv.GetFromLeader(ctx, "newest.0.session")
	if err != nil {
		t.Fatal(err)
	}
	answer, err := s.WriteRow(ctx, 0, "session", copyRow(), 0)
	if err != nil || answer.Outcome != Stored || answer.Seq != stored.Revision() {
		t.Fatalf("unknown own write not settled: %+v, %v", answer, err)
	}
	read, err := kv.GetFromLeader(ctx, "newest.0.session")
	if err != nil || read.Revision() != stored.Revision() {
		t.Fatalf("unknown own write repeated: %+v, %v", read, err)
	}
	next := copyRow()
	next.Copy, next.LogSeq = 2, 2
	if answer, err = s.WriteRow(ctx, 0, "session", next, answer.Seq); err != nil || answer.Outcome != Stored || answer.Seq <= stored.Revision() {
		t.Fatalf("a different row after the settled one: %+v, %v", answer, err)
	}
}

func TestInvalidOwnerDoesNotWritePlace(t *testing.T) {
	t.Parallel()
	s, _, _ := clusterState(t)
	answer, err := s.WritePlace(context.Background(), 0, placeAt(1), Owner{})
	if err == nil || answer.Outcome != Unknown {
		t.Fatalf("zero owner condition accepted: %+v, %v", answer, err)
	}
}

func TestRowCarriesItsOwn144HourTTL(t *testing.T) {
	t.Parallel()
	s, _, js := clusterState(t)
	ctx := context.Background()
	row := native.FanoutRow{Copy: 7, StoredAt: 123456789, MailboxID: "mailbox", LogID: "log", LogSeq: 11, LogTime: 123456000, MessageID: rowMessageID, Change: 2, FromChange: 1, FromListLogSeq: 9, Steps: []uint64{3, 0}}
	list := &native.FanoutListEntry{LogSeq: 12, WriteID: "0123456789abcdef0123456789abcdef", FirstSeq: 12, StoredAt: 123456000, LogID: "log", RecordsID: "records"}
	owed := &native.FanoutListID{LogSeq: list.LogSeq, WriteID: list.WriteID}
	var revision uint64
	for range 2 {
		answer, err := s.WriteRow(ctx, 0, "session", row, revision)
		if err != nil || answer.Outcome != Stored {
			t.Fatalf("row write: %+v, %v", answer, err)
		}
		raw, err := js.GetMsg("KV_envoy_fanout", answer.Seq)
		if err != nil {
			t.Fatal(err)
		}
		if ttl := raw.Header.Get(jetstream.MsgTTLHeader); ttl != "144h" {
			t.Fatalf("row TTL = %q, want 144h", ttl)
		}
		storedRow, err := native.DecodeFanoutRow(raw.Data)
		if err != nil {
			t.Fatal(err)
		}
		if storedRow.Copy != 7 || storedRow.StoredAt != 123456789 || storedRow.MailboxID != "mailbox" || storedRow.LogID != "log" || storedRow.LogSeq != 11 || storedRow.LogTime != 123456000 || storedRow.MessageID != rowMessageID || storedRow.Change != 2 || storedRow.FromChange != 1 || storedRow.FromListLogSeq != 9 || len(storedRow.Steps) != 2 || storedRow.Steps[0] != 3 || storedRow.Steps[1] != 0 {
			t.Fatalf("row renewal changed copy fields: %+v", storedRow)
		}
		if revision != 0 && (storedRow.List == nil || *storedRow.List != *list || storedRow.ReadyOwed == nil || *storedRow.ReadyOwed != *owed) {
			t.Fatalf("row renewal lost list fields: %+v, owed %+v", storedRow.List, storedRow.ReadyOwed)
		}
		revision = answer.Seq
		row.List, row.ReadyOwed = list, owed
	}
	owner, answer, err := s.TakeOwner(ctx, 0, "owner", 0)
	if err != nil || answer.Outcome != Stored {
		t.Fatalf("owner write: %+v, %v", answer, err)
	}
	answer, err = s.WritePlace(ctx, 0, placeAt(1), owner)
	if err != nil || answer.Outcome != Stored {
		t.Fatalf("place write: %+v, %v", answer, err)
	}
	for _, seq := range []uint64{owner.Revision, answer.Seq} {
		raw, err := js.GetMsg("KV_envoy_fanout", seq)
		if err != nil {
			t.Fatal(err)
		}
		if ttl := raw.Header.Get(jetstream.MsgTTLHeader); ttl != "" {
			t.Fatalf("owner/place unexpectedly expires: %q", ttl)
		}
	}
}
