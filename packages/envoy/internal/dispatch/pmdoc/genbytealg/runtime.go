package genbytealg

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type sourceEdit struct {
	from, to int
	text     string
}

type runtimeSource struct {
	data  []byte
	edits []sourceEdit
}

func (s *runtimeSource) change(set *token.FileSet, from, to token.Pos, text string) {
	s.edits = append(s.edits, sourceEdit{set.Position(from).Offset, set.Position(to).Offset, text})
}

func (s *runtimeSource) finish() ([]byte, error) {
	slices.SortFunc(s.edits, func(a, b sourceEdit) int { return b.from - a.from })
	out, end := slices.Clone(s.data), len(s.data)+1
	for _, e := range s.edits {
		if e.to > end {
			return nil, fmt.Errorf("overlapping runtime overlay edits at %d", e.from)
		}
		out = slices.Concat(out[:e.from], []byte(e.text), out[e.to:])
		end = e.from
	}
	return out, nil
}

// runtimeOverlay leaves callers and their operand evaluation unchanged. The runtime's own
// bookkeeping copies use separate entries; allocation already bounds their work.
func runtimeOverlay(root string) (map[string][]byte, error) {
	files := map[string]*runtimeSource{}
	open := func(path string) (*runtimeSource, *token.FileSet, *ast.File, error) {
		s, ok := files[path]
		if !ok {
			data, err := os.ReadFile(filepath.Join(root, "src", path))
			if err != nil {
				return nil, nil, nil, err
			}
			s = &runtimeSource{data: data}
			files[path] = s
		}
		set := token.NewFileSet()
		parsed, err := parser.ParseFile(set, path, s.data, parser.ParseComments|parser.SkipObjectResolution)
		return s, set, parsed, err
	}
	s, set, file, err := open("runtime/runtime2.go")
	if err != nil {
		return nil, err
	}
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		if t, ok := n.(*ast.TypeSpec); ok && t.Name.Name == "g" {
			st := t.Type.(*ast.StructType)
			s.change(set, st.Fields.Closing, st.Fields.Closing, "\n\tpmdocCounting bool\n\tpmdocWork [7]uint64\n")
			found = true
		}
		return !found
	})
	if !found {
		return nil, fmt.Errorf("runtime/runtime2.go declares no g")
	}

	s, set, file, err = open("runtime/stubs.go")
	if err != nil {
		return nil, err
	}
	declarations := 0
	for _, d := range file.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Body != nil {
			continue
		}
		switch name := fn.Name.Name; name {
		case "memmove", "memclrNoHeapPointers":
			for _, c := range fn.Doc.List {
				if c.Text == "//go:linkname "+name {
					s.change(set, c.Pos(), c.End()+1, "")
				}
			}
			s.change(set, fn.Name.Pos(), fn.Name.End(), name+"Uncounted")
			declarations++
		case "memequal":
			s.change(set, fn.Doc.Pos(), fn.End(), "")
			declarations++
		}
	}
	if declarations != 3 {
		return nil, fmt.Errorf("runtime/stubs.go declares %d of memmove, memclrNoHeapPointers, memequal", declarations)
	}

	// These runtime functions do variable-size work their non-runtime caller asked for, so their
	// own calls count as that caller's. A copy, append or clear the runtime itself writes reaches
	// the compiler's entry from a runtime function, which the entry tells by the caller's name.
	user := map[string]bool{"typedslicecopy": true, "slicecopy": true, "memclrHasPointers": true,
		"reflect_memclrNoHeapPointers": true, "reflect_memmove": true, "reflect_typedarrayclear": true,
		"reflect_typedmemclrpartial": true, "makeslicecopy": true}
	entries, err := os.ReadDir(filepath.Join(root, "src", "runtime"))
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		path := "runtime/" + name
		data, err := os.ReadFile(filepath.Join(root, "src", path))
		if err != nil {
			return nil, err
		}
		if !bytes.Contains(data, []byte("memmove")) && !bytes.Contains(data, []byte("memclrNoHeapPointers")) && name != "proc.go" {
			continue
		}
		s, set, file, err := open(path)
		if err != nil {
			return nil, err
		}
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			if fn.Name.Name == "newproc1" {
				s.change(set, fn.Body.Lbrace+1, fn.Body.Lbrace+1, "\nif callergp != nil && callergp.pmdocCounting && !pmdocRuntimeCaller(callerpc) { callergp.pmdocWork[6]++ };\n")
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				id, ok := call.Fun.(*ast.Ident)
				if !ok {
					return true
				}
				if id.Name == "memmove" || id.Name == "memclrNoHeapPointers" {
					// makeslicecopy's zeroing of the new slice's tail is allocation, not its copy.
					target := id.Name + "Runtime"
					if user[fn.Name.Name] && !(fn.Name.Name == "makeslicecopy" && id.Name == "memclrNoHeapPointers") {
						target = id.Name + "User"
					}
					s.change(set, id.Pos(), id.End(), target)
				}
				return true
			})
		}
	}

	for _, arch := range countedArchitectures {
		for _, pair := range [][2]string{{"memmove", "memmove"}, {"memclr", "memclrNoHeapPointers"}} {
			path := "runtime/" + pair[0] + "_" + arch + ".s"
			data, err := os.ReadFile(filepath.Join(root, "src", path))
			if err != nil {
				return nil, err
			}
			old := "TEXT runtime·" + pair[1] + "<ABIInternal>(SB)"
			if bytes.Count(data, []byte(old)) != 1 {
				return nil, fmt.Errorf("%s has no unique %s entry", path, pair[1])
			}
			files[path] = &runtimeSource{data: bytes.Replace(data, []byte(old), []byte("TEXT runtime·"+pair[1]+"Uncounted<ABIInternal>(SB)"), 1)}
		}
		path := "internal/bytealg/equal_" + arch + ".s"
		data, err := os.ReadFile(filepath.Join(root, "src", path))
		if err != nil {
			return nil, err
		}
		var names []string
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "TEXT ") {
				names = append(names, strings.SplitN(strings.TrimPrefix(line, "TEXT "), "(SB)", 2)[0])
			}
		}
		want := []string{"runtime·memequal<ABIInternal>", "runtime·memequal_varlen<ABIInternal>", "memeqbody<>"}
		loader := "MOVQ 8(DX), CX\nJMP runtime·memequal<ABIInternal>(SB)\n"
		if arch == "arm64" {
			want = []string{"runtime·memequal_varlen<ABIInternal>", "runtime·memequal<ABIInternal>"}
			loader = "MOVD 8(R26), R2\nB runtime·memequal<ABIInternal>(SB)\n"
		}
		if !slices.Equal(names, want) {
			return nil, fmt.Errorf("%s has unknown equality entries %v", path, names)
		}
		files[path] = &runtimeSource{data: []byte("#include \"textflag.h\"\nTEXT runtime·memequal_varlen<ABIInternal>(SB),NOSPLIT,$0-17\n" + loader)}
	}
	s, set, file, err = open("internal/bytealg/equal_native.go")
	if err != nil {
		return nil, err
	}
	found = false
	for _, d := range file.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Name.Name == "abigen_runtime_memequal" {
			s.change(set, fn.Doc.Pos(), fn.End(), "")
			found = true
		}
	}
	if !found {
		return nil, fmt.Errorf("equal_native.go declares no abigen_runtime_memequal")
	}

	entries, err = os.ReadDir(filepath.Join(root, "src", "internal/runtime/maps"))
	if err != nil {
		return nil, err
	}
	allocation := map[string]bool{"NewMap": true, "newTable": true, "reset": true, "replaceTable": true, "installTableSplit": true, "growToTable": true, "split": true, "grow": true, "clone": true, "Clone": true, "cloneGroup": true, "mapKeyError": true, "mapKeyError2": true}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || name == "table_debug.go" {
			continue
		}
		path := "internal/runtime/maps/" + name
		s, set, file, err := open(path)
		if err != nil {
			return nil, err
		}
		text := func(n ast.Node) string {
			return string(s.data[set.Position(n.Pos()).Offset:set.Position(n.End()).Offset])
		}
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil || allocation[fn.Name.Name] {
				continue
			}
			if strings.HasPrefix(fn.Name.Name, "runtime_map") {
				s.change(set, fn.Body.Lbrace+1, fn.Body.Lbrace+1, " pmdocMapWork(1, 0);")
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.FuncLit:
					return false
				case *ast.ForStmt:
					s.change(set, n.Body.Lbrace+1, n.Body.Lbrace+1, " pmdocMapWork(1, 0);")
				case *ast.RangeStmt:
					s.change(set, n.Body.Lbrace+1, n.Body.Lbrace+1, " pmdocMapWork(1, 0);")
				case *ast.CallExpr:
					hashed := ""
					switch fun := n.Fun.(type) {
					case *ast.SelectorExpr:
						if fun.Sel.Name == "Hasher" {
							hashed = "pmdocHashedBytes(" + text(fun.X) + ".Key, " + text(n.Args[0]) + ")"
						}
					case *ast.Ident:
						switch fun.Name {
						case "memHashAES", "memHashFallback":
							hashed = text(n.Args[2])
						case "memHash32AES", "memHash32Fallback":
							hashed = "4"
						case "memHash64AES", "memHash64Fallback":
							hashed = "8"
						case "typedmemclr":
							s.change(set, n.Pos(), n.Pos(), "pmdocMapCleared("+text(n.Args[0])+".Size_); ")
						}
					}
					if hashed != "" {
						s.change(set, n.Pos(), n.Pos(), "pmdocHash("+hashed+", ")
						s.change(set, n.End(), n.End(), ")")
					}
				}
				return true
			})
		}
	}
	out := map[string][]byte{"runtime/pmdoc_counted.go": []byte(runtimeCountedSource), "internal/runtime/maps/pmdoc_counted.go": []byte(mapCountedSource)}
	for path, s := range files {
		if len(s.edits) == 0 && !strings.HasSuffix(path, ".s") {
			continue
		}
		data, err := s.finish()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		out[path] = data
	}
	return out, nil
}

