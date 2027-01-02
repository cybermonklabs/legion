//go:build editorengine && cgo && linux

package editorengine

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"time"

	v8 "github.com/tommie/v8go"
	"golang.org/x/sys/unix"
)

type instance struct {
	iso                            *v8.Isolate
	ctx                            *v8.Context
	script                         *v8.UnboundScript
	host                           *v8.Object
	installSchema, ready, callHost *v8.Function
	version                        int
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
	value, err := inst.ctx.Global().Get("dispatchEngine")
	if err != nil {
		return fmt.Errorf("editorengine: reading dispatchEngine: %w", err)
	}
	if inst.host, err = value.AsObject(); err != nil {
		return fmt.Errorf("editorengine: dispatchEngine: %w", err)
	}
	for name, member := range map[string]**v8.Function{"install": &inst.installSchema, "ready": &inst.ready, "call": &inst.callHost} {
		value, err := inst.host.Get(name)
		if err != nil {
			return fmt.Errorf("editorengine: reading dispatchEngine.%s: %w", name, err)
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
		return "", nil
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
	answer, err := fn.Call(inst.host, value)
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
	answer, err := work()
	var ready *v8.Value
	if err == nil {
		ready, err = inst.ready.Call(inst.host)
	}
	if stopped := watch.stop(); stopped != nil {
		return "", stopped
	}
	if err != nil {
		return "", failure(err)
	}
	defer ready.Release()
	if !ready.Boolean() {
		return "", errors.New("editorengine: the editor's code is not ready, and waits for something that never comes")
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
	w.timer = time.AfterFunc(limit, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if left := limit - spent(); left > 0 && !w.over {
			w.timer.Reset(left)
			return
		}
		w.end(ErrCPULimit)
	})
	w.unwatch = context.AfterFunc(ctx, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.end(ctx.Err())
	})
	return w
}

func (w *watch) end(cause error) {
	if w.over || w.cause != nil {
		return
	}
	w.cause = cause
	w.iso.TerminateExecution()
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
