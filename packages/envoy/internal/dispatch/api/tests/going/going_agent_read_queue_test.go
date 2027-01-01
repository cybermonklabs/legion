//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// queued waits until q holds n reads waiting.
func queued(t *testing.T, q *core.AgentReadQueueForTest, n int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		core.AgentReadQueueMuForTest(q).Lock()
		waiting := len(core.AgentReadQueueWaitingForTest(q))
		core.AgentReadQueueMuForTest(q).Unlock()
		if waiting == n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d reads wait, want %d", waiting, n)
		}
		time.Sleep(time.Millisecond)
	}
}

// specReadPlaces is R16's bound on the agent's reads the server serves at once. The tests name it
// themselves, so that a change of agentReadPlaces fails them.
const specReadPlaces = 2

// TestTheAgentsReadsTakeAtMostTwoPlacesInTurn: the server serves at most two of the agent's
// reads at once, for every run together; the others wait, and each place given back goes
// to the read that has waited longest. A read whose context ends while it waits leaves the line
// and holds no place.
func TestTheAgentsReadsTakeAtMostTwoPlacesInTurn(t *testing.T) {
	t.Parallel()
	var q core.AgentReadQueueForTest
	var held []func()
	for range specReadPlaces {
		release, ok := core.AgentReadQueueTakeForTest(&q, t.Context())
		if !ok {
			t.Fatal("a read was refused a free place")
		}
		held = append(held, release)
	}
	entered := make(chan int, 8)
	for read := range 3 {
		go func() {
			release, ok := core.AgentReadQueueTakeForTest(&q, t.Context())
			if ok {
				entered <- read
				release()
			}
		}()
		queued(t, &q, read+1)
	}
	gone, leave := context.WithCancel(t.Context())
	left := make(chan bool, 1)
	go func() {
		_, ok := core.AgentReadQueueTakeForTest(&q, gone)
		left <- ok
	}()
	queued(t, &q, 4)
	leave()
	if <-left {
		t.Fatal("a read whose context ended took a place")
	}
	queued(t, &q, 3)
	select {
	case read := <-entered:
		t.Fatalf("read %d entered while %d places were held", read, specReadPlaces)
	case <-time.After(50 * time.Millisecond):
	}
	held[0]()
	for want := range 3 {
		select {
		case read := <-entered:
			if read != want {
				t.Fatalf("read %d entered at turn %d, want the reads in the order they came", read, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("no read entered at turn %d", want)
		}
	}
	held[1]()
	deadline := time.Now().Add(10 * time.Second)
	for {
		core.AgentReadQueueMuForTest(&q).Lock()
		serving, waiting := core.AgentReadQueueServingForTest(&q), len(core.AgentReadQueueWaitingForTest(&q))
		core.AgentReadQueueMuForTest(&q).Unlock()
		if serving == 0 && waiting == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("after every read: %d served and %d waiting, want none", serving, waiting)
		}
		time.Sleep(time.Millisecond)
	}
}

// TestTheServerServesAtMostTwoOfTheAgentsReadsAtOnce: five reads of one run at once through the
// agent's socket reach the read routes two at a time, and each is answered once a place is free.
func TestTheServerServesAtMostTwoOfTheAgentsReadsAtOnce(t *testing.T) {
	t.Parallel()
	mux, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	var inside, most atomic.Int32
	release := make(chan struct{})
	(*api.ServerAgentReadsForTest(served)) = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		raise(&most, inside.Add(1))
		<-release
		inside.Add(-1)
		_, _ = w.Write([]byte(`[]`))
	})
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(served, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	ctx, done := context.WithTimeout(t.Context(), 15*time.Second)
	defer done()
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	run := apitest.StartCommandBarRun(t, mux, "alice")
	claimed, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "reader"})
	if err != nil || claimed.Run == nil || claimed.Run.ID != run {
		t.Fatalf("claim = %+v, %v", claimed.Run, err)
	}
	const reads = 5
	answers := make(chan error, reads)
	var reading sync.WaitGroup
	for range reads {
		reading.Go(func() {
			answer, err := client.Call(ctx, agentwire.CallRequest{Run: run, LeaseToken: claimed.Run.LeaseToken, Kind: agentwire.KindRoute,
				Tool: agentwire.ToolDispatch, Arguments: json.RawMessage(`{"method":"GET","path":"/api/v2/projects/DEMO/issues"}`)})
			if err == nil && answer.Status != http.StatusOK {
				err = fmt.Errorf("status %d", answer.Status)
			}
			answers <- err
		})
	}
	queued(t, &(*api.ServerAgentReadingForTest(served)), reads-specReadPlaces)
	if now := inside.Load(); now != specReadPlaces {
		t.Errorf("%d reads are in the read routes while %d wait, want %d", now, reads-specReadPlaces, specReadPlaces)
	}
	close(release)
	reading.Wait()
	close(answers)
	for err := range answers {
		if err != nil {
			t.Errorf("a read: %v", err)
		}
	}
	if got := most.Load(); got != specReadPlaces {
		t.Errorf("at most %d reads were in the read routes at once, want %d", got, specReadPlaces)
	}
}

// raise sets most to now where now is more.
func raise(most *atomic.Int32, now int32) {
	for {
		seen := most.Load()
		if now <= seen || most.CompareAndSwap(seen, now) {
			return
		}
	}
}

// TestAnAnsweredAgentReadsWriterHoldsNoneOfItsAnswer: an idle database connection keeps the
// context of the last statement it ran, and through the access log's recorder in that context the
// writer of the agent's read that ran it. Once the read is answered, that writer holds none of the
// answer, so each connection of the pool cannot keep up to CallBodyLimit bytes of an answer sent.
func TestAnAnsweredAgentReadsWriterHoldsNoneOfItsAnswer(t *testing.T) {
	t.Parallel()
	mux, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	answer := `["` + strings.Repeat("a", 64<<10) + `"]`
	freed, writers := make(chan struct{}), make(chan http.ResponseWriter, 1)
	var first sync.Once
	(*api.ServerAgentReadsForTest(served)) = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(answer))
		first.Do(func() {
			written := going.GoingAgentResponseBodyForTest(w.(*going.GoingAgentResponseForTest)).Bytes()
			runtime.AddCleanup(&written[0], func(freed chan struct{}) { close(freed) }, freed)
			writers <- w
		})
	})
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(served, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	ctx, done := context.WithTimeout(t.Context(), 15*time.Second)
	defer done()
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	run := apitest.StartCommandBarRun(t, mux, "alice")
	claimed, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "reader"})
	if err != nil || claimed.Run == nil || claimed.Run.ID != run {
		t.Fatalf("claim = %+v, %v", claimed.Run, err)
	}
	read, err := client.Call(ctx, agentwire.CallRequest{Run: run, LeaseToken: claimed.Run.LeaseToken, Kind: agentwire.KindRoute,
		Tool: agentwire.ToolDispatch, Arguments: json.RawMessage(`{"method":"GET","path":"/api/v2/projects/DEMO/issues"}`)})
	if err != nil || read.Status != http.StatusOK || string(read.Body) != answer {
		t.Fatalf("the read = %d with %d bytes, %v; want 200 with the %d bytes of the answer", read.Status, len(read.Body), err, len(answer))
	}
	kept := <-writers
	deadline := time.Now().Add(10 * time.Second)
	for {
		runtime.GC()
		select {
		case <-freed:
			runtime.KeepAlive(kept)
			return
		case <-time.After(50 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			runtime.KeepAlive(kept)
			t.Fatal("the read's writer still holds its answer 10 s after the read was answered")
		}
	}
}
