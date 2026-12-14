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
	"runtime/trace"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	v8 "github.com/tommie/v8go"
)

// bundle is built from this checkout by packages/proof-editor's `bun run build:engine`.
//
//go:embed engine.js
var bundle string

// Available reports whether this build runs the engine: a cgo build does.
func Available() bool { return true }

// Engine reads and writes Markdown in a pool of V8 isolates, each running one call at a time.
// Its methods may be called from many goroutines.
type Engine struct {
	config Config
	// slots holds a token for each isolate that exists, so no more than Config.Instances do.
	slots chan struct{}
	// idle holds the isolates no call holds.
	idle chan *instance
	// done is closed by Close.
	done chan struct{}
	// installing makes one Install at a time.
	installing sync.Mutex

	mu sync.Mutex
	// schema is the block schema installed last, and version counts the installs: an isolate
	// installed with an older version installs schema before its next call.
	schema  []byte
	version int
	// cache is V8's code cache of the bundle, made by the first isolate once it had built the
	// engine, so a later isolate compiles less.
	cache  *v8.CompilerCachedData
	closed bool
	// reads counts the reads this engine was asked to run, refused and failed ones among them.
	reads atomic.Uint64
	// calls counts every call this engine was asked to run, of every op, refused and failed ones
	// among them.
	calls atomic.Uint64
}

// New makes an Engine. It makes no isolate until a call needs one. It refuses more isolates than
// the cage holds at HeapLimit each.
func New(config Config) (*Engine, error) {
	if config.Instances < 0 || config.CPULimit < 0 {
		return nil, fmt.Errorf("mdengine: a negative limit in %+v", config)
	}
	if config.CPULimit == 0 {
		config.CPULimit = DefaultCPULimit
	}
	if config.HeapLimit == 0 {
		config.HeapLimit = DefaultHeapLimit
	}
	fit := int(cageBytes / config.HeapLimit)
	if config.Instances == 0 {
		config.Instances = max(min(runtime.GOMAXPROCS(0), fit), 1)
	}
	if config.Instances > fit {
		return nil, fmt.Errorf("mdengine: %d isolates of a %d-byte heap limit pass the %d bytes of heap every isolate of the process shares", config.Instances, config.HeapLimit, uint64(cageBytes))
	}
	return &Engine{
		config: config,
		slots:  make(chan struct{}, config.Instances),
		idle:   make(chan *instance, config.Instances),
		done:   make(chan struct{}),
	}, nil
}

// shared is the process's one engine, made on its first use (Shared).
var shared = sync.OnceValues(func() (*Engine, error) { return New(Config{}) })

// Shared is the process's one engine, under the default limits: every reader and writer of
// Markdown in the process runs in its isolates, so the process holds one pool of them, however
// many packages read through it. pmdoc installs the block schema on it.
func Shared() (*Engine, error) { return shared() }

// Install installs a block schema, the JSON of pmdoc's schema/blocks.json, into every isolate:
// one installs it now, which refuses a schema the engine cannot build with, and each other before
// its next call.
func (e *Engine) Install(blockSchemaJSON []byte) error {
	if !json.Valid(blockSchemaJSON) {
		return errors.New("mdengine: the block schema is not JSON")
	}
	e.installing.Lock()
	defer e.installing.Unlock()
	return e.installLocked(append([]byte(nil), blockSchemaJSON...))
}

// InstallIfNone installs blockSchemaJSON as Install does where no block schema is installed yet,
// and does nothing where one is: a reader that reads with no typed-block step needs a built engine
// and no schema of its own, and must not replace the schema a document reader installed. The test
// and the install are one step, so no Install falls between them.
func (e *Engine) InstallIfNone(blockSchemaJSON []byte) error {
	if !json.Valid(blockSchemaJSON) {
		return errors.New("mdengine: the block schema is not JSON")
	}
	e.installing.Lock()
	defer e.installing.Unlock()
	e.mu.Lock()
	installed := e.schema != nil
	e.mu.Unlock()
	if installed {
		return nil
	}
	return e.installLocked(append([]byte(nil), blockSchemaJSON...))
}

