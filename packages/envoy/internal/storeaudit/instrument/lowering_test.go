package instrument

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"

	register "github.com/sjawhar/envoy/internal/storesites"
)

const (
	testModule   = "example.com/module"
	testRoot     = testModule + "/cmd/root"
	testHelper   = testModule + "/helper"
	testExternal = "example.com/external"
)

const reflectSource = `package reflect

type Type interface {
	Elem() Type
	Key() Type
	Field(int) StructField
	In(int) Type
	Out(int) Type
}

type StructField struct{ Type Type }

func TypeOf(any) Type { return nil }

func PointerTo(Type) Type { return nil }
`

const externalSource = `package external

import "github.com/nats-io/nats.go"

type Exported struct{ *nats.Conn }

type unexported struct{ *nats.Conn }

func MakeExported(conn *nats.Conn) Exported { return Exported{conn} }

func MakeHidden(conn *nats.Conn) unexported { return unexported{conn} }
`

const nativeSource = `package nats

type Msg struct{ Subject string }

type Conn struct{}

func (*Conn) PublishMsg(*Msg) error { return nil }

type JSOpt interface{}

type StreamInfo struct{}

type JetStreamManager interface {
	StreamInfo(string, ...JSOpt) (*StreamInfo, error)
}

type JetStreamContext interface{ JetStreamManager }
`

const recorderSource = `package siterecord

import "github.com/nats-io/nats.go"

type Token struct{}

type Message = nats.Msg

type Connection = nats.Conn

type Binding struct{ Root, Prelink string }

type RequestCaller struct {
	File   string
	Line   int
	Method string
}

var Prelink string

func Capture() Token { return Token{} }

func Spawn() Token { return Token{} }

func (Token) Adopt() func() { return func() {} }

func Enter(string) func() { return func() {} }

func Invoke(string, Token) func() { return func() {} }

func NativePublication(*nats.Conn, string, string) func() { return func() {} }

func CapturePromotedReceiver(any, []int) any { return nil }


func CaptureDispatchedReceiver(any, []int, string) any { return nil }

func RegisterNativePromotion(any, string, []int) bool { return true }
func NativePromotedPublication(any, []int, string, string) func() { return func() {} }

func RelayNilRecover() {}

func RegisterSourceMap(Binding, []RequestCaller) bool { return true }
`

const helperSource = `package helper

import "github.com/nats-io/nats.go"

type answer struct{ err error }

type named interface{ ~string }

type connection = nats.Conn

type Link struct{ *connection }

type Extra struct{}

type Generic[T any] struct {
	*connection
	Value T
}

func Anonymous() any { return struct{ *connection; Extra }{} }

func Hidden[T any](conn *nats.Conn) any {
	type repeated struct{ *connection; Value T }
	return repeated{connection: conn}
}

type Reader struct{}

func LookupAs[N named](js nats.JetStreamContext, name N) (answer, error) {
	_, err := js.StreamInfo(string(name))
	return answer{err}, err
}

func (Reader) Lookup[N named](js nats.JetStreamContext, name N) (answer, error) {
	return LookupAs(js, name)
}

func Use(read func(nats.JetStreamContext, string) (answer, error), js nats.JetStreamContext) {
	read(js, "S")
}
`

const earlyRootSource = `package main

var early = requesting("early")
`

const rootSource = `package main

import (
	"github.com/nats-io/nats.go"

	"example.com/external"
	"example.com/module/helper"
)

var js nats.JetStreamContext

var first = requesting("first")

var second = plain("second")

func requesting(name string) string {
	if js != nil {
		js.StreamInfo("S")
	}
	return name
}

func plain(name string) string { return name }

type flag bool

func wanted(js nats.JetStreamContext, asked flag) {
	if asked {
		js.StreamInfo("S")
	}
}

func linked() *helper.Link { return &helper.Link{} }

type publisher interface{ PublishMsg(*nats.Msg) error }

type owner struct{ *nats.Conn }

func (owner) PublishMsg(message *nats.Msg) error { return nil }

func dispatch[C publisher](conn C, message *nats.Msg) error {
	return conn.PublishMsg(message)
}

func localFirst(conn *nats.Conn) publisher {
	type repeated struct{ *nats.Conn }
	return repeated{conn}
}

func localSecond(conn *nats.Conn) publisher {
	type repeated struct{ owner }
	return repeated{owner{conn}}
}

func main() {
	helper.Use(helper.LookupAs, js)
	helper.Use(helper.Reader{}.Lookup, js)
	link := helper.Link{}
	link.PublishMsg(&nats.Msg{Subject: first})
	publish := link.PublishMsg
	publish(&nats.Msg{Subject: second})
	linked().PublishMsg(&nats.Msg{Subject: first})
	held := linked().PublishMsg
	defer held(&nats.Msg{Subject: first})
	defer link.PublishMsg(&nats.Msg{Subject: second})
	defer helper.Link.PublishMsg(link, &nats.Msg{Subject: second})
	go link.PublishMsg(&nats.Msg{Subject: second})
	go linked().PublishMsg(&nats.Msg{Subject: second})
	go wanted(js, first == second)
	launched := js
	go helper.Use(helper.LookupAs, launched)
	go helper.Use(helper.Reader{}.Lookup, launched)
	var dynamic publisher = &link
	dynamic.PublishMsg(&nats.Msg{Subject: first})
	bound := dynamic.PublishMsg
	bound(&nats.Msg{Subject: first})
	defer dynamic.PublishMsg(&nats.Msg{Subject: second})
	publisher.PublishMsg(dynamic, &nats.Msg{Subject: second})
	dispatch(helper.Generic[int]{}, &nats.Msg{Subject: first})
	anonymous := struct{ *nats.Conn; helper.Extra }{}
	dispatch(anonymous, &nats.Msg{Subject: first})
	dispatch(localFirst(nil), &nats.Msg{Subject: first})
	dispatch(localSecond(nil), &nats.Msg{Subject: first})
	helper.Anonymous()
	inferred := external.MakeExported(nil)
	dispatch(inferred, &nats.Msg{Subject: first})
	hidden := external.MakeHidden(nil)
	dispatch(hidden, &nats.Msg{Subject: first})
	helper.Hidden[string](nil)
}
`

