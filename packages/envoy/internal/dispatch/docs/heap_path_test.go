package docs

import (
	"bufio"
	"debug/elf"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"runtime"
	"runtime/debug"
	"runtime/pprof"
	"slices"
	"sort"
	"strings"
	"unsafe"
)

type heapObject struct {
	addr, size uint64
	name       string
	targets    []heapEdge
	root       bool
}

type heapEdge struct {
	offset, to uint64
	before     uint64
}

type heapReader struct {
	in      *bufio.Reader
	objects []heapObject
	types   map[uint64]string
	itabs   map[uint64]uint64
}

func (h *heapReader) number() uint64 {
	n, err := binary.ReadUvarint(h.in)
	if err != nil {
		panic(err)
	}
	return n
}

func (h *heapReader) bytes() []byte {
	b := make([]byte, h.number())
	if _, err := io.ReadFull(h.in, b); err != nil {
		panic(err)
	}
	return b
}

func (h *heapReader) edges(content []byte) (edges []heapEdge) {
	word := func(at uint64) uint64 {
		if at+8 > uint64(len(content)) {
			return 0
		}
		return binary.LittleEndian.Uint64(content[at:])
	}
	for {
		kind := h.number()
		if kind == 0 {
			return edges
		}
		at := h.number()
		if to := word(at); to != 0 {
			edge := heapEdge{offset: at, to: to}
			if at >= 8 {
				edge.before = word(at - 8)
			}
			edges = append(edges, edge)
		}
	}
}

func funcAt(pc uint64) string {
	if f := runtime.FuncForPC(uintptr(pc)); f != nil {
		return f.Name()
	}
	return ""
}

func (h *heapReader) read() {
	header := make([]byte, len("go1.7 heap dump\n"))
	if _, err := io.ReadFull(h.in, header); err != nil {
		panic(err)
	}
	goroutine := ""
	for {
		switch tag := h.number(); tag {
		case 0, 10:
			return
		case 1:
			addr, content := h.number(), h.bytes()
			o := heapObject{addr: addr, size: uint64(len(content)), targets: h.edges(content)}
			if len(content) >= 8 {
				o.name = funcAt(binary.LittleEndian.Uint64(content))
			}
			h.objects = append(h.objects, o)
		case 2:
			what, to := string(h.bytes()), h.number()
			h.objects = append(h.objects, heapObject{name: "root " + what, root: true, targets: []heapEdge{{to: to}}})
		case 3:
			addr, _ := h.number(), h.number()
			h.types[addr] = string(h.bytes())
			h.number()
		case 4:
			addr, _, id, created := h.number(), h.number(), h.number(), h.number()
			h.number()
			h.number()
			h.number()
			h.number()
			why := string(h.bytes())
			context, _, deferred, panicked := h.number(), h.number(), h.number(), h.number()
			goroutine = fmt.Sprintf("goroutine %d (%s, created by %s)", id, why, funcAt(created))
			h.objects = append(h.objects, heapObject{name: goroutine + " registers", root: true, targets: []heapEdge{{to: context}, {to: deferred}, {to: panicked}, {to: addr}}})
		case 5:
			h.number()
			h.number()
			h.number()
			content := h.bytes()
			h.number()
			h.number()
			h.number()
			name := string(h.bytes())
			h.objects = append(h.objects, heapObject{name: goroutine + " frame " + name, root: true, targets: h.edges(content)})
		case 6:
			h.number()
			h.number()
			h.number()
			h.number()
			h.bytes()
			h.bytes()
			h.number()
		case 7, 11:
			object, fn := h.number(), h.number()
			h.number()
			h.number()
			h.number()
			h.objects = append(h.objects, heapObject{name: fmt.Sprintf("finalizer of %#x", object), root: true, targets: []heapEdge{{to: fn}}})
		case 8:
			tab, kind := h.number(), h.number()
			h.itabs[tab] = kind
		case 9:
			h.number()
			h.number()
			h.number()
		case 12, 13:
			addr, content := h.number(), h.bytes()
			h.objects = append(h.objects, heapObject{addr: addr, name: "package variables", root: true, targets: h.edges(content)})
		case 14:
			for range 7 {
				h.number()
			}
		case 15:
			for range 6 {
				h.number()
			}
		default:
			panic(fmt.Sprintf("tag %d", tag))
		}
	}
}

