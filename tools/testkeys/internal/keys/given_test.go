package keys

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

const taker = `package third

import (
	"context"
	"reflect"
	"testing"
)

type TestingT interface {
	Errorf(format string, args ...any)
	FailNow()
}

type Cfg struct{ T *testing.T }

type Ring struct {
	Next *Link
	T    *testing.T
}

type Link struct{ Ring *Ring }

func ByLink(l Link) { take(l.Ring.T) }

func (c Cfg) Check() { take(c.T) }

func (c Cfg) Name() string { return "" }

type Checker struct{}

func (Checker) Check(t *testing.T) { take(t) }

var Hook *testing.T

var Checks = []func(t *testing.T){take}

func take(t *testing.T) { t.Run("taken", func(t *testing.T) {}) }

func Suite(t *testing.T) { take(t) }

func Make() func(t *testing.T) { return take }

func FromHook() { take(Hook) }

func ByStruct(c Cfg) { take(c.T) }

func ByPointer(c *Cfg) { take(c.T) }

func BySlice(ts []*testing.T) { take(ts[0]) }

func ByMap(m map[string]*testing.T) { take(m["t"]) }

func ByChan(c chan *testing.T) { take(<-c) }

func ByFunc(f func() *testing.T) { take(f()) }

func ByRun(run func(name string, f func(t *testing.T)) bool) { run("taken", func(t *testing.T) {}) }

func ByCallback(fill func(c *Cfg)) {
	var c Cfg
	fill(&c)
	take(c.T)
}

func ByAny(v any) {
	switch v := v.(type) {
	case interface{ Run(name string, f func(t *testing.T)) bool }:
		v.Run("taken", func(t *testing.T) {})
	case interface{ Test() *testing.T }:
		take(v.Test())
	case []any:
		ByAny(v[0])
	case func() any:
		ByAny(v())
	}
}

func Equal(t TestingT, want, got int) {
	if want != got {
		t.Errorf("%d is not %d", got, want)
	}
}

func Eventually(f func() bool) { f() }

func Serve(s interface{ Serve() }) { s.Serve() }

func IsAny(v any) bool {
	ByAny(v)
	return true
}

type Heap struct{}

func (Heap) Len() int { return 0 }

func (Heap) Less(i, j int) bool { return false }

func (Heap) Swap(i, j int) {}

func (Heap) Push(v any) { ByAny(v) }

func (Heap) Pop() any { return nil }

func G[T TestingT](t T) {
	if r, ok := any(t).(*testing.T); ok {
		take(r)
	}
}

func NewAny() any { return Checker{} }

func FuncAny() any { return Suite }

func Items() func(yield func(v any) bool) { return func(yield func(v any) bool) { yield(Suite) } }

var channels = map[string]chan func() *testing.T{}

func Register(name string, c chan func() *testing.T) { channels[name] = c }

func Drain(name string) { take((<-channels[name])()) }

var kept *Ring

func Keep(r *Ring) { kept = r }

func DrainKept() { take(kept.T) }

func Maker() any { return Make }

type getter struct{}

func (getter) Get() func(*testing.T) { return take }

func Getter() any { return getter{} }

func PtrFunc() any { f := take; return &f }

type setupError struct{}

func (setupError) Error() string { return "" }

func (setupError) Setup(t *testing.T) { take(t) }

func Err() error { return setupError{} }

type Key struct{}

func FromContext(ctx context.Context) { take(ctx.Value(Key{}).(*testing.T)) }

func Dig(v any) { take(*(**testing.T)(reflect.ValueOf(v).UnsafePointer())) }
`

