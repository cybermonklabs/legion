package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestMain removes the NATS server the package's tests share (testnats.Main).
func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

// refillrig's commands that create or recreate a bucket a listener copies act only on a server a
// fixture provisioned (bustest.Provision's ENVOY_TEST_FIXTURE marker): on any other they refuse
// and change nothing. The control is the same commands on the same server once a fixture has
// provisioned it, which act. Commands that act on any server fail this test.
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

	if err := bustest.Provision(conn, 1); err != nil {
		t.Fatalf("provision the server: %v", err)
	}
	if err := runRecreate([]string{"-nats", uri, "-bucket", "interests", "-sets", "a=1"}); err != nil {
		t.Fatalf("control: recreate on the fixture's server: %v", err)
	}
	if after, err := js.StreamInfo("KV_" + bus.InterestBucket); err != nil || after.Created.Equal(before.Created) {
		t.Fatalf("control: the recreate left the interest bucket as it was: %v", err)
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

func TestAwaitSignalsReadyOnlyAfterOpeningLog(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "listener.log")
	ready := filepath.Join(dir, "ready")
	if err := runAwait([]string{"-log", log, "-ready-file", ready, "-match", "found"}); err == nil {
		t.Fatal("await accepted a missing log")
	}
	if _, err := os.Stat(ready); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing-log await created a ready file: %v", err)
	}
	if err := os.WriteFile(log, nil, 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- runAwait([]string{"-log", log, "-ready-file", ready, "-match", "found", "-timeout", "5s"})
	}()
	testwait.Eventually(t, "the awaiter's ready file", func() bool {
		select {
		case err := <-done:
			t.Fatalf("awaiter ended before ready: %v", err)
		default:
		}
		_, err := os.Stat(ready)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		return err == nil
	})
	f, err := os.OpenFile(log, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(time.Now().Format("2006/01/02 15:04:05") + " found\n"); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("awaiter missed line after ready: %v", err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("awaiter did not finish")
	}
}

func TestEarliestNextTickBoundsDelayedMonitor(t *testing.T) {
	s := int64(time.Second)
	for _, tc := range []struct {
		name               string
		ready, monitor, at int64
		want               int64
		ok                 bool
	}{
		{"before first possible tick", s, 4 * s, 20 * s, 31 * s, true},
		{"inside tick uncertainty", s, 4 * s, 32 * s, 31 * s, false},
		{"after delayed first tick", s, 4 * s, 35 * s, 61 * s, true},
		{"inside next tick uncertainty", s, 4 * s, 63 * s, 61 * s, false},
		{"before monitor started", s, 4 * s, 3 * s, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := earliestNextTick(tc.ready, tc.monitor, tc.at, 30*s)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("earliestNextTick = (%d, %v), want (%d, %v)", got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestSelfHealthInterference(t *testing.T) {
	for _, tc := range []struct {
		message string
		want    bool
	}{
		{"self-health monitor started", false},
		{"self-health recovered", false},
		{"self-health probe failed", true},
		{"self-health rebuild started", true},
	} {
		t.Run(tc.message, func(t *testing.T) {
			_, got := selfHealthInterference([]logLine{{at: 1, msg: tc.message}})
			if got != tc.want {
				t.Fatalf("selfHealthInterference(%q) = %v, want %v", tc.message, got, tc.want)
			}
		})
	}
}
