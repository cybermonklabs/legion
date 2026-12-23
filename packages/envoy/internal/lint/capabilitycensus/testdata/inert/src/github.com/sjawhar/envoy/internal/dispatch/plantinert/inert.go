// Package plantinert stands in for a package beside api whose calls through func values run
// nothing a rule reads, which the census reads from its summary.
package plantinert

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"
)

var errStale = errors.New("stale")

// Bounded calls a context's cancel function, the result of a call outside the module.
func Bounded(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	return ctx.Err()
}

type watch struct{ stop context.CancelFunc }

// Watched calls through a field that holds a cancel function, stored from the call that gives it.
func Watched(ctx context.Context) error {
	w := &watch{}
	ctx, w.stop = context.WithCancel(ctx)
	w.stop()
	return ctx.Err()
}

// Clock reads the time through a field that only time.Now is written to.
type Clock struct{ now func() time.Time }

func NewClock() *Clock { return &Clock{now: time.Now} }

func (c *Clock) Stale(at time.Time) error {
	if c.now().Before(at) {
		return errStale
	}
	return nil
}

// Since calls its parameter, which Late passes time.Now, a function outside the module.
func Since(now func() time.Time, at time.Time) bool { return now().After(at) }

func Late(at time.Time) bool { return Since(time.Now, at) }

type order struct{ less func(a, b string) bool }

// Ordered calls through a field that holds a literal the summary keeps none of.
func Ordered(a, b string) bool {
	o := order{less: func(a, b string) bool { return a < b }}
	return o.less(a, b)
}

// Depth calls a literal that calls itself through the variable it is assigned to.
func Depth(names []string) int {
	var depth func(rest []string) int
	depth = func(rest []string) int {
		if len(rest) == 0 {
			return 0
		}
		return 1 + depth(rest[1:])
	}
	return depth(names)
}

// Names calls a local function literal that runs nothing a rule reads.
func Names(names []string) error {
	var kept []string
	add := func(name string) { kept = append(kept, name) }
	for _, name := range names {
		add(name)
	}
	if len(kept) == 0 {
		return errStale
	}
	return nil
}

// Each calls its parameter, which its one caller passes a literal that runs nothing a rule reads.
func Each(names []string, yield func(string) bool) bool {
	for _, name := range names {
		if !yield(name) {
			return false
		}
	}
	return true
}

func Count(names []string) int {
	count := 0
	Each(names, func(string) bool {
		count++
		return true
	})
	return count
}

type relay struct{ stop context.CancelFunc }

// Relayed calls through a field that holds the cancel function a local copied into it.
func Relayed(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	r := &relay{stop: cancel}
	r.stop()
	return ctx.Err()
}

// options are what a Client is built with: hook is a test seam, which only the package's test file
// sets.
type options struct{ hook func() }

// Client holds the options' hook, copied, and other, a test seam whose setter only plantrig, a
// package only api's tests import, calls.
type Client struct {
	hook  func()
	other func()
}

func Options() options { return options{} }

func NewClient(o options) *Client { return &Client{hook: o.hook} }

func (c *Client) SetOtherForTest(f func()) { c.other = f }

// Run calls the hook copied from the options and the other hook.
func (c *Client) Run() error {
	if c.hook != nil {
		c.hook()
	}
	if c.other != nil {
		c.other()
	}
	return errStale
}

// Gate holds open, which the census table names a test seam, though Wire, no test, calls its
// setter: the census reports the entry.
type Gate struct{ open func() }

func (g *Gate) SetOpenForTest(f func()) { g.open = f }

func Wire(g *Gate) { g.SetOpenForTest(func() {}) }

func (g *Gate) Pass() error {
	if g.open != nil {
		g.open()
	}
	return errStale
}

// Earliest calls an instantiation of a generic function in place, which names the function.
func Earliest(names []string) bool {
	_, ok := first[string](names, func(string) bool { return true })
	return ok
}