// plainPackage is code of another module that does not import testing, so it can call Run by a type
// parameter alone.
const plainPackage = `package plain

import (
	"context"
	"reflect"
)

type Pair[K, V any] struct {
	k K
	v V
	F func(K, V) bool
}

func Of[K, V any](k K, v V) Pair[K, V] { return Pair[K, V]{k: k, v: v} }

func (p Pair[K, V]) Do(k K, v V) { p.F(k, v) }

func (p Pair[K, V]) Each(f func(K, V) bool) { f(p.k, p.v) }

func Call[R interface{ Run(string, F) bool }, F any](r R, f F) { r.Run("taken", f) }

func All[S ~[]func(K, V) bool, K, V any](fs S, k K, v V) {
	for _, f := range fs {
		f(k, v)
	}
}

type Doer[K, V any] struct{ F func(K, V) bool }

func (d Doer[K, V]) Do(k K, v V) { d.F(k, v) }

func Asks[T any](v T) {
	if r, ok := any(v).(interface{ Run(string, func(T)) bool }); ok {
		r.Run("taken", func(T) {})
	}
}

func AsksElem[E any](v *E) {
	if r, ok := any(v).(interface{ Run(string, func(*E)) bool }); ok {
		r.Run("taken", func(*E) {})
	}
}

func UseGet[N, B, R any, T interface{ Get() func(N, B) R }](x T, n N, b B) R { return x.Get()(n, b) }

func Chan[N, B, R any](n N, b B) (chan<- func(N, B) R, func()) {
	c := make(chan func(N, B) R, 1)
	return c, func() { (<-c)(n, b) }
}

func Slot[N, B, R any](n N, b B) (*func(N, B) R, func()) {
	f := new(func(N, B) R)
	return f, func() { (*f)(n, b) }
}

func Reflect(f, n, b any) { reflect.ValueOf(f).Call([]reflect.Value{reflect.ValueOf(n), reflect.ValueOf(b)}) }

func Start[R interface{ Run(ctx context.Context) error }](r R) error { return r.Run(context.Background()) }

func Call3[A, N, B, R any](f func(A, N, B) R, a A, n N, b B) R { return f(a, n, b) }
`

// farPackage names Run only by the generic types of a second package, which does not import testing
// either.
const farPackage = `package far

import "example.com/third/iface"

func Asks[T any](v T) {
	if r, ok := any(v).(interface{ iface.Runner[T] }); ok {
		r.Run("taken", func(T) {})
	}
}

func AsksAlias[T any](v T) {
	if r, ok := any(v).(iface.Alias[T]); ok {
		r.Run("taken", func(T) {})
	}
}
`

const ifacePackage = `package iface

type Runner[T any] interface{ Run(name string, f func(T)) bool }

type Alias[T any] = interface{ Run(name string, f func(T)) bool }

type Runs[N, B, R any] interface{ Run(N, B) R }
`

