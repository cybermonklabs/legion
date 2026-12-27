//go:build linux

package testnats_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
)

func TestTheOwnerThatStillRuns(t *testing.T) {
	cluster := testnats.StartCluster(t, 3)
	dir := filepath.Dir(filepath.Dir(cluster.Servers[0].StoreDir()))
	here, _ := os.Getwd()
	println("LIVE", dir, "pid", os.Getpid(), here)
	if err := os.WriteFile("/dev/shm/control8440-live", []byte(dir), 0o600); err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat("/dev/shm/control8440-done"); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("the directory of this program, which still runs, was taken: %v", err)
	}
	js, err := testnats.Connect(t, cluster.URL()).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: "ALIVE", Subjects: []string{"alive"}, Replicas: 3}); err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish("alive", []byte("still here")); err != nil {
		t.Fatal(err)
	}
	t.Logf("%s stayed, and its cluster still stores", dir)
}
