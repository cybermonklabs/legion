package flags

import (
	"encoding/binary"
	"errors"
	"fmt"
	"go/ast"
	"os"
	"path/filepath"
	"strings"
)

// FormVariable chooses, for a trial of INFRA-9656, marks that also say which goroutine ran a function. Empty is the form of every day: one
// byte for each function in the whole process. "goroutine" gives each goroutine a pointer to a table of the same bytes, which a new goroutine
// takes over from the one that starts it, and each mark stores into the table of the goroutine that runs it as well; all goroutines share one
// table, and nothing of it is written. "tests" gives each test a table of its own, which is written into the directory of the process when the
// test ends. Switched off, where the process has no directory, a mark of both forms looks at the pointer and stores nothing more.
const FormVariable = "GOTESTS_MARKS"

const (
	formGoroutine = "goroutine"
	formTests     = "tests"
	testsMagic    = 0x7473_6574_6e6f6967
	testsPrefix   = "test-"
)

func markForm() (string, error) {
	switch form := os.Getenv(FormVariable); form {
	case "", formGoroutine, formTests:
		return form, nil
	default:
		return "", fmt.Errorf("%s=%q is no form of marks", FormVariable, form)
	}
}

// goroutineMark is the mark of one function in the forms with tables. To the compiler the statement stores into a counter, so it costs
// nothing where it decides what to build into callers, whatever stands on its right.
func goroutineMark(variable string, id int) string {
	return fmt.Sprintf("%s[%d] = __legionGo%s(&%s[%d]); ", variable, id, strings.TrimPrefix(variable, marksPrefix), variable, id)
}

// goroutineGroup is what the file of a group's bytes says beside them. The call is built into the mark where the program has no race detector.
func goroutineGroup(variable string) (imports, decls string) {
	return "import __legionRuntime \"runtime\"\n\n", fmt.Sprintf("\nfunc __legionGo%s(p *byte) byte { return __legionRuntime.LegionGo(p) }\n",
		strings.TrimPrefix(variable, marksPrefix))
}

// edit puts text into a file of a package of Go's own, right after a text that stands there once.
type edit struct {
	pkg, file, after, text string
	form                   func(string) bool
}

func withTables(form string) bool { return form != "" }

var allEdits = []edit{
	{"runtime", "runtime2.go", "\tvalgrindStackID uintptr\n", "\n\t// legionDelta leads from a byte of the marks to the same byte in the table of this goroutine, or is 0 where it has none.\n\tlegionDelta uintptr\n", withTables},
	{"runtime", "proc.go", "\tpp.goroutinesCreated++\n", "\tnewg.legionDelta = callergp.legionDelta\n", withTables},
}

// formHooks are the hooks of a form beside those of every day.
func formHooks(form string) []hook {
	if form != formTests {
		return nil
	}
	return []hook{{"testing", "", "tRunner", false, func(*ast.FuncDecl) (string, error) {
		return "fn = legionOwnTable(fn); ", nil
	}}}
}

// formTesting is what the copy of package testing holds beside what it holds every day.
func formTesting(form string) string {
	if form != formTests {
		return ""
	}
	return `
//go:linkname legionTestBegin runtime.legionTestBegin
func legionTestBegin(name string) uintptr

//go:linkname legionTestEnd runtime.legionTestEnd
func legionTestEnd(table uintptr)

// legionOwnTable gives the test its own table while its function runs, and writes the table before tRunner says that the test ended, after which the
// process can end.
func legionOwnTable(fn func(t *T)) func(t *T) {
	return func(t *T) {
		defer legionTestEnd(legionTestBegin(t.name))
		fn(t)
	}
}
`
}