// takers holds the ways in which a test can reach the code of another module. The body of each is
// that of a test whose name is its key, with a subtest beside it.
var takers = map[string]string{
	"Direct":        `third.Suite(t)`,
	"Struct":        `third.ByStruct(third.Cfg{T: t})`,
	"StructByName":  `c := third.Cfg{}; c.T = t; third.ByStruct(c)`,
	"Pointer":       `third.ByPointer(&third.Cfg{T: t})`,
	"PointerToKept": `c := new(third.Cfg); c.T = t; third.ByPointer(c)`,
	"Slice":         `third.BySlice([]*testing.T{t})`,
	"Append":        `var ts []*testing.T; ts = append(ts, t); third.BySlice(ts[:1])`,
	"Copy":          `ts := make([]*testing.T, 1); copy(ts, []*testing.T{t}); third.BySlice(ts)`,
	"Map":           `m := map[string]*testing.T{}; m["t"] = t; third.ByMap(m)`,
	"Channel":       `c := make(chan *testing.T, 1); c <- t; third.ByChan(c)`,
	"Closure":       `third.ByFunc(func() *testing.T { return t })`,
	"ClosureOfAny":  `third.ByAny(func() any { return t })`,
	"NamedResult":   `third.ByFunc(func() (u *testing.T) { u = t; return })`,
	"Callback":      `third.ByCallback(func(c *third.Cfg) { c.T = t })`,
	"MethodValue":   `third.ByFunc(holder{t}.Test)`,
	"RunValue":      `run := t.Run; third.ByRun(run)`,
	"Any":           `var v any = t; third.ByAny(v)`,
	"SliceOfAny":    `third.ByAny([]any{t})`,
	"Range":         `for _, v := range []any{t} { third.ByAny(v) }`,
	"Asserted":      `var v any = t; third.Suite(v.(*testing.T))`,
	"Switched":      `var v any = t; switch u := v.(type) { case *testing.T: third.Suite(u) }`,
	"Conversion":    `third.ByAny(testing.TB(t))`,
	"Receiver":      `third.Cfg{T: t}.Check()`,
	"OwnValue":      `third.ByAny(holder{t})`,
	"Embedded":      `third.ByAny(embedded{t})`,
	"Variable":      `third.Hook = t; third.FromHook()`,
	"Function":      `check := third.Suite; check(t)`,
	"FunctionTable": `for _, check := range []func(t *testing.T){third.Suite} { check(t) }`,
	"TheirTable":    `for _, check := range third.Checks { check(t) }`,
	"MadeFunction":  `third.Make()(t)`,
	"KeptFunction":  `check := third.Make(); check(t)`,
	"Interface":     `var c checker = third.Checker{}; c.Check(t)`,
	"Helper":        `helper(t)`,
	"HelperOfOne":   `outer(t)`,
	"HelperOfAny":   `helperOfAny(t)`,
	"HelperIsGiven": `runs(t, third.Suite)`,
	"HelperFills":   `var c third.Cfg; fill(&c, t); third.ByStruct(c)`,
	"HelperGives":   `third.ByStruct(give(t))`,
	"HelperAsAny":   `third.ByAny(giveAny(t))`,
	"Held":          `h := holder{t}; h.suite()`,
	"HeldByPointer": `h := hold(t); h.suite()`,
	"Shared":        `shared = t; giveShared()`,
	"InALiteral":    `func(u *testing.T) { third.Suite(u) }(t)`,
	"KeptLiteral":   `check := func(u *testing.T) { third.Suite(u) }; check(t)`,
	"Generic":       `generic(t)`,
	"Later":         `defer third.Suite(t)`,
	"Loaded":        `var m sync.Map; m.Store("t", t); v, _ := m.Load("t"); third.ByAny(v)`,
	"LoadedByOther": `registry.Store("t", t); giveLoaded(); registry.Clear()`,
	"Ranged":        `registry.Store("t", t); giveEach(); registry.Clear()`,
	"OnceValue":     `third.ByFunc(sync.OnceValue(func() *testing.T { return t }))`,
	"FieldOfAny":    `b := &box{}; b.v = t; b.give()`,
	"KeptByMethod":  `b := &box{}; b.keep(t); b.give()`,
	"LiteralOfAny":  `b := box{t}; b.give()`,
	"Interfaces":    `reflected := reflect.ValueOf(t).Interface(); third.ByAny(reflected)`,
	"Cycle":         `third.ByLink(third.Link{Ring: &third.Ring{T: t}})`,
	"Stringer":      `third.ByAny([]fmt.Stringer{holder{t}}[0])`,
	"FunctionOfAny": `f := asKey; third.ByAny(f(t))`,
	"LiteralTakes":  `f := func(v any) { third.ByAny(v) }; f(t)`,
	"MethodOfAny":   `keep := (&box{}).pass; third.ByAny(keep(t))`,
	"Variadic":      `each(t, t)`,
	"HeapInterface": `var h heap.Interface = third.Heap{}; h.Push(t)`,
	"HeapPush":      `heap.Push(third.Heap{}, t)`,
	"ContainsFunc":  `slices.ContainsFunc([]any{t}, third.IsAny)`,
	"MethodByType":  `holder.suite(holder{t})`,
	"KeptByType":    `var b box; (*box).keep(&b, t); b.give()`,
	"TheirByType":   `third.Cfg.Check(third.Cfg{T: t})`,
	"GenericValue":  `f := third.G[*testing.T]; f(t)`,
	"AssertedType":  `c := third.NewAny().(checker); c.Check(t)`,
	"SwitchedType":  `switch c := third.NewAny().(type) { case checker: c.Check(t) }`,
	"FuncOfAny":     `third.FuncAny().(func(t *testing.T))(t)`,
	"Iterator":      `for v := range third.Items() { v.(func(t *testing.T))(t) }`,
	"OtherPackage":  `apart.Func().(func(t *testing.T))(t)`,
	"GenericAs":     `as[func(t *testing.T)](third.FuncAny())(t)`,
	"GenericAsType": `as[checker](third.NewAny()).Check(t)`,
	"ReflectCall":   `reflect.ValueOf(third.NewAny()).MethodByName("Check").Call([]reflect.Value{reflect.ValueOf(t)})`,
	"FromInit":      `fromInit <- func() *testing.T { return t }; third.Drain("init")`,
	"FromMain":      `fromMain <- func() *testing.T { return t }; third.Drain("main")`,
	"FromTest":      `fromTest <- func() *testing.T { return t }; third.Drain("test")`,
	"FromVar":       `fromVar <- func() *testing.T { return t }; third.Drain("var")`,
	"FromKept":      `filled.T = t; third.DrainKept()`,
	"FromField":     `inField.ch <- func() *testing.T { return t }; third.Drain("field")`,
	"Maker":         `third.Maker().(func() func(*testing.T))()(t)`,
	"Getter":        `third.Getter().(interface{ Get() func(*testing.T) }).Get()(t)`,
	"PointerToFunc": `(*third.PtrFunc().(*func(*testing.T)))(t)`,
	"GenericPair":   `f, _ := asPair[func(*testing.T)](third.FuncAny()); f(t)`,
	"GenericInto":   `var f func(*testing.T); intoFunc(third.FuncAny(), &f); f(t)`,
	"ErrorsAs":      `var s interface { error; Setup(t *testing.T) }; if errors.As(third.Err(), &s) { s.Setup(t) }`,
	"ReflectSet":    `var f func(*testing.T); reflect.ValueOf(&f).Elem().Set(reflect.ValueOf(third.FuncAny())); f(t)`,
	"InContext":     `ctx := context.WithValue(context.Background(), third.Key{}, t); third.FromContext(ctx)`,
	"Unsafe":        `third.Dig(&hiddenTest{t})`,
	"GenericStd":    `maps.DeleteFunc(map[string]func(*testing.T){"taken": none}, t.Run)`,
	"GenericKept":   `del := maps.DeleteFunc[map[string]func(*testing.T)]; del(map[string]func(*testing.T){"taken": none}, t.Run)`,
	"GenericPairs":  `slices.EqualFunc([]string{"taken"}, []func(*testing.T){none}, t.Run)`,
	"GenericMethod": `plain.Pair[string, func(*testing.T)]{F: t.Run}.Do("taken", none)`,
	"GenericEach":   `plain.Of("taken", none).Each(t.Run)`,
	"GenericCaller": `plain.Call(t, none)`,
	"GenericList":   `plain.All([]func(string, func(*testing.T)) bool{t.Run}, "taken", none)`,
	"GenericLit":    `plain.Doer[string, func(*testing.T)]{t.Run}.Do("taken", none)`,
	"GenericAsks":   `plain.Asks(t)`,
	"GenericOfElem": `plain.AsksElem(t)`,
	"NamedSlice":    `plain.All(runList{t.Run}, "taken", none)`,
	"MethodGives":   `plain.UseGet(runHolder{t}, "taken", none)`,
	"SentRun":       `ch, wait := plain.Chan[string, func(*testing.T), bool]("taken", none); ch <- t.Run; wait()`,
	"PutRun":        `slot, call := plain.Slot[string, func(*testing.T), bool]("taken", none); *slot = t.Run; call()`,
	"ReflectedRun":  `plain.Reflect(t.Run, "taken", none)`,
	"InAClosure":    `shared = t; t.Run("x", func(t *testing.T) { giveShared() })`,
	"GivenOn":       `run := t.Run; plain.All(runList{run}, "taken", none)`,
	"GivenAsAny":    `var run any = t.Run; plain.Reflect(run, "taken", none)`,
	"GivenByRef":    `run := t.Run; ref := &run; plain.All(runList{*ref}, "taken", none)`,
	"GivenLater":    `var run func(string, func(*testing.T)) bool; run = t.Run; plain.All(runList{run}, "taken", none)`,
	"Expression":    `plain.Call3((*testing.T).Run, t, "taken", none)`,
	"ExpressionOf":  `f := (*testing.T).Run; plain.Call3(f, t, "taken", none)`,
	"OfInterface":   `plain.Call3(runner.Run, runner(t), "taken", none)`,
	"OfEmbedding":   `plain.Call3(embeds.Run, embeds{t}, "taken", none)`,
	"FarInterface":  `far.Asks(t)`,
	"FarAlias":      `far.AsksAlias(t)`,
	"FarOfOurs":     `apart.Gives(t, none)`,
	"OursGeneric":   `plain.All(runsOf[string, func(*testing.T), bool](t), "taken", none)`,
	"OursInferred":  `plain.All(runsOf(t), "taken", none)`,
	"OursOfExpr":    `plain.Call3(expressionOf[string, func(*testing.T), bool, *testing.T](), t, "taken", none)`,
	"OursFar":       `plain.All(farRunsOf[string, func(*testing.T), bool](t), "taken", none)`,
	"OursInAType":   `var f runField[string, func(*testing.T), bool, *testing.T]; f.set(t); plain.All(f.fs, "taken", none)`,
}

