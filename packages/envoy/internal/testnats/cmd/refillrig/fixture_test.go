package main

import (
	"errors"
	"os"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(testwait.Run(m)) }

func TestRefillrigCreatesOrRecreatesOnlyOnAFixturesServer(t *testing.T) {
	uri := testnats.URL(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	config, _ := bus.CopiedBucketConfig(bus.InterestBucket, 1)
	if _, err := js.CreateKeyValue(&config); err != nil {
		t.Fatalf("create the interest bucket as an operator would: %v", err)
	}
	before, err := js.StreamInfo("KV_" + bus.InterestBucket)
	if err != nil {
		t.Fatalf("read the interest bucket: %v", err)
	}

	seed := []string{"-nats", uri, "-buckets", "sessions", "-sets", "a=1", "-create"}
	if err := runSeed(seed); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("seed -create on an unmarked server = %v, want missing marker stream", err)
	}
	if _, err := js.KeyValue(bus.SessionBucket); !errors.Is(err, natsgo.ErrBucketNotFound) {
		t.Fatalf("the refused seed -create made the session bucket: %v", err)
	}
	recreate := []string{"-nats", uri, "-bucket", "interests", "-sets", "a=1"}
	if err := runRecreate(recreate); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("recreate on an unmarked server = %v, want missing marker stream", err)
	}
	after, err := js.StreamInfo("KV_" + bus.InterestBucket)
	if err != nil {
		t.Fatalf("read the interest bucket after the refused recreate: %v", err)
	}
	if !after.Created.Equal(before.Created) || after.State.LastSeq != before.State.LastSeq {
		t.Fatalf("the refused recreate changed the interest bucket: created %v, last sequence %d; want %v, %d",
			after.Created, after.State.LastSeq, before.Created, before.State.LastSeq)
	}

	if err := bustest.Provision(conn, 1); err != nil {
		t.Fatalf("provision the server: %v", err)
	}
	if err := js.DeleteKeyValue(bus.SessionBucket); err != nil {
		t.Fatalf("clear the fixture's session bucket so seed must create it: %v", err)
	}
	if err := runSeed(seed); err != nil {
		t.Fatalf("seed -create on the marked server: %v", err)
	}
	if err := runRecreate(recreate); err != nil {
		t.Fatalf("recreate on the marked server: %v", err)
	}
	after, err = js.StreamInfo("KV_" + bus.InterestBucket)
	if err != nil {
		t.Fatalf("read the recreated interest bucket: %v", err)
	}
	if after.Created.Equal(before.Created) {
		t.Fatal("recreate kept the original interest bucket")
	}
	for _, bucket := range []string{bus.SessionBucket, bus.InterestBucket} {
		kv, err := js.KeyValue(bucket)
		if err != nil {
			t.Fatalf("open %s: %v", bucket, err)
		}
		if _, err := kv.Get("ses_refill_a_0"); err != nil {
			t.Errorf("read the seeded record in %s: %v", bucket, err)
		}
	}
}

func TestRefillrigSetsMaxAgeOfBothSelectedBuckets(t *testing.T) {
	uri := testnats.URL(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	if err := bustest.Provision(conn, 1); err != nil {
		t.Fatal(err)
	}
	const ttl = 82 * time.Second
	if err := runSeed([]string{"-nats", uri, "-buckets", "sessions,interests", "-create", "-ttl", ttl.String()}); err != nil {
		t.Fatal(err)
	}
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	for _, bucket := range []string{bus.SessionBucket, bus.InterestBucket} {
		info, err := js.StreamInfo("KV_" + bucket)
		if err != nil {
			t.Fatal(err)
		}
		if info.Config.MaxAge != ttl {
			t.Errorf("%s MaxAge = %s, want %s", bucket, info.Config.MaxAge, ttl)
		}
	}
}
