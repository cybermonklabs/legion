//go:build editorengine

package editorengine

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/editorengine/bundle"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

const greedyCode = `
;{
  const { call } = dispatchEngine;
  let calls = 0;
  let list = [];
  const acts = {
    "a list that grows": () => { const held = []; for (;;) held.push(Array(1000).fill(held.length)); },
    "a list of 800 MB": () => { list = []; while (list.length < 200000) list.push(Array(1000).fill(list.length)); return "800 MB"; },
    "how long the list is": () => list.length + "",
    "a list that grows in a function called 20,000 times before": () => {
      const grow = new Function("most", "const held = []; for (let at = 0; at < most; at++) held.push(Array(1000).fill(at)); return held.length;");
      for (let at = 0; at < 20000; at++) grow(1);
      return grow(Infinity) + "";
    },
    "a list that doubles": () => { let held = [1, 2, 3, 4]; for (;;) held = held.concat(held); },
    "one parse that passes the limit": () => JSON.parse("[" + "{},".repeat(5592404) + "1]").length + "",
    "a parse whose garbage is gone before the answer": () => {
      JSON.parse("[" + "{},".repeat(5592404) + "1]");
      for (const size of [1, 2, 3]) JSON.parse("[" + "{},".repeat(600000 + size) + "1]");
      return "gone";
    },
    "a call that never ends": () => { for (;;); },
    "a function that calls itself": () => { const again = (depth) => again(depth + 1) + 1; return again(0); },
    "a warm-up": () => "warm",
    "how many calls": () => calls + "",
  };
  dispatchEngine.call = (request) => {
    calls += 1;
    return (acts[request] ?? (() => call(request)))();
  };
}`

const plainRead = `{"op":"read","markdown":"as ever"}`

func greedyEngine(t *testing.T, config Config, start ...exchange) *Engine {
	t.Helper()
	engine, err := newEngine(config, bundle.Code+greedyCode, start, 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.Close)
	if err := errors.Join(engine.Install(pmdoc.SchemaJSON()), engine.Warm(t.Context())); err != nil {
		t.Fatal(err)
	}
	return engine
}

func ofEveryInstance(engine *Engine, request string) ([]string, []error) {
	answers, failures := make([]string, engine.config.Instances), make([]error, engine.config.Instances)
	var calls sync.WaitGroup
	for index := range answers {
		calls.Go(func() { answers[index], failures[index] = engine.Call(context.Background(), []byte(request)) })
	}
	calls.Wait()
	return answers, failures
}

func everyInstanceStillAnswers(t *testing.T, engine *Engine) {
	t.Helper()
	answers, failures := ofEveryInstance(engine, plainRead)
	for index, answer := range answers {
		if failures[index] != nil || !strings.Contains(answer, `"text":"as ever"`) {
			t.Errorf("the next call answers %q, %v", answer, failures[index])
		}
	}
}

func TestEveryInstancePassesItsMemoryLimitAtOneTime(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	for _, request := range []string{
		"a list that grows",
		"a list that grows in a function called 20,000 times before",
		"a list that doubles",
		"one parse that passes the limit",
		"a parse whose garbage is gone before the answer",
	} {
		t.Run(request, func(t *testing.T) {
			engine := greedyEngine(t, Config{Instances: RoomBytes / HeapGrowth / DefaultHeapLimit})
			for range 4000 {
				ofEveryInstance(engine, "a warm-up")
			}
			answers, failures := ofEveryInstance(engine, request)
			for index, failure := range failures {
				if !errors.Is(failure, ErrMemoryLimit) {
					t.Errorf("call %d of %d past its memory limit answers %.100q, %v", index+1, len(failures), answers[index], failure)
				}
			}
			everyInstanceStillAnswers(t, engine)
		})
	}
}

func TestAHeapStaysInItsRoomUntilItsCallEnds(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	engine := greedyEngine(t, Config{Instances: 1})
	inst := <-engine.idle
	defer engine.put(inst)
	if answer, err := inst.call(t.Context(), DefaultCPULimit, "a list of 800 MB"); !errors.Is(err, ErrMemoryLimit) {
		t.Fatalf("a list of 800 MB answers %q, %v", answer, err)
	}
	answer, err := inst.call(t.Context(), DefaultCPULimit, "how long the list is")
	if err != nil {
		t.Fatal(err)
	}
	length, err := strconv.Atoi(answer)
	if err != nil {
		t.Fatal(err)
	}
	if held := uint64(length) * 4000; held < DefaultHeapLimit/2 || held > HeapGrowth*DefaultHeapLimit {
		t.Errorf("a call ends when its list holds %d MiB, and its memory limit is %d MiB", held>>20, DefaultHeapLimit>>20)
	}
}

func TestAStopThatComesBeforeTheCallIsKept(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	engine := greedyEngine(t, Config{Instances: 1})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	ended := make(chan error, 1)
	go func() {
		inst := <-engine.idle
		defer engine.put(inst)
		_, err := inst.limited(ctx, DefaultCPULimit, func() (string, error) {
			time.Sleep(50 * time.Millisecond)
			return inst.ask(inst.callHost, "a call that never ends")
		})
		ended <- err
	}()
	if err, stopped := testwait.Within(ended, 10*time.Second); !stopped || !errors.Is(err, context.Canceled) {
		t.Fatalf("a call whose stop came first has ended: %t, with %v", stopped, err)
	}
}