// keepers are uses beside another module's code that cannot register a subtest, whatever it gets.
var keepers = map[string]string{
	"Reports":     `third.Equal(t, 1, 1)`,
	"Alias":       `u := t; third.Equal(u, 1, 1)`,
	"Interfaced":  `var u third.TestingT = t; third.Equal(u, 1, 1)`,
	"Method":      `third.Eventually(func() bool { t.Log("x"); return !t.Failed() })`,
	"LogValue":    `log := t.Log; third.Eventually(func() bool { log("x"); return true })`,
	"Server":      `third.Serve(&server{t})`,
	"Quiet":       `quiet(t)`,
	"QuietHeld":   `h := quietHolder{t}; h.quiet()`,
	"QuietByType": `quietHolder.quiet(quietHolder{t: t})`,
	"Bubble":      `synctest.Test(t, func(t *testing.T) { third.Equal(t, 1, 1) })`,
	"BubbleBelow": `bubble(t)`,
	"QuietShared": `h := quietHolder{t: t}; third.Equal(h.t, 1, 1)`,
	"Asked":       `var f any = ownChecker{}; if c, ok := f.(checker); ok { c.Check(t) }`,
	"AskedAs":     `as[checker](ownChecker{}).Check(t)`,
	"ItsFuncs":    `for f := range slices.Values([]func(*testing.T){none}) { f(t) }`,
	"ItsValue":    `ctx := context.WithValue(context.Background(), third.Key{}, t); quiet(ctx.Value(third.Key{}).(*testing.T))`,
	"CalledRun":   `run := (t.Run); run("inner", none)`,
	"CallsOurs":   `callsOurs[string, func(*testing.T), bool](t, "inner", none)`,
	"OtherRun":    `plain.Start(service{})`,
	"Contains":    `slices.Contains([]*testing.T{t}, t)`,
	"InnerOnly":   `t.Run("inner", func(t *testing.T) { third.Suite(t) })`,
	"Forgotten":   `forget(t)`,
	"Reflected":   `if reflect.ValueOf(t).IsValid() { t.Log("valid") }`,
	"Printed":     `third.Equal(t, 1, min(1, len(fmt.Sprintf("%p", t))))`,
	"OwnChecker":  `var c checker = ownChecker{}; c.Check(t)`,
	"Compared":    `var u any = t; if u == any(t) { t.Log("same") }`,
	"LogsApart":   `apart.Logs(t)`,
	"OwnChannel":  `ours <- t; quiet(<-ours)`,
}

