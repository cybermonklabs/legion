package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
)

const (
	envoyDir    = "packages/envoy"
	envoybusDir = "packages/envoy/envoybus"
	envoyModule = "github.com/sjawhar/envoy"
	busImport   = envoyModule + "/internal/bus"
)

// added prints each exported declaration of package bus and of envoybus that head has and base
// lacks, and for each of bus's the files of packages/envoy outside internal/bus that use it at
// head, tests left out. It reports false on an envoybus addition or an added bus operation that no
// such file uses; non-operations are listed without requiring a user.
func added(r repository, base, head string, stdout io.Writer) (bool, error) {
	b, err := r.commit(base)
	if err != nil {
		return false, err
	}
	h, err := r.commit(head)
	if err != nil {
		return false, err
	}
	additions := map[string][]string{}
	var operations map[string]bool
	for _, dir := range []string{busDir, envoybusDir} {
		var keys [2]map[string]bool
		for i, commit := range []string{b, h} {
			sources, err := r.goSources(commit, dir)
			if err != nil {
				return false, err
			}
			if keys[i], err = exportedKeys(sources); err != nil {
				return false, fmt.Errorf("at %s: %w", commit, err)
			}
		}
		for _, key := range slices.Sorted(maps.Keys(keys[1])) {
			if _, exists := keys[0][key]; !exists {
				additions[dir] = append(additions[dir], key)
			}
		}
		if dir == busDir {
			operations = keys[1]
		}
	}
	users := map[string]map[string]bool{}
	if len(additions[busDir]) > 0 {
		if users, err = busUsers(r, h); err != nil {
			return false, err
		}
	}
	ok := true
	for _, key := range additions[busDir] {
		callers := "no caller"
		if files := users[key]; len(files) > 0 {
			callers = strings.Join(slices.Sorted(maps.Keys(files)), " ")
		}
		if !operations[key] {
			fmt.Fprintf(stdout, "bus %s: %s (not an operation)\n", key, callers)
			continue
		}
		if len(users[key]) == 0 {
			ok = false
		}
		fmt.Fprintf(stdout, "bus %s: %s\n", key, callers)
	}
	for _, key := range additions[envoybusDir] {
		ok = false
		fmt.Fprintf(stdout, "envoybus %s: added to envoybus\n", key)
	}
	if ok {
		fmt.Fprintln(stdout, "each added operation has a caller")
	}
	return ok, nil
}

// exportedKeys maps each exported declaration's key to whether it is an operation: a function or
// a method of an exported type. Error methods of unexported result types add no operation.
func exportedKeys(sources map[string][]byte) (map[string]bool, error) {
	keys := map[string]bool{}
	for file, src := range sources {
		f, err := parser.ParseFile(token.NewFileSet(), file, src, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if d.Name.IsExported() {
					keys[declarationKey(d)] = d.Recv == nil || ast.IsExported(receiverName(d.Recv.List[0].Type))
				}
			case *ast.GenDecl:
				for _, s := range d.Specs {
					switch s := s.(type) {
					case *ast.TypeSpec:
						if s.Name.IsExported() {
							keys[s.Name.Name] = false
						}
					case *ast.ValueSpec:
						for _, n := range s.Names {
							if n.IsExported() {
								keys[n.Name] = false
							}
						}
					}
				}
			}
		}
	}
	return keys, nil
}

