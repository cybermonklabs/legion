//go:build cgo

package mdengine

import (
	"context"
	"fmt"
	"runtime"
)

// fillStep is the bytes one step of FillYoungGenerationForTest allocates: a flat copy and a
// lower-cased copy of a 32 KiB string, each small enough for the young generation.
const fillStep = 64 << 10

// fillYoungGeneration defines, once in an isolate, a function that makes steps such strings and
// keeps none of them: each goes to a global that the next replaces and the end clears, so none
// survives, and the optimizing compiler cannot drop one as unused.
const fillYoungGeneration = `(globalThis.__fillYoungGenerationForTest ??= function (steps) {
	for (let step = 0; step < steps; step++) globalThis.__fillYoungGenerationSink = "X".repeat(32768).toLowerCase();
	globalThis.__fillYoungGenerationSink = undefined;
})(%d)`

// FillYoungGenerationForTest allocates about bytes of short-lived strings in the isolate the next
// call takes, where the engine holds one isolate, and leaves none of them live. Only tests call it:
// a timing loop that repeats one call moves with it where the young generation stands when the
// next call starts.
func (e *Engine) FillYoungGenerationForTest(bytes int) error {
	steps := (bytes + fillStep/2) / fillStep
	if steps <= 0 {
		return nil
	}
	inst, err := e.acquire(context.Background())
	if err != nil {
		return err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	value, err := inst.ctx.RunScript(fmt.Sprintf(fillYoungGeneration, steps), "fill-young-generation.js")
	if err == nil {
		value.Release()
	}
	e.release(inst, err != nil)
	return err
}