const takenHelpers = `package use

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"

	"example.com/third"
	"example.com/third/iface"
)

type holder struct{ t *testing.T }

func (h holder) Test() *testing.T { return h.t }

func (h holder) String() string { return h.t.Name() }

func (h holder) suite() { third.Suite(h.t) }

type quietHolder struct{ t *testing.T }

func (h quietHolder) quiet() { third.Equal(h.t, 1, 1) }

type embedded struct{ *testing.T }

type server struct{ t *testing.T }

type hiddenTest struct{ t *testing.T }

func (s *server) Serve() { s.t.Log("served") }

type checker interface{ Check(t *testing.T) }

var shared *testing.T

func giveShared() { third.Suite(shared) }

func hold(t *testing.T) *holder { return &holder{t: t} }

func helper(t *testing.T) { third.Suite(t) }

func outer(t *testing.T) { helper(t) }

func helperOfAny(v any) { third.ByAny(v) }

func (b *box) pass(v any) any { return v }

func each(vs ...any) { third.ByAny(vs) }

func runs(t *testing.T, check func(t *testing.T)) { check(t) }

func fill(c *third.Cfg, t *testing.T) { c.T = t }

func give(t *testing.T) third.Cfg { return third.Cfg{T: t} }

func giveAny(t *testing.T) any { return t }

func generic[T any](v T) { third.ByAny(v) }

func quiet(t *testing.T) { third.Equal(t, 1, 1) }

func bubble(t *testing.T) { synctest.Test(t, quiet) }

func as[T any](v any) T { return v.(T) }

var registry sync.Map

var others sync.Map

func giveLoaded() {
	v, _ := registry.Load("t")
	third.ByAny(v)
}

func giveEach() { registry.Range(func(_, v any) bool { third.ByAny(v); return true }) }

func forget(t *testing.T) {
	others.Store(asKey(t), 1)
	others.Range(func(k, _ any) bool { return k == asKey(t) })
	others.Delete(asKey(t))
}

func asKey(t testing.TB) any { return t }

type box struct{ v any }

func (b *box) give() { third.ByAny(b.v) }

func (b *box) keep(v any) { b.v = v }

type ownChecker struct{}

func (ownChecker) Check(t *testing.T) { t.Log("checked") }

var (
	fromInit = make(chan func() *testing.T, 1)
	fromMain = make(chan func() *testing.T, 1)
	fromTest = make(chan func() *testing.T, 1)
	fromVar  = make(chan func() *testing.T, 1)
	ours     = make(chan *testing.T, 1)
	filled   = &third.Ring{}
)

func init() { third.Register("init", fromInit) }

func TestMain(m *testing.M) {
	third.Register("main", fromMain)
	m.Run()
}

func TestARegisters(t *testing.T) {
	third.Register("test", fromTest)
	third.Keep(filled)
}

var registered = register(fromVar)

func register(c chan func() *testing.T) bool {
	third.Register("var", c)
	return true
}

func intoFunc[T any](v any, out *T) { *out = v.(T) }

func asPair[T any](v any) (T, bool) {
	out, ok := v.(T)
	return out, ok
}

type hidden struct{ ch chan func() *testing.T }

var inField = hidden{ch: make(chan func() *testing.T, 1)}

func init() { third.Register("field", inField.ch) }

func none(t *testing.T) {}

type runList []func(string, func(*testing.T)) bool

type runHolder struct{ t *testing.T }

func (h runHolder) Get() func(string, func(*testing.T)) bool { return h.t.Run }

type service struct{}

func (service) Run(ctx context.Context) error { return ctx.Err() }

type runner interface{ Run(name string, f func(*testing.T)) bool }

type embeds struct{ *testing.T }

func runsOf[N, B, R any, T interface{ Run(N, B) R }](x T) []func(N, B) R { return []func(N, B) R{x.Run} }

func expressionOf[N, B, R any, T interface{ Run(N, B) R }]() func(T, N, B) R { return T.Run }

func farRunsOf[N, B, R any, T iface.Runs[N, B, R]](x T) []func(N, B) R {
	run := x.Run
	return []func(N, B) R{run}
}

type runField[N, B, R any, T interface{ Run(N, B) R }] struct{ fs []func(N, B) R }

func (f *runField[N, B, R, T]) set(x T) { f.fs = append(f.fs, x.Run) }

func callsOurs[N, B, R any, T interface{ Run(N, B) R }](x T, n N, b B) R { return x.Run(n, b) }
`

