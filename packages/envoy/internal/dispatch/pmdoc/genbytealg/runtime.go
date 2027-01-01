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

var runtimeUserWork = map[string]bool{
	"typedslicecopy": true, "slicecopy": true, "memclrHasPointers": true, "makeslicecopy": true,
	"reflect_memclrNoHeapPointers": true, "reflect_memmove": true, "reflect_typedarrayclear": true,
	"reflect_typedmemclrpartial": true,
}

var mapAllocation = map[string]bool{"NewMap": true, "newTable": true, "reset": true, "replaceTable": true, "installTableSplit": true, "growToTable": true, "split": true, "grow": true, "clone": true, "Clone": true, "cloneGroup": true}

const mapHashAESAdapters = `package maps
func MemHash(p unsafe.Pointer, h, s uintptr) uintptr {
	if UseAeshash {
		return memHashAES(p, h, s)
	}
	return memHashFallback(p, h, s)
}
func MemHash32(k uint32, h uintptr) uintptr {
	if UseAeshash {
		return memHash32AES(k, h)
	}
	return memHash32Fallback(k, h)
}
func MemHash64(k uint64, h uintptr) uintptr {
	if UseAeshash {
		return memHash64AES(k, h)
	}
	return memHash64Fallback(k, h)
}
func StrHash(s string, h uintptr) uintptr {
	return MemHash(unsafe.Pointer(unsafe.StringData(s)), h, uintptr(len(s)))
}`

const mapHashFallbackAdapters = `package maps
func MemHash(p unsafe.Pointer, h, s uintptr) uintptr {
	return memHashFallback(p, h, s)
}
func MemHash32(k uint32, h uintptr) uintptr {
	return memHash32Fallback(k, h)
}
func MemHash64(k uint64, h uintptr) uintptr {
	return memHash64Fallback(k, h)
}
func StrHash(s string, h uintptr) uintptr {
	return memHashFallback(unsafe.Pointer(unsafe.StringData(s)), h, uintptr(len(s)))
}`

