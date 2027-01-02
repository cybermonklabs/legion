//go:build editorengine && cgo && linux

package editorengine

import (
	"context"
	"fmt"
	"time"

	v8 "github.com/tommie/v8go"
)

var epoch = time.Now()

type marks struct{ first, last time.Duration }

func (inst *instance) setClock() error {
	clock := v8.NewFunctionTemplate(inst.iso, func(*v8.FunctionCallbackInfo) *v8.Value {
		now := time.Since(epoch)
		if inst.marks.first == 0 {
			inst.marks.first = now
		}
		inst.marks.last = now
		value, err := v8.NewValue(inst.iso, float64(now)/float64(time.Millisecond))
		if err != nil {
			panic(err)
		}
		return value
	})
	return inst.ctx.Global().Set("speedClock", clock.GetFunction(inst.ctx))
}

// CallTimed is Call, and says where the time went.
func (e *Engine) CallTimed(ctx context.Context, request []byte) (answer string, took Timing, err error) {
	if len(request) > e.config.RequestLimit {
		return "", took, fmt.Errorf("%w: %d bytes, and the limit is %d", ErrRequestLimit, len(request), e.config.RequestLimit)
	}
	began := time.Now()
	leave, err := e.enter(ctx, request)
	if err != nil {
		return "", took, err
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
		return "", took, err
	}
	took.Wait = time.Since(began)
	e.mu.Lock()
	schema, version := e.schema, e.version
	e.mu.Unlock()
	if err = e.prepare(inst, schema, version); err != nil {
		return "", took, err
	}
	inst.marks = marks{}
	start := time.Since(epoch)
	answer, err = inst.call(ctx, e.config.CPULimit, string(request))
	end := time.Since(epoch)
	answered = err == nil
	took.Run = end - start
	if inst.marks.first > 0 {
		took.In, took.Out = inst.marks.first-start, end-inst.marks.last
	}
	return answer, took, err
}

// Profile runs work, whose calls go to the engine's one instance, and says where V8 was.
func (e *Engine) Profile(work func()) ([]Line, error) {
	if e.config.Instances != 1 {
		return nil, fmt.Errorf("a profile reads one instance, and the engine has %d", e.config.Instances)
	}
	inst := <-e.idle
	profiler := v8.NewCPUProfiler(inst.iso)
	defer profiler.Dispose()
	profiler.StartProfiling("steps")
	e.idle <- inst
	work()
	inst = <-e.idle
	profile := profiler.StopProfiling("steps")
	e.idle <- inst
	defer profile.Delete()
	lines := map[string]*Line{}
	var walk func(node *v8.CPUProfileNode, above map[string]bool) int
	walk = func(node *v8.CPUProfileNode, above map[string]bool) int {
		key := fmt.Sprintf("%s:%d", node.GetFunctionName(), node.GetLineNumber())
		line := lines[key]
		if line == nil {
			line = &Line{Name: node.GetFunctionName(), Row: node.GetLineNumber()}
			lines[key] = line
		}
		line.Own += node.GetHitCount()
		fresh := !above[key]
		if fresh {
			above[key] = true
		}
		all := node.GetHitCount()
		for i := range node.GetChildrenCount() {
			all += walk(node.GetChild(i), above)
		}
		if fresh {
			line.All += all
			delete(above, key)
		}
		return all
	}
	walk(profile.GetTopDownRoot(), map[string]bool{})
	out := make([]Line, 0, len(lines))
	for _, line := range lines {
		out = append(out, *line)
	}
	return out, nil
}