func first[T any](items []T, keep func(T) bool) (T, bool) {
	for _, item := range items {
		if keep(item) {
			return item, true
		}
	}
	var zero T
	return zero, false
}

// Timeouts arms a context's deadline; realTimeouts, the one type of the module that implements it,
// arms context's own.
type Timeouts interface {
	WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)
}

type realTimeouts struct{}

func (realTimeouts) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, d)
}

func NewTimeouts() Timeouts { return realTimeouts{} }

func withShownTimeout(c Timeouts, ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	clocked, cancel := c.WithTimeout(ctx, d)
	return clocked, cancel
}

// Timed calls the cancel function a deadline the clock interface arms gives back.
func Timed(ctx context.Context, c Timeouts) error {
	ctx, cancel := withShownTimeout(c, ctx, time.Second)
	defer cancel()
	return ctx.Err()
}

type timeoutsKey struct{}

// heldTimeouts is the value WithTimeouts stores: a struct, so no assertion of a context's value
// names the Timeouts interface, which would let a value of any type be one.
type heldTimeouts struct{ timeouts Timeouts }

func WithTimeouts(ctx context.Context, t Timeouts) context.Context {
	return context.WithValue(ctx, timeoutsKey{}, heldTimeouts{timeouts: t})
}

// TimedFrom is Timed with the Timeouts ctx carries.
func TimedFrom(ctx context.Context) error {
	if held, ok := ctx.Value(timeoutsKey{}).(heldTimeouts); ok && held.timeouts != nil {
		return Timed(ctx, held.timeouts)
	}
	return nil
}

// Hook runs the check its constructor's parameter stored; every call of NewHook passes a named
// function, directly or through HookOf's parameter, so each walk follows the field to them.
type Hook struct{ check func(string) error }

func NewHook(check func(string) error) *Hook { return &Hook{check: check} }

func HookOf(check func(string) error) *Hook { return NewHook(check) }

func (h *Hook) Run(state string) error { return h.check(state) }

// Probe runs the check its constructor's parameter stored; a call of NewProbe passes a map's
// element, which no walk can read, so the call through the field reports.
type Probe struct{ check func(string) error }

func NewProbe(check func(string) error) *Probe { return &Probe{check: check} }

func (p *Probe) Run(state string) error { return p.check(state) }

// source replays what it holds through each.
type source func(each func(string) error) error

// loadWith runs use with a source of its own, and Loaded's literal passes that source on to
// through, which calls it: a call through a parameter runs what the call the walk came through
// passes there.
func loadWith(use func(head int, updates source) error) error {
	return use(1, func(each func(string) error) error { return each("x") })
}

func Loaded() error {
	return loadWith(func(head int, updates source) error {
		return through(head, updates)
	})
}

func through(head int, updates source) error {
	return updates(func(string) error { return nil })
}

// RunAll runs each check its variadic parameter is given; RunSpread spreads a local slice of
// literals into it, and RunPassed spreads its own variadic parameter.
func RunAll(state string, checks ...func(string) error) error {
	for _, check := range checks {
		if err := check(state); err != nil {
			return err
		}
	}
	return nil
}

func RunSpread(state string) error {
	checks := []func(string) error{func(string) error { return nil }}
	checks = append(checks, func(string) error { return nil })
	return RunAll(state, checks...)
}

func RunPassed(state string, checks ...func(string) error) error {
	return RunAll(state, checks...)
}

// Bells keeps the hooks Add appends, and Ring runs a copy of them.
type Bells struct{ hooks []func() }

func (b *Bells) Add(hook func()) { b.hooks = append(b.hooks, hook) }

func (b *Bells) Ring() {
	for _, hook := range slices.Clone(b.hooks) {
		hook()
	}
}

// CheckEach runs each check its variadic parameter is given; a call passes it a type assertion's
// value after a named function, so the call through check reports.
func CheckEach(state string, checks ...func(string) error) error {
	for _, check := range checks {
		if err := check(state); err != nil {
			return err
		}
	}
	return nil
}