// installLocked is Install of schema, a copy the engine keeps, under e.installing.
func (e *Engine) installLocked(schema []byte) error {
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

// Read reads markdown into a ProseMirror document. A strict read the reader refuses answers a
// *Refusal.
func (e *Engine) Read(ctx context.Context, markdown string, policy ReadPolicy, syntax bool) (ReadResult, error) {
	defer trace.StartRegion(ctx, callRead).End()
	// Each offset counts the bytes of the text the engine reads, which JSON can carry only as
	// UTF-8.
	if !utf8.ValidString(markdown) {
		return ReadResult{}, errors.New("mdengine: the Markdown is not valid UTF-8")
	}
	request, err := encodeRequest(readRequest{Op: "read", Markdown: markdown, Policy: policy, Syntax: syntax})
	if err != nil {
		return ReadResult{}, err
	}
	e.reads.Add(1)
	text, err := e.call(ctx, request)
	if err != nil {
		return ReadResult{}, err
	}
	got, err := decodeAnswer(text)
	if err != nil {
		return ReadResult{}, err
	}
	if got.Doc == nil {
		return ReadResult{}, errors.New("mdengine: a read answered no document")
	}
	return ReadResult{Doc: got.Doc, Blocks: got.Blocks, Syntax: got.Syntax, AskBlocks: got.AskBlocks, Elements: got.Elements, GuardNodes: got.GuardNodes}, nil
}

// Reads is how many reads this engine was asked to run since it was made.
func (e *Engine) Reads() uint64 { return e.reads.Load() }

// Calls is how many calls, of every op, this engine was asked to run since it was made.
func (e *Engine) Calls() uint64 { return e.calls.Load() }

// ReadGeneration changes on every schema install. A kept read must belong to this generation
// before and after it runs, since an install during it can change the schema it read under.
func (e *Engine) ReadGeneration() (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return 0, ErrClosed
	}
	return e.version, nil
}

// Write writes a ProseMirror document, as its JSON, into Markdown.
func (e *Engine) Write(ctx context.Context, doc json.RawMessage) (WriteResult, error) {
	return e.WriteWithin(ctx, doc, WriteLimits{})
}

// WriteWithin holds every intermediate writing to limits.Ceiling UTF-16 units, stopping with a
// RefusalPastCeiling refusal when it passes. limits.Cap limits the final UTF-8 bytes of a second
// writing before the writer reads it and chooses between it and the first writing. Zero sets no bound.
func (e *Engine) WriteWithin(ctx context.Context, doc json.RawMessage, limits WriteLimits) (WriteResult, error) {
	return e.write(ctx, writeRequest{Op: "write", Doc: doc, Ceiling: limits.Ceiling, Cap: limits.Cap})
}

// WriteWithCodeFence retains a caller's source fence wherever it still encloses the code's value.
func (e *Engine) WriteWithCodeFence(ctx context.Context, doc json.RawMessage, width int) (WriteResult, error) {
	return e.write(ctx, writeRequest{Op: "write", Doc: doc, InlineCodeFenceWidth: width})
}

func (e *Engine) write(ctx context.Context, r writeRequest) (WriteResult, error) {
	defer trace.StartRegion(ctx, callWrite).End()
	request, err := r.marshal()
	if err != nil {
		return WriteResult{}, err
	}
	text, err := e.call(ctx, request)
	if err != nil {
		return WriteResult{}, err
	}
	got, err := decodeAnswer(text)
	if err != nil {
		return WriteResult{}, err
	}
	if got.Markdown == nil {
		return WriteResult{}, errors.New("mdengine: a write answered no Markdown")
	}
	return WriteResult{Markdown: *got.Markdown, Blocks: got.Blocks}, nil
}

