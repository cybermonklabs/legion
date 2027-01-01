package topology_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	reconcile "github.com/cybermonklabs/legion/packages/envoy/internal/topology"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

func TestOwnAccountNamesTheAccountOfTheLogin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, config, want string }{
		{"a hub without accounts", "", "$G"},
		{"a hub with accounts", `accounts { ENVOY { jetstream: enabled, users: [ { user: envoy, password: envoy } ] } }
no_auth_user: envoy`, "ENVOY"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, uri := testnats.StartConfig(t, tc.config, []string{"-js"}, true)
			conn := testnats.Connect(t, uri)
			t.Cleanup(conn.Close)
			if got, err := reconcile.OwnAccount(testwait.Context(t), conn); err != nil || got != tc.want {
				t.Fatalf("OwnAccount returned %q (%v), want %q", got, err, tc.want)
			}
		})
	}
}

// A store that waits for the hub's accounts is not made, nor is a consumer of it: Apply and Check return
// both owed, and Apply sends no create of either. One that the hub holds is a row like any other.
func TestApplyOwesAStoreThatWaitsForTheHubsAccounts(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	row := func(name string, maxBytes int64, durables ...string) topology.Store {
		store := topology.Store{Stream: &nats.StreamConfig{
			Name: name, Subjects: []string{strings.ToLower(name) + ".>"}, MaxBytes: maxBytes, Storage: nats.FileStorage, Replicas: 1,
		}}
		for _, durable := range durables {
			store.Consumers = append(store.Consumers, topology.Consumer{Config: nats.ConsumerConfig{Durable: durable, AckPolicy: nats.AckExplicitPolicy}})
		}
		return store
	}
	absent, standing, plain := row("ABSENT", 1<<20, "first", "second"), row("STANDING", 2<<20), row("PLAIN", 1<<20)
	if _, err := reconcile.Apply(testwait.Context(t), conn, []topology.Store{row("STANDING", 1<<20)}); err != nil {
		t.Fatalf("make the store that stands: %v", err)
	}
	stores := []topology.Store{absent, standing, plain}
	options := reconcile.Options{AwaitsAccounts: func(store topology.Store) bool { return store.Name() != "PLAIN" }}
	owed := []reconcile.Change{
		{Stream: "ABSENT", Owed: reconcile.AwaitedAccounts},
		{Stream: "ABSENT", Consumer: "first", Owed: reconcile.AwaitedAccounts},
		{Stream: "ABSENT", Consumer: "second", Owed: reconcile.AwaitedAccounts},
	}
	var sent []string
	recorded := requestFunc(func(ctx context.Context, subject string, body []byte) (*nats.Msg, error) {
		sent = append(sent, subject)
		return conn.RequestWithContext(ctx, subject, body)
	})
	changes, err := reconcile.Apply(testwait.Context(t), recorded, stores, options)
	want := slices.Concat(owed, []reconcile.Change{{Stream: "STANDING", Field: "max_bytes", From: "1048576", To: "2097152"}, {Stream: "PLAIN"}})
	if err != nil || !slices.Equal(changes, want) {
		t.Fatalf("Apply returned %v (%v), want %v", changes, err, want)
	}
	if slices.ContainsFunc(sent, func(subject string) bool {
		return strings.Contains(subject, ".ABSENT") && subject != "$JS.API.STREAM.INFO.ABSENT"
	}) {
		t.Fatalf("Apply sent %v, want no request about the store that waits but its read", sent)
	}
	differences, err := reconcile.Check(testwait.Context(t), conn, stores, options)
	if err != nil || !slices.EqualFunc(differences, owed, func(d reconcile.Difference, c reconcile.Change) bool {
		return d == reconcile.Difference{Stream: c.Stream, Consumer: c.Consumer, Owed: c.Owed}
	}) {
		t.Fatalf("Check returned %v (%v), want the store and its consumers owed alone", differences, err)
	}
}