// Ticker's Tick is a field only main stores, which the census's table names.
type Ticker struct{ Tick func() string }

func (t Ticker) Ticked() string { return t.Tick() }

// onceBounded holds what sync.OnceValue makes of a literal, which a call of it runs.
var onceBounded = sync.OnceValue(func() error { return Bounded(context.Background()) })

func OnceBounded() error { return onceBounded() }

// shaper's method has an unexported name, which only plantinert's own types implement, though
// Shaped's assertion takes its value from any; square's runs nothing a rule reads.
type shaper interface {
	shape() bool
}

type square struct{}

func (square) shape() bool { return true }

func Shaped(ctx context.Context, value any) error {
	if s, ok := value.(shaper); ok && s.shape() {
		return nil
	}
	return Bounded(ctx)
}

// Pinger's method has an exported name, so a type package api's program does not hold could
// implement it, and Pinged's assertion takes its value from any: Census.Implementers lists its
// types.
type Pinger interface {
	Ping() error
}

func Pinged(ctx context.Context, value any) error {
	if p, ok := value.(Pinger); ok && p.Ping() == nil {
		return nil
	}
	return Bounded(ctx)
}

// Fanout's Subscribe, a method of a generic type, answers the function that cancels the
// subscription, which runs nothing a rule reads.
type Fanout[T any] struct {
	mu      sync.Mutex
	waiting []chan T
}

func (f *Fanout[T]) Subscribe() (<-chan T, func()) {
	ch := make(chan T, 1)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.waiting = append(f.waiting, ch)
	return ch, func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.waiting = nil
	}
}

// Pager runs each page's ask through the retry NewPager stores.
type Pager struct{ retry func(ask func()) }

func NewPager(retry func(ask func())) *Pager { return &Pager{retry: retry} }

func (p *Pager) Page() { p.retry(func() {}) }

// AllOf answers a literal that runs each function its variadic parameter holds, which the literal
// captures: each element is read at every call of AllOf.
func AllOf(fns ...func()) func() {
	return func() {
		for _, fn := range fns {
			fn()
		}
	}
}

// RunSteps runs, from a literal, each step a slice it makes and appends to holds.
func RunSteps() {
	steps := make([]func(), 0, 1)
	steps = append(steps, Step)
	run := func() {
		for _, step := range steps {
			step()
		}
	}
	run()
}

// RunIndexed runs each step of a slice it writes an element of by its index, which the census
// reads no element of.
func RunIndexed() {
	steps := make([]func(), 1)
	steps[0] = Step
	for _, step := range steps {
		step()
	}
}

func Step() {}

// Queue runs, in Run, each step Add stored on it, as a transaction's write queue does.
type Queue struct{ steps []func() error }

func (q *Queue) Add(step func() error) { q.steps = append(q.steps, step) }

func (q *Queue) Run() error {
	for _, step := range q.steps {
		if err := step(); err != nil {
			return err
		}
	}
	return nil
}

// gatedStep is what Gated sets: a literal that runs Gated's parameter. No call of the program runs
// Gated, so there the literal's call of that parameter runs nothing.
var gatedStep func() error

// Gated sets gatedStep; only a test would call it.
func Gated(converted func(error)) {
	gatedStep = func() error {
		converted(nil)
		return nil
	}
}

// initStep is what initGated sets as the package initializes: a literal that runs what the
// initializer passes, an element of initSteps, which no store writes, so it runs nothing.
var initStep func() error

var initSteps = map[string]func(){}

var _ = initGated(initSteps["closed"])

func initGated(step func()) bool {
	initStep = func() error {
		step()
		return nil
	}
	return true
}

// resultStep holds the literal stepOf returns, the result of a call the package's initialization
// makes; the literal runs an element of initSteps.
var resultStep = stepOf("closed")

func stepOf(state string) func() error {
	return func() error {
		initSteps[state]()
		return nil
	}
}

