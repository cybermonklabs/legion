package jsstore

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/rolelease"
)

func TestBucketRolesFenceAdvancesStreamWithOnlyPlainOwnPublish(t *testing.T) {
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
	if _, err := js.Publish(t.Context(), bucket.subject("probe"), nil); err != nil {
		t.Fatal(err)
	}
	request := bucket.connection.requests
	puts := 0
	bucket.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		if msg.Subject == bucket.subject(rolelease.RolesFenceKey) {
			puts++
			if len(msg.Header) != 0 || len(msg.Data) != 0 {
				t.Errorf("roles fence is not plain: headers %v, body %q", msg.Header, msg.Data)
			}
		}
		return request(ctx, msg)
	}
	for _, want := range []uint64{2, 3} {
		got, err := bucket.PutRolesFence(t.Context())
		if err != nil || got != want {
			t.Fatalf("plain roles fence = %d, %v, want %d", got, err, want)
		}
		stored, err := stream.GetLastMsgForSubject(t.Context(), bucket.subject(rolelease.RolesFenceKey))
		if err != nil || stored.Sequence != want || len(stored.Data) != 0 {
			t.Fatalf("stored roles fence = %+v, %v", stored, err)
		}
		for name := range stored.Header {
			switch name {
			case "Nats-Sequence", "Nats-Stream", "Nats-Subject", "Nats-Time-Stamp":
			default:
				t.Fatalf("stored roles fence carried publisher header %q: %+v", name, stored.Header)
			}
		}
		info, err := stream.Info(t.Context())
		if err != nil || info.State.LastSeq != want || info.State.Msgs != 2 {
			t.Fatalf("roles fence stream = %+v, %v", info, err)
		}
	}
	if puts != 2 {
		t.Fatalf("two fence calls made %d plain publications", puts)
	}
}

func TestBucketRolesFenceRefusesUnqualifiedAcknowledgement(t *testing.T) {
	for name, ack := range map[string]string{
		"wrong stream": `{"stream":"KV_other","seq":1}`,
		"duplicate":    `{"stream":"KV_envoy_role_leases","seq":1,"duplicate":true}`,
		"batch":        `{"stream":"KV_envoy_role_leases","seq":1,"batch":"b"}`,
		"batch count":  `{"stream":"KV_envoy_role_leases","seq":1,"count":1}`,
		"zero":         `{"stream":"KV_envoy_role_leases","seq":0}`,
		"malformed":    `{`,
		"unknown":      `{}`,
		"lost":         "",
		"refused":      `{"error":{"code":403,"description":"not permitted"}}`,
		"full":         `{"error":{"code":400,"err_code":10077,"description":"maximum bytes exceeded"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bucket, _ := testBucket(t)
			request := bucket.connection.requests
			puts := 0
			bucket.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
				if msg.Subject == bucket.subject(rolelease.RolesFenceKey) {
					puts++
					if name == "lost" {
						return nil, context.DeadlineExceeded
					}
					return &nats.Msg{Data: []byte(ack)}, nil
				}
				return request(ctx, msg)
			}
			got, err := bucket.PutRolesFence(t.Context())
			if err == nil || got != 0 || puts != 1 {
				t.Fatalf("unqualified acknowledgement supplied fence %d, %v, %d puts", got, err, puts)
			}
			if name == "full" && !errors.Is(err, rolelease.ErrStoreFull) {
				t.Fatalf("full-store acknowledgement lost its cause: %v", err)
			}
		})
	}
}

func TestBucketRolesFenceRefusesWrongBucketWithoutWrite(t *testing.T) {
	t.Parallel()
	f := newMarksFixture(t)
	writes := f.countFences()
	got, err := f.reader.marks.PutRolesFence(t.Context())
	if err == nil || got != 0 || *writes != 0 {
		t.Fatalf("lease fence widened marks write authority: %d, %v, %d puts", got, err, *writes)
	}
}

func TestBucketRolesFenceRefusesHistoryChangeAndStaleAcknowledgement(t *testing.T) {
	for _, mutation := range []string{"identity", "created", "tail regressed", "stale acknowledgement", "ack above tail"} {
		t.Run(mutation, func(t *testing.T) {
			t.Parallel()
			bucket, conn := testBucket(t)
			js, err := jetstream.New(conn)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := js.Publish(t.Context(), bucket.subject("probe"), nil); err != nil {
				t.Fatal(err)
			}
			request := bucket.connection.requests
			published := false
			bucket.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
				answer, err := request(ctx, msg)
				if err != nil {
					return answer, err
				}
				if msg.Subject == bucket.subject(rolelease.RolesFenceKey) {
					published = true
					switch mutation {
					case "stale acknowledgement":
						answer.Data = []byte(`{"stream":"KV_envoy_role_leases","seq":1}`)
					case "ack above tail":
						answer.Data = []byte(`{"stream":"KV_envoy_role_leases","seq":100}`)
					}
				}
				if published && msg.Subject == "$JS.API.STREAM.INFO."+bucket.stream {
					var page streamPage
					if err := json.Unmarshal(answer.Data, &page); err != nil {
						return nil, err
					}
					switch mutation {
					case "identity":
						page.Config.Metadata[bus.StreamIDMetadataKey] = "replacement"
					case "created":
						page.Created = page.Created.Add(time.Second)
					case "tail regressed":
						page.State.LastSeq = 0
					}
					answer.Data, err = json.Marshal(page)
				}
				return answer, err
			}
			got, err := bucket.PutRolesFence(t.Context())
			if err == nil || got != 0 {
				t.Fatalf("%s supplied lease fence %d, %v", mutation, got, err)
			}
		})
	}
}

func TestBucketRolesFenceRefusesFullStoreAndEndedAttempt(t *testing.T) {
	for _, mutation := range []string{"full", "caller before", "attempt before", "caller answer", "attempt answer", "disconnect answer"} {
		t.Run(mutation, func(t *testing.T) {
			t.Parallel()
			bucket, conn := testBucket(t)
			attempt, endAttempt := context.WithCancel(t.Context())
			defer endAttempt()
			bucket.connection.attempt = attempt
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			js, err := jetstream.New(conn)
			if err != nil {
				t.Fatal(err)
			}
			stream, err := js.Stream(t.Context(), bucket.stream)
			if err != nil {
				t.Fatal(err)
			}
			if mutation == "full" {
				if _, err := js.Publish(t.Context(), bucket.subject("probe"), []byte("occupied")); err != nil {
					t.Fatal(err)
				}
				info, err := stream.Info(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				config := info.Config
				config.MaxBytes = int64(info.State.Bytes)
				if _, err := js.UpdateStream(t.Context(), config); err != nil {
					t.Fatal(err)
				}
			}
			request := bucket.connection.requests
			bucket.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
				answer, err := request(ctx, msg)
				if err == nil && msg.Subject == bucket.subject(rolelease.RolesFenceKey) {
					switch mutation {
					case "caller answer":
						cancel()
					case "attempt answer":
						endAttempt()
					case "disconnect answer":
						conn.Close()
					}
				}
				return answer, err
			}
			switch mutation {
			case "caller before":
				cancel()
			case "attempt before":
				endAttempt()
			}
			got, err := bucket.PutRolesFence(ctx)
			if err == nil || got != 0 {
				t.Fatalf("%s supplied lease fence %d, %v", mutation, got, err)
			}
			if mutation == "full" && !errors.Is(err, rolelease.ErrStoreFull) {
				t.Fatalf("real full store lost its cause: %v", err)
			}
		})
	}
}
