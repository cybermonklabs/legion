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

// stackRecord has the layout of StackRecord in internal/profilerecord, which the runtime fills.
type stackRecord struct {
	stack []uintptr
}

// goroutineStacks fills p with the stack of each goroutine and labels with its profile label, and
// reports how many there are and whether both had room. The runtime keeps the name and signature
// for packages that link to it.
//
//go:linkname goroutineStacks runtime.pprof_goroutineProfileWithLabels
func goroutineStacks(p []stackRecord, labels []unsafe.Pointer) (n int, ok bool)

// reader is the label of a goroutine that is reading the stacks. It holds a record that is never
// closed, so the reader's own stack counts for no test.
var reader = newLabels(nil, "", &record{})

// resolved are the stacks that have nothing left to share, by their program counters. Idle workers
// wait in the same few places, and a declaration that counts for every test does so for good. The
// lock of raw guards it.
var resolved = map[string]bool{}

// goroutinesCreated is how many goroutines the process has started, and 0 where the runtime does
// not say.
func goroutinesCreated() uint64 {
	sample := [1]metrics.Sample{{Name: "/sched/goroutines-created:goroutines"}}
	metrics.Read(sample[:])
	if sample[0].Value.Kind() != metrics.KindUint64 {
		return 0
	}
	return sample[0].Value.Uint64()
}

// shareRunning marks each declaration that a goroutine is still running, where that goroutine
// holds no open record, as run outside every record, so that it counts for every test. It runs as
// r ends, after r is closed and before its line is written.
//
// A function marks itself once, as it is entered. A worker that r's test started and that loops on
// in one function serves a later test with no new mark, so the later test's line would not name
// the function. What such a goroutine enters from here on marks itself where no record is held. A
// goroutine that dropped r's label by pprof.Do is in the same place, so the stacks that count are
// those of every goroutine that holds no open record, not of the ones that held r alone.
//
// A goroutine that has told its test it is done can still be on its way out. So a declaration
// counts only once the goroutine has stayed for a moment, or a test's own code would count for
// every test by chance.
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

// leaving is the first of the moments a goroutine is given to leave.
const leaving = 10 * time.Microsecond

// running returns the declarations on the stacks of the goroutines that hold no open record, but
// for the calling goroutine's, that do not count for every test yet, in rising order.
//
// A frame of a registered package that names no declaration of its table, such as a function
// literal of a package variable, which the runtime names after the package's initialization and not
// after the variable, stands for everything r's test ran: that holds the variable, because the
// literal marked it as it was entered.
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

// appendHeld appends those of the declarations that do not count for every test yet.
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
		// Goroutines start between the count and the read, so leave room for some.
		n += n/8 + 8
		stacks, held := make([]stackRecord, n), make([]unsafe.Pointer, n)
		got, ok := goroutineStacks(stacks, held)
		if ok {
			return stacks[:got], held[:got]
		}
		n = got
	}
}

// declarationOf returns the package and the index of the declaration that holds the code of a
// function the runtime names. p is nil where the package registered nothing, and where the code
// belongs to an init function, whose marks were made before any record opened.
//
// The runtime names a function <path>.F and a method <path>.T.M or <path>.(*T).M, writes [...]
// for type arguments, and gives the code of a literal, a range body or a wrapper inside either
// the same name with more parts or a suffix after a hyphen. The init functions of a package are
// init.0, init.1 and so on, and a literal of a package variable is init.func1 or one after it. A
// library and the test files compiled into it register apart under one path, so a name one of them
// lacks can be the other's.
func declarationOf(function string) (p *Pkg, i int, known bool) {
	slash := strings.LastIndexByte(function, '/') + 1
	dot := strings.IndexByte(function[slash:], '.')
	if dot < 0 {
		return nil, 0, false
	}
	// The compiler escapes a dot in the last element of a path, where it would end the path.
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

// plainName is a function's name without its type arguments, the parentheses and the star of its
// receiver, and what follows a hyphen.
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
