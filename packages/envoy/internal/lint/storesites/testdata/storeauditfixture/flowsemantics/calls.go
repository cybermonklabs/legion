package flowsemantics

import (
	"fmt"
	"strconv"
	"sync"

	"github.com/nats-io/nats.go"
)

type lookupFunc = func(string, ...nats.JSOpt) (*nats.StreamInfo, error)
type lookupSlice []lookupFunc

func shortCircuitAnd(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	_ = false && func() bool { lookup = js.StreamInfo; return true }()
	lookup("S")
}
func immediateWriter(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	func() { lookup = js.StreamInfo }()
	lookup("S")
}
func invokeLookup(callback lookupFunc)      { callback("S") }
func oneWrapper(callback lookupFunc) func() { return func() { callback("S") } }
func twoWrapper(callback lookupFunc, direct bool) func() {
	return func() {
		if direct {
			callback("S")
			return
		}
		invokeLookup(callback)
	}
}
func returnedOne(js nats.JetStreamContext) { run := oneWrapper(js.StreamInfo); run() }
func returnedTwo(js nats.JetStreamContext, direct bool) {
	run := twoWrapper(js.StreamInfo, direct)
	run()
}
func deferredStable(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	defer func() { lookup("S") }()
	return
}
func deferredReassigned(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	defer func() { lookup("S") }()
	lookup = js.StreamInfo
	lookup("S")
	return
}
func deferredSnapshot(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	defer func(saved lookupFunc) { saved("S") }(lookup)
	lookup = js.StreamInfo
	lookup("S")
	return
}
func invokeWriter(write func()) { write() }
func deferredWriter(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	defer func() { lookup("S") }()
	defer invokeWriter(func() { lookup = js.StreamInfo })
	lookup("S")
	return
}
func deferredLIFO(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	defer func() { lookup("S") }()
	defer invokeWriter(func() { lookup = js.StreamInfo })
	defer invokeWriter(func() { lookup = js.StreamInfo })
	lookup("S")
	return
}
func orderedGoroutine(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	release := make(chan struct{})
	done := make(chan struct{})
	go func() { <-release; lookup("S"); close(done) }()
	lookup = js.StreamInfo
	close(release)
	<-done
}
func knownCapture(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	run := func() { lookup("S") }
	lookup = js.StreamInfo
	run()
}
func copiedValue(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	copied := lookup
	lookup = js.StreamInfo
	copied("S")
	lookup("S")
}
func structWriter(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	holder := struct{ run func() }{func() { lookup = js.StreamInfo }}
	holder.run()
	lookup("S")
}
func mapWriter(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	writers := map[string]func(){"write": func() { lookup = js.StreamInfo }}
	writers["write"]()
	lookup("S")
}
func sliceWriter(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	writers := []func(){func() { lookup = js.StreamInfo }}
	writers[0]()
	lookup("S")
}
func returnedLocalWriter(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	makeWriter := func() func() { write := func() { lookup = js.StreamInfo }; return write }
	write := makeWriter()
	write()
	lookup("S")
}
func opaqueWriter(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	var once sync.Once
	once.Do(func() { lookup = js.StreamInfo })
	lookup("S")
}
func opaqueReader(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	var once sync.Once
	once.Do(func() { lookup("S") })
}
func invokeBoolean(write func(bool)) { write(true) }
func knownBoolean(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	invokeBoolean(func(enabled bool) {
		if enabled {
			lookup = js.StreamInfo
		}
	})
	lookup("S")
}
func variadicSecond(js nats.JetStreamContext) {
	run := func(callbacks ...lookupFunc) { callbacks[1]("S") }
	run(js.StreamInfo, js.StreamInfo)
}
func invokeNamedSlice(callbacks lookupSlice) { callbacks[1]("S") }
func namedSlice(js nats.JetStreamContext) {
	callbacks := lookupSlice{js.StreamInfo, js.StreamInfo}
	invokeNamedSlice(callbacks)
}
func invokeVariadic(callbacks ...lookupFunc) { callbacks[1]("S") }
func namedVariadic(js nats.JetStreamContext) {
	callbacks := lookupSlice{js.StreamInfo, js.StreamInfo}
	invokeVariadic(callbacks...)
}
func shortCircuitOr(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	_ = true || func() bool { lookup = js.StreamInfo; return false }()
	lookup("S")
}
func testedBeforeEffect(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	enabled := true
	if enabled && func() bool { enabled = false; return true }() {
		lookup = js.StreamInfo
	}
	lookup("S")
}
func pointerBoolean(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	enabled := true
	pointer := &enabled
	*pointer = false
	if enabled {
		lookup = js.StreamInfo
	}
	lookup("S")
}
func rangeBoolean(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	enabled := true
	for _, enabled = range []bool{false} {
	}
	if enabled {
		lookup = js.StreamInfo
	}
	lookup("S")
}
func changingLoop(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	for iteration := 0; ; iteration++ {
		if iteration == 0 {
			lookup = js.StreamInfo
			continue
		}
		break
	}
	lookup("S")
}
func recurse(write func(), again bool) {
	if again {
		recurse(write, false)
		return
	}
	write()
}
func recursiveWriter(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	recurse(func() { lookup = js.StreamInfo }, true)
	lookup("S")
}
func mutualFirst(write func(), again bool) {
	if again {
		mutualSecond(write, false)
		return
	}
	write()
}
func mutualSecond(write func(), again bool) {
	if again {
		mutualFirst(write, false)
		return
	}
	write()
}
func mutualWriterFirst(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	mutualFirst(func() { lookup = js.StreamInfo }, true)
	lookup("S")
}
func mutualWriterSecond(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	mutualSecond(func() { lookup = js.StreamInfo }, true)
	lookup("S")
}
func manyAlternatives(write func(), a, b, c, d, e, f, g bool) {
	if a {
		write()
	}
	if b {
		write()
	}
	if c {
		write()
	}
	if d {
		write()
	}
	if e {
		write()
	}
	if f {
		write()
	}
	if g {
		write()
	}
}
func overflowWriter(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	manyAlternatives(func() { lookup = js.StreamInfo }, true, true, true, true, true, true, true)
	lookup("S")
}
func maybeWrite(write func(), enabled bool) {
	if !enabled {
		return
	}
	write()
}
func earlyReturnTrue(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	maybeWrite(func() { lookup = js.StreamInfo }, true)
	lookup("S")
}
func earlyReturnFalse(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	maybeWrite(func() { lookup = js.StreamInfo }, false)
	lookup("S")
}
func breakBeforeWrite(write func(), stop bool) {
	for {
		if stop {
			break
		}
		write()
		break
	}
}
func breakTrue(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	breakBeforeWrite(func() { lookup = js.StreamInfo }, true)
	lookup("S")
}
func breakFalse(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	breakBeforeWrite(func() { lookup = js.StreamInfo }, false)
	lookup("S")
}
func switchWrite(write func(), enabled bool) {
	switch enabled {
	case true:
		write()
	case false:
	}
}
func switchTrue(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	switchWrite(func() { lookup = js.StreamInfo }, true)
	lookup("S")
}
func switchFalse(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	switchWrite(func() { lookup = js.StreamInfo }, false)
	lookup("S")
}
func returningOrPanicking(write func(), stop bool) {
	if stop {
		panic("stop")
	}
	write()
}
func panicNonreturn(js nats.JetStreamContext, stop bool) {
	lookup := js.StreamInfo
	returningOrPanicking(func() { lookup = js.StreamInfo }, stop)
	lookup("S")
}
func recoveringWrite(write func()) { defer func() { recover() }(); write(); panic("stop") }
func recoveredEffects(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	recoveringWrite(func() { lookup = js.StreamInfo })
	lookup("S")
}
func nilSelectDefault(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	var incoming chan lookupFunc
	select {
	case lookup = <-incoming:
	default:
	}
	lookup("S")
}
func aliasedChildWriter(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	alias := &lookup
	done := make(chan struct{})
	go func() { *alias = js.StreamInfo; close(done) }()
	<-done
	lookup("S")
}