const runtimeCountedSource = `package runtime

import (
	"internal/runtime/sys"
	"unsafe"
)

// Allocation bounds the runtime's zeroing, growth and bookkeeping copies, whose frequency can
// otherwise depend on heap reuse and profiling samples.
const pmdocCountRuntimeWork = false

// bytes.growSlice's nil append is a fresh allocation, unlike a clear of reused capacity.
//
//go:linkname pmdocMakeBuffer
//go:noinline
func pmdocMakeBuffer(c int) []byte {
	return append([]byte(nil), make([]byte, c)...)
}

//go:linkname pmdocCountedStart
func pmdocCountedStart() {
	gp := getg()
	gp.pmdocWork = [7]uint64{}
	gp.pmdocCounting = true
}

//go:linkname pmdocCountedRead
func pmdocCountedRead() [7]uint64 { return getg().pmdocWork }

//go:linkname pmdocCountedStop
func pmdocCountedStop() [7]uint64 {
	gp := getg()
	gp.pmdocCounting = false
	return gp.pmdocWork
}

//go:linkname pmdocCountedSearch
//go:nosplit
func pmdocCountedSearch(n uintptr) {
	if gp := getg(); gp != nil && gp.pmdocCounting {
		gp.pmdocWork[0] += uint64(n)
	}
}

// pmdocRuntimeCaller reports whether pc is in a function of the runtime, whose own copies, appends
// and clears the count leaves out. It reads the name table without a search, which would count.
//
//go:nosplit
func pmdocRuntimeCaller(pc uintptr) bool {
	f := findfunc(pc)
	if !f.valid() {
		return false
	}
	tab := f.datap.funcnametab
	for _, prefix := range [...]string{"runtime.", "internal/runtime/"} {
		at := int(f.nameOff)
		if at+len(prefix) > len(tab) {
			continue
		}
		same := true
		for i := range len(prefix) {
			if tab[at+i] != prefix[i] {
				same = false
				break
			}
		}
		if same {
			return true
		}
	}
	return false
}

//go:linkname memmove
//go:nosplit
func memmove(to, from unsafe.Pointer, n uintptr) {
	if gp := getg(); gp != nil && gp.pmdocCounting && (pmdocCountRuntimeWork || !pmdocRuntimeCaller(sys.GetCallerPC())) {
		gp.pmdocWork[1] += uint64(n)
	}
	memmoveUncounted(to, from, n)
}

//go:nosplit
func memmoveUser(to, from unsafe.Pointer, n uintptr) {
	if gp := getg(); gp != nil && gp.pmdocCounting {
		gp.pmdocWork[1] += uint64(n)
	}
	memmoveUncounted(to, from, n)
}

//go:nosplit
func memmoveRuntime(to, from unsafe.Pointer, n uintptr) {
	if pmdocCountRuntimeWork {
		if gp := getg(); gp != nil && gp.pmdocCounting {
			gp.pmdocWork[1] += uint64(n)
		}
	}
	memmoveUncounted(to, from, n)
}

//go:linkname memclrNoHeapPointers
//go:nosplit
func memclrNoHeapPointers(ptr unsafe.Pointer, n uintptr) {
	if gp := getg(); gp != nil && gp.pmdocCounting && (pmdocCountRuntimeWork || !pmdocRuntimeCaller(sys.GetCallerPC())) {
		gp.pmdocWork[3] += uint64(n)
	}
	memclrNoHeapPointersUncounted(ptr, n)
}

//go:nosplit
func memclrNoHeapPointersUser(ptr unsafe.Pointer, n uintptr) {
	if gp := getg(); gp != nil && gp.pmdocCounting {
		gp.pmdocWork[3] += uint64(n)
	}
	memclrNoHeapPointersUncounted(ptr, n)
}

//go:nosplit
func memclrNoHeapPointersRuntime(ptr unsafe.Pointer, n uintptr) {
	if pmdocCountRuntimeWork {
		if gp := getg(); gp != nil && gp.pmdocCounting {
			gp.pmdocWork[3] += uint64(n)
		}
	}
	memclrNoHeapPointersUncounted(ptr, n)
}

// memequal compares eight bytes at a time and counts the bytes it read: through the first word
// that differs, or all of them.
//
//go:linkname memequal
//go:nosplit
func memequal(a, b unsafe.Pointer, size uintptr) bool {
	if a == b {
		return true
	}
	read, equal := size, true
	i := uintptr(0)
	for ; i+8 <= size; i += 8 {
		if *(*uint64)(add(a, i)) != *(*uint64)(add(b, i)) {
			read, equal = i+8, false
			break
		}
	}
	if equal {
		for ; i < size; i++ {
			if *(*byte)(add(a, i)) != *(*byte)(add(b, i)) {
				read, equal = i+1, false
				break
			}
		}
	}
	if gp := getg(); gp != nil && gp.pmdocCounting {
		gp.pmdocWork[2] += uint64(read)
	}
	return equal
}

//go:linkname pmdocCountedMapWork
//go:nosplit
func pmdocCountedMapWork(steps, hashed uintptr) {
	if gp := getg(); gp != nil && gp.pmdocCounting {
		gp.pmdocWork[4] += uint64(steps)
		gp.pmdocWork[5] += uint64(hashed)
	}
}

//go:linkname pmdocCountedMapCleared
//go:nosplit
func pmdocCountedMapCleared(n uintptr) {
	if gp := getg(); gp != nil && gp.pmdocCounting {
		gp.pmdocWork[3] += uint64(n)
	}
}
`

