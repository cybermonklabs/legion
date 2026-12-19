// Package writingcheckform holds the writing check's marks of a multipart artifact upload's form:
// artifactUploadFormValues (internal/dispatch/api/writing_check_fields.go) marks each form value a
// multipart upload carries prose, or not prose with the reason it is not, as the field registry
// (proseRegistry) marks a JSON request's members, so the check reads every value a person reads
// as prose on a file upload too.
//
// The rule reads package api's own non-test files, in api's pass. The form values an upload
// carries are each value the functions of Readers read by a constant name, through
// Request.FormValue, Request.PostFormValue or Request.FormFile of net/http, as the name a call of
// multipartJSONField is handed last, instantiated or not, or as a key of
// Request.MultipartForm.Value; a name read through a variable (the parameter of
// multipartJSONField) is read where its caller names it. Besides those, each /api/v2 row whose
// body is an upload (bodyUpload) declares the form values its multipart body carries beside its
// file: each top-level JSON member of its Body.Type, an embedded struct with no JSON name read
// through, as encoding/json reads them. It reports each value read or declared that the map does
// not mark, each value the map marks that the JSON upload (JSON) also carries with another prose
// mark than the registry gives that member, each value the map marks that nothing reads or
// declares, and each value of Prose the map does not mark prose: the check reads the summary of
// every upload and the content of a Markdown one.
//
// A mark is read as the server holds it: a proseMark literal, a package-level variable holding
// one, or a call of a function of api whose body returns one (rawAs[T]()); it marks a value
// prose where its prose is true, and not prose with a reason where its why is not empty. A mark
// in any other form is reported where it is rather than passed over. The rule is held to what it
// must see, so it cannot pass by seeing nothing: each function of Readers is declared, the
// values they read include each of Seen, a /api/v2 row takes an upload body, and the registry
// marks the JSON upload's members.
package writingcheckform

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"reflect"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

// Analyzer reports, in api's pass, each form value of a multipart artifact upload that
// artifactUploadFormValues does not mark, marks against the JSON upload's member, or marks with
// nothing reading it.
var Analyzer = &analysis.Analyzer{
	Name:     "writingcheckform",
	Doc:      "reports a form value a multipart artifact upload of package api reads by name or a /api/v2 upload row declares that artifactUploadFormValues does not mark prose or not prose with a reason, a mark that differs from proseRegistry's mark of the JSON upload's member, a mark nothing reads or declares, and a summary or content not marked prose",
	Requires: []*analysis.Analyzer{routes.Analyzer},
	Run:      run,
}

const (
	// apiPackage is the package of the uploads and the marks.
	apiPackage = routes.APIPackage
	// formMarks is the map of the form values' marks, and registry the field registry of a JSON
	// request's members.
	formMarks = "artifactUploadFormValues"
	registry  = "proseRegistry"
	// JSON is the request type of a JSON artifact upload, whose members the registry marks.
	JSON = "jsonArtifactUpload"
	// jsonFieldReader is the function that decodes one form value as JSON, by the name it is handed
	// last.
	jsonFieldReader = "multipartJSONField"
)

// Readers are the functions, by the name astread.FuncName gives them, that read a multipart
// artifact upload's form by name at /api/v1 and /api/v2: the upload itself, and the JSON field
// reader it calls.
var Readers = []string{"server.multipartArtifactUpload", jsonFieldReader}

// Seen are form values the readers read, named so the rule cannot pass by seeing nothing.
var Seen = []string{"summary", "file"}

// Prose are the form values the check reads on every upload that carries them: the summary of
// every upload and the content of a Markdown one.
var Prose = []string{"content", "summary"}

// formReads are the methods of net/http's Request that read a form value by the name they are
// handed first.
var formReads = []string{"FormValue", "PostFormValue", "FormFile"}

// mark is what a proseMark says of one value: prose, or not prose with the reason why.
type mark struct {
	prose bool
	why   string
}

// marked is whether the mark says either.
func (m mark) marked() bool { return m.prose || m.why != "" }

// entry is one value a map of marks names, where its key is written, and its mark.
type entry struct {
	at   token.Pos
	mark mark
}

