//go:build natslive

package topology_test

import (
	"bytes"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const largestFileStoreSequence = 1<<62 - 1

// Each mark bucket, created on a server from its fixed settings, reads back discard new, one version
// of each key, no age limit, file storage, deletes allowed, direct gets, and purges, roll-ups,
// atomic batches and per-message TTLs refused. Its stream starts so that its last write lands on
// 2^62 - 1, the largest sequence nats-server's file store keeps, since it holds flags in a
// sequence's two top bits: each compare-and-set then names a sequence of 19 digits, the widest
// header a stored compare-and-set carries. envoy_session_marks takes the record at
// MarkRecordMaxBytes under the longest mark.<sid>, by compare-and-set; envoy_session_ends takes the
// operator's end.<owner>.<sid>.op by compare-and-set and the owner's end.<owner>.<sid> under its
// 32-hex Nats-Msg-Id, each at MarkEndMaxBytes under the longest owner token and session id. The
// server accepts each, and the stream's stored bytes grow with each by exactly the size the need
// counts for that key. A value a byte past what MaxValueSize leaves beside a compare-and-set's header is
// refused for its size. That limit is the largest value, the largest header block the bucket's
// writes carry and the longest Nats-Request-Info line an import adds to them.
func TestTheMarkStoresFixedSettings(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	ctx := testnats.Context(t)
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	creates, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	session, owner := strings.Repeat("s", native.NativeSessionIDMaxBytes), strings.Repeat("o", native.MarkOwnerMaxBytes)
	for _, store := range []struct {
		row                topology.Store
		bucket, casKey     string
		value, header      int
		casKeyBytes        uint64
		ownerKey           string
		ownerKeyBytes      uint64
		firstSeq, writeSeq uint64
	}{
		{
			row:         topology.SessionMarksFixedSettings(),
			bucket:      "envoy_session_marks",
			casKey:      "mark." + session,
			value:       native.MarkRecordMaxBytes,
			header:      116,
			casKeyBytes: topology.SessionMarksRecordBytes(),
			firstSeq:    largestFileStoreSequence - 1,
		},
		{
			row:           topology.SessionEndsFixedSettings(),
			bucket:        "envoy_session_ends",
			casKey:        "end." + owner + "." + session + ".op",
			value:         native.MarkEndMaxBytes,
			header:        topology.MarkCompareAndSetHeaderBytes,
			casKeyBytes:   topology.SessionEndsOperatorKeyBytes(),
			ownerKey:      "end." + owner + "." + session,
			ownerKeyBytes: topology.SessionEndsOwnerKeyBytes(),
			firstSeq:      largestFileStoreSequence - 2,
		},
	} {
		t.Run(store.bucket, func(t *testing.T) {
			if store.row.Owner != "INFRA-9512" || store.row.Source == "" || store.row.Stream == nil || store.row.Bucket != nil || store.row.Limit != nil {
				t.Fatalf("the row of %s has owner %q, source %q, stream %t, bucket %t and limit %v; want INFRA-9512's stream with a source and no limit", store.bucket, store.row.Owner, store.row.Source, store.row.Stream != nil, store.row.Bucket != nil, store.row.Limit)
			}
			config := store.row.Config()
			if config.Name != "KV_"+store.bucket {
				t.Fatalf("the row's stream is %s, want KV_%s", config.Name, store.bucket)
			}
			config.Replicas = 1
			config.FirstSeq = store.firstSeq
			if _, err := creates.AddStream(&config); err != nil {
				t.Fatalf("create %s from its row: %v", config.Name, err)
			}
			stream, err := js.Stream(ctx, config.Name)
			if err != nil {
				t.Fatalf("read %s: %v", config.Name, err)
			}
			made := stream.CachedInfo().Config
			if made.Discard != jetstream.DiscardNew || made.MaxMsgsPerSubject != 1 || made.MaxAge != 0 || made.Storage != jetstream.FileStorage {
				t.Errorf("%s reads back discard %v, history %d, age %v and storage %v; want discard new, history 1, no age limit and file storage", config.Name, made.Discard, made.MaxMsgsPerSubject, made.MaxAge, made.Storage)
			}
			if made.DenyDelete || !made.DenyPurge || made.AllowRollup || made.AllowAtomicPublish || made.AllowMsgTTL {
				t.Errorf("%s reads back deny_delete %t, deny_purge %t, allow_rollup_hdrs %t, allow_atomic %t and allow_msg_ttl %t; want false, true, false, false and false", config.Name, made.DenyDelete, made.DenyPurge, made.AllowRollup, made.AllowAtomicPublish, made.AllowMsgTTL)
			}
			if !made.AllowDirect {
				t.Errorf("%s reads back allow_direct false, want true", config.Name)
			}
			if want := int32(store.value + store.header + topology.RequestInfoHeaderMaxBytes); made.MaxMsgSize != want {
				t.Errorf("%s reads back a maximum message size of %d, want %d: its largest value, its writers' largest header block and the longest Nats-Request-Info line", config.Name, made.MaxMsgSize, want)
			}
			storedBytes := func() uint64 {
				t.Helper()
				info, err := stream.Info(ctx)
				if err != nil {
					t.Fatalf("read %s's state: %v", config.Name, err)
				}
				return info.State.Bytes
			}

			subject := "$KV." + store.bucket + "." + store.casKey
			first, err := js.Publish(ctx, subject, []byte("{}"), jetstream.WithExpectLastSequencePerSubject(0))
			if err != nil || first.Sequence != store.firstSeq {
				t.Fatalf("create %s at expectation 0: %+v, %v; want sequence %d", subject, first, err, store.firstSeq)
			}
			value := bytes.Repeat([]byte("v"), store.value)
			stored, err := js.Publish(ctx, subject, value, jetstream.WithExpectLastSequencePerSubject(first.Sequence))
			if err != nil {
				t.Fatalf("%s refused a %d-byte value under its longest key written by compare-and-set at sequence %d: %v", config.Name, store.value, first.Sequence, err)
			}
			if got := storedBytes(); got != store.casKeyBytes {
				t.Errorf("%s holds %d bytes after the compare-and-set of a %d-byte value under its longest key at sequence %d, want the %d bytes its need counts for that key", config.Name, got, store.value, first.Sequence, store.casKeyBytes)
			}
			header := "NATS/1.0\r\nNats-Expected-Last-Subject-Sequence: " + strconv.FormatUint(stored.Sequence, 10) + "\r\n\r\n"
			past := bytes.Repeat([]byte("v"), int(config.MaxMsgSize)-len(header)+1)
			if _, err := js.Publish(ctx, subject, past, jetstream.WithExpectLastSequencePerSubject(stored.Sequence)); !errors.Is(err, jetstream.ErrStreamMessageExceedsMaximum) {
				t.Errorf("%s answered a %d-byte value under a %d-byte compare-and-set header, a byte past its MaxValueSize of %d, with %v; want the size refusal", config.Name, len(past), len(header), config.MaxMsgSize, err)
			}
			if store.ownerKey == "" {
				if stored.Sequence != largestFileStoreSequence {
					t.Fatalf("%s stored the compare-and-set at sequence %d, want %d", config.Name, stored.Sequence, uint64(largestFileStoreSequence))
				}
				return
			}
			before := storedBytes()
			put, err := js.Publish(ctx, "$KV."+store.bucket+"."+store.ownerKey, value, jetstream.WithMsgID(strings.Repeat("f", 32)))
			if err != nil {
				t.Fatalf("%s refused the owner's put of a %d-byte value under its longest key and a 32-hex Nats-Msg-Id: %v", config.Name, store.value, err)
			}
			if put.Sequence != largestFileStoreSequence {
				t.Fatalf("%s stored the owner's put at sequence %d, want %d", config.Name, put.Sequence, uint64(largestFileStoreSequence))
			}
			if got := storedBytes() - before; got != store.ownerKeyBytes {
				t.Errorf("%s grew by %d bytes with the owner's put of a %d-byte value under its longest key, want the %d bytes its need counts for that key", config.Name, got, store.value, store.ownerKeyBytes)
			}
		})
	}
}