const mapCountedSource = `package maps

import (
	"internal/abi"
	"internal/goarch"
	"unsafe"
)

//go:linkname pmdocMapWork runtime.pmdocCountedMapWork
func pmdocMapWork(steps, hashed uintptr)

//go:linkname pmdocMapCleared runtime.pmdocCountedMapCleared
func pmdocMapCleared(n uintptr)

func pmdocHash(n, hash uintptr) uintptr {
	pmdocMapWork(0, n)
	return hash
}

// pmdocHashedBytes is the bytes t's hasher reads of the key at p, as the runtime's typehash walks
// it: a string's bytes, an interface's dynamic value, each field but a blank one, each element.
func pmdocHashedBytes(t *abi.Type, p unsafe.Pointer) uintptr {
	if t.TFlag&abi.TFlagRegularMemory != 0 {
		return t.Size_
	}
	switch t.Kind() {
	case abi.String:
		return uintptr(len(*(*string)(p)))
	case abi.Interface:
		word := *(*unsafe.Pointer)(p)
		if word == nil {
			return 0
		}
		dynamic := (*abi.Type)(word)
		if len((*abi.InterfaceType)(unsafe.Pointer(t)).Methods) != 0 {
			dynamic = (*abi.ITab)(word).Type
		}
		data := *(*unsafe.Pointer)(unsafe.Add(p, goarch.PtrSize))
		if dynamic.IsDirectIface() {
			return dynamic.Size_
		}
		return pmdocHashedBytes(dynamic, data)
	case abi.Struct:
		n := uintptr(0)
		for _, f := range (*abi.StructType)(unsafe.Pointer(t)).Fields {
			if !f.Name.IsBlank() {
				n += pmdocHashedBytes(f.Typ, unsafe.Add(p, f.Offset))
			}
		}
		return n
	case abi.Array:
		at := (*abi.ArrayType)(unsafe.Pointer(t))
		n := uintptr(0)
		for i := range at.Len {
			n += pmdocHashedBytes(at.Elem, unsafe.Add(p, i*at.Elem.Size_))
		}
		return n
	}
	return t.Size_
}
`
