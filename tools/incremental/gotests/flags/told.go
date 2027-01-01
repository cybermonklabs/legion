package flags

import (
	"cmp"
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

//go:embed told.go.txt
var toldGo []byte

// asksGo goes into syscall and into internal/testlog, standsGo into the first alone, and logGo into the second.
const (
	asksGo = `
import _ "unsafe" // for go:linkname

//go:linkname legionHears runtime.legionHears
func legionHears(kind, name string)
`
	// A child of a test that is the same program can begin in another directory, and then its names mean other files. No package opens a file
	// before syscall is ready.
	standsGo = `
var _ = legionStands()

func legionStands() bool {
	var dir [PathMax]byte
	if n, err := Getcwd(dir[:]); err == nil && n > 1 && dir[0] == '/' {
		legionHears("D", string(dir[:n-1]))
	}
	return true
}
`
	// Package os tells a logger of each file that it opens or looks at, once there is one. With this there always is one, and the one of
	// package testing hears of everything that it would hear of otherwise. Most of it comes from syscall as well, which has callers beside
	// os. What an os.Root asks for comes from here alone, because it makes its system calls itself.
	logGo = `
type legionLog struct{}

func (legionLog) Getenv(name string) {
	if log := logger.Load(); log != nil {
		(*log).Getenv(name)
	}
}

func (legionLog) Open(name string) {
	legionHears("O", name)
	if log := logger.Load(); log != nil {
		(*log).Open(name)
	}
}

func (legionLog) Stat(name string) {
	legionHears("S", name)
	if log := logger.Load(); log != nil {
		(*log).Stat(name)
	}
}

func (legionLog) Chdir(name string) {
	legionHears("C", name)
	if log := logger.Load(); log != nil {
		(*log).Chdir(name)
	}
}
`
)

const (
	toldFile = "told"
	toldSize = 1 << 26
)

// At is a place in the source of which a process was told. Name says that it was told the name of the function there, and not the line.
type At struct {
	File string
	Line int
	Name bool
}

// Said is what the processes of a program said that wrote into one directory.
type Said struct {
	// Ran are the declarations that ran.
	Ran  []string
	Told []At
	// Anything says why the process can have been told the place of everything that ran in it, or is empty.
	Anything string
	// Started is a program that a process started, or is empty. Nobody here hears what that one used.
	Started string
}

// Ask is what a process asked of the file system or of its variables. The verb is one of those in the test log of package testing: getenv,
// stat, open, and chdir for a directory that the process went to.
type Ask struct{ Verb, Name string }

var verbs = map[byte]string{'S': "stat", 'O': "open", 'C': "chdir"}

// hook is a statement for one function of a package of Go's own, made of the names of its receiver, its parameters and its results.
type hook struct {
	pkg, receiver, name string
	// atEnd puts it before the last statement, which has to be a return.
	atEnd bool
	text  func(fn *ast.FuncDecl) (string, error)
}

var allHooks = []hook{
	{"runtime", "", "main", false, func(*ast.FuncDecl) (string, error) { return "legionBegin(); ", nil }},
	{"runtime", "Frames", "Next", true, func(fn *ast.FuncDecl) (string, error) {
		names, err := namesOf(fn.Type.Results, 2)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("legionFrame(%[1]s.PC, %[1]s.File, %[1]s.Line); ", names[0]), nil
	}},
	{"runtime", "Func", "Name", false, func(fn *ast.FuncDecl) (string, error) {
		names, err := namesOf(fn.Recv, 1)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("if %[1]s != nil { legionName(%[1]s) }; ", names[0]), nil
	}},
	{"runtime", "Func", "FileLine", false, func(fn *ast.FuncDecl) (string, error) {
		names, err := namesOf(fn.Type.Results, 2)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf(`defer func() { legionLine("L", %s, %s) }(); `, names[0], names[1]), nil
	}},
	{"runtime", "", "Stack", true, func(fn *ast.FuncDecl) (string, error) {
		names, err := namesOf(fn.Type.Params, 2)
		if err != nil {
			return "", err
		}
		back := fn.Body.List[len(fn.Body.List)-1].(*ast.ReturnStmt)
		if len(back.Results) != 1 {
			return "", errors.New("it gives back something else")
		}
		size, ok := back.Results[0].(*ast.Ident)
		if !ok {
			return "", errors.New("it gives back something else")
		}
		return fmt.Sprintf("legionText(%s[:%s]); ", names[0], size.Name), nil
	}},
	{"syscall", "", "Getenv", false, hearsFirst("E", 1)},
	{"syscall", "", "Open", false, hearsFirst("O", 3)},
	{"syscall", "", "Stat", false, hearsFirst("S", 2)},
	{"syscall", "", "Lstat", false, hearsFirst("S", 2)},
	{"syscall", "", "Access", false, hearsFirst("S", 2)},
	{"syscall", "", "Readlink", false, hearsFirst("S", 2)},
	{"syscall", "", "Chdir", false, func(fn *ast.FuncDecl) (string, error) {
		names, err := namesOf(fn.Type.Params, 1)
		results, more := namesOf(fn.Type.Results, 1)
		if err = cmp.Or(err, more); err != nil {
			return "", err
		}
		return fmt.Sprintf(`defer func() { if %s == nil { legionHears("C", %s) } }(); `, results[0], names[0]), nil
	}},
	{"syscall", "", "forkExec", false, hearsFirst("P", 3)},
	{"syscall", "", "Exec", false, hearsFirst("P", 3)},
	{"internal/testlog", "", "Logger", false, func(*ast.FuncDecl) (string, error) { return "if true { return legionLog{} }; ", nil }},
}

// hearsFirst says what the first of so many parameters is.
func hearsFirst(kind string, of int) func(*ast.FuncDecl) (string, error) {
	return func(fn *ast.FuncDecl) (string, error) {
		names, err := namesOf(fn.Type.Params, of)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("legionHears(%q, %s); ", kind, names[0]), nil
	}
}

func namesOf(list *ast.FieldList, want int) ([]string, error) {
	var names []string
	if list != nil {
		for _, field := range list.List {
			for _, name := range field.Names {
				names = append(names, name.Name)
			}
		}
	}
	if len(names) != want {
		return nil, fmt.Errorf("it has the names %v, and %d are known", names, want)
	}
	return names, nil
}

// hears writes the copies of Go's own packages that say what they told and were asked. root is another name for the directory of this Go. The
// go command takes no copy of a file in the module cache, and a Go that it fetched itself lies there, but it goes by the name alone.
func hears(out string, b *analysis.Binary) (made map[string]string, root string, err error) {
	made = map[string]string{}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return nil, "", err
	}
	for path, text := range map[string][]byte{"runtime": toldGo, "syscall": []byte(generated + "package syscall\n" + asksGo + standsGo),
		"internal/testlog": []byte(generated + "package testlog\n" + asksGo + logGo)} {
		at := slices.IndexFunc(b.Packages, func(p *analysis.Package) bool { return p.Std && p.Path == path })
		if at < 0 {
			return nil, "", fmt.Errorf("the go command lists no %s among the program's packages", path)
		}
		p := b.Packages[at]
		real, ok := strings.CutSuffix(filepath.ToSlash(p.Dir), "/src/"+path)
		if !ok {
			return nil, "", fmt.Errorf("package %s of this Go stands in %s", path, p.Dir)
		}
		if root == "" {
			if root, err = otherName(real, out); err != nil {
				return nil, "", err
			}
		}
		one, err := hearsIn(filepath.Join(out, strings.ReplaceAll(path, "/", "-")), filepath.Join(root, "src", path), p, text)
		if err != nil {
			return nil, "", fmt.Errorf("package %s of this Go: %w", path, err)
		}
		maps.Copy(made, one)
	}
	return made, root, nil
}