func runtimeCompilerHooks(open func(string) (*runtimeSource, *token.FileSet, *ast.File, error)) error {
	const runeShape = `package runtime
func countrunes(s string) int {
	n := 0
	for range s {
		n++
	}
	return n
}`
	s, set, file, err := open("runtime/utf8.go")
	if err != nil {
		return err
	}
	known, err := parser.ParseFile(token.NewFileSet(), "countrunes", runeShape, parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	want := declarations(known)["countrunes"].(*ast.FuncDecl)
	runes, ok := declarations(file)["countrunes"].(*ast.FuncDecl)
	if !ok || runes.Recv != nil || syntax(runes.Type) != syntax(want.Type) || runes.Body == nil || syntax(runes.Body) != syntax(want.Body) {
		return fmt.Errorf("runtime/utf8.go has no countrunes of the shape the counted overlay knows")
	}
	s.change(set, runes.Body.Lbrace+1, runes.Body.Lbrace+1, "\npmdocCountedSearch(uintptr(len(s)));\n")

	s, set, file, err = open("runtime/proc.go")
	if err != nil {
		return err
	}
	spawn, ok := declarations(file)["newproc1"].(*ast.FuncDecl)
	const signature = "func(fn *funcval, callergp *g, callerpc uintptr, parked bool, waitreason waitReason) *g"
	if !ok || spawn.Recv != nil || spawn.Body == nil || syntax(spawn.Type) != signature {
		return fmt.Errorf("runtime/proc.go has no newproc1 of the shape the counted overlay knows")
	}
	s.change(set, spawn.Body.Lbrace+1, spawn.Body.Lbrace+1, "\nif callergp != nil && callergp.pmdocCounting && !pmdocRuntimeCaller(callerpc) { callergp.pmdocWork[6]++ };\n")

	const floatShape = `package runtime
func f32hash(p unsafe.Pointer, h uintptr) uintptr {
	f := *(*float32)(p)
	switch {
	case f == 0:
		return trimHash(c1 * (c0 ^ h))
	case f != f:
		return trimHash(c1 * (c0 ^ h ^ uintptr(rand())))
	default:
		return memhash(p, h, 4)
	}
}
func f64hash(p unsafe.Pointer, h uintptr) uintptr {
	f := *(*float64)(p)
	switch {
	case f == 0:
		return trimHash(c1 * (c0 ^ h))
	case f != f:
		return trimHash(c1 * (c0 ^ h ^ uintptr(rand())))
	default:
		return memhash(p, h, 8)
	}
}`
	s, set, file, err = open("runtime/alg.go")
	if err != nil {
		return err
	}
	known, err = parser.ParseFile(token.NewFileSet(), "float hashes", floatShape, parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	have, shapes := declarations(file), declarations(known)
	for _, hook := range []struct {
		name  string
		bytes string
	}{{"f32hash", "4"}, {"f64hash", "8"}} {
		want := shapes[hook.name].(*ast.FuncDecl)
		fn, ok := have[hook.name].(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Body == nil || syntax(fn.Type) != syntax(want.Type) || syntax(fn.Body) != syntax(want.Body) {
			return fmt.Errorf("runtime/alg.go has no %s of the shape the counted overlay knows", hook.name)
		}
		for _, branch := range fn.Body.List[1].(*ast.SwitchStmt).Body.List[:2] {
			clause := branch.(*ast.CaseClause)
			s.change(set, clause.Colon+1, clause.Colon+1, "\npmdocCountedMapWork(0, "+hook.bytes+");\n")
		}
	}
	return nil
}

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
	if err := runtimeCompilerHooks(open); err != nil {
		return nil, err
	}
	s, set, file, err := open("runtime/runtime2.go")
	if err != nil {
		return nil, err
	}
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		if t, ok := n.(*ast.TypeSpec); ok && t.Name.Name == "g" {
			st := t.Type.(*ast.StructType)
			s.change(set, st.Fields.Closing, st.Fields.Closing, "\n\tpmdocCounting bool\n\tpmdocWork [7]uint64\n\tpmdocCompareTrace [32]pmdocTraceEntry\n\tpmdocMapTrace [64]pmdocTraceEntry\n")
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
	stubDeclarations := 0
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
			stubDeclarations++
		case "memequal":
			s.change(set, fn.Doc.Pos(), fn.End(), "")
			stubDeclarations++
		}
	}
	if stubDeclarations != 3 {
		return nil, fmt.Errorf("runtime/stubs.go declares %d of memmove, memclrNoHeapPointers, memequal", stubDeclarations)
	}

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
		if !bytes.Contains(data, []byte("memmove")) && !bytes.Contains(data, []byte("memclrNoHeapPointers")) {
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
					target := id.Name + "Uncounted"
					if runtimeUserWork[fn.Name.Name] && !(fn.Name.Name == "makeslicecopy" && id.Name == "memclrNoHeapPointers") {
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
		if known := map[string]string{"memhash_aes.go": mapHashAESAdapters, "memhash_noaes.go": mapHashFallbackAdapters}[name]; known != "" {
			if _, _, _, err := readKnown(root, path, known); err != nil {
				return nil, err
			}
		}
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			if mapAllocation[fn.Name.Name] {
				continue
			}
			if strings.HasPrefix(fn.Name.Name, "runtime_map") {
				s.change(set, fn.Body.Lbrace+1, fn.Body.Lbrace+1, " pmdocMapWork(1, 0);")
				if slices.ContainsFunc(file.Imports, func(imp *ast.ImportSpec) bool {
					return imp.Path.Value == `"internal/runtime/sys"`
				}) {
					s.change(set, fn.Body.Lbrace+1, fn.Body.Lbrace+1, " pmdocTraceMap(sys.GetCallerPC());")
				}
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
					fun, ok := n.Fun.(*ast.Ident)
					if !ok {
						return true
					}
					hashed := ""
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
	gp.pmdocCompareTrace = [32]pmdocTraceEntry{}
	gp.pmdocMapTrace = [64]pmdocTraceEntry{}
	gp.pmdocCounting = true
}

//go:linkname pmdocCountedRead
func pmdocCountedRead() [7]uint64 { return getg().pmdocWork }

//go:linkname pmdocCountedStop
func pmdocCountedStop() [7]uint64 {
	gp := getg()
	gp.pmdocCounting = false
	pmdocPrintTrace("compare", gp.pmdocCompareTrace[:])
	pmdocPrintTrace("map", gp.pmdocMapTrace[:])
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
	if gp := getg(); gp != nil && gp.pmdocCounting && !pmdocRuntimeCaller(sys.GetCallerPC()) {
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

//go:linkname memclrNoHeapPointers
//go:nosplit
func memclrNoHeapPointers(ptr unsafe.Pointer, n uintptr) {
	if gp := getg(); gp != nil && gp.pmdocCounting && !pmdocRuntimeCaller(sys.GetCallerPC()) {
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
		pmdocTraceAdd(gp.pmdocCompareTrace[:], sys.GetCallerPC(), uint64(read))
	}
	return equal
}

type pmdocTraceEntry struct {
	pc uintptr
	count uint64
}

//go:nosplit
func pmdocTraceAdd(entries []pmdocTraceEntry, pc uintptr, n uint64) {
	for i := range entries[:len(entries)-1] {
		if entries[i].pc == pc || entries[i].pc == 0 {
			entries[i].pc = pc
			entries[i].count += n
			return
		}
	}
	entries[len(entries)-1].count += n
}

func pmdocPrintTrace(kind string, entries []pmdocTraceEntry) {
	for _, entry := range entries {
		if entry.count == 0 {
			continue
		}
		if entry.pc == 0 {
			println("pmdoc-map-trace", kind, "overflow", entry.count)
			continue
		}
		f := findfunc(entry.pc - 1)
		file, line := funcline1(f, entry.pc - 1, false)
		println("pmdoc-map-trace", kind, funcname(f), file, line, entry.count)
	}
}

//go:linkname pmdocTraceMap
//go:nosplit
func pmdocTraceMap(pc uintptr) {
	if gp := getg(); gp != nil && gp.pmdocCounting {
		pmdocTraceAdd(gp.pmdocMapTrace[:], pc, 1)
	}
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

import _ "unsafe"

//go:linkname pmdocTraceMap runtime.pmdocTraceMap
func pmdocTraceMap(pc uintptr)

//go:linkname pmdocMapWork runtime.pmdocCountedMapWork
func pmdocMapWork(steps, hashed uintptr)

//go:linkname pmdocMapCleared runtime.pmdocCountedMapCleared
func pmdocMapCleared(n uintptr)

func pmdocHash(n, hash uintptr) uintptr {
	pmdocMapWork(0, n)
	return hash
}

`
