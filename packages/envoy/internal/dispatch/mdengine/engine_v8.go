//go:build cgo

package mdengine

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"time"

	v8 "github.com/tommie/v8go"
)

//go:embed engine.js
var bundle string

// Available reports whether this build runs the engine: a cgo build does.
func Available() bool { return true }

// Engine reads and writes Markdown in a pool of V8 isolates, each running one call at a time.
// Its methods may be called from many goroutines.
type Engine struct {
	config     Config
	slots      chan struct{}
	idle       chan *instance
	done       chan struct{}
	installing sync.Mutex

	mu      sync.Mutex
	schema  []byte
	version int
	cache   *v8.CompilerCachedData
	closed  bool
}

// heapOfOne is the heap that one isolate can hold before a call in it ends. V8 raises the limit to
// twice itself when a call reaches it, so that it can throw the error, and a call that reaches the
// second limit too raises it once more.
const heapOfOne = 4

// New makes an Engine. It makes no isolate until a call needs one. It refuses more isolates than
// fit in the memory that every isolate of the process shares.
func New(config Config) (*Engine, error) {
	if config.Instances < 0 || config.CPULimit < 0 || config.RequestLimit < 0 {
		return nil, fmt.Errorf("mdengine: a negative limit in %+v", config)
	}
	if config.CPULimit == 0 {
		config.CPULimit = DefaultCPULimit
	}
	if config.HeapLimit == 0 {
		config.HeapLimit = DefaultHeapLimit
	}
	if config.RequestLimit == 0 {
		config.RequestLimit = DefaultRequestLimit
	}
	fit := int(roomBytes / (heapOfOne * config.HeapLimit))
	if config.Instances == 0 {
		config.Instances = max(min(runtime.GOMAXPROCS(0), fit), 1)
	}
	if config.Instances > fit {
		return nil, fmt.Errorf("mdengine: %d isolates that can each reach %d times the heap limit of %d bytes pass the %d bytes that the isolates of a process may hold together", config.Instances, heapOfOne, config.HeapLimit, roomBytes)
	}
	return &Engine{
		config: config,
		slots:  make(chan struct{}, config.Instances),
		idle:   make(chan *instance, config.Instances),
		done:   make(chan struct{}),
	}, nil
}

// Install installs a block schema, the JSON of pmdoc's schema/blocks.json, into every isolate:
// one installs it now, and each other before its next call.
func (e *Engine) Install(blockSchemaJSON []byte) error {
	if !json.Valid(blockSchemaJSON) {
		return errors.New("mdengine: the block schema is not JSON")
	}
	e.installing.Lock()
	defer e.installing.Unlock()
	schema := bytes.Clone(blockSchemaJSON)
	inst, err := e.acquire(context.Background())
	if err != nil {
		return err
	}
	if err := e.install(inst, schema); err != nil {
		e.release(inst, true)
		return err
	}
	e.mu.Lock()
	e.schema = schema
	e.version++
	inst.version = e.version
	e.mu.Unlock()
	e.release(inst, false)
	return nil
}

// Warm makes every isolate of the engine now, so that no later call waits for one to start.
func (e *Engine) Warm(ctx context.Context) error {
	var held []*instance
	defer func() {
		for _, inst := range held {
			e.release(inst, false)
		}
	}()
	for range e.config.Instances {
		inst, err := e.acquire(ctx)
		if err != nil {
			return err
		}
		held = append(held, inst)
	}
	return nil
}

// Close disposes of the idle isolates, and of each other one when its call ends. A call after it
// answers ErrClosed.
func (e *Engine) Close() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return
	}
	e.closed = true
	close(e.done)
	for {
		select {
		case inst := <-e.idle:
			e.discard(inst)
		default:
			return
		}
	}
}

// Call answers one request of packages/proof-editor's src/engine-host.ts, both as their JSON.
func (e *Engine) Call(ctx context.Context, request []byte) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if len(request) > e.config.RequestLimit {
		return "", fmt.Errorf("%w: %d bytes, and the limit is %d", ErrRequestLimit, len(request), e.config.RequestLimit)
	}
	inst, err := e.acquire(ctx)
	if err != nil {
		return "", err
	}
	e.mu.Lock()
	schema, version := e.schema, e.version
	e.mu.Unlock()
	if inst.version != version {
		if err := e.install(inst, schema); err != nil {
			e.release(inst, true)
			return "", err
		}
		inst.version = version
	}
	text, err := inst.run(ctx, e.config.CPULimit, request)
	e.release(inst, err != nil)
	return text, err
}