// reader reads api's non-test files.
type reader struct {
	pass   *analysis.Pass
	files  []*ast.File
	values map[*types.Var]ast.Expr
}

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != apiPackage {
		return nil, nil
	}
	r := &reader{pass: pass, values: map[*types.Var]ast.Expr{}}
	for _, file := range pass.Files {
		if !strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			r.files = append(r.files, file)
		}
	}
	for name, value := range astread.Vars(r.files) {
		if object, ok := pass.TypesInfo.Defs[name].(*types.Var); ok {
			r.values[object] = value
		}
	}
	read := r.formValuesRead()
	declared := r.uploadRowFields()
	marks, ok := r.marksOf(formMarks, "the form values' marks")
	if !ok {
		return nil, nil
	}
	for _, value := range slices.Sorted(maps.Keys(read)) {
		if !marks[value].mark.marked() {
			report.Reportf(pass, read[value], "the multipart upload reads the form value %q, which %s does not mark: mark it prose, or not prose with the reason it is not", value, formMarks)
		}
	}
	for _, row := range declared {
		for _, value := range row.fields {
			if !marks[value].mark.marked() {
				report.Reportf(pass, row.at, "%s declares the upload field %q, which %s does not mark: mark it prose, or not prose with the reason it is not", row.name, value, formMarks)
			}
		}
	}
	r.matchTheJSONUpload(marks)
	for _, value := range slices.Sorted(maps.Keys(marks)) {
		if _, isRead := read[value]; !isRead && !slices.ContainsFunc(declared, func(row uploadRow) bool { return slices.Contains(row.fields, value) }) {
			report.Reportf(pass, marks[value].at, "%s marks %q, which no upload reads or declares: delete the line", formMarks, value)
		}
	}
	for _, value := range Prose {
		if found, named := marks[value]; !named {
			report.Absence(pass, r.declarationOf(formMarks), "%s does not mark the upload's %s form value prose: the check reads it", formMarks, value)
		} else if !found.mark.prose {
			report.Reportf(pass, found.at, "%s does not mark the upload's %s form value prose: the check reads it", formMarks, value)
		}
	}
	return nil, nil
}

// formValuesRead is each form value the functions of Readers read by a constant name, at the
// first place it is read. A function of Readers that api does not declare is reported at api's
// first package clause, and a value of Seen none of them reads at the upload's declaration.
func (r *reader) formValuesRead() map[string]token.Pos {
	read := map[string]token.Pos{}
	note := func(expression ast.Expr) {
		if name, ok := astread.StringValue(r.pass, expression); ok {
			if _, noted := read[name]; !noted {
				read[name] = expression.Pos()
			}
		}
	}
	var first token.Pos
	for _, name := range Readers {
		declaration := r.function(name)
		if declaration == nil {
			report.Absence(r.pass, token.NoPos, "package api declares no %s, which reads a multipart upload's form by name: name the function that does in writingcheckform.Readers", name)
			continue
		}
		if !first.IsValid() {
			first = declaration.Pos()
		}
		ast.Inspect(declaration.Body, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.CallExpr:
				called := r.called(node)
				switch {
				case called == nil:
				case called.Pkg() != nil && called.Pkg().Path() == "net/http" && receiverNamed(called, "Request") && slices.Contains(formReads, called.Name()) && len(node.Args) > 0:
					note(node.Args[0])
				case called.Pkg() == r.pass.Pkg && called.Name() == jsonFieldReader && len(node.Args) > 0:
					note(node.Args[len(node.Args)-1])
				}
			case *ast.IndexExpr:
				if values, ok := ast.Unparen(node.X).(*ast.SelectorExpr); ok && values.Sel.Name == "Value" {
					if form, ok := ast.Unparen(values.X).(*ast.SelectorExpr); ok && form.Sel.Name == "MultipartForm" {
						note(node.Index)
					}
				}
			}
			return true
		})
	}
	for _, value := range Seen {
		if _, ok := read[value]; !ok {
			report.Absence(r.pass, first, "the rule reads no %s form value off the multipart upload (writingcheckform.Readers), so it would pass by seeing nothing: point the rule at the functions that read the upload's form", value)
		}
	}
	return read
}

// function is the declaration of api's non-test files that astread.FuncName names name, or nil.
func (r *reader) function(name string) *ast.FuncDecl {
	for _, file := range r.files {
		for _, declaration := range file.Decls {
			if fn, ok := declaration.(*ast.FuncDecl); ok && fn.Body != nil && astread.FuncName(fn) == name {
				return fn
			}
		}
	}
	return nil
}

// declarationOf is the declaration of the package-level variable name, or token.NoPos.
func (r *reader) declarationOf(name string) token.Pos {
	for declared := range astread.Vars(r.files) {
		if declared.Name == name {
			return declared.Pos()
		}
	}
	return token.NoPos
}

