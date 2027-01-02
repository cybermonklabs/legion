//go:build editorengine && cgo && linux

package editorengine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"sync"

	v8 "github.com/tommie/v8go"

	"github.com/sjawhar/envoy/internal/dispatch/editorengine/bundle"
)

const startRounds = 40

type exchange struct {
	Request string `json:"request"`
	Answer  string `json:"answer"`
}

// Engine answers calls of the editor's code. Its methods may be called from many goroutines.
type Engine struct {
	config Config
	code   string
	start  []exchange
	rounds int

	idle       chan *instance
	empty      chan struct{}
	large      chan struct{}
	done       chan struct{}
	installing sync.Mutex
	starting   sync.WaitGroup

	mu      sync.Mutex
	schema  []byte
	version int
	cache   []byte
	closed  bool
}

// New makes an Engine. It starts no instance: Install, Warm or a call does. It refuses more
// instances than fit in RoomBytes beside those of the process's other engines.
func New(config Config) (*Engine, error) {
	var start []exchange
	if err := json.Unmarshal(bundle.Start, &start); err != nil {
		return nil, fmt.Errorf("editorengine: start.json: %w", err)
	}
	return newEngine(config, bundle.Code, start, startRounds)
}

func newEngine(config Config, code string, start []exchange, rounds int) (*Engine, error) {
	if config.Instances < 0 || config.CPULimit < 0 || config.RequestLimit < 0 {
		return nil, fmt.Errorf("editorengine: a negative number in %+v", config)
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
	if config.Instances == 0 {
		config.Instances = max(1, min(runtime.GOMAXPROCS(0), int(RoomBytes/HeapGrowth/config.HeapLimit)))
	}
	if !heaps.take(uint64(config.Instances), config.HeapLimit) {
		return nil, fmt.Errorf("editorengine: %d instances with a memory limit of %d bytes can hold %d times that, more than the process has left of %d bytes", config.Instances, config.HeapLimit, HeapGrowth, RoomBytes)
	}
	e := &Engine{
		config: config,
		code:   code,
		start:  start,
		rounds: rounds,
		idle:   make(chan *instance, config.Instances),
		empty:  make(chan struct{}, config.Instances),
		large:  make(chan struct{}, max(1, config.Instances/2)),
		done:   make(chan struct{}),
	}
	for range config.Instances {
		e.empty <- struct{}{}
	}
	return e, nil
}

// Install gives the engine a block schema, the JSON of pmdoc's schema/blocks.json. One instance
// takes it now, and each other one before its next call.
func (e *Engine) Install(blockSchemaJSON []byte) error {
	if !json.Valid(blockSchemaJSON) {
		return errors.New("editorengine: the block schema is not JSON")
	}
	e.installing.Lock()
	defer e.installing.Unlock()
	inst, err := e.acquire(context.Background())
	if err != nil {
		return err
	}
	e.mu.Lock()
	version := e.version + 1
	e.mu.Unlock()
	schema := bytes.Clone(blockSchemaJSON)
	if err := e.prepare(inst, schema, version); err != nil {
		e.replace(inst, func() {})
		return err
	}
	e.mu.Lock()
	e.schema, e.version = schema, version
	e.mu.Unlock()
	e.put(inst)
	return nil
}

// Warm starts every instance, so that no later call waits for one.
func (e *Engine) Warm(ctx context.Context) error {
	var starts sync.WaitGroup
	instances := make([]*instance, e.config.Instances)
	failures := make([]error, e.config.Instances)
	for index := range instances {
		starts.Go(func() { instances[index], failures[index] = e.acquire(ctx) })
	}
	starts.Wait()
	for _, inst := range instances {
		if inst != nil {
			e.put(inst)
		}
	}
	return errors.Join(failures...)
}

// Instances says how many instances the engine has.
func (e *Engine) Instances() int { return e.config.Instances }

// Close ends each idle instance now and each other one when its call ends, and waits for one that
// starts. A later call answers ErrClosed.
func (e *Engine) Close() {
	e.shut()
	e.starting.Wait()
}

func (e *Engine) shut() {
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
			inst.dispose()
		case <-e.empty:
		default:
			return
		}
		heaps.give(e.config.HeapLimit)
	}
}