// quietStep holds the literal quietStepOf returns, the result of a call the package's
// initialization makes; the literal runs nothing.
var quietStep = quietStepOf()

func quietStepOf() func() error { return func() error { return nil } }

// RunGated runs gatedStep, initStep, quietStep and resultStep, and Spent, Stopped, RunValve and
// RunNamed.
func RunGated() error {
	Spent()
	Stopped(context.Background())
	RunNamed()
	if err := RunValve(); err != nil {
		return err
	}
	if gatedStep != nil {
		if err := gatedStep(); err != nil {
			return err
		}
	}
	if err := initStep(); err != nil {
		return err
	}
	if err := quietStep(); err != nil {
		return err
	}
	return resultStep()
}

// Arm bounds one call, as a context's WithTimeout does; or answers fallback where there is no arm.
type Arm func(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)

func (a Arm) or(fallback Arm) Arm {
	if a == nil {
		return fallback
	}
	return a
}

// armOptions' arm is a test seam: only WithArm sets it, and no function of the program calls that.
type armOptions struct{ arm Arm }

func (o *armOptions) WithArm(arm Arm) { o.arm = arm }

var armed armOptions

// Attempt calls the cancel function a call through or's result gives: the test seam's, or
// context.WithTimeout's, which runs only what its arguments can.
func Attempt(ctx context.Context) error {
	ctx, cancel := armed.arm.or(context.WithTimeout)(ctx, time.Second)
	defer cancel()
	return ctx.Err()
}

type armedTransport struct{ arm Arm }

func newArmedTransport(arm Arm) armedTransport { return armedTransport{arm: arm} }

// heldCancel keeps the cancel function a call through armedTransport's arm gives.
type heldCancel struct{ cancel context.CancelFunc }

func (t armedTransport) hold(ctx context.Context) *heldCancel {
	_, cancel := t.arm(ctx, time.Second)
	return &heldCancel{cancel: cancel}
}

func (h *heldCancel) release() { h.cancel() }

// Released calls the cancel function heldCancel keeps: what a call through a field gives, which
// holds the test seam or a Timeouts' method value, realTimeouts.WithTimeout's, whose cancel is
// context's.
func Released(ctx context.Context) error {
	newArmedTransport(armed.arm.or(NewTimeouts().WithTimeout)).hold(ctx).release()
	return nil
}

// loadTwice runs use with a source that replays nothing, then with replayed's literal: the walk
// reads foldAll's call through its parameter at the first call before it meets the second.
func loadTwice(use func(updates source) error) error {
	if err := use(func(func(string) error) error { return nil }); err != nil {
		return err
	}
	return use(replayed([]string{"x"}))
}

// replayed replays updates through each.
func replayed(updates []string) source {
	return func(each func(string) error) error {
		for _, update := range updates {
			if err := each(update); err != nil {
				return err
			}
		}
		return nil
	}
}

// LoadedTwice folds what loadTwice hands its literal, each source in turn.
func LoadedTwice() error {
	return loadTwice(func(updates source) error { return foldAll(updates) })
}

func foldAll(updates source) error {
	return updates(func(string) error { return nil })
}

// boxContext is a context of a generic type of the module whose Value runs step, a field no
// non-test file stores: the cancel function of a call outside the module given a context runs it.
type boxContext[T any] struct {
	context.Context
	step func()
	held T
}

func (b boxContext[T]) Value(key any) any {
	b.step()
	return b.Context.Value(key)
}

// Settings runs, in Apply, the option Init stores: what allSteps answers, a literal that runs each
// step its variadic parameter holds. The literal Dial holds passes allSteps its own parameter,
// which is read at each run of the literal Dial's summary follows: its own call, and connectFirst's
// call through the parameter Dial hands it to.
type Settings struct{ option func() }

func (s *Settings) Init() { s.option = allSteps(Step) }

func (s *Settings) Apply() { s.option() }

func allSteps(steps ...func()) func() {
	return func() {
		for _, step := range steps {
			step()
		}
	}
}

