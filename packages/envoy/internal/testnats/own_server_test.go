package testnats_test

import (
	"errors"
	"os"
	"slices"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(testwait.Run(m)) }

func TestATestReachesOnlyItsOwnServer(t *testing.T) {
	outer := testnats.URL(t)
	if again := testnats.URL(t); again != outer {
		t.Fatalf("a second call by one test answered %s, want its server's %s", again, outer)
	}
	js := makeStream(t, outer, "OUTER")

	var ended string
	t.Run("a subtest", func(t *testing.T) {
		ended = testnats.URL(t)
		if ended == outer {
			t.Fatalf("a subtest that asks for a server got its parent's, %s", outer)
		}
		js := makeStream(t, ended, "INNER")
		if err := js.PurgeStream("OUTER"); !errors.Is(err, natsgo.ErrStreamNotFound) {
			t.Fatalf("a purge of the parent's stream answered %v, want no such stream", err)
		}
	})

	var held []string
	for name := range js.StreamNames() {
		held = append(held, name)
	}
	if !slices.Equal(held, []string{"OUTER"}) {
		t.Fatalf("the parent's server holds the streams %v, want its own OUTER alone", held)
	}
	if conn, err := natsgo.Connect(ended, natsgo.NoReconnect()); err == nil {
		conn.Close()
		t.Fatal("the address of a test that ended still answers another test")
	}
}

func TestCallsOfOneTestAtOnceGetOneServer(t *testing.T) {
	addresses := make([]string, 8)
	var calls sync.WaitGroup
	for i := range addresses {
		calls.Go(func() { addresses[i] = testnats.URL(t) })
	}
	calls.Wait()
	first := addresses[0]
	if first == "" || slices.ContainsFunc(addresses, func(address string) bool { return address != first }) {
		t.Fatalf("calls of one test at once got the servers %q, want one address for all", addresses)
	}
}

func makeStream(t *testing.T, url, name string) natsgo.JetStreamContext {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: name}); err != nil {
		t.Fatalf("make %s: %v", name, err)
	}
	return js
}
