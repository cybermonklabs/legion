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
// atomic batches and per-message TTLs refused. Its stream starts one
// below 2^62 - 1, the largest sequence nats-server's file store keeps, since it holds flags in a
// sequence's two top bits, so a value of the bucket's largest size under its longest key, written
// by compare-and-set on the key stored there, carries the widest compare-and-set header a stored
// message can: it is stored, and so is, on envoy_session_ends, the owner's put of the largest value
// under its 32-hex Nats-Msg-Id. After each write the stream's stored bytes grow by
// StoredRecordBytes of that key's subject, header block and value, within what the need counts for
// the key, and a value a byte past what MaxValueSize leaves beside the header is refused for its
// size.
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
	ownerKey := "end." + strings.Repeat("o", 64) + "." + strings.Repeat("s", native.NativeSessionIDMaxBytes)
	for _, store := range []struct {
		row              topology.Store
		bucket, casKey   string
		largest, counted int
		ownerKey, msgID  string
	}{
		{
			row:     topology.SessionMarksFixedSettings(),
			bucket:  "envoy_session_marks",
			casKey:  "mark." + strings.Repeat("s", native.NativeSessionIDMaxBytes),
			largest: max(native.MarkRecordMaxBytes, native.HeldMaxBytes, native.IdentityRecordMaxBytes, native.ReconcileGenMaxBytes, native.FanoutFenceMaxBytes),
			counted: native.MarkRecordMaxBytes,
		},
		{
			row:      topology.SessionEndsFixedSettings(),
			bucket:   "envoy_session_ends",
			casKey:   ownerKey + ".op",
			largest:  native.MarkEndMaxBytes,
			counted:  512,
			ownerKey: ownerKey,
			msgID:    strings.Repeat("f", 32),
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
			config.FirstSeq = largestFileStoreSequence - 1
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

			subject := "$KV." + store.bucket + "." + store.casKey
			first, err := js.Publish(ctx, subject, []byte("{}"), jetstream.WithExpectLastSequencePerSubject(0))
			if err != nil || first.Sequence != largestFileStoreSequence-1 {
				t.Fatalf("create %s at expectation 0: %+v, %v; want sequence %d", subject, first, err, uint64(largestFileStoreSequence-1))
			}
			largest := bytes.Repeat([]byte("v"), store.largest)
			stored, err := js.Publish(ctx, subject, largest, jetstream.WithExpectLastSequencePerSubject(first.Sequence))
			if err != nil {
				t.Fatalf("%s refused a value of its largest size, %d bytes, written by compare-and-set at sequence %d: %v", config.Name, store.largest, first.Sequence, err)
			}
			header := "NATS/1.0\r\nNats-Expected-Last-Subject-Sequence: " + strconv.FormatUint(first.Sequence, 10) + "\r\n\r\n"
			info, err := stream.Info(ctx)
			if err != nil {
				t.Fatalf("read %s's state: %v", config.Name, err)
			}
			if want := uint64(topology.StoredRecordBytes(len(subject), len(header), store.largest)); info.State.Msgs != 1 || info.State.Bytes != want {
				t.Errorf("%s holds %d messages in %d bytes after the compare-and-set of its largest value under its longest key, want 1 in StoredRecordBytes(%d, %d, %d) = %d", config.Name, info.State.Msgs, info.State.Bytes, len(subject), len(header), store.largest, want)
			}
			needKey := uint64(topology.StoredRecordBytes(len(subject), len(casHeader), store.counted))
			if info.State.Bytes > needKey {
				t.Errorf("%s stores the key at its bound in %d bytes, past the %d bytes its need counts for it", config.Name, info.State.Bytes, needKey)
			}
			if stored.Sequence != largestFileStoreSequence {
				t.Fatalf("%s stored the compare-and-set at sequence %d, want %d", config.Name, stored.Sequence, uint64(largestFileStoreSequence))
			}
			pastHeader := "NATS/1.0\r\nNats-Expected-Last-Subject-Sequence: " + strconv.FormatUint(stored.Sequence, 10) + "\r\n\r\n"
			past := bytes.Repeat([]byte("v"), int(config.MaxMsgSize)-len(pastHeader)+1)
			if _, err := js.Publish(ctx, subject, past, jetstream.WithExpectLastSequencePerSubject(stored.Sequence)); !errors.Is(err, jetstream.ErrStreamMessageExceedsMaximum) {
				t.Errorf("%s answered a %d-byte value under a %d-byte compare-and-set header, a byte past its MaxValueSize of %d, with %v; want the size refusal", config.Name, len(past), len(pastHeader), config.MaxMsgSize, err)
			}
			if store.ownerKey != "" {
				ownerSubject := "$KV." + store.bucket + "." + store.ownerKey
				if _, err := js.Publish(ctx, ownerSubject, largest, jetstream.WithMsgID(store.msgID)); err != nil {
					t.Fatalf("%s refused an owner's put of a value of its largest size under a 32-hex Nats-Msg-Id: %v", config.Name, err)
				}
				after, err := stream.Info(ctx)
				if err != nil {
					t.Fatalf("read %s's state: %v", config.Name, err)
				}
				ownerHeader := "NATS/1.0\r\nNats-Msg-Id: " + store.msgID + "\r\n\r\n"
				ownerBytes := after.State.Bytes - info.State.Bytes
				if want := uint64(topology.StoredRecordBytes(len(ownerSubject), len(ownerHeader), store.largest)); ownerBytes != want || ownerBytes > needKey {
					t.Errorf("%s stores the owner's end key at its bound in %d bytes, want StoredRecordBytes(%d, %d, %d) = %d, within the %d bytes its need counts for an end key", config.Name, ownerBytes, len(ownerSubject), len(ownerHeader), store.largest, want, needKey)
				}
			}
		})
	}
}