// roomBytes is what the isolates of the process may hold together. Their heaps share one
// reservation of 4 GiB, and V8 ends the process when it is full.
var roomBytes uint64 = 3 << 30

var cage = &heapRoom{free: roomBytes, freed: make(chan struct{})}

type heapRoom struct {
	mu    sync.Mutex
	free  uint64
	freed chan struct{}
}

func (r *heapRoom) take(bytes uint64) (bool, <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.free < bytes {
		return false, r.freed
	}
	r.free -= bytes
	return true, nil
}

func (r *heapRoom) give(bytes uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.free += bytes
	close(r.freed)
	r.freed = make(chan struct{})
}

func (e *Engine) acquire(ctx context.Context) (*instance, error) {
	select {
	case <-e.done:
		return nil, ErrClosed
	case inst := <-e.idle:
		return inst, nil
	default:
	}
	for {
		var freed <-chan struct{}
		select {
		case <-e.done:
			return nil, ErrClosed
		case <-ctx.Done():
			return nil, ctx.Err()
		case inst := <-e.idle:
			return inst, nil
		case e.slots <- struct{}{}:
			var room bool
			if room, freed = cage.take(heapOfOne * e.config.HeapLimit); room {
				inst, err := e.newInstance()
				if err != nil {
					cage.give(heapOfOne * e.config.HeapLimit)
					<-e.slots
					return nil, err
				}
				return inst, nil
			}
			<-e.slots
		}
		select {
		case <-e.done:
			return nil, ErrClosed
		case <-ctx.Done():
			return nil, ctx.Err()
		case inst := <-e.idle:
			return inst, nil
		case <-freed:
		}
	}
}

func (e *Engine) release(inst *instance, broken bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if broken || e.closed {
		e.discard(inst)
		return
	}
	e.idle <- inst
}

func (e *Engine) discard(inst *instance) {
	inst.dispose()
	cage.give(heapOfOne * e.config.HeapLimit)
	<-e.slots
}

type instance struct {
	iso                        *v8.Isolate
	ctx                        *v8.Context
	engine                     *v8.Object
	installFn, readyFn, callFn *v8.Function
	script                     *v8.UnboundScript
	version                    int
	heapLimit                  uint64
}

var setFlags = sync.OnceFunc(func() {
	if len(V8Flags) > 0 {
		v8.SetFlags(V8Flags...)
	}
})

func (e *Engine) newInstance() (*instance, error) {
	e.mu.Lock()
	cache, schema, version := e.cache, e.schema, e.version
	e.mu.Unlock()

	setFlags()
	iso := v8.NewIsolate(v8.WithResourceConstraints(0, e.config.HeapLimit))
	inst := &instance{iso: iso, ctx: v8.NewContext(iso), heapLimit: iso.GetHeapStatistics().HeapSizeLimit}
	err := inst.setClock(e.config.Clock)
	if err == nil {
		text := bundle
		if e.config.Edit != nil {
			text = e.config.Edit(text)
		}
		err = inst.load(text, cache)
	}
	if err == nil && schema != nil {
		err = e.install(inst, schema)
	}
	if err != nil {
		inst.dispose()
		return nil, err
	}
	inst.version = version
	return inst, nil
}

func (e *Engine) install(inst *instance, schema []byte) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	watch := startWatchdog(context.Background(), inst.iso, e.config.CPULimit)
	err := inst.install(schema)
	if stopped := watch.stop(); stopped != nil {
		return stopped
	}
	if err != nil {
		if errors.Is(err, v8.ErrHeapLimitReached) {
			return fmt.Errorf("%w: %w", ErrMemoryLimit, err)
		}
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cache == nil {
		if cache := inst.script.CreateCodeCache(); !cache.Rejected && len(cache.Bytes) > 0 {
			e.cache = cache
		}
	}
	return nil
}

func (inst *instance) setClock(wanted bool) error {
	if !wanted {
		return nil
	}
	started := time.Now()
	var last *v8.Value
	clock := v8.NewFunctionTemplate(inst.iso, func(info *v8.FunctionCallbackInfo) *v8.Value {
		info.Release()
		if last != nil {
			last.Release()
		}
		now, err := v8.NewValue(inst.iso, float64(time.Since(started).Nanoseconds())/1e6)
		if err != nil {
			last = nil
			return nil
		}
		last = now
		return now
	})
	return inst.ctx.Global().Set("engineClock", clock.GetFunction(inst.ctx))
}

