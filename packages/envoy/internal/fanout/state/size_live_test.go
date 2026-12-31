//go:build natslive

package state

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	longestNumber                    = 20
	maximumConditionHeaderBytes      = len("NATS/1.0\r\n\r\n") + len(jetstream.ExpectedLastSubjSeqHeader) + len(": \r\n") + longestNumber
	maximumOwnerConditionHeaderBytes = maximumConditionHeaderBytes + len(jetstream.ExpectedLastSubjSeqSubjHeader) + len(": \r\n") + len("$KV.envoy_fanout.owner.7")
	maximumRowStoredBytes            = maximumConditionHeaderBytes + len(jetstream.MsgTTLHeader) + len(": 144h\r\n") + native.FanoutRowMaxBytes
	maximumBehindStoredBytes         = maximumOwnerConditionHeaderBytes + native.FanoutBehindMaxBytes
	maximumBehindEndStoredBytes      = maximumOwnerConditionHeaderBytes + len("KV-Operation: DEL\r\n") + len(jetstream.MsgTTLHeader) + len(": 1h\r\n")
	maximumPlaceStoredBytes          = maximumOwnerConditionHeaderBytes + native.FanoutPlaceMaxBytes
	maximumOwnerStoredBytes          = maximumConditionHeaderBytes + native.FanoutOwnerMaxBytes
	maximumSignStoredBytes           = maximumOwnerConditionHeaderBytes + native.FanoutSignMaxBytes
	maximumMailStoredBytes           = maximumConditionHeaderBytes + native.AnswerMaxBytes
	maximumLossStoredBytes           = maximumConditionHeaderBytes + native.FanoutLossMaxBytes
	gapRowMaxBytes                   = native.FanoutRowMaxBytes - len("log_time") + len("gap_at")
	signByWriteIDMaxBytes            = native.FanoutSignMaxBytes - len(`"publication_digest":""`) - 64 + len(`"write_id":""`) + 32
)

