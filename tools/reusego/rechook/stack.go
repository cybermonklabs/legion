package rechook

import (
	"runtime"
	"runtime/metrics"
	"slices"
	"sort"
	"strings"
	"time"
	"unsafe"
)

type stackRecord struct {
	stack []uintptr
}

//go:linkname goroutineStacks runtime.pprof_goroutineProfileWithLabels
func goroutineStacks(p []stackRecord, labels []unsafe.Pointer) (n int, ok bool)

var reader = newLabels(nil, "", &record{})

var resolved = map[string]bool{}

func goroutinesCreated() uint64 {
	sample := [1]metrics.Sample{{Name: "/sched/goroutines-created:goroutines"}}
	metrics.Read(sample[:])
	if sample[0].Value.Kind() != metrics.KindUint64 {
		return 0
	}
	return sample[0].Value.Uint64()
}

func shareRunning(r *record) {
	if created := goroutinesCreated(); created != 0 && created == r.created {
		return
	}
	ids := running(r)
	for wait := leaving; len(ids) > 0 && wait <= 256*leaving; wait *= 4 {
		time.Sleep(wait)
		ids = running(r)
	}
	if len(ids) > 0 {
		raw.mu.Lock()
		defer raw.mu.Unlock()
		unfit(ids)
	}
}

const leaving = 10 * time.Microsecond

func running(r *record) []int {
	label := getProfLabel()
	setProfLabel(unsafe.Pointer(reader))
	stacks, held := goroutines()
	setProfLabel(label)

	raw.mu.Lock()
	defer raw.mu.Unlock()
	var ids []int
	for at, s := range stacks {
		if l := ownLabels(held[at]); l != nil && l.held.Load() != nil || len(s.stack) == 0 {
			continue
		}
		key := unsafe.String((*byte)(unsafe.Pointer(&s.stack[0])), len(s.stack)*int(unsafe.Sizeof(s.stack[0])))
		if resolved[key] {
			continue
		}
		before, whole := len(ids), true
		frames := runtime.CallersFrames(s.stack)
		for more := true; more; {
			var frame runtime.Frame
			frame, more = frames.Next()
			p, i, known := declarationOf(frame.Function)
			switch {
			case p == nil:
			case known:
				ids = appendHeld(ids, p.base+i)
			default:
				whole = false
				ids = appendHeld(ids, r.own()...)
			}
		}
		if whole && len(ids) == before {
			resolved[key] = true
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

func appendHeld(ids []int, more ...int) []int {
	for _, id := range more {
		at := sort.Search(len(raw.packages), func(at int) bool { return raw.packages[at].base > id }) - 1
		p := raw.packages[at]
		if i := id - p.base; p.unheld[i>>6].Load()&(1<<(i&63)) == 0 {
			ids = append(ids, id)
		}
	}
	return ids
}

func goroutines() ([]stackRecord, []unsafe.Pointer) {
	n := runtime.NumGoroutine()
	for {
		n += n/8 + 8
		stacks, held := make([]stackRecord, n), make([]unsafe.Pointer, n)
		got, ok := goroutineStacks(stacks, held)
		if ok {
			return stacks[:got], held[:got]
		}
		n = got
	}
}

func declarationOf(function string) (p *Pkg, i int, known bool) {
	slash := strings.LastIndexByte(function, '/') + 1
	dot := strings.IndexByte(function[slash:], '.')
	if dot < 0 {
		return nil, 0, false
	}
	path := strings.ReplaceAll(function[:slash+dot], "%2e", ".")
	name := function[slash+dot+1:]
	if n, ok := strings.CutPrefix(name, "init."); ok && n != "" && n[0] >= '0' && n[0] <= '9' {
		return nil, 0, false
	}
	parts := strings.Split(plainName(name), ".")
	var of *Pkg
	for _, p := range raw.packages {
		if p.path != path {
			continue
		}
		of = p
		if p.names == nil {
			p.names = make(map[string]int, len(p.decls))
			for i, id := range p.decls {
				p.names[plainName(strings.TrimPrefix(id, p.path+"."))] = i
			}
		}
		if len(parts) > 1 {
			if i, known := p.names[parts[0]+"."+parts[1]]; known {
				return p, i, true
			}
		}
		if i, known := p.names[parts[0]]; known {
			return p, i, true
		}
	}
	return of, 0, false
}

func plainName(name string) string {
	var plain strings.Builder
	depth := 0
	for _, c := range name {
		switch {
		case c == '[':
			depth++
		case c == ']':
			depth--
		case depth > 0 || c == '(' || c == ')' || c == '*':
		case c == '-':
			return plain.String()
		default:
			plain.WriteRune(c)
		}
	}
	return plain.String()
}
