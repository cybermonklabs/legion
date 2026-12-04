package dispatchstack

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// A stack's bus is a JetStream server in the launcher's process on a 127.0.0.1 port the kernel
// chose, its store under the stack's own directory; a run that names its bus starts none.
func TestTheBusServesJetStreamOnAPortTheKernelChose(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runDir := t.TempDir()
	bus, err := startStackBus(ctx, Settings{}, runDir, 3, io.Discard)
	if err != nil {
		t.Fatalf("start the bus: %v", err)
	}
	t.Cleanup(bus.stop)
	if len(bus.urls) != 1 || !strings.HasPrefix(bus.urls[0], "nats://127.0.0.1:") || bus.urls[0] == "nats://127.0.0.1:4222" {
		t.Fatalf("the bus serves at %v, not one port the kernel chose on 127.0.0.1", bus.urls)
	}
	client, err := nats.Connect(bus.urls[0])
	if err != nil {
		t.Fatalf("connect to the bus: %v", err)
	}
	js, err := jetstream.New(client)
	if err != nil {
		client.Close()
		t.Fatal(err)
	}
	_, err = js.CreateStream(ctx, jetstream.StreamConfig{Name: "PROBE", Subjects: []string{"probe.>"}})
	client.Close()
	if err != nil {
		t.Fatalf("the bus takes no stream: %v", err)
	}
	if _, err := os.Stat(filepath.Join(runDir, "worker-3", "nats-store", "jetstream")); err != nil {
		t.Errorf("the bus keeps no store under the stack's own directory: %v", err)
	}
	bus.stop()

	given := []string{"nats://127.0.0.1:4222", "nats://127.0.0.1:4223"}
	named, err := startStackBus(ctx, Settings{NATSURLs: given}, runDir, 0, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if named.server != nil || !reflect.DeepEqual(named.urls, given) {
		t.Fatalf("a run that names its bus got %+v", named)
	}
	if _, err := os.Stat(filepath.Join(runDir, "worker-0")); err == nil {
		t.Error("a run that names its bus made a store of its own")
	}
}