// WriteAttributes writes attributes, in their order, as the serializer writes them on the opening
// line of a typed block named name, and answers what that line holds between its braces: each
// value quoted and escaped by the serializer's directive handler, with no attribute added or left
// out.
func (e *Engine) WriteAttributes(ctx context.Context, name string, attributes []WrittenAttribute) (string, error) {
	defer trace.StartRegion(ctx, callWriteAttributes).End()
	request, err := encodeRequest(writeAttributesRequest{Op: "writeAttributes", Name: name, Attributes: attributes})
	if err != nil {
		return "", err
	}
	text, err := e.call(ctx, request)
	if err != nil {
		return "", err
	}
	got, err := decodeAnswer(text)
	if err != nil {
		return "", err
	}
	if got.Attributes == nil {
		return "", errors.New("mdengine: an attributes write answered no attributes")
	}
	return *got.Attributes, nil
}

func (e *Engine) WithoutHTMLComments(ctx context.Context, value string) (HTMLCommentResult, error) {
	defer trace.StartRegion(ctx, callWithoutHTMLComments).End()
	if !utf8.ValidString(value) {
		return HTMLCommentResult{}, errors.New("mdengine: the HTML value is not valid UTF-8")
	}
	request, err := encodeRequest(struct {
		Op    string `json:"op"`
		Value string `json:"value"`
	}{Op: "withoutHTMLComments", Value: value})
	if err != nil {
		return HTMLCommentResult{}, err
	}
	text, err := e.call(ctx, request)
	if err != nil {
		return HTMLCommentResult{}, err
	}
	got, err := decodeAnswer(text)
	if err != nil {
		return HTMLCommentResult{}, err
	}
	if got.Value == nil || got.ScanWork == nil {
		return HTMLCommentResult{}, errors.New("mdengine: an HTML transform answered no value or work count")
	}
	return HTMLCommentResult{Value: *got.Value, ScanWork: *got.ScanWork}, nil
}