// called is the function or method call names, through the type arguments a generic one is
// instantiated with (f[T](…)); nil for a call through a value, a conversion or a builtin.
func (r *reader) called(call *ast.CallExpr) *types.Func {
	fun := ast.Unparen(call.Fun)
	switch generic := fun.(type) {
	case *ast.IndexExpr:
		fun = ast.Unparen(generic.X)
	case *ast.IndexListExpr:
		fun = ast.Unparen(generic.X)
	}
	var object types.Object
	switch fun := fun.(type) {
	case *ast.Ident:
		object = r.pass.TypesInfo.Uses[fun]
	case *ast.SelectorExpr:
		if selection, ok := r.pass.TypesInfo.Selections[fun]; ok {
			object = selection.Obj()
		} else {
			object = r.pass.TypesInfo.Uses[fun.Sel]
		}
	}
	called, _ := object.(*types.Func)
	if called != nil {
		called = called.Origin()
	}
	return called
}

// receiverNamed reports whether fn is a method of the named type name, or of a pointer to it.
func receiverNamed(fn *types.Func, name string) bool {
	receiver := fn.Signature().Recv()
	if receiver == nil {
		return false
	}
	named, ok := throughPointers(receiver.Type()).(*types.Named)
	return ok && named.Obj().Name() == name
}

// uploadRow is a /api/v2 row whose body is an upload, by "<method> /api/v2<pattern>", where it is
// declared, and the fields its body type declares.
type uploadRow struct {
	name   string
	at     token.Pos
	fields []string
}

// uploadRowFields is every row whose body is an upload (bodyUpload) and names a Body.Type, with
// the top-level JSON members of that type. A table with no such row is reported at api's first
// package clause.
func (r *reader) uploadRowFields() []uploadRow {
	var rows []uploadRow
	read, _ := r.pass.ResultOf[routes.Analyzer].(*routes.Result)
	if read != nil {
		for _, declared := range read.Declared {
			declaration := declared.Declaration
			if !declaration.Row || declaration.BodyKind != "bodyUpload" || declared.Request == nil {
				continue
			}
			rows = append(rows, uploadRow{
				name:   declaration.Method + " /api/v2" + declaration.Pattern,
				at:     declared.Call.Pos(),
				fields: members(declared.Request, map[types.Type]bool{}),
			})
		}
	}
	if len(rows) == 0 {
		report.Absence(r.pass, token.NoPos, "no /api/v2 row of api's route table takes an upload body (bodyUpload) with a Body.Type, so the rule reads no field an upload row declares")
	}
	return rows
}

// members is each top-level JSON member of t as encoding/json reads it: an exported field by its
// json tag's name, or its own where the tag names none; an embedded struct with no JSON name read
// through as members of t; a field the tag names "-", and an unexported one, left out. seen holds
// each struct type read on the way, so a type that embeds a pointer to itself ends.
func members(t types.Type, seen map[types.Type]bool) []string {
	t = throughPointers(t)
	structure, ok := t.Underlying().(*types.Struct)
	if !ok || seen[t] {
		return nil
	}
	seen[t] = true
	var names []string
	for index := range structure.NumFields() {
		field := structure.Field(index)
		if !field.Exported() && !field.Embedded() {
			continue
		}
		name, _, _ := strings.Cut(reflect.StructTag(structure.Tag(index)).Get("json"), ",")
		if name == "-" {
			continue
		}
		if field.Embedded() && name == "" {
			if _, isStruct := throughPointers(field.Type()).Underlying().(*types.Struct); isStruct {
				names = append(names, members(field.Type(), seen)...)
				continue
			}
		}
		if !field.Exported() {
			continue
		}
		if name == "" {
			name = field.Name()
		}
		names = append(names, name)
	}
	return names
}

// throughPointers is t with every pointer read through.
func throughPointers(t types.Type) types.Type {
	for {
		pointer, ok := t.Underlying().(*types.Pointer)
		if !ok {
			return t
		}
		t = pointer.Elem()
	}
}

// marksOf is each entry of the package-level variable name, a map literal of marks keyed by string
// constants, by its key. A variable the package does not declare, or one in a form the rule cannot
// read, is reported, and ok is false.
func (r *reader) marksOf(name, what string) (map[string]entry, bool) {
	value := astread.Value(r.files, name)
	if value == nil {
		report.Absence(r.pass, token.NoPos, "package api declares no variable %s, so the rule cannot read %s", name, what)
		return nil, false
	}
	literal, ok := astread.Composite(r.pass, ast.Unparen(value), name, what)
	if !ok {
		return nil, false
	}
	return r.entries(literal, name), true
}

// entries is each entry of literal, a map literal of marks keyed by string constants that the
// variable name holds, by its key; an entry whose key or mark the rule cannot read is reported
// and left out.
func (r *reader) entries(literal *ast.CompositeLit, name string) map[string]entry {
	marks := map[string]entry{}
	for _, key := range astread.Keys(r.pass, literal, name, "a value and its mark") {
		read, ok := r.markOf(key.Value, 0)
		if !ok {
			report.Reportf(r.pass, key.Value.Pos(), "the rule cannot read the mark %s gives %q: write it as a proseMark literal, a package-level variable holding one, or a call of a function of api that returns one", name, key.Name)
			continue
		}
		marks[key.Name] = entry{at: key.At, mark: read}
	}
	return marks
}

