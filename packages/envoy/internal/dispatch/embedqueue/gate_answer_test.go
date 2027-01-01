package embedqueue

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestTheQueueAsksOnceASecondWhetherItMayRun(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	activateTestQueue(t, database)
	const batches = 20
	for i := range batches {
		queueTestWindow(t, database, fmt.Sprintf("asked#%d", i), fmt.Sprintf("text %d", i))
	}
	statements := &storetest.StatementRecorder{}
	first := make(chan struct{}, batches)
	embedder := &oneTextEmbedder{call: func(string) ([][]float32, error) {
		first <- struct{}{}
		return fakeVectors(1), nil
	}}
	runQueue(t, Deps{Store: storetest.TracedStore(t, database, statements), Embedder: embedder})
	testwait.Receive(t, "the first text to be embedded", first)
	started, before := time.Now(), len(statements.Statements())
	testwait.Eventually(t, "every text to be stored", func() bool { return pendingCount(t, database) == 0 })
	seconds := int(time.Since(started) / time.Second)
	asked := 0
	for _, sql := range statements.Statements()[before:] {
		if strings.Contains(sql, "select identity from embedder_active") {
			asked++
		}
	}
	t.Logf("%d batches in %d s: asked %d times, %d statements", batches, seconds, asked, len(statements.Statements())-before)
	if asked > 2*(seconds+1) {
		t.Errorf("%d batches in %d s asked %d times whether the queue may run", batches, seconds, asked)
	}
}