func Dial() {
	dial := func(first func()) { allSteps(Step, first)() }
	connectFirst(dial)
	dial(nil)
}

func connectFirst(dial func(first func())) { dial(Step) }

// Hold is Settings with a literal Held hands to keep, which stores the parameter: no reading
// follows each run of the literal, so holdSteps' call through its parameter reports.
type Hold struct{ option func() }

func (h *Hold) Init() { h.option = holdSteps(Step) }

func (h *Hold) Run() { h.option() }

func holdSteps(steps ...func()) func() {
	return func() {
		for _, step := range steps {
			step()
		}
	}
}

var kept func(first func())

func Held() {
	dial := func(first func()) { holdSteps(Step, first)() }
	keep(dial)
}

func keep(dial func(first func())) { kept = dial }

// Mark visits the names it holds. Anchored ranges over what Strings answers, so the literal
// nameStrings answers runs the loop body as its yield parameter, which valueStrings calls.
type Mark struct{ names []string }

// seq is an iterator over strings, as iter.Seq[string] is.
type seq func(yield func(string) bool)

func (m Mark) Strings() seq { return nameStrings(m.names) }

func nameStrings(names []string) seq {
	return func(yield func(string) bool) {
		for _, name := range names {
			if !valueStrings(name, yield) {
				return
			}
		}
	}
}

func valueStrings(value string, yield func(string) bool) bool { return yield(value) }

func Anchored(m Mark) int {
	length := 0
	for value := range m.Strings() {
		length += len(value)
	}
	return length
}

// Hub runs, in Notify, each handler Handle appends to the slice a map field holds for a channel.
type Hub struct{ handlers map[string][]func(string) }

func (h *Hub) Handle(channel string, onNotify func(string)) {
	if h.handlers == nil {
		h.handlers = map[string][]func(string){}
	}
	h.handlers[channel] = append(h.handlers[channel], onNotify)
}

func (h *Hub) Notify(channel, payload string) {
	for _, handler := range h.handlers[channel] {
		handler(payload)
	}
}

// Viewers runs, in Publish, each viewer Subscribe writes into the map a map field holds for a
// session, through a local it reads that map into or stores it from.
type Viewers struct {
	viewers map[string]map[int]func(string)
}

func NewViewers() *Viewers { return &Viewers{viewers: make(map[string]map[int]func(string))} }

func (v *Viewers) Subscribe(session string, id int, deliver func(string)) {
	viewers, found := v.viewers[session]
	if !found {
		viewers = make(map[int]func(string))
		v.viewers[session] = viewers
	}
	viewers[id] = deliver
}

func (v *Viewers) Publish(session, frame string) {
	delivers := make([]func(string), 0, len(v.viewers[session]))
	for _, deliver := range v.viewers[session] {
		delivers = append(delivers, deliver)
	}
	for _, deliver := range delivers {
		deliver(frame)
	}
}

// Board is Viewers with Adopt, which hands a session's map to fill, whose write of an element is
// not the field's: Show's call reports.
type Board struct {
	pins map[string]map[int]func(string)
}

func (b *Board) Pin(board string, id int, pin func(string)) {
	pins, found := b.pins[board]
	if !found {
		pins = make(map[int]func(string))
		b.pins[board] = pins
	}
	pins[id] = pin
}

func (b *Board) Adopt(board string, pin func(string)) { fill(b.pins[board], pin) }

func fill(pins map[int]func(string), pin func(string)) { pins[0] = pin }

func (b *Board) Show(board, frame string) {
	for _, pin := range b.pins[board] {
		pin(frame)
	}
}

// Tones rings, in Each, a tone no non-test file stores. Toll ranges over Each as a method value,
// which runs Each with the loop body as its yield, so Each's call of ring reports.
type Tones struct{ ring func() }

func (t Tones) Each(yield func(string) bool) {
	t.ring()
	yield("tone")
}

func Toll(t Tones) {
	for range t.Each {
	}
}