func TestMaximumStoredFanoutForms(t *testing.T) {
	cluster := testnats.StartCluster(t, 3)
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	_, err = js.AddStream(&nats.StreamConfig{Name: "KV_envoy_fanout", Subjects: []string{"$KV.envoy_fanout.>"}, Storage: nats.FileStorage, Replicas: 3, MaxMsgsPerSubject: 1, Discard: nats.DiscardNew, AllowMsgTTL: true, AllowDirect: true})
	if err != nil {
		t.Fatal(err)
	}
	bucket, err := js.KeyValue("envoy_fanout")
	if err != nil {
		t.Fatal(err)
	}
	kv, err := bus.WrapKeyValue(conn, bucket)
	if err != nil {
		t.Fatal(err)
	}
	st, ctx := New(kv), t.Context()
	raw := func(key string, header nats.Header, body []byte) func() (Answer, error) {
		return func() (Answer, error) {
			ack, err := js.PublishMsg(&nats.Msg{Subject: "$KV.envoy_fanout." + key, Header: header, Data: body})
			if err != nil {
				return Answer{}, err
			}
			return Answer{Outcome: Stored, Seq: ack.Sequence}, nil
		}
	}
	ownerKey, err := native.FanoutOwnerKey(7)
	if err != nil {
		t.Fatal(err)
	}
	sid := strings.Repeat("s", native.NativeSessionIDMaxBytes)
	rowKey, err := native.FanoutRowKey(7, sid)
	if err != nil {
		t.Fatal(err)
	}
	gapSession := strings.Repeat("g", native.NativeSessionIDMaxBytes)
	gapRowKey, err := native.FanoutRowKey(7, gapSession)
	if err != nil {
		t.Fatal(err)
	}
	behindKey, err := native.FanoutBehindKey(7, sid)
	if err != nil {
		t.Fatal(err)
	}
	placeKey, err := native.FanoutPlaceKey(7)
	if err != nil {
		t.Fatal(err)
	}
	signKey, err := native.FanoutSignKey(7)
	if err != nil {
		t.Fatal(err)
	}
	mailKey, err := native.MailKey(strings.Repeat("a", native.MarkOwnerMaxBytes), sid)
	if err != nil {
		t.Fatal(err)
	}
	if len("$KV.envoy_fanout."+mailKey) != native.FanoutMailSubjectMaxBytes {
		t.Fatalf("mail subject has %d bytes, want %d", len("$KV.envoy_fanout."+mailKey), native.FanoutMailSubjectMaxBytes)
	}
	seeded, err := raw(mailKey, nats.Header{"KV-Operation": {"DEL"}}, nil)()
	if err != nil {
		t.Fatal(err)
	}
	mailRevision := seeded.Seq
	owner, taken, err := st.TakeOwner(ctx, 7, "seed", 0)
	if err != nil || taken.Outcome != Stored {
		t.Fatalf("the slice's owner: %+v, %v", taken, err)
	}
	const ns = int64(9223372036854775807)
	const seq = uint64(native.JSONSequenceMax)
	stream := strings.Repeat("s", native.StreamIDMaxBytes)
	store := strings.Repeat("s", native.SessionStoreIDMaxBytes)
	id := strings.Repeat("f", 32)
	digest := strings.Repeat("f", 64)
	list := &native.FanoutListEntry{LogSeq: seq, WriteID: id, FirstSeq: seq, WriteBefore: id, StoredAt: ns, LogID: store, RecordsID: store}
	steps := make([]uint64, native.FanoutStepsMax)
	for i := range steps {
		steps[i] = seq
	}
	var counts [native.FanoutNewSessionNames]native.FanoutNameCount
	for i := range counts {
		counts[i] = native.FanoutNameCount{Count: seq, LastSeq: seq}
	}
	ownCondition := func(revision uint64) nats.Header {
		return nats.Header{jetstream.ExpectedLastSubjSeqHeader: {strconv.FormatUint(revision, 10)}}
	}
	ownerCondition := ownCondition(owner.Revision)
	ownerCondition.Set(jetstream.ExpectedLastSubjSeqSubjHeader, "$KV.envoy_fanout."+ownerKey)
	written := func(key string, header nats.Header, encode func() ([]byte, error)) func() (Answer, error) {
		return func() (Answer, error) {
			body, err := encode()
			if err != nil {
				return Answer{}, err
			}
			return raw(key, header, body)()
		}
	}
	row := native.FanoutRow{Copy: seq, Gap: true, StoredAt: ns, MailboxID: store, MessageID: digest, LogID: store, LogSeq: seq, LogTime: ns, Change: seq, FromChange: seq, FromListLogSeq: seq, List: list, PreviousList: list, RemovalSeq: seq, Steps: steps, SubagentBeforeList: &native.FanoutSubagentBeforeList{LogSeq: seq, StoredAt: ns}, ReadyOwed: &native.FanoutListID{LogSeq: seq, WriteID: id}}
	gapRow := row
	gapRow.LogTime, gapRow.GapAt = 0, ns
	mark := native.FanoutBehind{LogID: store, LogSeq: seq, LogAt: ns, List: json.RawMessage(`{"a":"` + strings.Repeat("l", native.SessionListMaxBytes-8) + `"}`), ListLogSeq: seq, ListLogID: store, ListWriteID: id, ListCountFrom: seq, Change: seq, Reason: native.FanoutBehindRightsNotReadable, NewSession: &native.FanoutNewSession{Counts: counts, LogFirst: seq}}
	place := native.FanoutPlace{LogID: store, LogSeq: seq, LogAt: ns, MailboxID: store, MailboxSeq: seq, NamedSeq: seq, NamedLogID: store, NamedAt: ns, EmptyAt: ns, Stopped: &native.FanoutStop{Cause: native.FanoutStopHubRefused, Since: ns}}
	mail := func() ([]byte, error) {
		return native.EncodeAnswer(native.Answer{ID: strings.Repeat("f", 32), State: native.AnswerStateNone, UpTo: &native.MailCopy{Copy: native.JSONSequenceMax, Stores: strings.Repeat("f", 32)}})
	}
	forms := []struct {
		name, key             string
		write                 func() (Answer, error)
		dataBytes, totalBytes int
	}{
		{"row", rowKey, func() (Answer, error) { return st.WriteRow(ctx, 7, sid, row, 0) }, native.FanoutRowMaxBytes, maximumRowStoredBytes},
		{"gap_row", gapRowKey, func() (Answer, error) { return st.WriteRow(ctx, 7, gapSession, gapRow, 0) }, gapRowMaxBytes, maximumRowStoredBytes},
		{"behind", behindKey, func() (Answer, error) { return st.WriteBehind(ctx, 7, sid, mark, owner) }, native.FanoutBehindMaxBytes, maximumBehindStoredBytes},
		{"behind_end", behindKey, func() (Answer, error) { return st.EndBehind(ctx, 7, sid, owner) }, 0, maximumBehindEndStoredBytes},
		{"place", placeKey, func() (Answer, error) { return st.WritePlace(ctx, 7, place, owner) }, native.FanoutPlaceMaxBytes, maximumPlaceStoredBytes},
		{"sign", signKey, written(signKey, ownerCondition, native.FanoutSign{Store: store, Bucket: store, Seq: seq, PublicationDigest: digest, StoredAt: ns}.Encode), native.FanoutSignMaxBytes, maximumSignStoredBytes},
		{"sign_by_write_id", signKey, written(signKey, ownerCondition, native.FanoutSign{Store: store, Bucket: store, Seq: seq, WriteID: id, StoredAt: ns}.Encode), signByWriteIDMaxBytes, maximumSignStoredBytes},
		{"owner", ownerKey, func() (Answer, error) {
			_, answer, err := st.TakeOwner(ctx, 7, strings.Repeat("\"", 256), owner.Revision)
			return answer, err
		}, native.FanoutOwnerMaxBytes, maximumOwnerStoredBytes},
		{"mail", mailKey, written(mailKey, ownCondition(mailRevision), mail), native.AnswerMaxBytes, maximumMailStoredBytes},
	}
	measure := func(t *testing.T, key string, write func() (Answer, error), dataBytes, totalBytes int) uint64 {
		t.Helper()
		answer, err := write()
		if err != nil || answer.Outcome != Stored {
			t.Fatalf("the write: %+v, %v", answer, err)
		}
		stored, err := js.GetLastMsg("KV_envoy_fanout", "$KV.envoy_fanout."+key)
		if err != nil {
			t.Fatal(err)
		}
		if stored.Sequence != answer.Seq {
			t.Fatalf("the key's newest value has number %d, want %d", stored.Sequence, answer.Seq)
		}
		var lines native.Headers
		for name, values := range stored.Header {
			for _, value := range values {
				lines = append(lines, native.HeaderField{Name: name, Value: value})
			}
		}
		block, err := native.EncodeHeaderBlock(lines)
		if err != nil {
			t.Fatal(err)
		}
		longest := len(block) + longestNumber - len(stored.Header.Get(jetstream.ExpectedLastSubjSeqHeader)) + len(stored.Data)
		t.Logf("stored bytes: header=%d data=%d, and %d in all under the longest number", len(block), len(stored.Data), longest)
		if len(stored.Data) != dataBytes || longest > totalBytes {
			t.Fatalf("stored size data=%d, and %d in all under the longest number, want data=%d and at most %d", len(stored.Data), longest, dataBytes, totalBytes)
		}
		return answer.Seq
	}
	for _, form := range forms {
		t.Run(form.name, func(t *testing.T) { measure(t, form.key, form.write, form.dataBytes, form.totalBytes) })
	}
	for _, store := range []string{"log", "mailboxes"} {
		t.Run("loss_"+store, func(t *testing.T) {
			key, err := native.FanoutLossKey(store)
			if err != nil {
				t.Fatal(err)
			}
			if store == "mailboxes" && len("$KV.envoy_fanout."+key) != native.FanoutLossSubjectMaxBytes {
				t.Fatal("loss subject is not maximal")
			}
			body := (native.FanoutLoss{Value: id, Before: id, Through: seq, At: seq, StreamID: stream}).Encode
			first := measure(t, key, written(key, ownCondition(0), body), native.FanoutLossMaxBytes, maximumLossStoredBytes)
			measure(t, key, written(key, ownCondition(first), body), native.FanoutLossMaxBytes, maximumLossStoredBytes)
		})
	}
}