// otherName makes another name for the directory of this Go. It is the same for all programs of a user, because the compiled packages hold it. The
// go command does not know that: it keeps one such package for all, so with two names a program would be another file each time that
// somebody else built one. out is for a user without a directory for such things.
func otherName(real, out string) (string, error) {
	name := filepath.Join(out, "root")
	if cache, err := os.UserCacheDir(); err == nil {
		name = filepath.Join(cache, "gotests", fmt.Sprintf("go-%.16x", sha256.Sum256([]byte(real))))
	}
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return "", err
	}
	if err := os.Symlink(real, name); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	if to, err := os.Readlink(name); err != nil || to != real {
		return "", fmt.Errorf("%s leads to %q, and not to %s: %w", name, to, real, cmp.Or(err, os.ErrExist))
	}
	return name, nil
}

// hearsIn writes the copies of one package's files, which stand in the directory dir, and one more file with this text.
func hearsIn(out, dir string, p *analysis.Package, text []byte) (map[string]string, error) {
	if err := os.MkdirAll(out, 0o755); err != nil {
		return nil, err
	}
	var hooks []hook
	for _, h := range allHooks {
		if h.pkg == p.Path {
			hooks = append(hooks, h)
		}
	}
	made, placed := map[string]string{}, map[string]bool{}
	write := func(name string, data []byte) error {
		to := filepath.Join(out, name+".txt")
		made[filepath.Join(dir, name)] = to
		return os.WriteFile(to, data, 0o644)
	}
	for _, path := range p.GoFiles {
		src, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if !mayHold(string(src), hooks) {
			continue
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		at := fset.File(file.FileStart)
		var marks []mark
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			for _, h := range hooks {
				if fn.Name.Name != h.name || h.receiver != "" && (fn.Recv == nil || receiverName(fn.Recv) != h.receiver) || h.receiver == "" && fn.Recv != nil {
					continue
				}
				place := fn.Body.Lbrace + 1
				if h.atEnd {
					var back *ast.ReturnStmt
					if n := len(fn.Body.List); n > 0 {
						back, _ = fn.Body.List[n-1].(*ast.ReturnStmt)
					}
					if back == nil {
						return nil, fmt.Errorf("%s does not end with a return", h.name)
					}
					place = back.Pos()
				}
				text, err := h.text(fn)
				if err != nil {
					return nil, fmt.Errorf("%s: %w", h.name, err)
				}
				marks = append(marks, mark{at.Offset(place), text})
				placed[h.receiver+"."+h.name] = true
			}
		}
		if len(marks) > 0 {
			if err := write(filepath.Base(path), insert(src, marks)); err != nil {
				return nil, err
			}
		}
	}
	for _, h := range hooks {
		if !placed[h.receiver+"."+h.name] {
			return nil, fmt.Errorf("there is no %s", strings.TrimPrefix(h.receiver+"."+h.name, "."))
		}
	}
	return made, write("zz_legion_told.go", text)
}

