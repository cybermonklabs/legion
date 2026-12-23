package sessionanswers

import (
	"sync"
	"testing"
	"time"
)

func TestEveryAnswersReadThatEndedRunsNoLonger(t *testing.T) {
	t.Parallel()
	latency := NewLatency(time.Now)
	const readers, reads = 16, 200
	var wg sync.WaitGroup
	for range readers {
		wg.Go(func() {
			for range reads {
				latency.Begin().End()
			}
		})
	}
	stop := make(chan struct{})
	asked := make(chan struct{})
	go func() {
		defer close(asked)
		for {
			select {
			case <-stop:
				return
			default:
				latency.Slow(time.Now())
			}
		}
	}()
	wg.Wait()
	close(stop)
	<-asked
	ended := time.Now()
	if len(latency.running) != 0 {
		t.Fatalf("%d reads that each ended left %d running", readers*reads, len(latency.running))
	}
	if latency.Slow(ended.Add(SlowRead + time.Millisecond)) {
		t.Fatalf("%d reads that each ended at once left one slow past %v", readers*reads, SlowRead)
	}
}
