// drives compares the read drives of Dispatch's API as a program holds them, before and after the
// split, because a copy's row stands in no literal.
//
//	drives <before.zip> <after.zip> <scratch folder>
//
// For each side it writes a module of the drive lists, of each init and each blank variable that
// names one, and of every declaration that those need. It runs the module, which prints each row
// with its members, and it ends with 1 when the two sides print different rows. A constant of a
// package that the archive does not hold is its own name, on both sides.
package main

import (
	"archive/zip"
	"bytes"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const (
	module     = "github.com/sjawhar/envoy"
	root       = "packages/envoy/"
	apitest    = "internal/dispatch/api/apitest"
	testserver = apitest + "/testserver"
)

var lists = []string{"ReadRowDrives", "GetWriteDrives", "readDriveCopies", "getWriteDriveCopies"}

func stop(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "drives: "+format+"\n", args...)
	os.Exit(2)
}

type file struct {
	name    string
	src     []byte
	fset    *token.FileSet
	ast     *ast.File
	imports map[string]*ast.ImportSpec
	folders map[string]string
	keep    []string
	used    map[string]bool
}

func (f *file) text(n ast.Node) string {
	return string(f.src[f.fset.Position(n.Pos()).Offset:f.fset.Position(n.End()).Offset])
}

type declared struct {
	in   *file
	node ast.Node
	word string
}

type side struct {
	archive map[string][]*zip.File
	folders map[string]map[string]declared
	files   map[string][]*file
	taken   map[ast.Node]bool
	// methods holds the methods of each generic type, which a list of module rows calls.
	methods map[string][]declared
	// unknown holds the names that a drive reads from a package outside the archive.
	unknown map[string]map[string]bool
}

func built(src []byte) bool {
	for line := range strings.Lines(string(src)) {
		if strings.HasPrefix(line, "package ") {
			return true
		}
		if !constraint.IsGoBuild(line) {
			continue
		}
		expr, err := constraint.Parse(strings.TrimSpace(line))
		if err != nil {
			stop("%v", err)
		}
		return expr.Eval(func(tag string) bool {
			return tag == "testhooks" || tag == "linux" || tag == "amd64" || tag == "unix" || strings.HasPrefix(tag, "go1.")
		})
	}
	return true
}

func (s *side) load(folder string) map[string]declared {
	if names, ok := s.folders[folder]; ok {
		return names
	}
	names := map[string]declared{}
	s.folders[folder] = names
	for _, entry := range s.archive[folder] {
		base := path.Base(entry.Name)
		if !strings.HasSuffix(base, ".go") || strings.HasSuffix(base, "_test.go") {
			continue
		}
		r, err := entry.Open()
		if err != nil {
			stop("%v", err)
		}
		src, err := io.ReadAll(r)
		if err != nil {
			stop("%v", err)
		}
		if !built(src) {
			continue
		}
		f := &file{name: base, src: src, fset: token.NewFileSet(), imports: map[string]*ast.ImportSpec{}, folders: map[string]string{}, used: map[string]bool{}}
		if f.ast, err = parser.ParseFile(f.fset, entry.Name, src, 0); err != nil {
			stop("%v", err)
		}
		for _, spec := range f.ast.Imports {
			at, _ := strconv.Unquote(spec.Path.Value)
			name := path.Base(at)
			if spec.Name != nil {
				name = spec.Name.Name
			}
			f.imports[name] = spec
			if inside, ok := strings.CutPrefix(at, module+"/"); ok {
				f.folders[name] = inside
			}
		}
		s.files[folder] = append(s.files[folder], f)
		for _, decl := range f.ast.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				if decl.Recv == nil && decl.Name.Name != "init" {
					names[decl.Name.Name] = declared{f, decl, ""}
				}
				if of, _, generic := strings.Cut(receiver(f, decl), "["); generic {
					s.methods[of] = append(s.methods[of], declared{f, decl, ""})
				}
			case *ast.GenDecl:
				whole := decl.Tok == token.CONST && slices.ContainsFunc(decl.Specs, func(spec ast.Spec) bool { return len(spec.(*ast.ValueSpec).Values) == 0 })
				for _, spec := range decl.Specs {
					held := declared{f, spec, decl.Tok.String() + " "}
					if whole {
						held = declared{f, decl, ""}
					}
					switch spec := spec.(type) {
					case *ast.TypeSpec:
						names[spec.Name.Name] = held
					case *ast.ValueSpec:
						for _, name := range spec.Names {
							if name.Name != "_" {
								names[name.Name] = held
							}
						}
					}
				}
			}
		}
	}
	return names
}

