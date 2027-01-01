package session

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func knownBucketGrant() []string {
	stream := "KV_" + bus.KnownSessionBucket
	return []string{
		"$JS.API.INFO",
		"$JS.API.STREAM.INFO." + stream,
		"$JS.API.STREAM.CREATE." + stream,
		"$JS.API.DIRECT.GET." + stream + ".>",
		"$JS.API.STREAM.MSG.GET." + stream,
		"$KV." + bus.KnownSessionBucket + ".>",
		"$JS.API.CONSUMER.CREATE." + stream + ".>",
		"$JS.API.CONSUMER.DELETE." + stream + ".>",
		"$JS.FC." + stream + ".>",
	}
}

// If this test fails because it is brittle, delete it.
func TestAKnownBucketOpenWhileNATSReconnectsFailsByName(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	client, err := bus.Connect([]string{uri}, append(givenUpWallOptions(t), bus.WithName(t.Name()))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	srv.Stop(t)
	testwait.Until(t, "the connection to read RECONNECTING after its server stopped", func() (nats.Status, bool) {
		status := client.Conn.Status()
		return status, status == nats.RECONNECTING
	})

	opening, err := knownJetStream(client.Conn, knownBucketOpenWait)
	if err != nil {
		t.Fatalf("build the open's JetStream context: %v", err)
	}
	if _, err := openKnownBucket(context.Background(), client.Conn, 1, opening, knownBucketServeWait); !errors.Is(err, bus.ErrReconnecting) {
		t.Fatalf("the open while NATS reconnects failed with %v, want bus.ErrReconnecting", err)
	}

	logs := &lockedWriter{}
	known, err := OpenKnownSessions(t.Context(), client.Conn, append(givenUpKnownOptions(t),
		WithKnownSessionReplicas(1),
		WithKnownSessionLogger(slog.New(slog.NewTextHandler(logs, nil))),
		withKnownSessionRetry(time.Hour, time.Hour))...)
	if err != nil {
		t.Fatalf("open the store while NATS reconnects: %v", err)
	}
	t.Cleanup(known.StopWatch)
	if warned := logs.Lines("the known-session bucket is not open"); !strings.Contains(warned, "bus: NATS is reconnecting") {
		t.Fatalf("the start's WARN reads %q, want it to name the reconnect: bus: NATS is reconnecting", warned)
	}
}

// The WARN is the only line a listener logs of a known-session bucket that is missing at its start.
func TestAStoreThatOpensOverAMissingBucketNamesTheDeploymentsRepair(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, want, never string
		options           []KnownSessionsOption
	}{
		{"set to restore", "#recovery-of-the-hub", "buckets create", []KnownSessionsOption{WithKnownSessionBucketRepair("restore")}},
		{"unset", "NATS_NKEY_SEED_FILE", "#recovery-of-the-hub", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, err := bus.Connect([]string{testnats.URL(t)}, append(givenUpWallOptions(t), bus.WithName(t.Name()))...)
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(client.Close)
			logs := &lockedWriter{}
			known, err := OpenKnownSessions(t.Context(), client.Conn, append(append(givenUpKnownOptions(t),
				WithKnownSessionLogger(slog.New(slog.NewTextHandler(logs, nil))),
				withKnownSessionRetry(time.Hour, time.Hour)), row.options...)...)
			if err != nil {
				t.Fatalf("open the store over a server without its bucket: %v", err)
			}
			t.Cleanup(known.StopWatch)
			if !known.BucketMissing() {
				t.Fatalf("control: the store does not report its bucket missing; its log:\n%s", logs.String())
			}
			if warned := logs.Lines("the known-session bucket is not open"); !strings.Contains(warned, row.want) || strings.Contains(warned, row.never) {
				t.Fatalf("the start's WARN reads %q, want it to name %q and not %q", warned, row.want, row.never)
			}
		})
	}
}

const knownLookupSubject = "$JS.API.STREAM.INFO.KV_" + bus.KnownSessionBucket

func openKnownFillingStore(t *testing.T, uri, seed string) *KnownSessions {
	t.Helper()
	client := bustest.HeldClient(t, uri, bus.WithEnvironment(testnats.SeedOnly(seed)))
	return openKnownOn(t, bustest.Fixture(client.Connection()), time.Now)
}

