//go:build editorengine && cgo && linux

package editorengine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	v8 "github.com/tommie/v8go"
	"golang.org/x/sys/unix"
)

var keepTheStopCheckOfEachLoop = sync.OnceFunc(func() {
	if flags, set := os.LookupEnv("SPEED_V8_FLAGS"); set {
		if flags != "" {
			v8.SetFlags(strings.Fields(flags)...)
		}
		return
	}
	v8.SetFlags("--no-turbofan", "--no-maglev-inlining")
})

const askCode = `(host, name) => {
  const enter = (left) => (left === 0 ? 0 : 1 + enter(left - 1));
  return (argument) => {
    const answer = host[name](argument);
    enter(100);
    return answer;
  };
}`

const stopAgain = 10 * time.Millisecond

type instance struct {
	iso                            *v8.Isolate
	ctx                            *v8.Context
	script                         *v8.UnboundScript
	installSchema, ready, callHost *v8.Function
	version                        int
	marks                          marks
}

func (inst *instance) load(code string, cache []byte) error {
	options := v8.CompileOptions{}
	if cache != nil {
		options.CachedData = &v8.CompilerCachedData{Bytes: cache}
	}
	script, err := inst.iso.CompileUnboundScript(code, "engine.js", options)
	if err != nil {
		return fmt.Errorf("editorengine: compiling the editor's code: %w", err)
	}
	inst.script = script
	loaded, err := script.Run(inst.ctx)
	if err != nil {
		return fmt.Errorf("editorengine: loading the editor's code: %w", failure(err))
	}
	loaded.Release()
	host, err := inst.ctx.Global().Get("dispatchEngine")
	if err != nil {
		return fmt.Errorf("editorengine: reading dispatchEngine: %w", err)
	}
	value, err := inst.ctx.RunScript(askCode, "ask.js")
	if err != nil {
		return fmt.Errorf("editorengine: loading ask.js: %w", failure(err))
	}
	ask, err := value.AsFunction()
	if err != nil {
		return fmt.Errorf("editorengine: ask.js: %w", err)
	}
	for name, member := range map[string]**v8.Function{"install": &inst.installSchema, "ready": &inst.ready, "call": &inst.callHost} {
		method, err := v8.NewValue(inst.iso, name)
		if err != nil {
			return err
		}
		value, err := ask.Call(v8.Undefined(inst.iso), host, method)
		if err != nil {
			return fmt.Errorf("editorengine: dispatchEngine.%s: %w", name, failure(err))
		}
		if *member, err = value.AsFunction(); err != nil {
			return fmt.Errorf("editorengine: dispatchEngine.%s: %w", name, err)
		}
	}
	return nil
}

func (inst *instance) install(limit time.Duration, schema string) error {
	_, err := inst.limited(context.Background(), limit, func() (string, error) {
		if _, err := inst.ask(inst.installSchema, schema); err != nil {
			return "", err
		}
		inst.ctx.PerformMicrotaskCheckpoint()
		ready, err := inst.ask(inst.ready, "")
		if err == nil && ready != "true" {
			err = errors.New("it waits for something that never comes")
		}
		return "", err
	})
	if err != nil {
		return fmt.Errorf("editorengine: installing the block schema: %w", err)
	}
	return nil
}

func (inst *instance) call(ctx context.Context, limit time.Duration, request string) (string, error) {
	return inst.limited(ctx, limit, func() (string, error) { return inst.ask(inst.callHost, request) })
}

func (inst *instance) ask(fn *v8.Function, argument string) (string, error) {
	value, err := v8.NewValue(inst.iso, argument)
	if err != nil {
		return "", err
	}
	defer value.Release()
	answer, err := fn.Call(v8.Undefined(inst.iso), value)
	if err != nil {
		return "", err
	}
	defer answer.Release()
	return answer.String(), nil
}

func (inst *instance) limited(ctx context.Context, limit time.Duration, work func() (string, error)) (string, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	watch := startWatch(ctx, inst.iso, limit)
	defer watch.stop()
	answer, err := work()
	if stopped := watch.stop(); stopped != nil {
		return "", stopped
	}
	if err != nil {
		return "", failure(err)
	}
	return answer, nil
}

func failure(err error) error {
	if errors.Is(err, v8.ErrHeapLimitReached) {
		return ErrMemoryLimit
	}
	return fmt.Errorf("editorengine: the editor's code threw: %w", err)
}

func (inst *instance) dispose() {
	inst.ctx.Close()
	inst.iso.Dispose()
}

type watch struct {
	mu      sync.Mutex
	iso     *v8.Isolate
	cause   error
	over    bool
	timer   *time.Timer
	unwatch func() bool
}

func startWatch(ctx context.Context, iso *v8.Isolate, limit time.Duration) *watch {
	spent := threadCPUTime()
	w := &watch{iso: iso}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.unwatch = context.AfterFunc(ctx, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.end(ctx.Err())
	})
	w.timer = time.AfterFunc(limit, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if left := limit - spent(); left > 0 && w.cause == nil && !w.over {
			w.timer.Reset(left)
			return
		}
		w.end(ErrCPULimit)
	})
	return w
}

func (w *watch) end(cause error) {
	if w.over {
		return
	}
	if w.cause == nil {
		w.cause = cause
	}
	w.iso.TerminateExecution()
	w.timer.Reset(stopAgain)
}

func (w *watch) stop() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.over = true
	w.timer.Stop()
	w.unwatch()
	return w.cause
}

func threadCPUTime() func() time.Duration {
	clock := int32(^uint32(unix.Gettid())<<3) | 6
	began := time.Now()
	var start unix.Timespec
	if unix.ClockGettime(clock, &start) != nil {
		return func() time.Duration { return time.Since(began) }
	}
	return func() time.Duration {
		var now unix.Timespec
		if unix.ClockGettime(clock, &now) != nil {
			return time.Since(began)
		}
		return time.Duration(now.Nano() - start.Nano())
	}
}
