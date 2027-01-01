package fanouttest

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func holdsHere(t *testing.T) bool {
	t.Helper()
	err := new(syncHold).run(func() error { return nil })
	if err == nil {
		return true
	}
	if !strings.Contains(err.Error(), "Linux 5.19") {
		t.Fatal(err)
	}
	t.Logf("this kernel holds no synced write, and a run that asks for it is told so: %v", err)
	return false
}

// inMemory is a directory off the machine's disk, which can stall for longer than a server is slowed by.
func inMemory(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/dev/shm", "fanouttest-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestOnlyTheSyncedWritesOfASlowedServerWait(t *testing.T) {
	server := standIn(t, `cd "$(dirname "$2")"; while [ ! -e go ]; do sleep 0.01; done; dd if=/dev/zero of=synced bs=4096 count=1 conv=fsync && echo done; exec sleep 60`)
	r, err := OpenRig(t.Context(), RigConfig{Server: server, Dir: inMemory(t), Held: []string{"n2"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Stop() })
	want := Steady{P99: time.Minute, PerSecond: 50, Clocks: time.Second, Window: 500 * time.Millisecond, Within: time.Second}
	const by = 500 * time.Millisecond
	before, err := r.TimeWrites(t.Context(), want)
	if !holdsHere(t) {
		if err == nil || !strings.Contains(err.Error(), "the member of n2") || !strings.Contains(err.Error(), "Linux 5.19") {
			t.Errorf("a server to be slowed on a kernel that holds no write: %v, want n2 named with the reason", err)
		}
		if err := r.Slow(t.Context(), 0); err == nil || !strings.Contains(err.Error(), "the member of n2") {
			t.Errorf("a server to be slowed on a kernel that holds no write, asked without a write: %v, want n2 named", err)
		}
		return
	}
	if err != nil || before[1].Median >= by.Seconds() {
		t.Fatalf("the disks before a server is slowed: %+v, %v; want none as slow as %s", before, err, by)
	}
	startAll(t, r)
	if err := r.Slow(t.Context(), by); err != nil {
		t.Fatal(err)
	}
	slowed, err := r.TimeWrites(t.Context(), want)
	if err != nil || slowed[1].Syncs == 0 || slowed[1].Median < by.Seconds() || slowed[0].Median >= by.Seconds() || slowed[2].Median >= by.Seconds() {
		t.Errorf("the disks once n2 is slowed: %+v, %v; want each synced write on n2's alone to take at least %s", slowed, err, by)
	}
	took := make([]time.Duration, members)
	for i := range members {
		dir, began := r.own[i].dir, time.Now()
		if err := os.WriteFile(filepath.Join(dir, "go"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		waiting, stop := context.WithTimeout(t.Context(), 10*time.Second)
		defer stop()
		for log := ""; !strings.Contains(log, "done"); {
			data, err := os.ReadFile(filepath.Join(dir, "nats.log"))
			if log = string(data); err != nil || waiting.Err() != nil {
				t.Fatalf("n%d did not write: %q, %v", i+1, log, err)
			}
			time.Sleep(time.Millisecond)
		}
		took[i] = time.Since(began)
	}
	if took[1] < by || took[0] >= by || took[2] >= by {
		t.Errorf("a synced write of the servers took %s; want at least %s on n2 alone", took, by)
	}
	if err := r.Slow(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	if after, err := r.TimeWrites(t.Context(), want); err != nil || after[1].Median >= by.Seconds() {
		t.Errorf("the disks once no server is slowed: %+v, %v; want n2's as fast as before", after, err)
	}
}
