package kvwatch_test

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAWatcherARewatchInstalledOutlivesTheRunThatInstalledIt(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	logger, records := jsonLogger(t)
	into := newSeen()
	w := kvwatch.New("test cache", kv, into, answeredRewatch(t), kvwatch.WithLogger(logger))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the first read's completion", w.Following)

	conn, _ := bucket(t, uri)
	run, end := context.WithCancel(context.Background())
	t.Cleanup(end)
	if err := w.Rewatch(run, conn); err != nil {
		t.Fatalf("the replacing Rewatch: %v", err)
	}
	eventually(t, "the replacement's read to complete", w.Following)
	ending := make(chan uint64, 1)
	go func() {
		ending <- goroutinetest.ID()
		end()
	}()
	id := testwait.Receive(t, "the goroutine ending the run", ending)
	returned(t, "the run's cancellation to return", id)
	testwait.Until(t, "any cancellation callbacks to return", func() ([]string, bool) {
		children := startedIn(id, "")
		return children, len(children) == 0
	})
	if err := w.Err(); err != nil {
		t.Fatalf("the watcher ended with the run that installed it: %v", err)
	}
	if !w.Following() {
		t.Fatal("the copy stopped following its bucket with the run that installed its watcher")
	}
	if _, err := w.KV().Put("after-the-run", []byte("1")); err != nil {
		t.Fatalf("put: %v", err)
	}
	eventually(t, "the watcher to deliver a write made after its run ended", func() bool { return into.has("after-the-run") })
	if err := w.Err(); err != nil {
		t.Fatalf("the watcher ended after its run: %v", err)
	}
	if logged := atError(records()); len(logged) != 0 {
		t.Fatalf("the watcher logged %v after its run ended, want no ERROR", logged)
	}
	if ended := matching(records(), "WARN", stoppedWarn); len(ended) != 0 {
		t.Fatalf("the watcher logged its end after the run that installed it ended: %v", ended)
	}
}
