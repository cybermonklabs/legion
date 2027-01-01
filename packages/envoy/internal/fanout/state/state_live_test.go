//go:build natslive

package state

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/unanswered"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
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
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, store := range topology.Declared() {
		if store.Name() != "KV_"+native.FanoutBucket {
			continue
		}
		declared := store.Config()
		if _, err := js.AddStream(&declared); err != nil {
			t.Fatal(err)
		}
	}
	kv, err := bus.OpenKeyValue(testwait.Context(t), conn, js, native.FanoutBucket)
	if err != nil {
		t.Fatal(err)
	}
	return New(kv), kv, js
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
	read, revision, err := s.ReadRow(ctx, 0, "session")
	if err != nil || revision != stored.Seq || read.List != nil {
		t.Fatalf("read row %+v without a list entry at revision %d: %v", read, revision, err)
	}
	if _, revision, err := s.ReadRow(ctx, 0, "unknown"); !errors.Is(err, nats.ErrKeyNotFound) || revision != 0 {
		t.Fatalf("row of an unknown session at revision %d: %v", revision, err)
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
	renewed, answer, err := s.RenewOwner(ctx, 0, owner)
	if err != nil || answer.Outcome != Stored || renewed.Process != "first" || renewed.Revision != answer.Seq || renewed.Revision <= owner.Revision {
		t.Fatalf("renewed owner: %+v, %+v, %v", renewed, answer, err)
	}
	if kept, answer, err := s.RenewOwner(ctx, 0, owner); err != nil || answer.Outcome != Refused || kept != owner {
		t.Fatalf("renewal on the old revision: %+v, %+v, %v", kept, answer, err)
	}
	if answer, err := s.WritePlace(ctx, 0, placeAt(1), owner); err != nil || answer.Outcome != Refused || answer.Seq != renewed.Revision {
		t.Fatalf("place under the claim before its renewal: %+v, %v", answer, err)
	}
	if answer, err := s.ReleaseOwner(ctx, 0, owner); err != nil || answer.Outcome != Refused || answer.Seq != renewed.Revision {
		t.Fatalf("release of the claim before its renewal: %+v, %v", answer, err)
	}
	released, err := s.ReleaseOwner(ctx, 0, renewed)
	if err != nil || released.Outcome != Stored {
		t.Fatalf("release: %+v, %v", released, err)
	}
	free, err := s.ReadOwner(ctx, 0)
	if !errors.Is(err, nats.ErrKeyNotFound) || free != (Owner{Revision: released.Seq}) {
		t.Fatalf("released owner: %+v, %v, want the marker's revision %d", free, err, released.Seq)
	}
	if _, answer, err := s.TakeOwner(ctx, 0, "second", 0); err != nil || answer.Outcome != Refused || answer.Seq != released.Seq {
		t.Fatalf("claim over a release as if the key were new: %+v, %v", answer, err)
	}
	claim(t, s, 0, "second", free.Revision)
	if never, err := s.ReadOwner(ctx, 1); !errors.Is(err, nats.ErrKeyNotFound) || never != (Owner{}) {
		t.Fatalf("owner of a slice that never had one: %+v, %v", never, err)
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
	if _, err := js.Publish("$KV.envoy_fanout.place.2", []byte("no place")); err != nil {
		t.Fatal(err)
	}
	for slice, want := range map[int]time.Time{0: storedMsg.Time, 1: {}, 2: {}} {
		if at, err := s.PlaceWritten(ctx, slice); err != nil || !at.Equal(want) {
			t.Errorf("the place of slice %d was written at %s, %v, want %s", slice, at, err, want)
		}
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
	first := placeAt(40)
	first.Began = &native.FanoutBegan{LogID: first.LogID}
	if answer, err := s.WritePlace(ctx, 0, first, owner); err != nil || answer.Outcome != Stored {
		t.Fatalf("first place: %+v, %v", answer, err)
	}
	if got, _, err := s.ReadPlace(ctx, 0); err != nil || got.LogSeq != 40 || got.Began == nil || *got.Began != *first.Began {
		t.Fatalf("a first place lost the began it was given: began=%+v want=%+v place=%+v err=%v", got.Began, first.Began, got, err)
	}
	without := placeAt(40)
	without.Began = nil
	if answer, err := s.WritePlace(ctx, 1, without, claim(t, s, 1, "first", 0)); err == nil || answer.Outcome != Unknown {
		t.Fatalf("a first place without a began: %+v, %v", answer, err)
	}
	if got, _, err := s.ReadPlace(ctx, 1); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("a refused first place was stored: %+v, %v", got, err)
	}
	s = New(kv)
	owner, answer, err = s.TakeOwner(ctx, 0, "second", owner.Revision)
	if err != nil || answer.Outcome != Stored {
		t.Fatalf("second owner: %+v, %v", answer, err)
	}
	second := placeAt(50)
	second.LogID = "another-log"
	second.Began = &native.FanoutBegan{LogID: second.LogID, LogSeq: second.LogSeq}
	if answer, err := s.WritePlace(ctx, 0, second, owner); err != nil || answer.Outcome != Stored {
		t.Fatalf("second place: %+v, %v", answer, err)
	}
	got, _, err := s.ReadPlace(ctx, 0)
	if err != nil || got.LogID != second.LogID || got.LogSeq != 50 || got.Began == nil || *got.Began != *first.Began {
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
	if _, revision, err := s.ReadPlace(ctx, 0); !errors.Is(err, nats.ErrKeyNotFound) || revision != 0 {
		t.Fatalf("a slice without a place: revision %d, %v", revision, err)
	}
	if _, err := kv.Put(key, withoutBegan); err != nil {
		t.Fatal(err)
	}
	if got, revision, err := s.ReadPlace(ctx, 0); err != nil || got.LogSeq != 10 || got.Began != nil || revision == 0 {
		t.Fatalf("a place without a readable began: %+v at %d, %v", got, revision, err)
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
	lose      error
	instead   *jetstream.PubAck
	published map[string]int
}

func (j *lostAnswer) PublishMsg(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	if j.published != nil {
		j.published[msg.Subject]++
	}
	ack, err := j.JetStream.PublishMsg(ctx, msg, opts...)
	if err == nil && (j.lose != nil || j.instead != nil) {
		ack, err = j.instead, j.lose
		j.instead, j.lose = nil, nil
	}
	return ack, err
}

func wrongLast(code jetstream.ErrorCode, description string) error {
	return &jetstream.APIError{Code: 400, ErrorCode: code, Description: description}
}

func claim(t *testing.T, s *State, slice int, process string, revision uint64) Owner {
	t.Helper()
	owner, answer, err := s.TakeOwner(testwait.Context(t), slice, process, revision)
	if err != nil || answer.Outcome != Stored {
		t.Fatalf("claim of slice %d by %s: %+v, %v", slice, process, answer, err)
	}
	return owner
}

func behindAt(logSeq uint64) native.FanoutBehind {
	return native.FanoutBehind{LogID: "log", LogSeq: logSeq, List: json.RawMessage(`{}`), ListLogSeq: 1, ListLogID: "log", ListWriteID: strings.Repeat("a", 32), ListCountFrom: 1, Reason: native.FanoutBehindCopiesInLine}
}

func signAt(seq uint64) native.FanoutSign {
	return native.FanoutSign{Store: "log", Bucket: "bucket", Seq: seq, WriteID: strings.Repeat("a", 32), StoredAt: 1798000000000}
}

func lossValue(digit string) native.FanoutLoss {
	return native.FanoutLoss{Value: strings.Repeat(digit, 32), At: 1798000000000, StreamID: "stream"}
}

func TestUnknownKeyWriteSettledBeforeNextWrite(t *testing.T) {
	t.Parallel()
	s, kv, _ := clusterState(t)
	ctx := testwait.Context(t)
	lost := &lostAnswer{JetStream: s.js, published: make(map[string]int)}
	s.js = lost
	var lossLog uint64
	for slice, answered := range []struct {
		name    string
		err     error
		instead *jetstream.PubAck
		outcome Outcome
	}{
		{"no answer", nats.ErrTimeout, nil, Unknown},
		{"a refusal with a number", wrongLast(jetstream.JSErrCodeStreamWrongLastSequence, "wrong last sequence: 1000000"), nil, Refused},
		{"a refusal without a number", wrongLast(jetstream.JSErrCodeStreamWrongLastSequenceConstant, "wrong last sequence"), nil, Refused},
		{"the answer of a write to another stream", nil, &jetstream.PubAck{Stream: "ENVOY_MAILBOXES", Sequence: 77}, Unknown},
	} {
		var owner, renewed Owner
		var sign uint64
		n := strconv.Itoa(slice)
		renew := func() (answer Answer, err error) {
			renewed, answer, err = s.RenewOwner(ctx, slice, owner)
			return answer, err
		}
		for _, step := range []struct {
			name, key string
			write     func() (Answer, error)
			then      func(revision uint64)
		}{
			{"claim", "owner." + n, func() (answer Answer, err error) {
				renewed, answer, err = s.TakeOwner(ctx, slice, "owner", 0)
				return answer, err
			}, func(uint64) { owner = renewed }},
			{"renewal", "owner." + n, renew, func(uint64) { owner = renewed }},
			{"row", "newest." + n + ".session", func() (Answer, error) { return s.WriteRow(ctx, slice, "session", copyRow(), 0) }, nil},
			{"place", "place." + n, func() (Answer, error) { return s.WritePlace(ctx, slice, placeAt(1), owner) }, nil},
			{"mark", "behind." + n + ".session", func() (Answer, error) { return s.WriteBehind(ctx, slice, "session", behindAt(4), owner) }, nil},
			{"mark end", "behind." + n + ".session", func() (Answer, error) { return s.EndBehind(ctx, slice, "session", owner) }, nil},
			{"sign note", "sign." + n, func() (Answer, error) { return s.WriteSign(ctx, slice, signAt(4), owner) }, func(revision uint64) { sign = revision }},
			{"sign end", "sign." + n, func() (Answer, error) { return s.DeleteSign(ctx, slice, sign) }, nil},
			{"loss value", []string{"loss.log", "loss.mailboxes", "loss.log", "loss.log"}[slice], func() (Answer, error) {
				if slice == 1 {
					return s.WriteLoss(ctx, native.FanoutLossStoreMailboxes, lossValue("b"), 0)
				}
				return s.WriteLoss(ctx, native.FanoutLossStoreLog, lossValue(n), lossLog)
			}, func(revision uint64) {
				if slice != 1 {
					lossLog = revision
				}
			}},
			{"release", "owner." + n, func() (Answer, error) { return s.ReleaseOwner(ctx, slice, owner) }, nil},
		} {
			clear(lost.published)
			lost.lose, lost.instead = answered.err, answered.instead
			first, err := step.write()
			if first.Outcome != answered.outcome || unanswered.Is(err) != (first.Outcome == Unknown) {
				t.Fatalf("%s after %s was not left open: %+v, %v", step.name, answered.name, first, err)
			}
			latest, err := kv.GetLatestFromLeader(ctx, step.key)
			if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
				t.Fatal(err)
			}
			answer, err := step.write()
			if errors.Is(err, ErrOwnerRenewalNeeded) && answered.outcome == Unknown {
				if renewal, err := renew(); err != nil || renewal.Outcome != Stored {
					t.Fatalf("renewal before the next %s: %+v, %v", step.name, renewal, err)
				}
				owner = renewed
				answer, err = step.write()
			}
			if err != nil || answer.Outcome != Stored || answer.Seq != latest.Revision {
				t.Fatalf("own write not settled: %s after %s: %+v, %v, want the stored revision %d", step.name, answered.name, answer, err, latest.Revision)
			}
			if sent := lost.published["$KV.envoy_fanout."+step.key]; sent != 1 {
				t.Fatalf("own write sent %d times, want once: %s after %s", sent, step.name, answered.name)
			}
			if step.then != nil {
				step.then(answer.Seq)
			}
		}
	}
}

func TestAnAnswerWithANumberThatTheSenderKnowsIsNone(t *testing.T) {
	t.Parallel()
	s, _, _ := clusterState(t)
	ctx := testwait.Context(t)
	answers := &lostAnswer{JetStream: s.js}
	s.js = answers
	owner := claim(t, s, 0, "owner", 0)
	place := func(seq uint64) func() (Answer, error) {
		return func() (Answer, error) { return s.WritePlace(ctx, 0, placeAt(seq), owner) }
	}
	stored, err := place(1)()
	if err != nil || stored.Outcome != Stored {
		t.Fatalf("first place: %+v, %v", stored, err)
	}
	answeredWith := func(known uint64, name string, write func() (Answer, error)) {
		t.Helper()
		answers.instead = &jetstream.PubAck{Stream: "KV_" + native.FanoutBucket, Sequence: known}
		if got, err := write(); got.Outcome != Unknown || !unanswered.Is(err) {
			t.Fatalf("%s whose answer names %d, which the sender knew: %+v, %v, want no answer", name, known, got, err)
		}
		if got, err := write(); err != nil || got.Outcome != Stored || got.Seq <= known {
			t.Fatalf("%s, asked about again: %+v, %v, want a number above %d", name, got, err, known)
		}
	}
	answeredWith(stored.Seq, "a place", place(2))
	var renewed Owner
	answeredWith(owner.Revision, "a renewal", func() (answer Answer, err error) {
		renewed, answer, err = s.RenewOwner(ctx, 0, owner)
		return answer, err
	})
	owner = renewed
	answeredWith(owner.Revision, "a place under a newer claim", place(3))
}

func TestInvalidOwnerDoesNotWritePlace(t *testing.T) {
	t.Parallel()
	s, kv, _ := clusterState(t)
	ctx := testwait.Context(t)
	for name, write := range map[string]func(Owner) (Answer, error){
		"place":    func(owner Owner) (Answer, error) { return s.WritePlace(ctx, 0, placeAt(1), owner) },
		"mark":     func(owner Owner) (Answer, error) { return s.WriteBehind(ctx, 0, "session", behindAt(1), owner) },
		"mark end": func(owner Owner) (Answer, error) { return s.EndBehind(ctx, 0, "session", owner) },
		"sign":     func(owner Owner) (Answer, error) { return s.WriteSign(ctx, 0, signAt(1), owner) },
		"release":  func(owner Owner) (Answer, error) { return s.ReleaseOwner(ctx, 0, owner) },
		"renewal": func(owner Owner) (Answer, error) {
			_, answer, err := s.RenewOwner(ctx, 0, owner)
			return answer, err
		},
	} {
		for _, owner := range []Owner{{}, {Process: "owner"}, {Revision: 1}} {
			if answer, err := write(owner); err == nil || answer.Outcome != Unknown {
				t.Errorf("%s under the unanswered claim %+v accepted: %+v, %v", name, owner, answer, err)
			}
		}
	}
	if stored, err := kv.StoredKeys(ctx, ">", 0); err != nil || len(stored) != 0 {
		t.Fatalf("an unanswered claim wrote %v, %v", stored, err)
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
