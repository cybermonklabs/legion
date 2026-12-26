package jsstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/rolelease"
)

func TestHeadersOnlyOrderedScanAndBoundedPurgeKeepLaterWrite(t *testing.T) {
	t.Parallel()
	bucket, _ := testBucket(t)
	const key = "lease.1.INFRA.reviewer"
	apply(t, bucket, rolelease.PutOp(key, []byte("old")))
	apply(t, bucket, rolelease.DeleteOp(key, 1))
	apply(t, bucket, rolelease.PutOp(rolelease.ProbeKey, []byte("fence")))
	info, err := bucket.Info(t.Context())
	if err != nil || info.StreamID != "0123456789abcdef0123456789abcdef" || info.Created.IsZero() || info.FirstSequence != 2 || info.LastSequence != 3 {
		t.Fatalf("bucket info = %+v, %v", info, err)
	}
	var saw []ScanEntry
	request := bucket.connection.requests
	bucket.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		if strings.Contains(msg.Subject, ".CONSUMER.CREATE.") {
			var req struct {
				Config struct {
					Name        string   `json:"name"`
					Durable     string   `json:"durable_name"`
					HeadersOnly bool     `json:"headers_only"`
					Filter      string   `json:"filter_subject"`
					Filters     []string `json:"filter_subjects"`
				} `json:"config"`
			}
			if err := json.Unmarshal(msg.Data, &req); err != nil || req.Config.Name == "" || req.Config.Durable != "" || !req.Config.HeadersOnly || req.Config.Filter != "" || len(req.Config.Filters) != 0 {
				t.Fatalf("collector consumer = %s, %v", msg.Data, err)
			}
		}
		return request(ctx, msg)
	}
	next, err := bucket.Scan(t.Context(), info.FirstSequence, 3, func(entry ScanEntry) error {
		saw = append(saw, entry)
		apply(t, bucket, rolelease.PutOp(key, []byte("new")))
		return bucket.PurgeMarker(t.Context(), entry.Key, entry.Sequence)
	})
	if err != nil || next != 3 || len(saw) != 1 || saw[0].Key != key || saw[0].Sequence != 2 || !saw[0].Deleted {
		t.Fatalf("scan = next %d entries %+v, %v", next, saw, err)
	}
	got, err := bucket.GetFromLeader(t.Context(), key)
	if err != nil || got.Revision != 4 || string(got.Value) != "new" {
		t.Fatalf("later write after exact marker purge = %+v, %v", got, err)
	}
	if err := bucket.PurgeMarker(t.Context(), rolelease.StampKey, 2); err == nil {
		t.Fatal("collector accepted a protected key")
	}
	for _, invalid := range []struct {
		key string
		seq uint64
	}{{"", 2}, {"lease.1.*", 2}, {key, 0}, {key, math.MaxUint64}} {
		if err := bucket.PurgeMarker(t.Context(), invalid.key, invalid.seq); err == nil {
			t.Fatalf("collector accepted invalid purge %+v", invalid)
		}
	}
}

func TestScanReturnsOnlyTheAcknowledgedPrefixOnVisitorFailure(t *testing.T) {
	t.Parallel()
	bucket, _ := testBucket(t)
	apply(t, bucket, rolelease.PutOp("lease.1.INFRA.a", []byte("a")), rolelease.PutOp("lease.1.INFRA.b", []byte("b")), rolelease.PutOp(rolelease.ProbeKey, nil))
	stopped := errors.New("purge was not acknowledged")
	var seen []uint64
	next, err := bucket.Scan(t.Context(), 1, 3, func(entry ScanEntry) error {
		seen = append(seen, entry.Sequence)
		if entry.Sequence == 2 {
			return stopped
		}
		return nil
	})
	if !errors.Is(err, stopped) || next != 2 || !slices.Equal(seen, []uint64{1, 2}) {
		t.Fatalf("failed scan = %d %v, %v", next, seen, err)
	}
}

func TestScanDetectsDroppedConsumerDelivery(t *testing.T) {
	t.Parallel()
	bucket, _ := testBucket(t)
	apply(t, bucket, rolelease.PutOp("lease.1.INFRA.a", nil), rolelease.PutOp(rolelease.ProbeKey, nil))
	request := bucket.connection.requests
	bucket.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		answer, err := request(ctx, msg)
		if err != nil || !strings.Contains(msg.Subject, ".CONSUMER.CREATE.") {
			return answer, err
		}
		var info struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(answer.Data, &info); err != nil {
			return nil, err
		}
		consume := &nats.Msg{Subject: "$JS.API.CONSUMER.MSG.NEXT." + bucket.stream + "." + info.Name, Data: []byte(`{"batch":1,"no_wait":true}`)}
		if _, err := request(ctx, consume); err != nil {
			return nil, err
		}
		return answer, nil
	}
	called := false
	next, err := bucket.Scan(t.Context(), 1, 2, func(ScanEntry) error { called = true; return nil })
	if err == nil || next != 1 || called {
		t.Fatalf("missing consumer delivery accepted: next %d called %v error %v", next, called, err)
	}
}

func TestSuccessionUsesOnlyLeaderReadsAndAtomicWrites(t *testing.T) {
	t.Parallel()
	bucket, conn := testBucket(t)
	request := bucket.connection.requests
	body := []byte(fmt.Sprintf(`{"name":"KV_%s","subjects":["$KV.%s.>"],"storage":"memory","retention":"limits","discard":"new","max_msgs_per_subject":1,"allow_atomic":true}`, rolelease.SuccessionBucket, rolelease.SuccessionBucket))
	answer, err := request(t.Context(), &nats.Msg{Subject: "$JS.API.STREAM.CREATE.KV_" + rolelease.SuccessionBucket, Data: body})
	if err != nil {
		t.Fatal(err)
	}
	var created struct {
		Error any `json:"error"`
	}
	if err := json.Unmarshal(answer.Data, &created); err != nil || created.Error != nil {
		t.Fatalf("create succession stream: %s, %v", answer.Data, err)
	}
	succession, err := NewBucket(t.Context(), conn, rolelease.SuccessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := succession.Apply(t.Context(), rolelease.NewBatch(rolelease.SuccessionBucket, nil, rolelease.CreateOp("markers", []byte("checkpoint")))); err != nil {
		t.Fatal(err)
	}
	got, err := succession.Get(t.Context(), "markers")
	if err != nil || got.Revision != 1 || string(got.Value) != "checkpoint" {
		t.Fatalf("succession get = %+v, %v", got, err)
	}
	listing, err := succession.List(t.Context())
	if err != nil || len(listing.Entries) != 1 || !reflect.DeepEqual(got.Value, listing.Entries[0].Value) {
		t.Fatalf("succession list = %+v, %v", listing, err)
	}
}