func symbolNames() []elf.Symbol {
	file, err := elf.Open(os.Args[0])
	if err != nil {
		return nil
	}
	defer file.Close()
	symbols, err := file.Symbols()
	if err != nil {
		fmt.Fprintf(os.Stderr, "docs: HEAP no symbols: %v\n", err)
		return nil
	}
	slices.SortFunc(symbols, func(a, b elf.Symbol) int { return int(int64(a.Value) - int64(b.Value)) })
	return symbols
}

//go:noinline
func liveServiceAddresses() (addresses []uint64) {
	builtServicesMu.Lock()
	defer builtServicesMu.Unlock()
	for _, entry := range builtServices {
		if service := entry.service.Value(); service != nil {
			addresses = append(addresses, uint64(uintptr(unsafe.Pointer(service))))
		}
	}
	return addresses
}

func explainLiveServices() {
	targets := liveServiceAddresses()
	runtime.GC()
	pprof.Lookup("goroutine").WriteTo(os.Stderr, 1)
	file, err := os.CreateTemp("", "heap")
	if err != nil {
		fmt.Fprintf(os.Stderr, "docs: HEAP %v\n", err)
		return
	}
	defer os.Remove(file.Name())
	defer file.Close()
	debug.WriteHeapDump(file.Fd())
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		fmt.Fprintf(os.Stderr, "docs: HEAP %v\n", err)
		return
	}
	h := &heapReader{in: bufio.NewReaderSize(file, 1<<20), types: map[uint64]string{}, itabs: map[uint64]uint64{}}
	h.read()
	fmt.Fprintf(os.Stderr, "docs: HEAP %d objects and roots, %d live services\n", len(h.objects), len(targets))
	symbols := symbolNames()
	var heap []int
	for i, o := range h.objects {
		if !o.root {
			heap = append(heap, i)
		}
	}
	sort.Slice(heap, func(a, b int) bool { return h.objects[heap[a]].addr < h.objects[heap[b]].addr })
	find := func(address uint64) int {
		at := sort.Search(len(heap), func(i int) bool { return h.objects[heap[i]].addr > address }) - 1
		if at < 0 {
			return -1
		}
		if o := h.objects[heap[at]]; address >= o.addr+o.size {
			return -1
		}
		return heap[at]
	}
	type step struct {
		from int
		edge heapEdge
	}
	search := func(skip func(heapObject) bool) map[int]step {
		came := map[int]step{}
		var queue []int
		for i, o := range h.objects {
			if o.root && !skip(o) {
				queue = append(queue, i)
			}
		}
		for len(queue) > 0 {
			i := queue[0]
			queue = queue[1:]
			for _, edge := range h.objects[i].targets {
				to := find(edge.to)
				if to < 0 {
					continue
				}
				if _, known := came[to]; !known {
					came[to] = step{from: i, edge: edge}
					queue = append(queue, to)
				}
			}
		}
		return came
	}
	kindOf := func(edge heapEdge) string {
		if name := h.types[edge.before]; name != "" {
			return " holding a " + name
		}
		if name := h.types[h.itabs[edge.before]]; name != "" {
			return " holding a " + name
		}
		return ""
	}
	came := search(func(o heapObject) bool {
		return strings.Contains(o.name, "explainLiveServices") || strings.Contains(o.name, "liveServices")
	})
	for n, target := range targets {
		if n == 3 {
			break
		}
		fmt.Fprintf(os.Stderr, "docs: HEAP path to the service at %#x\n", target)
		at := find(target)
		if at < 0 {
			fmt.Fprintln(os.Stderr, "docs: HEAP   not in the dump")
			continue
		}
		var lines []string
		for {
			o := h.objects[at]
			s, reached := came[at]
			if o.root {
				lines = append(lines, "root "+o.name)
				break
			}
			if !reached {
				lines = append(lines, "no root reaches it")
				break
			}
			line := fmt.Sprintf("object %#x of %d bytes %s <- offset %d%s", o.addr, o.size, o.name, s.edge.offset, kindOf(s.edge))
			if from := h.objects[s.from]; from.root && from.addr != 0 {
				address := from.addr + s.edge.offset
				i := sort.Search(len(symbols), func(i int) bool { return symbols[i].Value > address }) - 1
				if i >= 0 {
					line += fmt.Sprintf(" of %s+%d", symbols[i].Name, address-symbols[i].Value)
				}
			}
			lines = append(lines, line)
			at = s.from
		}
		for _, line := range lines {
			fmt.Fprintln(os.Stderr, "docs: HEAP   "+line)
		}
	}
}