func (e *Engine) TableCodePipes(ctx context.Context, doc json.RawMessage) ([]TableCodePipeFact, error) {
	defer trace.StartRegion(ctx, callTableCodePipes).End()
	r := writeRequest{Op: "tableCodePipes", Doc: doc}
	request, err := r.marshal()
	if err != nil {
		return nil, err
	}
	text, err := e.call(ctx, request)
	if err != nil {
		return nil, err
	}
	got, err := decodeAnswer(text)
	if err != nil {
		return nil, err
	}
	if got.TableCodePipes == nil {
		return nil, errors.New("mdengine: a table code read answered no facts")
	}
	return *got.TableCodePipes, nil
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

type readRequest struct {
	Op       string     `json:"op"`
	Markdown string     `json:"markdown"`
	Policy   ReadPolicy `json:"policy"`
	Syntax   bool       `json:"syntax,omitempty"`
}

// encodeRequest encodes value as JSON without escaping `<`, `>` or `&`: the engine reads the
// request with JSON.parse rather than embedding it in HTML, so HTML escaping would expand markup
// sixfold without changing what the engine reads.
func encodeRequest(value any) ([]byte, error) {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n")), nil
}

type writeRequest struct {
	Op                   string          `json:"op"`
	Doc                  json.RawMessage `json:"doc"`
	Ceiling              int             `json:"ceiling,omitempty"`
	Cap                  int             `json:"cap,omitempty"`
	InlineCodeFenceWidth int             `json:"inlineCodeFenceWidth,omitempty"`
}

// Reformatting an already encoded document through json.Marshal allocates several times its
// size. Copy it once when no compaction or escaping can change its bytes.
func (r writeRequest) marshal() ([]byte, error) {
	if (r.Op != "write" && r.Op != "tableCodePipes") || !compactAsMarshaled(r.Doc) {
		return json.Marshal(r)
	}
	size := len(`{"op":"","doc":}`) + len(r.Op) + len(r.Doc)
	if r.Ceiling != 0 {
		size += len(`,"ceiling":`) + 20
	}
	if r.Cap != 0 {
		size += len(`,"cap":`) + 20
	}
	if r.InlineCodeFenceWidth != 0 {
		size += len(`,"inlineCodeFenceWidth":`) + 20
	}
	request := make([]byte, 0, size)
	request = append(request, `{"op":"`...)
	request = append(request, r.Op...)
	request = append(request, `","doc":`...)
	request = append(request, r.Doc...)
	if r.Ceiling != 0 {
		request = append(request, `,"ceiling":`...)
		request = strconv.AppendInt(request, int64(r.Ceiling), 10)
	}
	if r.Cap != 0 {
		request = append(request, `,"cap":`...)
		request = strconv.AppendInt(request, int64(r.Cap), 10)
	}
	if r.InlineCodeFenceWidth != 0 {
		request = append(request, `,"inlineCodeFenceWidth":`...)
		request = strconv.AppendInt(request, int64(r.InlineCodeFenceWidth), 10)
	}
	return append(request, '}'), nil
}

func compactAsMarshaled(doc json.RawMessage) bool {
	if !utf8.Valid(doc) || !json.Valid(doc) {
		return false
	}
	inString, depth := false, 0
	for index := 0; index < len(doc); index++ {
		switch doc[index] {
		case '<', '>', '&':
			return false
		case 0xE2:
			if index+2 < len(doc) && doc[index+1] == 0x80 && (doc[index+2] == 0xA8 || doc[index+2] == 0xA9) {
				return false
			}
		case '"':
			inString = !inString
		case '\\':
			index++
		case ' ', '\t', '\n', '\r':
			if !inString {
				return false
			}
		case '{', '[':
			if !inString {
				depth++
				// The request's outer object also counts toward encoding/json's depth limit.
				if depth >= 10_000 {
					return false
				}
			}
		case '}', ']':
			if !inString {
				depth--
			}
		}
	}
	return true
}

type writeAttributesRequest struct {
	Op         string             `json:"op"`
	Name       string             `json:"name"`
	Attributes []WrittenAttribute `json:"attributes"`
}

// answer is any answer of the engine (packages/proof-editor/src/engine-host.ts, EngineAnswer).
type answer struct {
	Doc      json.RawMessage `json:"doc"`
	Markdown *string         `json:"markdown"`
	// Attributes is an attributes write's answer (WriteAttributes).
	Attributes     *string              `json:"attributes"`
	Value          *string              `json:"value"`
	ScanWork       *uint64              `json:"scanWork"`
	TableCodePipes *[]TableCodePipeFact `json:"tableCodePipes"`
	Blocks         []BlockSpan          `json:"blocks"`
	Syntax         *SyntaxNode          `json:"syntax"`
	AskBlocks      []AskBlock           `json:"askBlocks"`
	Elements       int                  `json:"elements"`
	GuardNodes     int                  `json:"guardNodes"`
	Refusal        *Refusal             `json:"refusal"`
	Error          *ScriptError         `json:"error"`
}

// decodeAnswer reads the engine's answer, or the refusal or the error it answers.
func decodeAnswer(text string) (answer, error) {
	var got answer
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		return answer{}, fmt.Errorf("mdengine: the engine answered no JSON: %w", err)
	}
	switch {
	case got.Refusal != nil:
		return answer{}, got.Refusal
	case got.Error != nil:
		return answer{}, got.Error
	}
	return got, nil
}

