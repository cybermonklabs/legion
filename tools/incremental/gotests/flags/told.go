package flags

import (
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

//go:embed told.go.txt
var toldGo []byte

const (
	toldFile = "told"
	toldSize = 1 << 20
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
}

// hook is a statement for one function of the runtime, made of the names of its receiver, its parameters and its results.
type hook struct {
	receiver, name string
	// atEnd puts it before the last statement, which has to be a return.
	atEnd bool
	text  func(fn *ast.FuncDecl) (string, error)
}

var hooks = []hook{
	{"", "main", false, func(*ast.FuncDecl) (string, error) { return "legionBegin(); ", nil }},
	{"Frames", "Next", true, func(fn *ast.FuncDecl) (string, error) {
		names, err := namesOf(fn.Type.Results, 2)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("legionFrame(%[1]s.PC, %[1]s.File, %[1]s.Line); ", names[0]), nil
	}},
	{"Func", "Name", false, func(fn *ast.FuncDecl) (string, error) {
		names, err := namesOf(fn.Recv, 1)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("if %[1]s != nil { legionName(%[1]s) }; ", names[0]), nil
	}},
	{"Func", "FileLine", false, func(fn *ast.FuncDecl) (string, error) {
		names, err := namesOf(fn.Type.Results, 2)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf(`defer func() { legionLine("L", %s, %s) }(); `, names[0], names[1]), nil
	}},
	{"", "Stack", true, func(fn *ast.FuncDecl) (string, error) {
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

// hears writes the copy of the runtime that says what it told.
func hears(out string, b *analysis.Binary) (map[string]string, error) {
	var runtime *analysis.Package
	for _, p := range b.Packages {
		if p.Std && p.Path == "runtime" {
			runtime = p
		}
	}
	if runtime == nil {
		return nil, errors.New("the go command lists no runtime among the program's packages")
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return nil, err
	}
	made, placed := map[string]string{}, map[string]bool{}
	write := func(name string, data []byte) error {
		to := filepath.Join(out, filepath.Base(name)+".txt")
		made[name] = to
		return os.WriteFile(to, data, 0o644)
	}
	for _, path := range runtime.GoFiles {
		src, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if !mayHold(string(src)) {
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
						return nil, fmt.Errorf("the runtime's %s does not end with a return", h.name)
					}
					place = back.Pos()
				}
				text, err := h.text(fn)
				if err != nil {
					return nil, fmt.Errorf("the runtime's %s: %w", h.name, err)
				}
				marks = append(marks, mark{at.Offset(place), text})
				placed[h.receiver+"."+h.name] = true
			}
		}
		if len(marks) > 0 {
			if err := write(path, insert(src, marks)); err != nil {
				return nil, err
			}
		}
	}
	for _, h := range hooks {
		if !placed[h.receiver+"."+h.name] {
			return nil, fmt.Errorf("this Go's runtime has no %s", strings.TrimPrefix(h.receiver+"."+h.name, "."))
		}
	}
	return made, write(filepath.Join(runtime.Dir, "zz_legion_told.go"), toldGo)
}

// mayHold says whether a file can hold one of the functions, so that not every file of the runtime has to be parsed.
func mayHold(src string) bool {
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

// told reads what the processes were told. Without the line of a process that began there was none.
func told(dir string) (places []At, anything string, err error) {
	f, err := os.Open(filepath.Join(dir, toldFile))
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	var head [8]byte
	if _, err := io.ReadFull(f, head[:]); err != nil {
		return nil, "", err
	}
	size := binary.LittleEndian.Uint64(head[:])
	if size == 0 {
		return nil, "", ErrNothing
	}
	if size > toldSize-8 {
		return nil, "it was told more places than the file for them holds", nil
	}
	text := make([]byte, size)
	if _, err := io.ReadFull(f, text); err != nil {
		return nil, "", err
	}
	for line := range strings.Lines(string(text)) {
		line = strings.TrimSuffix(line, "\n")
		if line == "B" {
			continue
		}
		colon := strings.LastIndexByte(line, ':')
		if colon < 1 || line[0] != 'L' && line[0] != 'N' || strings.ContainsRune(line, 0) {
			anything = fmt.Sprintf("it was told a place that nobody can read: %q", line)
			continue
		}
		n, err := strconv.Atoi(line[colon+1:])
		if err != nil {
			anything = fmt.Sprintf("it was told a place that nobody can read: %q", line)
			continue
		}
		places = append(places, At{File: line[1:colon], Line: n, Name: line[0] == 'N'})
	}
	return places, anything, nil
}