var asyncDone chan struct{}

func immutableAsyncCapture(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	go func() { lookup("S"); close(asyncDone) }()
}

var savedBoolean *bool

func flipSavedBoolean() { *savedBoolean = !*savedBoolean }
func globalPointee(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	enabled := true
	savedBoolean = &enabled
	flipSavedBoolean()
	if enabled {
		lookup = js.StreamInfo
	}
	lookup("S")
}
func callbackBox(callback lookupFunc) *lookupFunc { return &callback }
func distinctConstructorCells(js nats.JetStreamContext) {
	initial := js.StreamInfo
	first := callbackBox(initial)
	second := callbackBox(initial)
	*first = js.StreamInfo
	(*second)("S")
}
func positive(value int) bool { return value > 0 }
func independentPredicates(js nats.JetStreamContext, first, second int) {
	lookup := js.StreamInfo
	if positive(first) && !positive(second) {
		lookup = js.StreamInfo
	}
	lookup("S")
}
func knownIndependentPredicates(js nats.JetStreamContext) { independentPredicates(js, 1, 0) }
func lastCallback(callbacks ...lookupFunc)                { callbacks[len(callbacks)-1]("S") }
func boundedSliceView(js nats.JetStreamContext) {
	callbacks := lookupSlice{js.StreamInfo, js.StreamInfo}
	lastCallback(callbacks[:1]...)
}
func unknownSliceOffset(js nats.JetStreamContext, offset int) {
	callbacks := lookupSlice{js.StreamInfo, js.StreamInfo}
	callbacks[offset:][0]("S")
}
func nonemptyMapRange(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	for range map[int]bool{1: true} {
		lookup = js.StreamInfo
	}
	lookup("S")
}
func integerDivision(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	number := 4
	number /= 2
	if number == 2 {
		lookup = js.StreamInfo
	}
	lookup("S")
}
func narrowIntegerWrap(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	number := uint8(255)
	number++
	if number == 0 {
		lookup = js.StreamInfo
	}
	lookup("S")
}
func recoverNilLoad(write func()) {
	defer func() {
		if recover() != nil {
			write()
		}
	}()
	var pointer *int
	_ = *pointer
}
func unusedNilLoadRecovery(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	recoverNilLoad(func() { lookup = js.StreamInfo })
	lookup("S")
}
func joinedClosureWriter(js nats.JetStreamContext, index int) {
	lookup := js.StreamInfo
	writers := []func(){func() { lookup = js.StreamInfo }, func() {}}
	invokeWriter(writers[index])
	lookup("S")
}

