package fanouttest

import (
	"context"
	"fmt"
	"sync"
	"testing"
)

// StoredTimeFaults holds each replica's fault of its ENVOY_NOTIFICATIONS stored-time reads: the
// partition lag gauge's reads, the ends frontier's at-once read (scan.Partition.ReadOwedNow) and
// its kept-move read (scan.Partition.StoredTimeAt), which all go through one seam
// (scan.MarksHooks.BeforeStoredTime). The zero value fails nothing.
type StoredTimeFaults struct {
	mu      sync.Mutex
	failing map[string]bool
}

// Hook is replica's seam on its stored-time reads, for its configuration at every start and
// takeover (scan.MarksHooks.BeforeStoredTime): it fails each read while FailStoredTimeReads holds
// replica's reads, and lets it through otherwise.
func (f *StoredTimeFaults) Hook(replica string) func(ctx context.Context, partition uint32, seq uint64) error {
	return func(_ context.Context, partition uint32, seq uint64) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.failing[replica] {
			return fmt.Errorf("fanouttest: %s's stored-time read of partition %d at %d fails", replica, partition, seq)
		}
		return nil
	}
}

// FailStoredTimeReads fails every stored-time read of replica through faults until answer, which
// the test calls, or its end does.
func FailStoredTimeReads(t testing.TB, faults *StoredTimeFaults, replica string) (answer func()) {
	t.Helper()
	faults.set(replica, true)
	var once sync.Once
	answer = func() { once.Do(func() { faults.set(replica, false) }) }
	t.Cleanup(answer)
	return answer
}

func (f *StoredTimeFaults) set(replica string, failing bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failing == nil {
		f.failing = map[string]bool{}
	}
	f.failing[replica] = failing
}
