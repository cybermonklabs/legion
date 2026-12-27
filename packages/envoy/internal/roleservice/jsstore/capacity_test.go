package jsstore

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/rolelease"
)

func TestCapacityReadsFiniteLeaderLimitAndTotalBytes(t *testing.T) {
	t.Parallel()
	bucket, conn := testBucket(t)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(t.Context(), bucket.stream)
	if err != nil {
		t.Fatal(err)
	}
	cfg := stream.CachedInfo().Config
	cfg.MaxBytes = 32768
	if _, err := js.UpdateStream(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	apply(t, bucket, rolelease.PutOp("capacity", []byte("stored payload")))
	info, err := stream.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	capacity, err := NewCapacity(t.Context(), conn, bucket.stream)
	if err != nil {
		t.Fatal(err)
	}
	reads := 0
	request := capacity.connection.requests
	capacity.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		reads++
		return request(ctx, msg)
	}
	room, err := capacity.FreeRoom(t.Context())
	if err != nil || info.State.Bytes == 0 || room != 32768-int64(info.State.Bytes) || reads != 1 {
		t.Fatalf("capacity=%d err=%v bytes=%d reads=%d", room, err, info.State.Bytes, reads)
	}
	cfg.MaxBytes = -1
	if _, err := js.UpdateStream(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	if room, err := capacity.FreeRoom(t.Context()); err == nil || room != 0 {
		t.Fatalf("negative control: unlimited store invented room=%d err=%v", room, err)
	}
}

func TestCapacityRefusesUnsafeHistoryAndCanceledAttempt(t *testing.T) {
	for _, mutation := range []string{"malformed", "leaderless", "leader-is-peer", "wrong-stream", "changed-id", "changed-created", "missing-limit", "missing-bytes", "negative-limit", "negative-bytes", "canceled-before", "canceled-answer"} {
		t.Run(mutation, func(t *testing.T) {
			bucket, conn := testBucket(t)
			js, err := jetstream.New(conn)
			if err != nil {
				t.Fatal(err)
			}
			stream, err := js.Stream(t.Context(), bucket.stream)
			if err != nil {
				t.Fatal(err)
			}
			cfg := stream.CachedInfo().Config
			cfg.MaxBytes = 32768
			if _, err := js.UpdateStream(t.Context(), cfg); err != nil {
				t.Fatal(err)
			}
			attempt, cancel := context.WithCancel(t.Context())
			defer cancel()
			capacity, err := NewCapacity(attempt, conn, bucket.stream)
			if err != nil {
				t.Fatal(err)
			}
			reads := 0
			plain := capacity.connection.requests
			capacity.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
				reads++
				return plain(ctx, msg)
			}
			if _, err := capacity.FreeRoom(t.Context()); err != nil || reads != 1 {
				t.Fatalf("positive control: unmodified leader capacity=%v reads=%d", err, reads)
			}
			request := capacity.connection.requests
			requests := 0
			capacity.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
				requests++
				answer, err := request(ctx, msg)
				if err != nil {
					return nil, err
				}
				if mutation == "canceled-answer" {
					cancel()
					return answer, nil
				}
				if mutation == "malformed" {
					answer.Data = []byte("{")
					return answer, nil
				}
				var page map[string]json.RawMessage
				if err := json.Unmarshal(answer.Data, &page); err != nil {
					return nil, err
				}
				var config, state map[string]json.RawMessage
				if err := json.Unmarshal(page["config"], &config); err != nil {
					return nil, err
				}
				if err := json.Unmarshal(page["state"], &state); err != nil {
					return nil, err
				}
				switch mutation {
				case "leaderless":
					page["cluster"] = json.RawMessage(`{"name":"test","leader":""}`)
				case "leader-is-peer":
					page["cluster"] = json.RawMessage(`{"leader":"n1","replicas":[{"name":"n1"}]}`)
				case "wrong-stream":
					config["name"] = json.RawMessage(`"OTHER"`)
				case "changed-id":
					config["metadata"] = json.RawMessage(`{"envoy_stream_id":"` + strings.Repeat("f", 32) + `"}`)
				case "changed-created":
					page["created"] = json.RawMessage(`"2020-01-01T00:00:00Z"`)
				case "missing-limit":
					delete(config, "max_bytes")
				case "missing-bytes":
					delete(state, "bytes")
				case "negative-limit":
					config["max_bytes"] = json.RawMessage(`-1`)
				case "negative-bytes":
					state["bytes"] = json.RawMessage(`-1`)
				}
				page["config"], _ = json.Marshal(config)
				page["state"], _ = json.Marshal(state)
				answer.Data, err = json.Marshal(page)
				return answer, err
			}
			if mutation == "canceled-before" {
				cancel()
			}
			room, err := capacity.FreeRoom(t.Context())
			if err == nil || room != 0 {
				t.Fatalf("negative control: unsafe %s supplied room=%d err=%v", mutation, room, err)
			}
			if strings.HasPrefix(mutation, "canceled") && !errors.Is(err, context.Canceled) {
				t.Fatalf("cancel=%v", err)
			}
			if mutation == "canceled-before" && requests != 0 {
				t.Fatalf("negative control: canceled attempt sent %d reads", requests)
			}
		})
	}
}

func TestCapacityConstructorRefusesReconnectAndMissingHistory(t *testing.T) {
	t.Parallel()
	bucket, conn := testBucket(t)
	if _, err := NewCapacity(t.Context(), conn, "BAD.*"); err == nil {
		t.Fatal("negative control: wildcard stream accepted")
	}
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(t.Context(), bucket.stream)
	if err != nil {
		t.Fatal(err)
	}
	cfg := stream.CachedInfo().Config
	cfg.Metadata = nil
	if _, err := js.UpdateStream(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := NewCapacity(t.Context(), conn, bucket.stream); err == nil {
		t.Fatal("negative control: missing stream identity accepted")
	}
	buffered := testnats.Connect(t, testnats.URL(t))
	defer buffered.Close()
	if _, err := NewCapacity(t.Context(), buffered, bucket.stream); err == nil {
		t.Fatal("negative control: reconnect-buffered connection accepted")
	}
}