type scalarCounter struct{ number int }

func unrelatedScalarWrite(counter *scalarCounter, js nats.JetStreamContext) {
	counter.number++
	js.StreamInfo("S")
}
func knownAsyncRequest(js nats.JetStreamContext) {
	var group sync.WaitGroup
	group.Go(func() { js.StreamInfo("S") })
	group.Wait()
}

func Run(js nats.JetStreamContext, name string, args ...string) (recovered string, err error) {
	defer func() {
		if value := recover(); value != nil {
			recovered = fmt.Sprint(value)
		}
	}()
	cases := map[string]func(nats.JetStreamContext){
		"shortCircuitAnd": shortCircuitAnd, "immediateWriter": immediateWriter, "returnedOne": returnedOne,
		"deferredStable": deferredStable, "deferredReassigned": deferredReassigned, "deferredSnapshot": deferredSnapshot,
		"deferredWriter": deferredWriter, "deferredLIFO": deferredLIFO, "orderedGoroutine": orderedGoroutine,
		"knownCapture": knownCapture, "copiedValue": copiedValue, "structWriter": structWriter, "mapWriter": mapWriter,
		"sliceWriter": sliceWriter, "returnedLocalWriter": returnedLocalWriter, "opaqueWriter": opaqueWriter, "opaqueReader": opaqueReader,
		"knownBoolean": knownBoolean, "variadicSecond": variadicSecond, "namedSlice": namedSlice, "namedVariadic": namedVariadic,
		"shortCircuitOr": shortCircuitOr, "testedBeforeEffect": testedBeforeEffect, "pointerBoolean": pointerBoolean, "rangeBoolean": rangeBoolean,
		"changingLoop": changingLoop, "recursiveWriter": recursiveWriter, "mutualWriterFirst": mutualWriterFirst, "mutualWriterSecond": mutualWriterSecond,
		"overflowWriter": overflowWriter, "earlyReturnTrue": earlyReturnTrue, "earlyReturnFalse": earlyReturnFalse, "breakTrue": breakTrue, "breakFalse": breakFalse,
		"switchTrue": switchTrue, "switchFalse": switchFalse, "recoveredEffects": recoveredEffects, "nilSelectDefault": nilSelectDefault,
		"aliasedChildWriter": aliasedChildWriter, "globalPointee": globalPointee, "distinctConstructorCells": distinctConstructorCells,
		"knownIndependentPredicates": knownIndependentPredicates, "boundedSliceView": boundedSliceView, "nonemptyMapRange": nonemptyMapRange,
		"integerDivision": integerDivision, "narrowIntegerWrap": narrowIntegerWrap, "unusedNilLoadRecovery": unusedNilLoadRecovery, "knownAsyncRequest": knownAsyncRequest,
	}
	if run := cases[name]; run != nil {
		if len(args) != 0 {
			return "", fmt.Errorf("%s takes no arguments", name)
		}
		run(js)
		return "", nil
	}
	switch name {
	case "immutableAsyncCapture":
		if len(args) != 0 {
			return "", fmt.Errorf("%s takes no arguments", name)
		}
		asyncDone = make(chan struct{})
		immutableAsyncCapture(js)
		<-asyncDone
	case "unrelatedScalarWrite":
		unrelatedScalarWrite(&scalarCounter{}, js)
	case "returnedTwo", "panicNonreturn":
		if len(args) != 1 {
			return "", fmt.Errorf("%s requires one boolean", name)
		}
		value, err := strconv.ParseBool(args[0])
		if err != nil {
			return "", err
		}
		if name == "returnedTwo" {
			returnedTwo(js, value)
		} else {
			panicNonreturn(js, value)
		}
	case "unknownSliceOffset", "joinedClosureWriter":
		if len(args) != 1 {
			return "", fmt.Errorf("%s requires one index", name)
		}
		value, err := strconv.Atoi(args[0])
		if err != nil {
			return "", err
		}
		if value < 0 || value > 1 {
			return "", fmt.Errorf("index must be 0 or 1")
		}
		if name == "unknownSliceOffset" {
			unknownSliceOffset(js, value)
		} else {
			joinedClosureWriter(js, value)
		}
	case "independentPredicates":
		if len(args) != 2 {
			return "", fmt.Errorf("independentPredicates requires two integers")
		}
		first, err := strconv.Atoi(args[0])
		if err != nil {
			return "", err
		}
		second, err := strconv.Atoi(args[1])
		if err != nil {
			return "", err
		}
		independentPredicates(js, first, second)
	default:
		return "", fmt.Errorf("unknown flowsemantics case %q", name)
	}
	return "", nil
}