func TestEveryInstanceIsStoppedWhenItsCallNeverEnds(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	engine := greedyEngine(t, Config{Instances: 2, CPULimit: time.Second})
	_, failures := ofEveryInstance(engine, "a call that never ends")
	for _, failure := range failures {
		if !errors.Is(failure, ErrCPULimit) {
			t.Errorf("a call that never ends answers %v", failure)
		}
	}
	everyInstanceStillAnswers(t, engine)
}

func TestACallEndsWithItsContext(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	engine := greedyEngine(t, Config{Instances: 1})
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err := engine.Call(ctx, []byte("a call that never ends")); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a call past its context answers %v", err)
	}
	everyInstanceStillAnswers(t, engine)
}

func TestAVeryDeepRecursionIsAnError(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	engine := greedyEngine(t, Config{Instances: 2})
	_, failures := ofEveryInstance(engine, "a function that calls itself")
	for _, failure := range failures {
		if failure == nil || !strings.Contains(failure.Error(), "Maximum call stack size exceeded") {
			t.Errorf("a function that calls itself answers %v", failure)
		}
	}
	everyInstanceStillAnswers(t, engine)
}

func TestARequestPastItsLimitIsRefused(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	engine := greedyEngine(t, Config{Instances: 1, RequestLimit: 1000})
	if _, err := engine.Call(t.Context(), make([]byte, 1001)); !errors.Is(err, ErrRequestLimit) {
		t.Errorf("a request of 1001 bytes answers %v", err)
	}
	everyInstanceStillAnswers(t, engine)
}

func TestAStoppedInstanceIsReplacedWithNoCallThatWaitsForIt(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	engine := greedyEngine(t, Config{Instances: 1}, exchange{Request: "a warm-up", Answer: "warm"})
	if _, err := engine.Call(t.Context(), []byte("a function that calls itself")); err == nil {
		t.Fatal("a function that calls itself has an answer")
	}
	fresh, started := testwait.Within(engine.idle, 10*time.Second)
	if !started {
		t.Fatal("no instance took the place of the stopped one, and no call asked for it")
	}
	engine.idle <- fresh
	if calls, err := engine.Call(t.Context(), []byte("how many calls")); err != nil || calls != "3" {
		t.Errorf("the new instance took the first call as its call %q, %v; its two warm-up calls come first", calls, err)
	}
}

func TestEnginesShareTheRoomOfTheProcess(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	if engine, err := New(Config{Instances: 7, HeapLimit: 128 << 20}); err == nil {
		engine.Close()
		t.Error("7 instances of 128 MiB, which can hold 3.5 GiB, are taken")
	}
	first, err := New(Config{Instances: 4, HeapLimit: 128 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if second, err := New(Config{Instances: 3, HeapLimit: 128 << 20}); err == nil {
		second.Close()
		t.Error("3 instances are taken beside 4 others, which can hold 3.5 GiB together")
	}
	first.Close()
	again, err := New(Config{Instances: 6, HeapLimit: 128 << 20})
	if err != nil {
		t.Fatalf("a closed engine keeps its room: %v", err)
	}
	again.Close()
}

func TestACallAfterCloseIsRefused(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	engine := greedyEngine(t, Config{Instances: 1})
	engine.Close()
	if _, err := engine.Call(t.Context(), []byte(plainRead)); !errors.Is(err, ErrClosed) {
		t.Errorf("a call after Close answers %v", err)
	}
}

const withoutLimit = "EDITORENGINE_TEST_WITHOUT_LIMIT"

func TestWithoutALimit(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	switch os.Getenv(withoutLimit) {
	case "memory":
		heaps.bytes = 1 << 40
		engine := greedyEngine(t, Config{Instances: 5, HeapLimit: 934 << 20})
		ofEveryInstance(engine, "a list that grows")
		everyInstanceStillAnswers(t, engine)
	case "time":
		ofEveryInstance(greedyEngine(t, Config{Instances: 1, CPULimit: 24 * time.Hour}), "a call that never ends")
	default:
		t.Skip("TestEachLimitIsNeeded runs this in a process of its own")
	}
}

func TestEachLimitIsNeeded(t *testing.T) {
	for limit, wait := range map[string]time.Duration{"memory": 50 * time.Second, "time": 5 * time.Second} {
		t.Run(limit, func(t *testing.T) {
			t.Parallel()
			out, errs, err := testwait.RunChild(t, os.Args[0], wait, "^TestWithoutALimit$", withoutLimit+"="+limit)
			if err == nil {
				t.Fatalf("without its limit of %s the process answers as with it:\n%s%s", limit, out, errs)
			}
			t.Logf("without its limit of %s: %v\n%.600s", limit, err, out+errs)
		})
	}
}
