package testnats

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAStopWaitsForAConsumerSaveThatHadBegun(t *testing.T) {
	for _, row := range []struct {
		name string
		stop func(*testing.T, *Server)
	}{
		{"a stop", func(t *testing.T, server *Server) { server.Stop(t) }},
		{"a lame duck", func(t *testing.T, server *Server) {
			if err := server.LameDuck(); err != nil {
				t.Error(err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			server, url := Start(t)
			release := holdConsumerSaves(t, server, Connect(t, url), 1)
			returned := make(chan struct{})
			go func() {
				defer close(returned)
				row.stop(t, server)
			}()
			requireWaiting(t, "awaitConsumerSaves", returned, "the server's stop returned while the server still saved a consumer's state")
			release()
			testwait.Receive(t, "the stop to return after the save", returned)
		})
	}
}

func TestTheWaitForStreamDeletesSeesOneThatRuns(t *testing.T) {
	const diskSlots = 4 // the fewest nats-server takes
	server, url := StartConfig(t, fmt.Sprintf("jetstream { max_concurrent_io: %d }\n", diskSlots), []string{"-js"}, true)
	conn := Connect(t, url)
	js := makeFileStream(t, conn, "GONE")
	release := holdConsumerSaves(t, server, conn, diskSlots)
	if err := js.DeleteStream("GONE"); err != nil {
		t.Fatal(err)
	}
	removed := filepath.Join(server.StoreDir(), "jetstream", "$G", "streams", ".GONE.*")
	if left, err := filepath.Glob(removed); err != nil || len(left) != 1 {
		t.Fatalf("the deleted stream left the directories %v (%v) while every disk slot is held, want its one", left, err)
	}
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		AwaitStreamDeleteCleanups(t)
	}()
	requireWaiting(t, "awaitStreamDeleteCleanups", returned, "the wait for stream deletes returned while the server still removed a deleted stream")
	release()
	testwait.Receive(t, "the wait to return after the removal", returned)
	if left, err := filepath.Glob(removed); err != nil || len(left) != 0 {
		t.Fatalf("after the wait the deleted stream's directories are %v (%v), want none", left, err)
	}
}

// requireWaiting returns once wait has looked, found work that still runs, and sleeps until its next look.
func requireWaiting(t *testing.T, wait string, returned <-chan struct{}, early string) {
	t.Helper()
	testwait.Until(t, wait+" to be waiting", func() (string, bool) {
		select {
		case <-returned:
			t.Fatal(early)
		default:
		}
		return "", slices.ContainsFunc(goroutinetest.Traces(), func(trace string) bool {
			header, _, _ := strings.Cut(trace, "\n")
			return strings.Contains(header, "[sleep") && strings.Contains(trace, "internal/testnats."+wait+"(")
		})
	})
}

func makeFileStream(t *testing.T, conn *natsgo.Conn, name string) natsgo.JetStreamContext {
	t.Helper()
	js, err := conn.JetStream(MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: name, Subjects: []string{name}, Storage: natsgo.FileStorage}); err != nil {
		t.Fatal(err)
	}
	return js
}

// holdConsumerSaves makes a stream with count durable consumers and returns once nats-server's save of
// each one's last acknowledgement has begun and is held: its temporary file is a pipe that nobody reads.
// release lets the saves go on and returns once each has ended.
func holdConsumerSaves(t *testing.T, server *Server, conn *natsgo.Conn, count int) (release func()) {
	t.Helper()
	const stream = "HELD"
	js := makeFileStream(t, conn, stream)
	if _, err := js.Publish(stream, []byte("x")); err != nil {
		t.Fatal(err)
	}
	pipes := make([]string, count)
	messages := make([]*natsgo.Msg, count)
	for i := range count {
		name := fmt.Sprintf("held-%d", i)
		if _, err := js.AddConsumer(stream, &natsgo.ConsumerConfig{Durable: name, AckPolicy: natsgo.AckExplicitPolicy}); err != nil {
			t.Fatal(err)
		}
		pull, err := js.PullSubscribe("", name, natsgo.Bind(stream, name))
		if err != nil {
			t.Fatal(err)
		}
		fetched, err := pull.Fetch(1, natsgo.Context(Context(t)))
		if err != nil {
			t.Fatal(err)
		}
		AwaitConsumerStored(t, conn, stream, name)
		messages[i] = fetched[0]
		pipes[i] = filepath.Join(server.StoreDir(), "jetstream", "$G", "streams", stream, "obs", name, "o.dat.tmp")
	}
	for _, pipe := range pipes {
		if err := syscall.Mkfifo(pipe, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	release = sync.OnceFunc(func() {
		var readers []*os.File
		for _, pipe := range pipes {
			reader, err := os.OpenFile(pipe, os.O_RDWR, 0)
			if err != nil {
				t.Error(err)
				continue
			}
			readers = append(readers, reader)
		}
		awaitSaving(t, 0, "(*fileStore).writeFileWithOptionalSync(")
		for _, reader := range readers {
			_ = reader.Close()
		}
	})
	t.Cleanup(release)
	for _, message := range messages {
		if err := message.AckSync(); err != nil {
			t.Fatal(err)
		}
	}
	awaitSaving(t, count, "os.OpenFile(")
	return release
}

// awaitSaving waits until count consumers of this program's servers have a save of their state in the function in.
func awaitSaving(t *testing.T, count int, in string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d consumers' states to be in the middle of a save", count), func() (int, bool) {
		saving := 0
		for _, trace := range goroutinetest.Traces() {
			if strings.Contains(trace, "(*consumerFileStore).flushLoop(") && strings.Contains(trace, in) {
				saving++
			}
		}
		return saving, saving == count
	})
}