// markOf reads a mark: a proseMark literal naming each field it sets, a package-level variable
// holding one, or a call of a function of api whose body is one return of one. depth bounds the
// variables and calls followed, so a mark that names itself ends.
func (r *reader) markOf(expression ast.Expr, depth int) (mark, bool) {
	if depth > 8 {
		return mark{}, false
	}
	switch expression := ast.Unparen(expression).(type) {
	case *ast.Ident:
		variable, ok := r.pass.TypesInfo.Uses[expression].(*types.Var)
		if !ok || r.values[variable] == nil {
			return mark{}, false
		}
		return r.markOf(r.values[variable], depth+1)
	case *ast.CallExpr:
		called := r.called(expression)
		if called == nil || called.Pkg() != r.pass.Pkg {
			return mark{}, false
		}
		declaration := r.function(called.Name())
		if declaration == nil || len(declaration.Body.List) != 1 {
			return mark{}, false
		}
		returned, ok := declaration.Body.List[0].(*ast.ReturnStmt)
		if !ok || len(returned.Results) != 1 {
			return mark{}, false
		}
		return r.markOf(returned.Results[0], depth+1)
	case *ast.CompositeLit:
		var read mark
		for _, element := range expression.Elts {
			pair, ok := element.(*ast.KeyValueExpr)
			if !ok {
				return mark{}, false
			}
			field, ok := pair.Key.(*ast.Ident)
			if !ok {
				return mark{}, false
			}
			value := r.pass.TypesInfo.Types[pair.Value].Value
			switch field.Name {
			case "prose":
				if value == nil || value.Kind() != constant.Bool {
					return mark{}, false
				}
				read.prose = constant.BoolVal(value)
			case "why":
				if value == nil || value.Kind() != constant.String {
					return mark{}, false
				}
				read.why = constant.StringVal(value)
			}
		}
		return read, true
	}
	return mark{}, false
}

// matchTheJSONUpload reports each value marks marks that the JSON upload also carries with
// another prose mark than the registry gives that member, and the registry's entry for the JSON
// upload where the rule cannot find it.
func (r *reader) matchTheJSONUpload(marks map[string]entry) {
	value := astread.Value(r.files, registry)
	if value == nil {
		report.Absence(r.pass, token.NoPos, "package api declares no variable %s, so the rule cannot read the marks of the JSON upload (%s) the form values match", registry, JSON)
		return
	}
	literal, ok := astread.Composite(r.pass, ast.Unparen(value), registry, "the marks of the JSON upload")
	if !ok {
		return
	}
	upload, _ := r.pass.Pkg.Scope().Lookup(JSON).(*types.TypeName)
	for _, element := range literal.Elts {
		pair, ok := element.(*ast.KeyValueExpr)
		if !ok || upload == nil || !types.Identical(r.typeFor(pair.Key), upload.Type()) {
			continue
		}
		members, ok := ast.Unparen(pair.Value).(*ast.CompositeLit)
		if !ok {
			report.Reportf(r.pass, pair.Value.Pos(), "%s's entry for %s is no composite literal, so the rule cannot read the marks the form values match", registry, JSON)
			return
		}
		json := r.entries(members, registry)
		for _, member := range slices.Sorted(maps.Keys(json)) {
			form, named := marks[member]
			if form.mark.prose == json[member].mark.prose {
				continue
			}
			at := json[member].at
			if named {
				at = form.at
			}
			report.Reportf(r.pass, at, "%s marks the upload's form value %q prose=%v, and %s marks the JSON upload's member prose=%v: a value the JSON upload also carries has the JSON member's mark", formMarks, member, form.mark.prose, registry, json[member].mark.prose)
		}
		return
	}
	report.Reportf(r.pass, value.Pos(), "%s has no entry for %s, so the rule cannot read the marks the form values match", registry, JSON)
}

// typeFor is the type a registry key names: T of reflect.TypeFor[T](), nil for a key in any other
// form.
func (r *reader) typeFor(key ast.Expr) types.Type {
	call, ok := ast.Unparen(key).(*ast.CallExpr)
	if !ok {
		return nil
	}
	instance, ok := ast.Unparen(call.Fun).(*ast.IndexExpr)
	if !ok {
		return nil
	}
	called := r.called(call)
	if called == nil || called.Pkg() == nil || called.Pkg().Path() != "reflect" || called.Name() != "TypeFor" {
		return nil
	}
	return r.pass.TypesInfo.TypeOf(instance.Index)
}