// If this test fails because it is brittle, delete it.
func TestAnUnrecordedPermissionRefusalWaitsTheClientsBackoff(t *testing.T) {
	t.Parallel()
	const backoff = 100 * time.Millisecond
	uri := testnats.URL(t)
	client, err := bus.Connect([]string{uri}, bus.WithName(t.Name()), bus.WithCopiedBucketNoGrantBackoff(backoff))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	refused := fmt.Errorf("%w for Publish to %q", nats.ErrPermissionViolation,
		"$JS.API.CONSUMER.CREATE.KV_"+bus.KnownSessionBucket+".watcher")

	if wait := knownGrantWait(client.Conn, refused); wait != backoff {
		t.Errorf("an unrecorded refusal on the client's connection waits %s, want the client's backoff %s", wait, backoff)
	}
	raw := testnats.Connect(t, uri)
	t.Cleanup(raw.Close)
	if wait := knownGrantWait(raw, refused); wait != bus.CopiedBucketNoGrantBackoff {
		t.Errorf("an unrecorded refusal on a connection no client owns waits %s, want the default %s", wait, bus.CopiedBucketNoGrantBackoff)
	}
}

// The listener's start waits for the open, and then for the cache gate, before it opens /v1. In a
// testing/synctest bubble the clock moves only while every goroutine waits, so each span is exact
// on a machine of any speed, and every wait shows, a bare sleep among them; a slow computation or a
// blocking system call does not, since the clock stands still meanwhile. The store runs with its
// own retry, and the gate is asked for the first time here, under a context with a deadline, as the
// start's is.
//
// What the store sent is read as soon as the gate has answered, for the waits that the bubble's
// clock does not see. nats.go's Request, NextMsg and FlushTimeout take their timers from a pool
// that the whole process shares: one of them in the open or the gate could wait on a timer of
// another test, or could leave the pool a timer of this bubble, and a test outside it that took
// that timer would crash under its own name. FlushTimeout sends a PING, and NextMsg needs a
// subscription of its own, whose SUB is sent: this row fails for both. A lookup sent by Request
// sends the same two lines as the right one:
// TestAKnownSessionStoreOpensItsDeniedBucketOnceTheGrantArrives, which wants KeyValue called once,
// fails for it by name.
// If this test fails because it is brittle, delete it.
func TestADeniedKnownBucketHoldsTheStartForOneLookupsWaitAndNoLonger(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		server := testnats.NewPipeServer(func(string) (string, bool) { return "", false })
		conn, err := nats.Connect(nats.DefaultURL, nats.InProcessServer(server), nats.NoReconnect(),
			nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}))
		if err != nil {
			t.Fatalf("connect to the server that refuses each publish: %v", err)
		}
		defer conn.Close()

		var known *KnownSessions
		var openErr, gateErr error
		began := time.Now()
		testwait.Returns(t, "the open over a bucket its user may not open to return", func() {
			known, openErr = OpenKnownSessions(t.Context(), conn,
				WithKnownSessionLogger(slog.New(slog.NewTextHandler(&lockedWriter{}, nil))))
		})
		opened := time.Now()
		defer known.StopWatch()
		start, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		testwait.Returns(t, "WaitForCacheReady over a bucket that is not open to answer", func() { gateErr = known.WaitForCacheReady(start) })
		answered := time.Now()

		synctest.Wait()
		sent := server.Sent()
		if openErr != nil || gateErr != nil {
			t.Fatalf("over a bucket its user may not open, the open answered %v and WaitForCacheReady %v, want nil from both", openErr, gateErr)
		}
		if took := opened.Sub(began); took != knownBucketOpenWait {
			t.Fatalf("the open held the start for %s, want its one lookup's wait, %s, and no longer", took, knownBucketOpenWait)
		}
		if took := answered.Sub(opened); took != 0 {
			t.Fatalf("WaitForCacheReady held the start for %s over a bucket that is not open, want it to wait for nothing", took)
		}
		if len(sent) != 2 || !strings.HasPrefix(sent[0], "SUB "+nats.InboxPrefix) || sent[1] != "PUB "+knownLookupSubject {
			t.Fatalf("the open and the cache gate sent %q, want the subscription that takes the lookup's answer, then the lookup %s, and nothing else", sent, knownLookupSubject)
		}
	})
}
