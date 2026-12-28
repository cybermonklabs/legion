package rolestore_test

import (
	"bytes"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// An answer to a suspend mark is the one record without a version, by which a bucket knows its own values.
func TestAnAnswerToAMarkStaysUntilItIsSpoiled(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	config := rolestoretest.Configs()["KV_"+bus.RoleSuccessionBucket]
	config.Replicas = 1
	testnats.CreateStreamOn(t, conn, config)
	ctx := testwait.Context(t)
	bucket, err := rolestore.OpenBucket(ctx, conn, bus.RoleSuccessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	key, err := native.RolesKey("owner-1", "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	answer, err := native.EncodeAnswer(native.Answer{ID: "0123456789abcdef0123456789abcdef", State: native.AnswerStateNone})
	if err != nil {
		t.Fatal(err)
	}
	read := func() roleservice.Record {
		t.Helper()
		record, err := bucket.Read(ctx, key)
		if err != nil || !record.Found || !bytes.Equal(record.Value, answer) {
			t.Fatalf("the answer is read as %+v (%v), want %s", record, err, answer)
		}
		return record
	}
	if landed, err := bucket.Write(ctx, key, answer, 0); err != nil || !landed {
		t.Fatalf("the answer is written: %t (%v)", landed, err)
	}
	first := read()
	if again := read(); again.Revision != first.Revision {
		t.Errorf("a read moves the answer from revision %d to %d", first.Revision, again.Revision)
	}
	for _, spoiled := range []string{`{"type":"io.nats.jetstream.api.v1.stream_info_response","state":{"messages":1}}`, `{"v":1}`, `nothing`} {
		before := read().Revision
		rolestoretest.Put(t, conn, bus.RoleSuccessionBucket, key, []byte(spoiled))
		if after := read().Revision; after <= before+1 {
			t.Errorf("over %s the answer has revision %d, want one past %d", spoiled, after, before+1)
		}
	}
}