func TestGeneratedSourcesKeepTypesAndInitializationOrder(t *testing.T) {
	directory := t.TempDir()
	sources := []struct {
		path, module, name, file, text string
		imports                        []string
	}{
		{"reflect", "std", "reflect", "reflect/reflect.go", reflectSource, nil},
		{natsGo, natsGo, "nats", "native/nats.go", nativeSource, nil},
		{testExternal, testExternal, "external", "external/external.go", externalSource, []string{natsGo}},
		{testModule + "/internal/siterecord", testModule, "siterecord", "internal/siterecord/siterecord.go", recorderSource, []string{natsGo}},
		{testHelper, testModule, "helper", "helper/helper.go", helperSource, []string{natsGo}},
		{testRoot, testModule, "main", "cmd/root/main.go", rootSource, []string{natsGo, testHelper, testExternal}},
	}
	loaded := map[string]*packages.Package{}
	for _, source := range sources {
		name := filepath.Join(directory, filepath.FromSlash(source.file))
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(source.text), 0o600); err != nil {
			t.Fatal(err)
		}
		pkg := &packages.Package{PkgPath: source.path, Name: source.name, CompiledGoFiles: []string{name},
			Module: &packages.Module{Path: source.module, GoVersion: "1.27"}, Imports: map[string]*packages.Package{}}
		for _, imported := range source.imports {
			pkg.Imports[imported] = loaded[imported]
		}
		loaded[source.path] = pkg
	}
	earlyPath := filepath.Join(directory, "cmd/root/early.go")
	if err := os.WriteFile(earlyPath, []byte(earlyRootSource), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded[testRoot].CompiledGoFiles = append([]string{earlyPath}, loaded[testRoot].CompiledGoFiles...)
	function := originOf(t, rootSource, "cmd/root/main.go", "LookupAs, js")
	method := originOf(t, rootSource, "cmd/root/main.go", "Lookup, js")
	launchedFunction := originOf(t, rootSource, "cmd/root/main.go", "LookupAs, launched")
	launchedMethod := originOf(t, rootSource, "cmd/root/main.go", "Lookup, launched")
	config := Config{ModuleDir: directory, ModulePath: testModule, Roots: []string{testRoot}, Index: &register.Index{
		Version: register.IndexVersion, Sites: []register.IndexedSite{{Origin: function}, {Origin: method}, {Origin: launchedFunction}, {Origin: launchedMethod}},
	}}
	p := &program{
		fset: token.NewFileSet(), module: directory, byPath: map[string]*sourcePackage{}, bodies: map[string]*ast.File{},
		closures: map[string]map[string]bool{testRoot: {testRoot: true, testHelper: true}},
	}
	// The recorder is in the module but only generated sources import it.
	checked := map[*packages.Package]*types.Package{}
	for _, pkg := range []string{testModule + "/internal/siterecord", testRoot} {
		if _, err := p.check(config, loaded[pkg], checked); err != nil {
			t.Fatal(err)
		}
	}
	out, err := generate(config, p)
	if err != nil {
		t.Fatal(err)
	}
	if err := out.Bind("prelink"); err != nil {
		t.Fatal(err)
	}

	fset, imports := token.NewFileSet(), importMap{}
	var order []string
	promotionsBeforeFirst := false
	for _, source := range sources {
		var files []*ast.File
		parse := func(name string, data []byte) {
			file, err := parser.ParseFile(fset, name, data, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, file)
		}
		if source.module != testModule || source.name == "siterecord" {
			parse(source.file, []byte(source.text))
		}
		for _, file := range out.Files {
			if path.Dir(file.Path) == path.Dir(source.file) {
				parse(file.Path, file.Data)
			}
		}
		info := &types.Info{}
		settings := types.Config{Importer: imports, GoVersion: "go1.27"}
		pkg, err := settings.Check(source.path, fset, files, info)
		if err != nil {
			t.Fatalf("typecheck the generated %s: %v", source.path, err)
		}
		imports[source.path] = pkg
		if source.path == testRoot {
			for _, initialized := range info.InitOrder {
				if name := initialized.Lhs[0].Name(); name != "_" {
					order = append(order, name)
					continue
				}
				if call, ok := initialized.Rhs.(*ast.CallExpr); ok {
					if ident, ok := call.Fun.(*ast.Ident); ok && ident.Name == "storeauditRegisterPromotions" && len(order) == 0 {
						promotionsBeforeFirst = true
					}
				}
			}
		}
	}
	if want := []string{"early", "first", "second"}; !slices.Equal(order, want) {
		t.Errorf("the generated package initializes %v, want %v", order, want)
	}
	if !promotionsBeforeFirst {
		t.Errorf("storeauditRegisterPromotions did not initialize before the package's first variable; order=%v", order)
	}

	for _, row := range []struct {
		name   string
		origin register.Origin
		target string
	}{
		{"function", function, "LookupAs"}, {"method", method, "Reader.Lookup"},
		{"launched function", launchedFunction, "LookupAs"}, {"launched method", launchedMethod, "Reader.Lookup"},
	} {
		t.Run(row.name, func(t *testing.T) {
			caller := register.Source{Package: testRoot, Function: "main", Origin: row.origin}
			held := slices.IndexFunc(out.Maps[0].Origins, func(origin register.GeneratedOrigin) bool { return origin.Source == caller })
			if held < 0 {
				t.Fatalf("no origin names %+v", caller)
			}
			want := register.Source{Package: testHelper, Function: row.target}
			if target := out.Maps[0].Origins[held].Target; target.Package != want.Package || target.Function != want.Function {
				t.Errorf("the origin's target is %+v, want %+v", target, want)
			}
			if !slices.ContainsFunc(out.Maps[0].Applications, func(call register.GeneratedApplication) bool {
				return call.Source == caller && call.Position.File == PositionRoot+"helper/"+AdapterFile &&
					call.Target.Package == want.Package && call.Target.Function == want.Function
			}) {
				t.Errorf("no application in the helper's package keeps the caller %+v", caller)
			}
		})
	}
}