func (s *side) take(folder string, d declared) {
	if s.taken[d.node] {
		return
	}
	s.taken[d.node] = true
	d.in.keep = append(d.in.keep, d.word+d.in.text(d.node))
	names := s.load(folder)
	var visit func(n ast.Node) bool
	visit = func(n ast.Node) bool {
		if picked, ok := n.(*ast.SelectorExpr); ok {
			of, ok := picked.X.(*ast.Ident)
			if !ok || d.in.imports[of.Name] == nil {
				ast.Inspect(picked.X, visit)
				return false
			}
			d.in.used[of.Name] = true
			other := d.in.folders[of.Name]
			if other != "" && len(s.archive[other]) == 0 {
				if s.unknown[other] == nil {
					s.unknown[other] = map[string]bool{}
				}
				s.unknown[other][picked.Sel.Name] = true
			} else if other != "" {
				found, ok := s.load(other)[picked.Sel.Name]
				if !ok {
					stop("%s names %s.%s, which %s does not declare", d.in.name, of.Name, picked.Sel.Name, other)
				}
				s.take(other, found)
			}
			return false
		}
		if name, ok := n.(*ast.Ident); ok && (name.Obj == nil || d.in.ast.Scope.Lookup(name.Name) == name.Obj) {
			if found, ok := names[name.Name]; ok {
				s.take(folder, found)
			}
		}
		return true
	}
	ast.Inspect(d.node, visit)
	if spec, ok := d.node.(*ast.TypeSpec); ok && spec.TypeParams != nil {
		for _, method := range s.methods[spec.Name.Name] {
			s.take(folder, method)
		}
	}
}

func receiver(f *file, decl *ast.FuncDecl) string {
	if decl.Recv == nil {
		return ""
	}
	return strings.TrimPrefix(f.text(decl.Recv.List[0].Type), "*")
}

const printer = `package main

import (
	"fmt"
	"reflect"
	"regexp"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func show(v reflect.Value) string {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return "nil"
		}
		if re, ok := v.Interface().(*regexp.Regexp); ok {
			return fmt.Sprintf("%q", re.String())
		}
		return show(v.Elem())
	case reflect.Func:
		return fmt.Sprintf("func %v", !v.IsNil())
	case reflect.Struct:
		text := "{"
		for i := range v.NumField() {
			text += v.Type().Field(i).Name + ":" + show(v.Field(i)) + " "
		}
		return text + "}"
	case reflect.Slice:
		text := "["
		for i := range v.Len() {
			text += show(v.Index(i)) + " "
		}
		return text + "]"
	case reflect.String:
		return fmt.Sprintf("%q", v.String())
	case reflect.Int, reflect.Uint8:
		return fmt.Sprint(v)
	case reflect.Bool:
		return fmt.Sprint(v.Bool())
	}
	panic("a drive has a member of kind " + v.Kind().String())
}

func main() {
	for name, rows := range map[string]map[string]apitest.RowDrive{"ReadRowDrives": testserver.ReadRowDrives, "GetWriteDrives": apitest.GetWriteDrives} {
		for key, row := range rows {
			fmt.Printf("%s\t%s\t%s\n", name, key, show(reflect.ValueOf(row)))
		}
	}
}
`

