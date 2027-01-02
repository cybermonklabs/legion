//go:build cgo

package mdengine

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const greedy = `
;{
  const own = dispatchEngine.call;
  const acts = {
    "a list that grows": () => { const held = []; for (;;) held.push([held.length]); },
    "a list that doubles": () => { let held = [1, 2, 3, 4]; for (;;) held = held.concat(held); },
    "a call that never ends": () => { for (;;); },
    "a function that calls itself": () => { const again = (depth) => again(depth + 1) + 1; return again(0); },
  };
  dispatchEngine.call = (request) => (acts[request] ?? (() => own(request)))();
}`

func limited(t *testing.T, config Config) *Engine {
	t.Helper()
	plain := bundle
	bundle += greedy
	t.Cleanup(func() { bundle = plain })
	engine, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.Close)
	if err := engine.Install(pmdoc.SchemaJSON()); err != nil {
		t.Fatal(err)
	}
	if err := engine.Warm(context.Background()); err != nil {
		t.Fatal(err)
	}
	return engine
}

// answers fails unless as many calls at one time as the engine has isolates give their answer.
func answers(t *testing.T, engine *Engine) {
	t.Helper()
	var calls sync.WaitGroup
	for range engine.config.Instances {
		calls.Go(func() {
			got, err := engine.Call(context.Background(), []byte(`{"op":"write","doc":{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"as ever"}]}]}}`))
			if err != nil || !strings.Contains(got, `"markdown":"as ever"`) {
				t.Errorf("the next call answers %q, %v", got, err)
			}
		})
	}
	calls.Wait()
}

func together(engine *Engine, act string) []error {
	failures := make([]error, engine.config.Instances)
	var calls sync.WaitGroup
	for index := range failures {
		calls.Go(func() { _, failures[index] = engine.Call(context.Background(), []byte(act)) })
	}
	calls.Wait()
	return failures
}

func peakMiB(t *testing.T) int {
	t.Helper()
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0
	}
	for line := range strings.Lines(string(status)) {
		if kib, found := strings.CutPrefix(line, "VmHWM:"); found {
			size, _ := strconv.Atoi(strings.Fields(kib)[0])
			return size >> 10
		}
	}
	return 0
}

func TestEveryInstancePassesTheMemoryLimitAtOneTime(t *testing.T) {
	for _, act := range []string{"a list that grows", "a list that doubles"} {
		t.Run(act, func(t *testing.T) {
			engine := limited(t, Config{})
			for index, failure := range together(engine, act) {
				if !errors.Is(failure, ErrMemoryLimit) {
					t.Errorf("instance %d of %d answers %v", index+1, engine.config.Instances, failure)
				}
				t.Logf("instance %d: %v", index+1, failure)
			}
			answers(t, engine)
			t.Logf("%d instances of %d MiB; peak of the process so far %d MiB", engine.config.Instances, engine.config.HeapLimit>>20, peakMiB(t))
		})
	}
}

func TestEveryInstanceGetsAJSONTextOf60MB(t *testing.T) {
	engine := limited(t, Config{})
	for index, failure := range together(engine, jsonText(60_000_000)) {
		if !errors.Is(failure, ErrRequestLimit) {
			t.Errorf("instance %d of %d answers %v", index+1, engine.config.Instances, failure)
		}
		t.Logf("instance %d: %v", index+1, failure)
	}
	answers(t, engine)
}

func TestEveryInstanceGetsTheLongestJSONTextThatARequestMayHave(t *testing.T) {
	engine := limited(t, Config{})
	for index, failure := range together(engine, jsonText(DefaultRequestLimit)) {
		if !errors.Is(failure, ErrMemoryLimit) {
			t.Errorf("instance %d of %d answers %v", index+1, engine.config.Instances, failure)
		}
		t.Logf("instance %d: %v", index+1, failure)
	}
	answers(t, engine)
	t.Logf("peak of the process so far %d MiB", peakMiB(t))
}

// jsonText is a request of the size that takes as much memory as one can.
func jsonText(size int) string {
	return "[" + strings.Repeat("{},", size/3-1) + "0]"
}

func TestACallThatNeverEndsIsStopped(t *testing.T) {
	engine := limited(t, Config{})
	for _, failure := range together(engine, "a call that never ends") {
		if !errors.Is(failure, ErrCPULimit) {
			t.Errorf("a call that never ends answers %v", failure)
		}
	}
	answers(t, engine)
}

func TestADeepRecursionIsAnError(t *testing.T) {
	engine := limited(t, Config{Instances: 2})
	for _, failure := range together(engine, "a function that calls itself") {
		if failure == nil || !strings.Contains(failure.Error(), "stack") {
			t.Errorf("a function that calls itself answers %v", failure)
		}
	}
	answers(t, engine)
}

func TestARequestPastItsLimitIsRefused(t *testing.T) {
	engine := limited(t, Config{Instances: 1, RequestLimit: 1000})
	if _, err := engine.Call(context.Background(), make([]byte, 1001)); !errors.Is(err, ErrRequestLimit) {
		t.Errorf("a request of 1001 bytes answers %v", err)
	}
	answers(t, engine)
}

func TestNewRefusesMoreInstancesThanTheProcessHolds(t *testing.T) {
	if engine, err := New(Config{Instances: 7, HeapLimit: 128 << 20}); err == nil {
		engine.Close()
		t.Error("7 instances of 128 MiB, which can hold 3.5 GiB, are taken")
	}
}

const unlimited = "MDENGINE_WITHOUT_ITS_LIMITS"

// TestWithoutItsLimits runs only in the process that TestEachLimitIsNeeded starts.
func TestWithoutItsLimits(t *testing.T) {
	switch os.Getenv(unlimited) {
	case "memory":
		roomBytes = 1 << 40
		cage.free = roomBytes
		engine := limited(t, Config{Instances: 8, HeapLimit: 934 << 20})
		together(engine, "a list that grows")
		answers(t, engine)
	case "time":
		engine := limited(t, Config{Instances: 1, CPULimit: 24 * time.Hour})
		together(engine, "a call that never ends")
	default:
		t.Skip("another test starts this one")
	}
}

func TestEachLimitIsNeeded(t *testing.T) {
	if os.Getenv(unlimited) != "" {
		t.Skip("this is the process that it starts")
	}
	for name, wait := range map[string]time.Duration{"memory": 2 * time.Minute, "time": 10 * time.Second} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), wait)
			defer cancel()
			child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWithoutItsLimits$", "-test.v")
			child.Env = append(os.Environ(), unlimited+"="+name)
			out, err := child.CombinedOutput()
			if err == nil {
				t.Fatalf("without its limit of %s the process answers as with it:\n%s", name, out)
			}
			text := string(out)
			t.Logf("without its limit of %s: %v, %v\n%s", name, err, ctx.Err(), text[:min(len(text), 600)])
		})
	}
}