// Call answers one request of the editor's code. Both are JSON, as packages/proof-editor's
// src/engine-host.ts declares them, and an error inside the editor's code is an answer too. It
// waits for an idle instance, and a large request first for its place among those that large
// requests may take. Hold no database connection and no lock over a large request.
func (e *Engine) Call(ctx context.Context, request []byte) (answer string, err error) {
	if len(request) > e.config.RequestLimit {
		return "", fmt.Errorf("%w: %d bytes, and the limit is %d", ErrRequestLimit, len(request), e.config.RequestLimit)
	}
	leave, err := e.enter(ctx, request)
	if err != nil {
		return "", err
	}
	var inst *instance
	answered := false
	defer func() {
		switch {
		case inst == nil:
			leave()
		case answered:
			e.put(inst)
			leave()
		default:
			e.replace(inst, leave)
		}
	}()
	if inst, err = e.acquire(ctx); err != nil {
		return "", err
	}
	e.mu.Lock()
	schema, version := e.schema, e.version
	e.mu.Unlock()
	if err = e.prepare(inst, schema, version); err != nil {
		return "", err
	}
	answer, err = inst.call(ctx, e.config.CPULimit, string(request))
	answered = err == nil
	return answer, err
}

func isLarge(request []byte) bool {
	if bytes.HasPrefix(request, []byte(`{"op":"write"`)) {
		return len(request) >= LargeWrite
	}
	return len(request) >= LargeRead
}

func (e *Engine) enter(ctx context.Context, request []byte) (leave func(), err error) {
	if !isLarge(request) {
		return func() {}, nil
	}
	select {
	case <-e.done:
		return nil, ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	case e.large <- struct{}{}:
		return func() { <-e.large }, nil
	}
}

func (e *Engine) acquire(ctx context.Context) (*instance, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case inst := <-e.idle:
		return inst, nil
	default:
	}
	select {
	case <-e.done:
		return nil, ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	case inst := <-e.idle:
		return inst, nil
	case <-e.empty:
		inst, err := e.newInstance()
		if err != nil {
			e.vacate()
			return nil, err
		}
		return inst, nil
	}
}

func (e *Engine) put(inst *instance) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		inst.dispose()
		heaps.give(e.config.HeapLimit)
		return
	}
	e.idle <- inst
}

func (e *Engine) vacate() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		heaps.give(e.config.HeapLimit)
		return
	}
	e.empty <- struct{}{}
}

func (e *Engine) replace(inst *instance, leave func()) {
	inst.dispose()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		heaps.give(e.config.HeapLimit)
		leave()
		return
	}
	e.starting.Go(func() {
		defer leave()
		fresh, err := e.newInstance()
		if err != nil {
			e.vacate()
			return
		}
		e.put(fresh)
	})
}

func (e *Engine) newInstance() (*instance, error) {
	e.mu.Lock()
	schema, version, cache := e.schema, e.version, e.cache
	e.mu.Unlock()
	keepTheStopCheckOfEachLoop()
	inst := &instance{iso: v8.NewIsolate(v8.WithResourceConstraints(0, e.config.HeapLimit))}
	inst.ctx = v8.NewContext(inst.iso)
	err := inst.setClock()
	if err == nil {
		err = inst.load(e.code, cache)
	}
	if err == nil {
		err = e.prepare(inst, schema, version)
	}
	if err != nil {
		inst.dispose()
		return nil, err
	}
	return inst, nil
}

func (e *Engine) prepare(inst *instance, schema []byte, version int) error {
	if inst.version == version {
		return nil
	}
	if err := inst.install(e.config.CPULimit, string(schema)); err != nil {
		return err
	}
	for range e.rounds {
		for _, own := range e.start {
			answer, err := inst.call(context.Background(), e.config.CPULimit, own.Request)
			if err != nil {
				return fmt.Errorf("editorengine: the fixed text: %w", err)
			}
			if answer != own.Answer {
				return fmt.Errorf("editorengine: V8 answers the request %.200q of the fixed text with %.400q, and Bun with %.400q", own.Request, answer, own.Answer)
			}
		}
	}
	inst.version = version
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cache == nil {
		e.cache = inst.script.CreateCodeCache().Bytes
	}
	return nil
}

type heapRoom struct {
	mu    sync.Mutex
	bytes uint64
}

var heaps = heapRoom{bytes: RoomBytes}

func (r *heapRoom) take(instances, limit uint64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if limit > r.bytes/HeapGrowth/instances {
		return false
	}
	r.bytes -= instances * limit * HeapGrowth
	return true
}

func (r *heapRoom) give(limit uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.bytes += limit * HeapGrowth
}