// formRuntime are the files of the copy of the runtime that the form needs beside those of every day.
func formRuntime(form string) map[string]string {
	if form == "" {
		return nil
	}
	text := `package runtime

import (
	"internal/runtime/atomic"
	"unsafe"
)

// legionBase is the address that the first byte of each table stands for, and legionTableSize the size of a table.
var legionBase, legionTableSize uintptr

// The table of the main goroutine, which all goroutines share that no test has started. Nothing in the runtime runs code of ours before this.
func init() {
	datap := &firstmoduledata
	if atomic.Loaduintptr(&legionAt) == 0 || datap.ecovctrs == 0 {
		return
	}
	// The linker can name a begin that is up to three bytes late (go.dev/issue/58936).
	legionBase, legionTableSize = datap.covctrs-3, datap.ecovctrs-datap.covctrs+3
	at := legionTable()
	if at == 0 {
		legionBase = 0
		return
	}
	getg().legionDelta = at + physPageSize - legionBase
}

// legionTable maps a table with a page before it for what is written with it.
func legionTable() uintptr {
	// PROT_READ|PROT_WRITE, MAP_PRIVATE|MAP_ANONYMOUS
	at, failed := mmap(nil, physPageSize+legionTableSize, 0x1|0x2, 0x2|0x20, -1, 0)
	if failed != 0 {
		return 0
	}
	return uintptr(at)
}

// LegionGo stores the mark at p into the table of the goroutine that runs it, and gives what the caller stores at p itself.
//
//go:nosplit
func LegionGo(p *byte) byte {
	if d := getg().legionDelta; d != 0 {
		*(*byte)(unsafe.Add(unsafe.Pointer(p), d)) = 1
	}
	return 1
}
`
	if form == formTests {
		text += `
var legionTests atomic.Uint64

// legionTestBegin gives the goroutine of a test a table of its own, which its goroutines take over.
//
//go:linkname legionTestBegin
func legionTestBegin(name string) uintptr {
	if legionBase == 0 {
		return 0
	}
	at := legionTable()
	if at == 0 {
		return 0
	}
	datap := &firstmoduledata
	*(*[8]uintptr)(unsafe.Pointer(at)) = [8]uintptr{` + fmt.Sprint(testsMagic) + `, physPageSize, legionBase, legionTableSize, datap.covctrs, datap.ecovctrs, datap.text, datap.etext}
	room := physPageSize - 72
	if uintptr(len(name)) < room {
		room = uintptr(len(name))
	}
	*(*uintptr)(unsafe.Pointer(at + 64)) = room
	copy(unsafe.Slice((*byte)(unsafe.Pointer(at+72)), room), name)
	getg().legionDelta = at + physPageSize - legionBase
	return at
}

// legionTestEnd writes the table of a test that ended into a file of its own. What its goroutines do later goes into the table and is not
// written.
//
//go:linkname legionTestEnd
func legionTestEnd(at uintptr) {
	if at == 0 {
		return
	}
	name := append([]byte(legionDir), "/` + testsPrefix + `"...)
	var digits [20]byte
	name = append(name, itoa(digits[:], uint64(legionPid))...)
	name = append(name, '-')
	name = append(name, itoa(digits[:], legionTests.Add(1))...)
	name = append(name, 0)
	// O_RDWR with O_CREAT, O_EXCL and O_CLOEXEC
	fd := open(&name[0], 0x2|0x40|0x80|0x80000, 0o600)
	if fd < 0 {
		return
	}
	from, n := at, physPageSize+legionTableSize
	for n > 0 {
		did := write1(uintptr(fd), unsafe.Pointer(from), int32(min(n, 1<<30)))
		if did == -_EINTR {
			continue
		}
		if did <= 0 {
			break
		}
		from, n = from+uintptr(did), n-uintptr(did)
	}
	closefd(fd)
}
`
	}
	return map[string]string{"0-legion_goroutine.go": text}
}

// Tests gives the declarations that ran in each test of the processes that wrote into dir, by the names of the tests, in the form "tests". A test
// that ran more than once has what ran in each time.
func (t *Tables) Tests(dir string) (map[string][]string, error) {
	if t.laid == nil {
		return nil, errors.Join(t.unlaid, errors.New("nobody looked where the program says what it ran"))
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), testsPrefix) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		var head [9]uint64
		if _, err := binary.Decode(data, binary.LittleEndian, &head); err != nil {
			return nil, err
		}
		magic, page, base, size := head[0], head[1], head[2], head[3]
		if magic != testsMagic || uint64(len(data)) != page+size || 72+head[8] > page {
			return nil, fmt.Errorf("%s is no table of a test", e.Name())
		}
		l, moved := t.laid, head[6]-t.laid.text
		if head[7]-moved != l.etext {
			return nil, fmt.Errorf("%s is of another program", e.Name())
		}
		name := string(data[72 : 72+head[8]])
		table := data[page:]
		ran := out[name]
		for file, at := range l.at {
			ids, first := t.IDs[file], at+moved-base
			if at+moved < base || first+uint64(len(ids)) > size {
				return nil, fmt.Errorf("%s does not hold the bytes of %s", e.Name(), ids[0])
			}
			for i, id := range ids {
				if table[first+uint64(i)] != 0 {
					ran = append(ran, id)
				}
			}
		}
		out[name] = ran
	}
	return out, nil
}