// apartPackage is a second package of the repository's own.
const apartPackage = `package apart

import (
	"testing"

	"example.com/third"
	"example.com/third/plain"
)

func Func() any { return third.FuncAny() }

func Logs(l interface{ Logf(format string, args ...any) }) { l.Logf("logged") }

func Gives(t *testing.T, body func(*testing.T)) {
	plain.All([]func(string, func(*testing.T)) bool{t.Run}, "taken", body)
}
`

// The names beside a use of another module's code that can register a subtest have no key, whatever
// gives that code the test. A run of the package judges which case is which: only the code of the
// other module registers "taken".
func TestATestThatReachesAnotherModuleInAnyWayLeavesNoKeyBesideIt(t *testing.T) {
	t.Parallel()
	proxy := t.TempDir()
	module(t, proxy, "v1.0.0", map[string]string{"third.go": taker, "plain/plain.go": plainPackage, "far/far.go": farPackage, "iface/iface.go": ifacePackage})
	var src strings.Builder
	src.WriteString("package use\n\nimport (\n\t\"container/heap\"\n\t\"context\"\n\t\"errors\"\n\t\"fmt\"\n\t\"maps\"\n\t\"reflect\"\n\t\"slices\"\n\t\"sync\"\n\t\"testing\"\n\t\"testing/synctest\"\n\n\t\"example.com/fixture/apart\"\n\t\"example.com/third\"\n\t\"example.com/third/far\"\n\t\"example.com/third/plain\"\n)\n")
	cases := maps.Clone(takers)
	maps.Copy(cases, keepers)
	for _, name := range slices.Sorted(maps.Keys(cases)) {
		src.WriteString("\nfunc Test" + name + "(t *testing.T) {\n\t" + cases[name] + "\n\tt.Run(\"own\", func(t *testing.T) {})\n}\n")
	}
	c := newUser(t, proxy, map[string]string{"use/use.go": "package use\n", "use/helpers_test.go": takenHelpers, "use/use_test.go": src.String(), "apart/apart.go": apartPackage})
	res := c.run(engine())
	keyed, without, ran := keyedNames(res), withoutKey(res), ranNames(t, c)
	for name, body := range cases {
		own, taken := "Test"+name+"/own", slices.Contains(ran, "Test"+name+"/taken")
		if _, takes := takers[name]; takes != taken {
			t.Errorf("%s: the other module's subtest runs: %t, want %t", body, taken, takes)
		}
		if got := slices.Contains(keyed, own); got == taken {
			t.Errorf("%s: the name beside it has a key: %t, and the other module registers a subtest there: %t", body, got, taken)
		}
		if why := without[own]; taken && !strings.HasPrefix(why, "code that runs beside it ") {
			t.Errorf("%s: the name beside it has no key because %q", body, why)
		}
	}
}