func TestALaterPackagesTypeOverAKnownHolderIsRegistered(t *testing.T) {
	t.Parallel()
	native := types.NewPackage(natsGo, "nats")
	conn := types.NewNamed(types.NewTypeName(token.NoPos, native, "Conn", nil), types.NewStruct(nil, nil), nil)
	receiver := types.NewVar(token.NoPos, native, "", types.NewPointer(conn))
	failed := types.NewTuple(types.NewVar(token.NoPos, native, "", types.Universe.Lookup("error").Type()))
	conn.AddMethod(types.NewFunc(token.NoPos, native, "PublishMsg", types.NewSignatureType(receiver, nil, nil, nil, failed, false)))
	held := types.NewPackage("example.com/held", "held")
	holder := types.NewNamed(types.NewTypeName(token.NoPos, held, "holder", nil),
		types.NewStruct([]*types.Var{types.NewField(token.NoPos, held, "Conn", types.NewPointer(conn), true)}, nil), nil)
	index := &promotionIndex{census: &census{program: &program{bodies: map[string]*ast.File{}}}}
	index.add(holder)
	index.mark()
	made := types.NewSignatureType(nil, nil, nil, nil, types.NewTuple(types.NewVar(token.NoPos, held, "", holder)), false)
	index.add(made)
	index.mark()
	if !index.hasUnemitted(made, nil) {
		t.Fatal("a function that returns a known holder leads to no registration")
	}
	plain := types.NewSignatureType(nil, nil, nil, nil, failed, false)
	index.add(plain)
	index.mark()
	if index.hasUnemitted(plain, nil) {
		t.Fatal("a function that returns no holder leads to a registration")
	}
}

func originOf(t *testing.T, source, file, marker string) register.Origin {
	t.Helper()
	before, _, found := strings.Cut(source, marker)
	if !found {
		t.Fatalf("the source holds no %q", marker)
	}
	return register.Origin{Path: file, Line: strings.Count(before, "\n") + 1, Column: len(before) - strings.LastIndex(before, "\n")}
}
