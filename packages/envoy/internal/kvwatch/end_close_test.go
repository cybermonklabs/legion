package kvwatch_test

import (
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// F-reader-kvwatch: a watcher's stop at End whose consumer delete the close of a running client's
// connection cut off is a lost connection, logged at WARN as a consumer left to the server, and
// never an ERROR: the server deletes a consumer whose interest is gone on its own. The watcher's
// stop takes the connection's watch (bus.KeyWatcher.Stop), so the close answers
// bus.ErrRequestLostWithConnection rather than nats.go's nats.ErrConnectionClosed; without the loss
// in lostConnection, End logs the stop as a failed end, at ERROR. The hold withholds the delete's
// reply, so the close comes while the stop waits for it.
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
