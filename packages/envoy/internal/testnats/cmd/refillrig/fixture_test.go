package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// TestMain removes the NATS server the package's tests share (testnats.Main).
func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

// refillrig's commands that create, recreate, restore or delete a bucket a listener copies act only
// on a server a fixture provisioned (bustest.Provision's ENVOY_TEST_FIXTURE marker): on any other
// they refuse and change nothing. The control is the same commands on the same server once a
// fixture has provisioned it, which act. Commands that act on any server fail this test.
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

	if err := runSeed([]string{"-nats", uri, "-buckets", "sessions", "-sets", "a=1", "-create"}); err == nil || !strings.Contains(err.Error(), bustest.MarkerStream) {
		t.Fatalf("seed -create on a server no fixture provisioned = %v, want refused naming %s", err, bustest.MarkerStream)
	}
	if _, err := js.KeyValue(bus.SessionBucket); !errors.Is(err, natsgo.ErrBucketNotFound) {
		t.Fatalf("the refused seed -create made the session bucket: %v", err)
	}
	if err := runRecreate([]string{"-nats", uri, "-bucket", "interests", "-sets", "a=1"}); err == nil || !strings.Contains(err.Error(), bustest.MarkerStream) {
		t.Fatalf("recreate on a server no fixture provisioned = %v, want refused naming %s", err, bustest.MarkerStream)
	}
	if after, err := js.StreamInfo("KV_" + bus.InterestBucket); err != nil || !after.Created.Equal(before.Created) {
		t.Fatalf("the refused recreate changed the interest bucket: %v, created %v, was %v", err, after.Created, before.Created)
	}
	if err := runDeleteStream([]string{"-nats", uri, "-stream", "KV_" + bus.InterestBucket}); err == nil || !strings.Contains(err.Error(), bustest.MarkerStream) {
		t.Fatalf("delete-stream on a server no fixture provisioned = %v, want refused naming %s", err, bustest.MarkerStream)
	}
	if after, err := js.StreamInfo("KV_" + bus.InterestBucket); err != nil || !after.Created.Equal(before.Created) {
		t.Fatalf("the refused delete-stream changed the interest bucket: %v, %+v", err, after)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: "REFILL_RESTORE", Subjects: []string{"refill.restore"}, Storage: natsgo.FileStorage}); err != nil {
		t.Fatalf("create the stream the snapshot holds: %v", err)
	}
	if _, err := js.Publish("refill.restore", []byte("kept")); err != nil {
		t.Fatalf("write the record the snapshot holds: %v", err)
	}
	archive := filepath.Join(t.TempDir(), "restore")
	if err := runStreamSnapshot([]string{"-nats", uri, "-stream", "REFILL_RESTORE", "-out", archive}); err != nil {
		t.Fatalf("snapshot the stream: %v", err)
	}
	t.Run("restore on a server no fixture provisioned", func(t *testing.T) {
		target := testnats.URL(t)
		if err := runRestore([]string{"-nats", target, "-stream", "REFILL_RESTORE", "-from", archive}); err == nil || !strings.Contains(err.Error(), bustest.MarkerStream) {
			t.Fatalf("restore = %v, want refused naming %s", err, bustest.MarkerStream)
		}
		targetConn := testnats.Connect(t, target)
		defer targetConn.Close()
		targetJS, err := targetConn.JetStream()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := targetJS.StreamInfo("REFILL_RESTORE"); !errors.Is(err, natsgo.ErrStreamNotFound) {
			t.Fatalf("the refused restore created its stream: %v", err)
		}
	})
	t.Run("control: restore on a fixture's server", func(t *testing.T) {
		target := testnats.URL(t)
		bustest.ProvisionURL(t, target, 1)
		if err := runRestore([]string{"-nats", target, "-stream", "REFILL_RESTORE", "-from", archive}); err != nil {
			t.Fatalf("restore: %v", err)
		}
		targetConn := testnats.Connect(t, target)
		defer targetConn.Close()
		targetJS, err := targetConn.JetStream()
		if err != nil {
			t.Fatal(err)
		}
		message, err := targetJS.GetMsg("REFILL_RESTORE", 1)
		if err != nil || string(message.Data) != "kept" {
			t.Fatalf("restored record = %+v, error %v; want kept", message, err)
		}
	})

	if err := bustest.Provision(conn, 1); err != nil {
		t.Fatalf("provision the server: %v", err)
	}
	if err := runRecreate([]string{"-nats", uri, "-bucket", "interests", "-sets", "a=1"}); err != nil {
		t.Fatalf("control: recreate on the fixture's server: %v", err)
	}
	if after, err := js.StreamInfo("KV_" + bus.InterestBucket); err != nil || after.Created.Equal(before.Created) {
		t.Fatalf("control: the recreate left the interest bucket as it was: %v", err)
	}
	if err := runDeleteStream([]string{"-nats", uri, "-stream", "KV_" + bus.InterestBucket}); err != nil {
		t.Fatalf("control: delete-stream on the fixture's server: %v", err)
	}
	if _, err := js.StreamInfo("KV_" + bus.InterestBucket); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("control: the delete-stream left the interest bucket: %v", err)
	}
}
