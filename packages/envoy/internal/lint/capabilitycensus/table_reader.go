package capabilitycensus

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"
)

const tableFiles = "capability_census*.go"

const lowerTablePlace = "lower_tables.go of package capabilitycensus"

// Read answers the census as the pass of package api reads it: Stops of the files
// capability_census*.go of dir, package api's directory, with the tables this package compiles.
// It holds package api's own Census.UnreadDeletes alone: each other package keeps its own beside its functions.
func Read(dir string) (Census, error) {
	files, err := filepath.Glob(filepath.Join(dir, tableFiles))
	if err != nil {
		return Census{}, err
	}
	return readStops(files, os.ReadFile)
}

func passTables(pass *analysis.Pass) (Census, error) {
	if !serverCode(pass.Pkg.Path()) || strings.HasSuffix(pass.Pkg.Name(), "test") {
		return lowerTables, nil
	}
	var files []string
	for _, name := range pass.IgnoredFiles {
		if matched, _ := filepath.Match(tableFiles, filepath.Base(name)); matched {
			files = append(files, name)
		}
	}
	if pass.Pkg.Path() == apiPath {
		return readStops(files, pass.ReadFile)
	}
	table := lowerTables
	if len(files) == 0 {
		return table, nil
	}
	err := readTable(files, pass.ReadFile, "unreadDeletes", &table.UnreadDeletes)
	return table, err
}

func readStops(files []string, read func(string) ([]byte, error)) (Census, error) {
	table := lowerTables
	err := readTable(files, read, "Stops", &table)
	return table, err
}

type servedTables struct {
	Implementers  map[string][]string
	DepsFields    map[string]string
	MainHashes    map[string]string
	DepsReads     map[string]map[string]string
	ResultOnly    map[string]string
	ThirdParty    map[string]ThirdPartyRead
	OutboundReads map[string]string
}

type servedTablesFact struct {
	JSON []byte
}

func (*servedTablesFact) AFact() {}

func (f *servedTablesFact) String() string {
	return "served census tables of " + strconv.Itoa(len(f.JSON)) + " bytes"
}

func exportServedTables(pass *analysis.Pass, table Census) error {
	text, err := json.Marshal(servedTables{Implementers: table.Implementers, DepsFields: table.DepsFields, MainHashes: table.MainHashes,
		DepsReads: table.DepsReads, ResultOnly: table.ResultOnly, ThirdParty: table.ThirdParty, OutboundReads: table.OutboundReads})
	if err != nil {
		return err
	}
	pass.ExportPackageFact(&servedTablesFact{JSON: text})
	return nil
}

func importServedTables(pass *analysis.Pass) (servedTables, error) {
	var table servedTables
	for _, imported := range pass.Pkg.Imports() {
		var fact servedTablesFact
		if imported.Path() == apiPath && pass.ImportPackageFact(imported, &fact) {
			err := json.Unmarshal(fact.JSON, &table)
			return table, err
		}
	}
	return table, errors.New("package api's pass gives it no census tables: import package api, and mend what its own pass reports of its " + tableFiles + " files")
}

type tableReader struct {
	fset     *token.FileSet
	declared map[string]*tableValue
}

type tableValue struct {
	name          *ast.Ident
	value         ast.Expr
	reading, read bool
}

