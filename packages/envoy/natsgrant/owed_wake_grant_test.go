//go:build unix

package natsgrant_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/owedwakes"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestWakeGrantsAgainstJetStream(t *testing.T) {
	t.Parallel()
	const private = "private.ACME.notifications.legion.acme.wake"
	const stream = "WAKE_GRANT_TEST"
	const key = "0123456789abcdef0123456789abcdef.00000000000000000000000000000001"
	edge, err := natsgrant.Edge("probe", []string{"ACME"})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name  string
		grant natsgrant.Permissions
		write bool
	}{
		{"Listener", natsgrant.Listener("probe"), true},
		{"ListenerHost", natsgrant.ListenerHost("probe"), true},
		{"WebhookListener", natsgrant.WebhookListener("probe"), true},
		{"WebhookListenerHost", natsgrant.WebhookListenerHost("probe"), true},
		{"Dispatch", natsgrant.Dispatch("probe"), true},
		{"Host", natsgrant.Host("probe"), false},
		{"Edge", edge, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			seed, public := testnats.User(t)
			server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: streamNamesServerGrant(row.grant)})
			admin := testnats.Connect(t, server.AdminURL)
			js, err := admin.JetStream()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := js.AddStream(&natsgo.StreamConfig{Name: stream, Subjects: []string{private}}); err != nil {
				t.Fatal(err)
			}
			conn, refusals := streamNamesConnection(t, server.URL(), seed, row.name)
			ctx, cancel := context.WithTimeout(testwait.Context(t), 3*time.Second)
			defer cancel()
			if row.write {
				store, err := owedwakes.Open(ctx, conn, 1, time.Hour, slog.Default())
				if err != nil {
					t.Fatalf("%s cannot open the owed bucket: %v", row.name, err)
				}
				const data = `{"probe":"an owed wake"}`
				if _, err := store.Put(ctx, key, []byte(data), 0); err != nil {
					t.Fatal(err)
				}
				value, revision, err := store.Get(ctx, key)
				if err != nil || string(value) != data || revision == 0 {
					t.Fatalf("read owed record: %q, revision %d, %v", value, revision, err)
				}
				var listed []string
				if err := store.Each(ctx, ">", func(key string, _ []byte, _ uint64) error {
					listed = append(listed, key)
					return nil
				}); err != nil || !slices.Equal(listed, []string{key}) {
					t.Fatalf("list owed records: %v, %v", listed, err)
				}
				if err := store.Delete(ctx, key, revision); err != nil {
					t.Fatal(err)
				}
				if _, revision, err := store.Get(ctx, key); err != nil || revision != 0 {
					t.Fatalf("record after deletion: revision %d, %v", revision, err)
				}
				writer, err := conn.JetStream()
				if err != nil {
					t.Fatal(err)
				}
				if ack, err := writer.Publish(private, []byte(row.name), natsgo.Context(ctx)); err != nil || ack.Stream != stream {
					t.Fatalf("publish private wake: %v, %v", ack, err)
				}
				return
			}
			if _, err := owedwakes.Open(ctx, admin, 1, time.Hour, slog.Default()); err != nil {
				t.Fatal(err)
			}
			for _, subject := range []string{
				"$JS.API.STREAM.INFO.KV_envoy_owed_wakes",
				"$JS.API.DIRECT.GET.KV_envoy_owed_wakes.$KV.envoy_owed_wakes." + key,
				"$JS.API.CONSUMER.CREATE.KV_envoy_owed_wakes.probe",
				"$KV.envoy_owed_wakes." + key,
				private,
			} {
				if err := conn.Publish(subject, []byte(row.name)); err != nil {
					t.Fatal(err)
				}
				select {
				case err := <-refusals:
					if !errors.Is(err, natsgo.ErrPermissionViolation) || !strings.Contains(err.Error(), `Publish to "`+subject+`"`) {
						t.Fatalf("%s did not get a permission refusal for %s: %v", row.name, subject, err)
					}
				case <-ctx.Done():
					t.Fatalf("%s got no permission refusal for %s", row.name, subject)
				}
			}
			if info, err := js.StreamInfo(stream); err != nil || info.State.Msgs != 0 {
				t.Fatalf("the private wake stream is not empty: %v, %v", info, err)
			}
			if info, err := js.StreamInfo("KV_envoy_owed_wakes"); err != nil || info.State.Msgs != 0 {
				t.Fatalf("the owed wake bucket is not empty: %v, %v", info, err)
			}
		})
	}
}

func TestTheEdgeGoldenItsHubUserCopiesIsTheEdgeGrant(t *testing.T) {
	t.Parallel()
	edge, err := natsgrant.Edge("m", []string{"PRIV"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("testdata/edge.golden.json")
	if err != nil {
		t.Fatalf("read the edge golden: %v", err)
	}
	var golden struct {
		Publish     []string `json:"publish"`
		Subscribe   []string `json:"subscribe"`
		PublishDeny []string `json:"publish_deny"`
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatalf("decode the edge golden: %v", err)
	}
	if !slices.Equal(golden.Publish, edge.Publish) || !slices.Equal(golden.Subscribe, edge.Subscribe) || !slices.Equal(golden.PublishDeny, edge.PublishDeny) {
		t.Errorf("testdata/edge.golden.json differs from natsgrant.Edge(\"m\", [PRIV]):\ngolden deny %q, grant deny %q\ngolden publish %q\ngrant publish %q",
			golden.PublishDeny, edge.PublishDeny, golden.Publish, edge.Publish)
	}
}