func (inst *instance) load(text string, cache *v8.CompilerCachedData) error {
	options := v8.CompileOptions{}
	if cache != nil {
		options.CachedData = &v8.CompilerCachedData{Bytes: cache.Bytes}
	}
	script, err := inst.iso.CompileUnboundScript(text, "engine.js", options)
	if err != nil {
		return fmt.Errorf("mdengine: compiling the bundle: %w", err)
	}
	inst.script = script
	loaded, err := script.Run(inst.ctx)
	if err != nil {
		return fmt.Errorf("mdengine: loading the bundle: %w", err)
	}
	loaded.Release()
	return inst.bind()
}

func (inst *instance) bind() error {
	value, err := inst.ctx.Global().Get("dispatchEngine")
	if err != nil {
		return fmt.Errorf("mdengine: the bundle set no dispatchEngine: %w", err)
	}
	inst.engine, err = value.AsObject()
	if err != nil {
		return fmt.Errorf("mdengine: dispatchEngine is no object: %w", err)
	}
	member := func(name string) (*v8.Function, error) {
		value, err := inst.engine.Get(name)
		if err != nil {
			return nil, err
		}
		fn, err := value.AsFunction()
		if err != nil {
			return nil, fmt.Errorf("mdengine: dispatchEngine.%s is no function: %w", name, err)
		}
		return fn, nil
	}
	if inst.installFn, err = member("install"); err != nil {
		return err
	}
	if inst.readyFn, err = member("ready"); err != nil {
		return err
	}
	inst.callFn, err = member("call")
	return err
}

func (inst *instance) install(schema []byte) error {
	arg, err := v8.NewValue(inst.iso, string(schema))
	if err != nil {
		return err
	}
	defer arg.Release()
	done, err := inst.installFn.Call(inst.engine, arg)
	if err != nil {
		return fmt.Errorf("mdengine: installing the block schema: %w", err)
	}
	done.Release()
	inst.ctx.PerformMicrotaskCheckpoint()
	ready, err := inst.readyFn.Call(inst.engine)
	if err != nil {
		return fmt.Errorf("mdengine: building the engine: %w", err)
	}
	defer ready.Release()
	if !ready.Boolean() {
		return errors.New("mdengine: the engine was not built once its microtasks ran")
	}
	return nil
}

func (inst *instance) run(ctx context.Context, limit time.Duration, request []byte) (string, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	arg, err := v8.NewValue(inst.iso, string(request))
	if err != nil {
		return "", err
	}
	defer arg.Release()
	watch := startWatchdog(ctx, inst.iso, limit)
	result, err := inst.callFn.Call(inst.engine, arg)
	if stopped := watch.stop(); stopped != nil {
		if result != nil {
			result.Release()
		}
		return "", stopped
	}
	if err != nil {
		if errors.Is(err, v8.ErrHeapLimitReached) {
			return "", fmt.Errorf("%w: %w", ErrMemoryLimit, err)
		}
		return "", fmt.Errorf("mdengine: the engine threw: %w", err)
	}
	defer result.Release()
	if raised := inst.iso.GetHeapStatistics().HeapSizeLimit; raised > inst.heapLimit {
		return "", fmt.Errorf("%w: V8 raised the limit from %d to %d bytes and the call went on", ErrMemoryLimit, inst.heapLimit, raised)
	}
	return result.String(), nil
}

func (inst *instance) dispose() {
	inst.ctx.Close()
	inst.iso.Dispose()
}

type watchdog struct {
	mu      sync.Mutex
	running bool
	cause   error
	timer   *time.Timer
	release func() bool
}

func startWatchdog(ctx context.Context, iso *v8.Isolate, limit time.Duration) *watchdog {
	spent := threadCPUTime()
	w := &watchdog{running: true}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.timer = time.AfterFunc(limit, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if !w.running {
			return
		}
		if used := spent(); used < limit {
			w.timer.Reset(limit - used)
			return
		}
		w.stopLocked(iso, ErrCPULimit)
	})
	w.release = context.AfterFunc(ctx, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.running {
			w.stopLocked(iso, ctx.Err())
		}
	})
	return w
}

func (w *watchdog) stopLocked(iso *v8.Isolate, cause error) {
	if w.cause == nil {
		w.cause = cause
		iso.TerminateExecution()
	}
}

func (w *watchdog) stop() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.running = false
	w.timer.Stop()
	w.release()
	return w.cause
}