func readTable(files []string, read func(string) ([]byte, error), name string, into any) error {
	r := &tableReader{fset: token.NewFileSet(), declared: map[string]*tableValue{}}
	for _, path := range files {
		text, err := read(path)
		if err != nil {
			return err
		}
		file, err := parser.ParseFile(r.fset, filepath.Base(path), text, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, declaration := range file.Decls {
			if err := r.declare(declaration); err != nil {
				return err
			}
		}
	}
	if err := r.named(ast.NewIdent(name), reflect.ValueOf(into).Elem()); err != nil {
		return err
	}
	for _, each := range slices.Sorted(maps.Keys(r.declared)) {
		if value := r.declared[each]; !value.read {
			return r.fault(value.name, "nothing %s holds names %s: name it there, or take it out", name, each)
		}
	}
	return nil
}

func (r *tableReader) declare(declaration ast.Decl) error {
	general, ok := declaration.(*ast.GenDecl)
	if !ok || general.Tok != token.CONST && general.Tok != token.VAR {
		return r.fault(declaration, "a census table file declares constants and variables alone")
	}
	for _, spec := range general.Specs {
		value := spec.(*ast.ValueSpec)
		if len(value.Names) != 1 || len(value.Values) != 1 || value.Type != nil {
			return r.fault(spec, "a declaration of a census table file gives one name its value, and no type")
		}
		name := value.Names[0]
		if slices.Contains([]string{"nil", "true", "false", "Drops", "Holds"}, name.Name) {
			return r.fault(name, "%s is reserved by the census table reader", name.Name)
		}
		if bare, _ := ast.Unparen(value.Values[0]).(*ast.Ident); bare != nil && bare.Name == "nil" {
			return r.fault(value, "a declaration cannot hold bare nil: set the Census field to nil directly")
		}
		if r.declared[name.Name] != nil {
			return r.fault(name, "%s is declared twice", name.Name)
		}
		r.declared[name.Name] = &tableValue{name: name, value: value.Values[0]}
	}
	return nil
}

func (r *tableReader) fault(at ast.Node, format string, args ...any) error {
	message := fmt.Sprintf(format, args...)
	if !at.Pos().IsValid() {
		return errors.New(message)
	}
	return fmt.Errorf("%s: %s", r.fset.Position(at.Pos()), message)
}

func (r *tableReader) named(name *ast.Ident, into reflect.Value) error {
	switch kind := into.Kind(); {
	case name.Name == "nil" && (kind == reflect.Map || kind == reflect.Slice):
		into.SetZero()
		return nil
	case kind == reflect.Bool && (name.Name == "true" || name.Name == "false"):
		into.SetBool(name.Name == "true")
		return nil
	case into.Type() == reflect.TypeFor[Kind]() && name.Name == "Drops":
		into.SetInt(int64(Drops))
		return nil
	case into.Type() == reflect.TypeFor[Kind]() && name.Name == "Holds":
		into.SetInt(int64(Holds))
		return nil
	}
	value := r.declared[name.Name]
	switch {
	case value == nil:
		return r.fault(name, "no %s file the build leaves out declares %s: declare it in one, and name that file in the srcs of the package's go_library",
			tableFiles, name.Name)
	case value.reading:
		return r.fault(name, "%s is named in its own value", name.Name)
	}
	value.reading, value.read = true, true
	defer func() { value.reading = false }()
	return r.decode(value.value, into, false)
}

func (r *tableReader) decode(expr ast.Expr, into reflect.Value, elided bool) error {
	want := strings.ReplaceAll(into.Type().String(), "capabilitycensus.", "")
	switch x := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return r.named(x, into)
	case *ast.BasicLit:
		if x.Kind == token.STRING && into.Kind() == reflect.String {
			text, err := strconv.Unquote(x.Value)
			into.SetString(text)
			return err
		}
		if x.Kind == token.INT && into.Type() == reflect.TypeFor[int]() {
			number, err := strconv.Atoi(x.Value)
			if err != nil {
				return err
			}
			if strconv.Itoa(number) != x.Value {
				return r.fault(x, "an integer in a census table is plain decimal")
			}
			into.SetInt(int64(number))
			return nil
		}
	case *ast.UnaryExpr:
		if x.Op == token.SUB && into.Type() == reflect.TypeFor[int]() {
			err := r.decode(x.X, into, false)
			into.SetInt(-into.Int())
			return err
		}
	case *ast.BinaryExpr:
		if x.Op == token.ADD && into.Kind() == reflect.String {
			if err := r.decode(x.X, into, false); err != nil {
				return err
			}
			left := into.String()
			if err := r.decode(x.Y, into, false); err != nil {
				return err
			}
			into.SetString(left + into.String())
			return nil
		}
	case *ast.CompositeLit:
		if x.Type == nil && !elided || x.Type != nil && types.ExprString(x.Type) != want {
			break
		}
		switch into.Kind() {
		case reflect.Struct:
			return r.fields(x, into, want)
		case reflect.Map:
			return r.entries(x, into, want)
		case reflect.Slice:
			return r.elements(x, into, want)
		}
	}
	return r.fault(expr, "this is no %s: a census table holds literals and the names of its own files' declarations, and calls nothing", want)
}

func (r *tableReader) fields(literal *ast.CompositeLit, into reflect.Value, want string) error {
	set := map[string]bool{}
	for _, element := range literal.Elts {
		pair, _ := element.(*ast.KeyValueExpr)
		if pair == nil {
			return r.fault(element, "a value of a %s names no field", want)
		}
		name, _ := pair.Key.(*ast.Ident)
		if name == nil || !into.FieldByName(name.Name).IsValid() {
			return r.fault(pair.Key, "%s has no field %s", want, types.ExprString(pair.Key))
		}
		if set[name.Name] {
			return r.fault(name, "a %s sets %s twice", want, name.Name)
		}
		set[name.Name] = true
		if into.Type() == reflect.TypeFor[Census]() && !reflect.ValueOf(lowerTables).FieldByName(name.Name).IsZero() {
			return r.fault(name, "Census.%s is kept in %s, where the passes that read it find it", name.Name, lowerTablePlace)
		}
		if err := r.decode(pair.Value, into.FieldByName(name.Name), false); err != nil {
			return err
		}
	}
	if into.Type() != reflect.TypeFor[Census]() {
		return nil
	}
	for index := range into.NumField() {
		if name := into.Type().Field(index).Name; !set[name] && reflect.ValueOf(lowerTables).Field(index).IsZero() {
			return r.fault(literal, "Stops leaves out Census.%s: set it, to nil where it holds nothing", name)
		}
	}
	return nil
}

func (r *tableReader) entries(literal *ast.CompositeLit, into reflect.Value, want string) error {
	into.Set(reflect.MakeMapWithSize(into.Type(), len(literal.Elts)))
	for _, element := range literal.Elts {
		pair, _ := element.(*ast.KeyValueExpr)
		if pair == nil {
			return r.fault(element, "an entry of a %s has no key", want)
		}
		key, value := reflect.New(into.Type().Key()).Elem(), reflect.New(into.Type().Elem()).Elem()
		if err := r.decode(pair.Key, key, true); err != nil {
			return err
		}
		if into.MapIndex(key).IsValid() {
			return r.fault(pair.Key, "a %s holds the key %v twice", want, key.Interface())
		}
		if err := r.decode(pair.Value, value, true); err != nil {
			return err
		}
		into.SetMapIndex(key, value)
	}
	return nil
}

func (r *tableReader) elements(literal *ast.CompositeLit, into reflect.Value, want string) error {
	into.Set(reflect.MakeSlice(into.Type(), len(literal.Elts), len(literal.Elts)))
	for index, element := range literal.Elts {
		if _, keyed := element.(*ast.KeyValueExpr); keyed {
			return r.fault(element, "an element of a %s has a key", want)
		}
		if err := r.decode(element, into.Index(index), true); err != nil {
			return err
		}
	}
	return nil
}