func rows(archive, work string) map[string]string {
	held, err := zip.OpenReader(archive)
	if err != nil {
		stop("%v", err)
	}
	s := &side{archive: map[string][]*zip.File{}, folders: map[string]map[string]declared{}, files: map[string][]*file{}, taken: map[ast.Node]bool{}, methods: map[string][]declared{}, unknown: map[string]map[string]bool{}}
	for _, entry := range held.File {
		folder := strings.TrimPrefix(path.Dir(entry.Name), root)
		s.archive[folder] = append(s.archive[folder], entry)
	}
	for folder, list := range map[string]string{testserver: "ReadRowDrives", apitest: "GetWriteDrives"} {
		found, ok := s.load(folder)[list]
		if !ok {
			stop("%s declares no %s", folder, list)
		}
		s.take(folder, found)
		for _, f := range s.files[folder] {
			for _, decl := range f.ast.Decls {
				adds := false
				switch decl := decl.(type) {
				case *ast.FuncDecl:
					adds = decl.Recv == nil && decl.Name.Name == "init"
				case *ast.GenDecl:
					value, ok := decl.Specs[0].(*ast.ValueSpec)
					adds = ok && decl.Tok == token.VAR && value.Names[0].Name == "_"
				}
				if adds && slices.ContainsFunc(lists, func(list string) bool { return strings.Contains(f.text(decl), list) }) {
					s.take(folder, declared{f, decl, ""})
				}
			}
		}
	}
	write := func(name, text string) {
		at := filepath.Join(work, name)
		if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
			stop("%v", err)
		}
		if err := os.WriteFile(at, []byte(text), 0o644); err != nil {
			stop("%v", err)
		}
	}
	write("go.mod", "module "+module+"\n\ngo 1.25\n")
	write("main.go", printer)
	for folder, files := range s.files {
		for _, f := range files {
			if len(f.keep) == 0 {
				continue
			}
			text := "package " + f.ast.Name.Name + "\n\n"
			for _, name := range slices.Sorted(maps.Keys(f.used)) {
				text += "import " + f.text(f.imports[name]) + "\n"
			}
			write(filepath.Join(folder, f.name), text+"\n"+strings.Join(f.keep, "\n\n")+"\n")
		}
	}
	for folder, names := range s.unknown {
		text := "package " + path.Base(folder) + "\n"
		for _, name := range slices.Sorted(maps.Keys(names)) {
			text += "\nconst " + name + " = " + strconv.Quote(path.Base(folder)+"."+name) + "\n"
		}
		write(filepath.Join(folder, "unknown.go"), text)
	}
	run := exec.Command("go", "run", ".")
	run.Dir, run.Env = work, append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod")
	var out, said bytes.Buffer
	run.Stdout, run.Stderr = &out, &said
	if err := run.Run(); err != nil {
		stop("%s: %v\n%s", work, err, said.String())
	}
	found := map[string]string{}
	for line := range strings.Lines(out.String()) {
		list, rest, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
		key, row, _ := strings.Cut(rest, "\t")
		found[list+" "+key] = row
	}
	return found
}

func main() {
	if len(os.Args) != 4 {
		stop("want <before.zip> <after.zip> <scratch folder>")
	}
	before, after := rows(os.Args[1], filepath.Join(os.Args[3], "before")), rows(os.Args[2], filepath.Join(os.Args[3], "after"))
	differ := 0
	for _, key := range slices.Sorted(maps.Keys(before)) {
		if row, ok := after[key]; !ok {
			fmt.Printf("lost: %s\n", key)
			differ++
		} else if row != before[key] {
			fmt.Printf("changed: %s\n  before %s\n  after  %s\n", key, before[key], row)
			differ++
		}
	}
	for _, key := range slices.Sorted(maps.Keys(after)) {
		if _, ok := before[key]; !ok {
			fmt.Printf("added: %s\n", key)
			differ++
		}
	}
	count := map[string]int{}
	for key := range after {
		list, _, _ := strings.Cut(key, " ")
		count[list]++
	}
	for _, list := range slices.Sorted(maps.Keys(count)) {
		fmt.Printf("%s: %d rows with their members resolved\n", list, count[list])
	}
	if differ != 0 {
		fmt.Printf("drives: %d rows differ\n", differ)
		os.Exit(1)
	}
}