// call runs one request in an isolate and answers the engine's answer. An isolate whose call
// failed is disposed of rather than kept: a call stopped at a limit leaves the engine's state
// where it stopped, and a throw out of the engine is a defect.
func (e *Engine) call(ctx context.Context, request []byte) (string, error) {
	e.calls.Add(1)
	if err := ctx.Err(); err != nil {
		return "", err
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

// cageBytes is the heap every isolate of the process shares. v8go's V8 compresses pointers and
// places each isolate in one group, whose heaps together cannot pass 4 GiB
// (deps/include/v8-isolate.h, IsolateGroup), and a page V8 cannot place there ends the process in
// whichever isolate asks for it. Four isolates of DefaultHeapLimit, each reading past it at once,
// held at most 3,464 MiB of the cage and each answered ErrMemoryLimit; five ended the process.
const cageBytes = 4 << 30

// cage is what remains of cageBytes once each isolate, of any engine, has taken its HeapLimit.
var cage = &heapRoom{free: cageBytes, freed: make(chan struct{})}

type heapRoom struct {
	mu   sync.Mutex
	free uint64
	// freed is closed, and replaced, whenever room is given back.
	freed chan struct{}
}

// take takes bytes of room where they remain, or answers a channel closed once room is given back.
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

// acquire takes an idle isolate, or makes one where fewer than Config.Instances exist and the cage
// holds another HeapLimit, or waits for either.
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
			if room, freed = cage.take(e.config.HeapLimit); room {
				inst, err := e.newInstance()
				if err != nil {
					cage.give(e.config.HeapLimit)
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

// release hands inst back to the pool, or disposes of it where it is broken or the engine closed.
func (e *Engine) release(inst *instance, broken bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if broken || e.closed {
		e.discard(inst)
		return
	}
	e.idle <- inst
}

// discard disposes of inst, and gives back its slot and its room in the cage.
func (e *Engine) discard(inst *instance) {
	inst.dispose()
	cage.give(e.config.HeapLimit)
	<-e.slots
}

// instance is one isolate that has loaded the bundle.
type instance struct {
	iso *v8.Isolate
	ctx *v8.Context
	// engine is the bundle's `dispatchEngine`, and installFn, readyFn and callFn its members.
	engine                     *v8.Object
	installFn, readyFn, callFn *v8.Function
	// script is the bundle as this isolate compiled it, whose code cache the engine keeps.
	script  *v8.UnboundScript
	version int
}

// newInstance makes an isolate, loads the bundle into it through the code cache once one exists,
// and installs the block schema installed last.
func (e *Engine) newInstance() (*instance, error) {
	e.mu.Lock()
	cache, schema, version := e.cache, e.schema, e.version
	e.mu.Unlock()

	iso := v8.NewIsolate(v8.WithResourceConstraints(0, e.config.HeapLimit))
	inst := &instance{iso: iso, ctx: v8.NewContext(iso)}
	err := inst.load(cache)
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

// install installs schema into inst, and keeps inst's code cache where no isolate has yet once its
// engine is built, so the cache holds the functions the build compiled.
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

// load compiles the bundle, through cache where it is not nil, and runs it.
func (inst *instance) load(cache *v8.CompilerCachedData) error {
	options := v8.CompileOptions{}
	if cache != nil {
		// A copy: V8 writes whether it rejected the cache into the struct.
		options.CachedData = &v8.CompilerCachedData{Bytes: cache.Bytes}
	}
	script, err := inst.iso.CompileUnboundScript(bundle, "engine.js", options)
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

// bind finds `dispatchEngine` and its members.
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

// install installs schema, runs the microtasks that build the engine, and checks it is built.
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

// run calls the engine with request on this goroutine's thread, held for the call, under the
// limits: the watchdog stops the call once the thread's CPU time passes limit or ctx ends, and V8
// stops it once the heap passes the isolate's limit.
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
	return result.String(), nil
}

func (inst *instance) dispose() {
	inst.ctx.Close()
	inst.iso.Dispose()
}

// watchdog stops one call: it terminates the isolate's JavaScript once the calling thread's CPU
// time passes the limit, or once the call's context ends, and never after the call returned.
type watchdog struct {
	mu      sync.Mutex
	running bool
	cause   error
	timer   *time.Timer
	release func() bool
}

// startWatchdog watches the call about to run on this thread, which the caller holds.
func startWatchdog(ctx context.Context, iso *v8.Isolate, limit time.Duration) *watchdog {
	spent := threadCPUTime()
	w := &watchdog{running: true}
	w.mu.Lock()
	defer w.mu.Unlock()
	// The CPU time cannot pass the limit before as much wall time has passed, so the watchdog
	// reads the clock then, and again as late as the time left allows.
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

// stop ends the watch, and answers why it stopped the call, or nil.
func (w *watchdog) stop() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.running = false
	w.timer.Stop()
	w.release()
	return w.cause
}
