package main

import (
	"sync"

	"github.com/nats-io/nats.go"
)

func invokeLookup(callback lookupFunc) {
	callback("S")
}

func oneWrapper(callback lookupFunc) func() {
	return func() {
		callback("S")
	}
}

func twoWrapper(callback lookupFunc, direct bool) func() {
	return func() {
		if direct {
			callback("S")
			return
		}
		invokeLookup(callback)
	}
}

func returnedOne(js nats.JetStreamContext) {
	run := oneWrapper(js.StreamInfo)
	run()
}

func returnedTwo(js nats.JetStreamContext, direct bool) {
	run := twoWrapper(js.StreamInfo, direct)
	run()
}

func deferredStable(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	defer func() {
		lookup("S")
	}()
	return
}

func deferredReassigned(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	defer func() {
		lookup("S")
	}()
	lookup = js.StreamInfo
	lookup("S")
	return
}

func deferredSnapshot(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	defer func(saved lookupFunc) {
		saved("S")
	}(lookup)
	lookup = js.StreamInfo
	lookup("S")
	return
}

func invokeWriter(write func()) {
	write()
}

func deferredWriter(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	defer func() {
		lookup("S")
	}()
	defer invokeWriter(func() {
		lookup = js.StreamInfo
	})
	lookup("S")
	return
}

func deferredLIFO(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	defer func() {
		lookup("S")
	}()
	defer invokeWriter(func() {
		lookup = js.StreamInfo
	})
	defer invokeWriter(func() {
		lookup = js.StreamInfo
	})
	lookup("S")
	return
}

func orderedGoroutine(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	release := make(chan struct{})
	done := make(chan struct{})
	go func() {
		<-release
		lookup("S")
		close(done)
	}()
	lookup = js.StreamInfo
	close(release)
	<-done
}

func knownCapture(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	run := func() {
		lookup("S")
	}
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
	holder := struct{ run func() }{func() {
		lookup = js.StreamInfo
	}}
	holder.run()
	lookup("S")
}

func mapWriter(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	writers := map[string]func(){"write": func() {
		lookup = js.StreamInfo
	}}
	writers["write"]()
	lookup("S")
}

func sliceWriter(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	writers := []func(){func() {
		lookup = js.StreamInfo
	}}
	writers[0]()
	lookup("S")
}

func returnedLocalWriter(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	makeWriter := func() func() {
		write := func() {
			lookup = js.StreamInfo
		}
		return write
	}
	write := makeWriter()
	write()
	lookup("S")
}

func opaqueWriter(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	var once sync.Once
	once.Do(func() {
		lookup = js.StreamInfo
	})
	lookup("S")
}

func opaqueReader(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	var once sync.Once
	once.Do(func() {
		lookup("S")
	})
}

func invokeBoolean(write func(bool)) {
	write(true)
}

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
	run := func(callbacks ...lookupFunc) {
		callbacks[1]("S")
	}
	run(js.StreamInfo, js.StreamInfo)
}

func invokeNamedSlice(callbacks lookupSlice) {
	callbacks[1]("S")
}

func namedSlice(js nats.JetStreamContext) {
	callbacks := lookupSlice{js.StreamInfo, js.StreamInfo}
	invokeNamedSlice(callbacks)
}

func invokeVariadic(callbacks ...lookupFunc) {
	callbacks[1]("S")
}

func namedVariadic(js nats.JetStreamContext) {
	callbacks := lookupSlice{js.StreamInfo, js.StreamInfo}
	invokeVariadic(callbacks...)
}

func shortCircuitOr(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	_ = true || func() bool {
		lookup = js.StreamInfo
		return false
	}()
	lookup("S")
}

func testedBeforeEffect(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	enabled := true
	if enabled && func() bool {
		enabled = false
		return true
	}() {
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
	recurse(func() {
		lookup = js.StreamInfo
	}, true)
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
	mutualFirst(func() {
		lookup = js.StreamInfo
	}, true)
	lookup("S")
}

func mutualWriterSecond(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	mutualSecond(func() {
		lookup = js.StreamInfo
	}, true)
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
	manyAlternatives(func() {
		lookup = js.StreamInfo
	}, true, true, true, true, true, true, true)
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
	maybeWrite(func() {
		lookup = js.StreamInfo
	}, true)
	lookup("S")
}

func earlyReturnFalse(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	maybeWrite(func() {
		lookup = js.StreamInfo
	}, false)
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
	breakBeforeWrite(func() {
		lookup = js.StreamInfo
	}, true)
	lookup("S")
}

func breakFalse(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	breakBeforeWrite(func() {
		lookup = js.StreamInfo
	}, false)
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
	switchWrite(func() {
		lookup = js.StreamInfo
	}, true)
	lookup("S")
}

func switchFalse(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	switchWrite(func() {
		lookup = js.StreamInfo
	}, false)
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
	returningOrPanicking(func() {
		lookup = js.StreamInfo
	}, stop)
	lookup("S")
}

func recoveringWrite(write func()) {
	defer func() {
		recover()
	}()
	write()
	panic("stop")
}

func recoveredEffects(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	recoveringWrite(func() {
		lookup = js.StreamInfo
	})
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
