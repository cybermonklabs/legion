package kvwatch_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

func TestAStopARunningClientsCloseCutOffIsLeftToTheServer(t *testing.T) {
	const bucket = "kvwatch-close-stop"
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	kv, err := bus.EnsureKeyValue(testwait.Context(t), client.Connection(), client.JS(), &natsgo.KeyValueConfig{Bucket: bucket, Storage: natsgo.MemoryStorage})
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	logger, records := jsonLogger(t)
	w := kvwatch.New("test cache", kv, newSeen(), kvwatch.WithLogger(logger))
	w.Start()
	eventually(t, "the first scan", w.Ready)
	held := hold.Hold("$JS.API.CONSUMER.DELETE.KV_" + bucket + ".")
	ended := make(chan struct{})
	go func() {
		w.End(testwait.Context(t))
		close(ended)
	}()
	testwait.Receive(t, "the hold to withhold the consumer delete's reply", held.Withheld())
	client.Connection().Close()
	testwait.Receive(t, "End to return once the close cut its stop off", ended)
	hold.Release()
	got := warnings(records())
	want := "WARN test cache watcher's consumer was left to the server: the connection was lost before its delete: "
	if len(got) != 1 || !strings.HasPrefix(got[0], want) || !strings.Contains(got[0], bus.ErrRequestLostWithConnection.Error()) {
		t.Fatalf("End logged %q, want one line %q naming %q", got, want+"…", bus.ErrRequestLostWithConnection)
	}
	if lines := endedLines(records(), "test cache"); lines != 1 {
		t.Fatalf("End logged %d lines saying the watcher ended, want 1: its stop returned", lines)
	}
}
