//go:build natslive

package state

import (
	"bytes"
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	maximumConditionHeaderBytes      = len("NATS/1.0\r\n\r\n") + len(jetstream.ExpectedLastSubjSeqHeader) + len(": \r\n") + 20
	maximumOwnerConditionHeaderBytes = maximumConditionHeaderBytes + len(jetstream.ExpectedLastSubjSeqSubjHeader) + len(": \r\n") + len("$KV.envoy_fanout.owner.7")
	maximumRowStoredBytes            = maximumConditionHeaderBytes + len(jetstream.MsgTTLHeader) + len(": 144h\r\n") + native.FanoutRowMaxBytes
	maximumBehindStoredBytes         = maximumOwnerConditionHeaderBytes + native.FanoutBehindMaxBytes
	maximumBehindEndStoredBytes      = maximumOwnerConditionHeaderBytes + len("KV-Operation: DEL\r\n") + len(jetstream.MsgTTLHeader) + len(": 1h\r\n")
	maximumPlaceStoredBytes          = maximumOwnerConditionHeaderBytes + native.FanoutPlaceMaxBytes
	maximumOwnerStoredBytes          = maximumConditionHeaderBytes + native.FanoutOwnerMaxBytes
	maximumSignStoredBytes           = maximumOwnerConditionHeaderBytes + native.FanoutSignMaxBytes
	maximumMailStoredBytes           = maximumConditionHeaderBytes + native.AnswerMaxBytes
	maximumLossStoredBytes           = maximumConditionHeaderBytes + native.FanoutLossMaxBytes
	maximumLossCreateStoredBytes     = maximumLossStoredBytes - 19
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
	publish := func(tb testing.TB, key string, header nats.Header, body []byte) uint64 {
		tb.Helper()
		ack, err := js.PublishMsg(&nats.Msg{Subject: "$KV.envoy_fanout." + key, Header: header, Data: body}, nats.Context(context.Background()))
		if err != nil {
			tb.Fatal(err)
		}
		return ack.Sequence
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
	mailRevision := publish(t, mailKey, nats.Header{"KV-Operation": {"DEL"}}, nil)
	ownerRevision := publish(t, ownerKey, nil, []byte(`{"process":"seed"}`))
	rowRevision := publish(t, rowKey, nil, []byte(`{}`))
	const u = ^uint64(0)
	const ns = int64(9223372036854775807)
	stream := strings.Repeat("s", 64)
	list := &native.FanoutListEntry{LogSeq: u, FirstSeq: u, WriteID: strings.Repeat("f", 32)}
	steps := make([]uint64, native.FanoutStepsMax)
	for i := range steps {
		steps[i] = u
	}
	ownCondition := func(revision uint64) nats.Header {
		// NATS reserves the top two sequence bits, so padding a real revision supplies
		// the widest uint64 wire text without using an unstoreable sequence.
		text := strconv.FormatUint(revision, 10)
		return nats.Header{jetstream.ExpectedLastSubjSeqHeader: {strings.Repeat("0", 20-len(text)) + text}}
	}
	ownerCondition := func() nats.Header {
		h := ownCondition(ownerRevision)
		h.Set(jetstream.ExpectedLastSubjSeqSubjHeader, "$KV.envoy_fanout."+ownerKey)
		return h
	}
	rowHeader := ownCondition(rowRevision)
	rowHeader.Set(jetstream.MsgTTLHeader, "144h")
	endHeader := ownerCondition()
	endHeader.Set("KV-Operation", "DEL")
	endHeader.Set(jetstream.MsgTTLHeader, "1h")
	forms := []struct {
		name, key             string
		header                nats.Header
		encode                func() ([]byte, error)
		dataBytes, totalBytes int
	}{
		{"row", rowKey, rowHeader, native.FanoutRow{Copy: u, StoredAt: ns, MailboxID: stream, LogID: stream, LogSeq: u, MessageID: strings.Repeat("\"", 256), Change: u, FromChange: u, List: list, PreviousList: list, Steps: steps, ReadyOwed: true, SubagentBeforeList: &native.FanoutSubagentBeforeList{LogSeq: u, StoredAt: ns}}.Encode, native.FanoutRowMaxBytes, maximumRowStoredBytes},
		{"behind", behindKey, ownerCondition(), native.FanoutBehind{LogID: stream, LogSeq: u, List: json.RawMessage(`{"a":"` + strings.Repeat("l", native.SessionListMaxBytes-8) + `"}`), Change: u, Reason: native.FanoutBehindRightsNotReadable}.Encode, native.FanoutBehindMaxBytes, maximumBehindStoredBytes},
		{"behind_end", behindKey, endHeader, func() ([]byte, error) { return nil, nil }, 0, maximumBehindEndStoredBytes},
		{"place", placeKey, ownerCondition(), native.FanoutPlace{LogID: stream, LogSeq: u, LogAt: new(ns), MailboxID: stream, MailboxSeq: u, NamedSeq: u, NamedAt: ns, EmptyAt: ns}.Encode, native.FanoutPlaceMaxBytes, maximumPlaceStoredBytes},
		{"sign", signKey, ownerCondition(), native.FanoutSign{Store: stream, Bucket: stream, Seq: u, PublicationDigest: strings.Repeat("f", 64), StoredAt: ns}.Encode, native.FanoutSignMaxBytes, maximumSignStoredBytes},
		{"owner", ownerKey, ownCondition(ownerRevision), native.FanoutOwner{Process: strings.Repeat("\"", 256)}.Encode, native.FanoutOwnerMaxBytes, maximumOwnerStoredBytes},
		{"mail", mailKey, ownCondition(mailRevision), func() ([]byte, error) {
			return native.EncodeAnswer(native.Answer{ID: strings.Repeat("f", 32), State: native.AnswerStateNone, UpTo: &native.MailCopy{Copy: native.JSONSequenceMax, Stores: strings.Repeat("f", 32)}})
		}, native.AnswerMaxBytes, maximumMailStoredBytes},
	}
	measure := func(t *testing.T, key string, header nats.Header, body []byte, dataBytes, totalBytes int) uint64 {
		t.Helper()
		seq := publish(t, key, header, body)
		raw, err := js.GetLastMsg("KV_envoy_fanout", "$KV.envoy_fanout."+key)
		if err != nil {
			t.Fatal(err)
		}
		if raw.Sequence != seq || !bytes.Equal(raw.Data, body) {
			t.Fatalf("leader read did not return stored form: %+v", raw)
		}
		var lines native.Headers
		for name, values := range raw.Header {
			for _, value := range values {
				lines = append(lines, native.HeaderField{Name: name, Value: value})
			}
		}
		block, err := native.EncodeHeaderBlock(lines)
		if err != nil {
			t.Fatal(err)
		}
		total := len(block) + len(raw.Data)
		t.Logf("stored bytes: header=%d data=%d total=%d subject=%d", len(block), len(raw.Data), total, len(raw.Subject))
		if len(raw.Data) != dataBytes || total > totalBytes {
			t.Fatalf("stored size header=%d data=%d total=%d, want data=%d total<=%d", len(block), len(raw.Data), total, dataBytes, totalBytes)
		}
		return seq
	}
	for _, form := range forms {
		t.Run(form.name, func(t *testing.T) {
			body, err := form.encode()
			if err != nil {
				t.Fatal(err)
			}
			measure(t, form.key, form.header, body, form.dataBytes, form.totalBytes)
		})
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
			body, err := (native.FanoutLoss{Value: strings.Repeat("f", 32), Before: strings.Repeat("f", 32), Through: u, StreamID: stream}).Encode()
			if err != nil {
				t.Fatal(err)
			}
			var revision uint64
			if !t.Run("create", func(t *testing.T) {
				revision = measure(t, key, nats.Header{jetstream.ExpectedLastSubjSeqHeader: {"0"}}, body, native.FanoutLossMaxBytes, maximumLossCreateStoredBytes)
			}) {
				return
			}
			t.Run("update", func(t *testing.T) {
				measure(t, key, ownCondition(revision), body, native.FanoutLossMaxBytes, maximumLossStoredBytes)
			})
		})
	}
}