// busUsers is, for each key of a declaration of package bus at head, the files that use it: the
// sources of each package of packages/envoy outside internal/bus that imports bus, type-checked
// against bus's own declarations, every other import an empty package (stubImporter). A file uses
// a declaration where the check resolves a name of it to the declaration, a method called on a
// value of bus's type included, and a type where an expression of it holds a value of the type,
// as the result of an operation the file calls does. A call through an interface the caller
// declares is no use.
func busUsers(r repository, head string) (map[string]map[string]bool, error) {
	fset := token.NewFileSet()
	sources, err := r.goSources(head, busDir)
	if err != nil {
		return nil, err
	}
	files, err := parseBuildable(fset, sources)
	if err != nil {
		return nil, err
	}
	imports := &stubImporter{}
	bus := typeCheck(busImport, fset, files, imports, nil)
	imports.checked = map[string]*types.Package{busImport: bus}
	out, err := r.git("", "grep", "-l", "-z", "-F", "-e", strconv.Quote(busImport), head, "--", envoyDir+"/")
	if err != nil && exitCode(err) != 1 {
		return nil, err
	}
	dirs := map[string]bool{}
	for _, name := range strings.Split(string(out), "\x00") {
		file := strings.TrimPrefix(name, head+":")
		if strings.HasSuffix(file, ".go") && !strings.HasSuffix(file, "_test.go") && !strings.HasPrefix(file, busDir+"/") &&
			!slices.Contains(strings.Split(file, "/"), "testdata") {
			dirs[path.Dir(file)] = true
		}
	}
	users := map[string]map[string]bool{}
	use := func(key string, pos token.Pos) {
		if users[key] == nil {
			users[key] = map[string]bool{}
		}
		users[key][fset.Position(pos).Filename] = true
	}
	for _, dir := range slices.Sorted(maps.Keys(dirs)) {
		sources, err := r.goSources(head, dir)
		if err != nil {
			return nil, err
		}
		files, err := parseBuildable(fset, sources)
		if err != nil {
			return nil, err
		}
		info := &types.Info{Uses: map[*ast.Ident]types.Object{}, Types: map[ast.Expr]types.TypeAndValue{}}
		typeCheck(envoyModule+strings.TrimPrefix(dir, envoyDir), fset, files, imports, info)
		for ident, obj := range info.Uses {
			if obj.Pkg() != bus {
				continue
			}
			if key := objectKey(obj); key != "" {
				use(key, ident.Pos())
			}
		}
		for expr, value := range info.Types {
			if named := heldType(value.Type); named != nil && named.Obj().Pkg() == bus {
				use(named.Origin().Obj().Name(), expr.Pos())
			}
		}
	}
	return users, nil
}

// heldType is the named type a value of t holds: t's own, or that of the elements of the pointer,
// slice, array, map or channel t is.
func heldType(t types.Type) *types.Named {
	for {
		switch u := t.(type) {
		case *types.Named:
			return u
		case *types.Pointer:
			t = u.Elem()
		case *types.Slice:
			t = u.Elem()
		case *types.Array:
			t = u.Elem()
		case *types.Map:
			t = u.Elem()
		case *types.Chan:
			t = u.Elem()
		default:
			return nil
		}
	}
}

// parseBuildable parses each source whose build constraint holds with no tag set but gc, so a
// package's files of one build do not declare a name twice.
func parseBuildable(fset *token.FileSet, sources map[string][]byte) ([]*ast.File, error) {
	var files []*ast.File
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		expr, err := buildConstraint(sources[name])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if expr != nil && !expr.Eval(func(tag string) bool { return tag == "gc" }) {
			continue
		}
		f, err := parser.ParseFile(fset, name, sources[name], parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		files = append(files, f)
	}
	return files, nil
}

// objectKey is the key exportedKeys gives obj's declaration: a method's Receiver.Name, a
// package-level name's name, and "" for anything else, a struct field or a method an interface
// declares.
func objectKey(obj types.Object) string {
	if f, ok := obj.(*types.Func); ok {
		if recv := f.Signature().Recv(); recv != nil {
			t := recv.Type()
			if p, ok := t.(*types.Pointer); ok {
				t = p.Elem()
			}
			if n, ok := t.(*types.Named); ok {
				if _, isInterface := n.Underlying().(*types.Interface); !isInterface {
					return n.Origin().Obj().Name() + "." + f.Name()
				}
			}
			return ""
		}
	}
	if obj.Parent() == obj.Pkg().Scope() {
		return obj.Name()
	}
	return ""
}