// mayHold says whether a file can hold one of the functions, so that not every file of a package has to be parsed.
func mayHold(src string, hooks []hook) bool {
	for _, h := range hooks {
		if h.receiver == "" && strings.Contains(src, "\nfunc "+h.name+"(") || h.receiver != "" && strings.Contains(src, h.receiver+") "+h.name+"(") {
			return true
		}
	}
	return false
}

// Ready puts into the directory dir what the processes of a program need there. It comes before the first of them.
func Ready(dir string) error {
	name := filepath.Join(dir, toldFile)
	return errors.Join(os.WriteFile(name, nil, 0o644), os.Truncate(name, toldSize))
}

// heard is what the processes of a program were told and asked for.
type heard struct {
	places  []At
	asked   []Ask
	started string
	// anything says why they can have been told any place, and lost why they can have asked for more than is here.
	anything, lost string
}

// Asked gives what the processes asked of the file system and of their variables, in the order in which they did.
func Asked(dir string) ([]Ask, error) {
	h, err := hear(dir)
	if err == nil && h.lost != "" {
		err = errors.New(h.lost)
	}
	if err != nil {
		return nil, err
	}
	return h.asked, nil
}

// hear reads what the processes left. Without the line of a process that began there was none.
func hear(dir string) (*heard, error) {
	f, err := os.Open(filepath.Join(dir, toldFile))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var head [8]byte
	if _, err := io.ReadFull(f, head[:]); err != nil {
		return nil, err
	}
	size := binary.LittleEndian.Uint64(head[:])
	if size == 0 {
		return nil, ErrNothing
	}
	h := &heard{}
	if size > toldSize-8 {
		h.anything = "it was told and asked for more than the file for that holds"
		h.lost = h.anything
		return h, nil
	}
	text := make([]byte, size)
	if _, err := io.ReadFull(f, text); err != nil {
		return nil, err
	}
	first := 0
	// stands are the directories in which the children are.
	stands := map[int]string{}
	for line := range strings.Lines(string(text)) {
		kind, rest := line[0], strings.TrimSuffix(line[1:], "\n")
		switch verb := verbs[kind]; {
		case strings.ContainsRune(line, 0) || rest == "" && kind != 'X':
			// It was killed while it wrote, and what stands before the line can belong to another one.
			h.anything = fmt.Sprintf("nobody can read a line of what it was told and asked for: %q", line)
			h.lost = h.anything
		case kind == 'P':
			h.started = rest
		case kind == 'X':
			h.lost = "it asked for a name that does not fit into a line"
		case kind == 'E':
			h.asked = append(h.asked, Ask{"getenv", rest})
		default:
			colon := strings.LastIndexByte(rest, ':')
			n, err := strconv.Atoi(rest[colon+1:])
			switch {
			case colon < 0 || err != nil:
				h.anything = fmt.Sprintf("nobody can read a line of what it was told and asked for: %q", line)
				if verb != "" || kind == 'B' || kind == 'D' {
					h.lost = h.anything
				}
			case kind == 'B' && first == 0:
				first = n
			case kind == 'B':
				delete(stands, n)
			case kind == 'D':
				stands[n] = rest[:colon]
			case kind == 'L' || kind == 'N':
				h.places = append(h.places, At{File: rest[:colon], Line: n, Name: kind == 'N'})
			case verb == "":
				h.anything = fmt.Sprintf("it was told a place that nobody can read: %q", line)
			case n == first:
				h.asked = append(h.asked, Ask{verb, rest[:colon]})
			default:
				name := rest[:colon]
				if !filepath.IsAbs(name) {
					if stands[n] == "" {
						h.lost = fmt.Sprintf("its child asked for %q, and nobody knows in which directory", name)
					}
					// Where the directory is a link, a name with two dots means another file than it seems to, so nothing is made shorter here.
					name = stands[n] + "/" + name
				}
				if kind == 'C' {
					stands[n] = name
				} else {
					h.asked = append(h.asked, Ask{verb, name})
				}
			}
		}
	}
	return h, nil
}
