// Package headsreads holds plan D30's inventory of the reads of pull_request_heads on the results
// path of package internal/dispatch/delivery, and plan D32's rule that a read-only read keeps
// nothing after its request.
//
// Each head read of the results path is one statement for both of its callers, a writer's results
// read and a read-only caller's, with one function that takes the request's answers (HeadAnswers):
// resultsHeadsReads, the census of internal/dispatch/delivery/read_only_fold_test.go, names each
// with its function and its statement, and TestEachHeadsReadOnTheResultsPathIsOneStatement there
// runs each and holds it to sending that one statement. A second copy of a writer's read, or a
// second entry point of one, would be a read no test holds to the writer's statement; and an
// answer kept past its request would make a read-only read answer what another request learned.
// The rule reads the package's non-test files, as go build selects them, by name, and reports:
//
//   - a type but answerShapes that holds an answer shape, directly or through another such type,
//     and every function or method that takes one, as a parameter or as its receiver;
//   - a field of a type the server holds for the process that processHolds does not name, and a
//     field it names that the type does not hold;
//   - a function or method that takes the request's answers and that the registry
//     (resultsHeadsReads, answeredReads) does not name;
//   - a name in the registry that the package does not declare;
//   - a read whose statement is not a constant or variable of the package, or is not reached from
//     the read's function, or is reached from another exported function: a second entry point.
//
// A name is read as every declaration of the package it could refer to, so a method call reaches
// every method of that name, and a keyed field of a literal of a package struct type, where that
// type declares the field a headsStatement, is read as a declaration of its own: a constructor
// that builds a read's statement into its type runs nothing, and the method that reads the field
// runs it.
//
// The censuses are a test file's, so the rule is judged in the pass of package delivery whose files
// hold its test files; the package's plain pass reports nothing.
package headsreads

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer reports each break of the heads reads' inventory of package delivery, and each type,
// field or function that keeps a request's answers past it.
var Analyzer = &analysis.Analyzer{
	Name: "headsreads",
	Doc:  "reports, in internal/dispatch/delivery, a type that keeps a request's answers past it, a field of a process-held type processHolds does not name, a function taking HeadAnswers that resultsHeadsReads and answeredReads do not name, a stale entry of those censuses, and a heads read whose statement its one function does not reach or another exported function reaches",
	Run:  run,
}

const (
	// deliveryPackage is the package whose source and test files the rule reads.
	deliveryPackage = "github.com/sjawhar/envoy/internal/dispatch/delivery"
	// requestAnswers is the type the reads of the results path take one request's answers in: the
	// heads its read-throughs learned from GitHub and stored nowhere.
	requestAnswers = "HeadAnswers"
	// headsStatementType is the type of a read's statement held in a struct's field.
	headsStatementType = "headsStatement"
	// The test files' censuses.
	readsCensus    = "resultsHeadsReads"
	answeredCensus = "answeredReads"
	shapesCensus   = "answerShapes"
	holdsCensus    = "processHolds"
)

// headsRead is one row of resultsHeadsReads: the read's name, its one function and the name of
// its statement, each with where the row says it.
type headsRead struct {
	read, function, statement       string
	readAt, functionAt, statementAt token.Pos
}

// named is one name a census holds, with where it holds it.
type named struct {
	name string
	at   token.Pos
}

// processHold is one entry of processHolds: a type and the fields it holds.
type processHold struct {
	named
	fields []named
}

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != deliveryPackage {
		return nil, nil
	}
	var files []*ast.File
	censuses := map[string]ast.Expr{}
	tests := false
	for _, file := range pass.Files {
		if !strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			files = append(files, file)
			continue
		}
		tests = true
		for _, name := range []string{readsCensus, answeredCensus, shapesCensus, holdsCensus} {
			if value := packageValue(file, name); value != nil {
				censuses[name] = value
			}
		}
	}
	if !tests {
		return nil, nil
	}
	missing := false
	for _, name := range []string{readsCensus, answeredCensus, shapesCensus, holdsCensus} {
		if censuses[name] == nil {
			report.Absence(pass, token.NoPos, "no test file of package delivery declares %s, so the heads reads of the results path are held to no inventory", name)
			missing = true
		}
	}
	if missing {
		return nil, nil
	}
	reads, readsOK := readRows(pass, censuses[readsCensus])
	answered, answeredOK := stringList(pass, answeredCensus, censuses[answeredCensus])
	shapes, shapesOK := stringList(pass, shapesCensus, censuses[shapesCensus])
	holds, holdsOK := holdEntries(pass, censuses[holdsCensus])
	if !readsOK || !answeredOK || !shapesOK || !holdsOK {
		return nil, nil
	}

	source := readSource(files)
	keeping := source.keepingTypes(shapes)
	for _, name := range slices.Sorted(maps.Keys(keeping)) {
		report.Reportf(pass, source.types[name].Pos(), "the type %s holds %s, so it keeps answers past the request that read them. "+
			"A read-only results read keeps nothing after its request (plan D32): pass the answers to that request's reads alone",
			name, keeping[name])
	}
	for _, hold := range holds {
		spec, declared := source.types[hold.name]
		if !declared {
			report.Reportf(pass, hold.at, "%s names %s, which is no type of the package", holdsCensus, hold.name)
			continue
		}
		structure, isStruct := spec.Type.(*ast.StructType)
		if !isStruct {
			report.Reportf(pass, spec.Pos(), "%s names %s, which is no struct", holdsCensus, hold.name)
			continue
		}
		listed := map[string]bool{}
		for _, field := range hold.fields {
			listed[field.name] = true
		}
		held := map[string]bool{}
		for _, field := range structure.Fields.List {
			for _, fieldName := range fieldNames(field) {
				held[fieldName] = true
				if !listed[fieldName] {
					report.Reportf(pass, field.Pos(), "%s holds %s, which %s does not name: the server holds a %s for the process, so the field "+
						"keeps what it holds across requests. A read-only results read keeps nothing after its request (plan D32): "+
						"carry what it learns for that request alone (HeadAnswers, BranchCarry)",
						hold.name, fieldName, holdsCensus, hold.name)
				}
			}
		}
		for _, field := range hold.fields {
			if !held[field.name] {
				report.Reportf(pass, field.at, "%s names %s.%s, which %s does not hold", holdsCensus, hold.name, field.name, hold.name)
			}
		}
	}

	registered := map[string]bool{}
	for _, name := range answered {
		registered[name.name] = true
	}
	for _, read := range reads {
		registered[read.function] = true
	}
	answers := map[string]string{requestAnswers: requestAnswers}
	for _, function := range source.functions {
		if kept := function.takes(keeping, true); kept != "" {
			report.Reportf(pass, function.decl.Pos(), "%s takes answers kept across requests, in %s (plan D32)", function.key, kept)
		}
		if registered[function.key] {
			continue
		}
		if takes := function.takes(answers, false); takes != "" {
			report.Reportf(pass, function.decl.Pos(), "%s takes the request's answers as %s, and the registry names it nowhere (%s, %s): "+
				"it is a second copy of a writer's read, which no test holds to the writer's statement. "+
				"Run the read's one statement instead, through the read's one function",
				function.key, takes, readsCensus, answeredCensus)
		}
	}

	for _, name := range answered {
		if source.function(name.name) == nil {
			report.Reportf(pass, name.at, "%s names %s, which is no function or method of the package", answeredCensus, name.name)
		}
	}
	for _, read := range reads {
		if source.function(read.read) == nil && !source.values[read.read] {
			report.Reportf(pass, read.readAt, "%s names the read %s, which the package does not declare", readsCensus, read.read)
		}
		function := source.function(read.function)
		if function == nil {
			report.Reportf(pass, read.functionAt, "the read %s names its function %s, which is no function of the package", read.read, read.function)
		}
		if !source.values[read.statement] {
			report.Reportf(pass, read.statementAt, "the read %s names its statement %q, which is no constant or variable of the package", read.read, read.statement)
			continue
		}
		if function != nil && !source.reaches(read.function, read.statement, "") {
			report.Absence(pass, function.decl.Pos(), "%s does not run %s, the one statement of the read %s", read.function, read.statement, read.read)
		}
		for _, other := range source.functions {
			if other.key == read.function || !token.IsExported(other.decl.Name.Name) {
				continue
			}
			if source.reaches(other.key, read.statement, read.function) {
				report.Reportf(pass, other.decl.Pos(), "%s runs %s, the one statement of the read %s, and not through %s: "+
					"it is a second entry point of the read, which a caller can pick in place of the other. "+
					"Give the read one function, which a writer calls with no answers",
					other.key, read.statement, read.read, read.function)
			}
		}
	}
	return nil, nil
}

// packageValue is the value of the package-level variable name that file declares one name to
// one value, or nil.
func packageValue(file *ast.File, name string) ast.Expr {
	for _, declaration := range file.Decls {
		general, ok := declaration.(*ast.GenDecl)
		if !ok || general.Tok != token.VAR {
			continue
		}
		for _, spec := range general.Specs {
			value, ok := spec.(*ast.ValueSpec)
			if !ok || len(value.Names) != len(value.Values) {
				continue
			}
			for index, declared := range value.Names {
				if declared.Name == name {
					return value.Values[index]
				}
			}
		}
	}
	return nil
}

// stringValue is the value of expr where it is a string constant.
func stringValue(pass *analysis.Pass, expr ast.Expr) (string, bool) {
	value := pass.TypesInfo.Types[expr].Value
	if value == nil || value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(value), true
}

// compositeOf is the census's literal, or a report at it where it is none.
func compositeOf(pass *analysis.Pass, census string, value ast.Expr) (*ast.CompositeLit, bool) {
	literal, ok := value.(*ast.CompositeLit)
	if !ok {
		report.Reportf(pass, value.Pos(), "%s is no composite literal, so the rule cannot read the names it holds", census)
	}
	return literal, ok
}

// stringList is each string constant of a census that is a list of names. An element the rule
// cannot read is reported where it is.
func stringList(pass *analysis.Pass, census string, value ast.Expr) ([]named, bool) {
	literal, ok := compositeOf(pass, census, value)
	if !ok {
		return nil, false
	}
	var names []named
	for _, element := range literal.Elts {
		name, ok := stringValue(pass, element)
		if !ok {
			report.Reportf(pass, element.Pos(), "an entry of %s the rule cannot read as a string constant", census)
			continue
		}
		names = append(names, named{name: name, at: element.Pos()})
	}
	return names, true
}

// holdEntries is each entry of processHolds, a map of a type's name to the fields it holds.
func holdEntries(pass *analysis.Pass, value ast.Expr) ([]processHold, bool) {
	literal, ok := compositeOf(pass, holdsCensus, value)
	if !ok {
		return nil, false
	}
	var holds []processHold
	for _, element := range literal.Elts {
		pair, ok := element.(*ast.KeyValueExpr)
		var name string
		if ok {
			name, ok = stringValue(pass, pair.Key)
		}
		if !ok {
			report.Reportf(pass, element.Pos(), "an entry of %s whose type the rule cannot read as a string constant", holdsCensus)
			continue
		}
		// A field list the rule cannot read is the entry's, not the census's.
		fields, ok := stringList(pass, holdsCensus+"'s fields of "+name, pair.Value)
		if !ok {
			continue
		}
		holds = append(holds, processHold{named: named{name: name, at: pair.Key.Pos()}, fields: fields})
	}
	return holds, true
}

// readRows is each row of resultsHeadsReads, by its read, function and statement fields, keyed or
// in their places. A row whose field the rule cannot read as a string constant is reported.
func readRows(pass *analysis.Pass, value ast.Expr) ([]headsRead, bool) {
	literal, ok := compositeOf(pass, readsCensus, value)
	if !ok {
		return nil, false
	}
	var reads []headsRead
	for _, element := range literal.Elts {
		row, ok := element.(*ast.CompositeLit)
		var shape *types.Struct
		if ok {
			shape, ok = pass.TypesInfo.TypeOf(row).Underlying().(*types.Struct)
		}
		if !ok {
			report.Reportf(pass, element.Pos(), "a row of %s the rule cannot read as a struct literal", readsCensus)
			continue
		}
		fields := map[string]ast.Expr{}
		for index, part := range row.Elts {
			if pair, ok := part.(*ast.KeyValueExpr); ok {
				if key, ok := pair.Key.(*ast.Ident); ok {
					fields[key.Name] = pair.Value
				}
				continue
			}
			if index < shape.NumFields() {
				fields[shape.Field(index).Name()] = part
			}
		}
		var read headsRead
		readable := true
		for _, field := range []struct {
			name  string
			value *string
			at    *token.Pos
		}{
			{"read", &read.read, &read.readAt},
			{"function", &read.function, &read.functionAt},
			{"statement", &read.statement, &read.statementAt},
		} {
			expr := fields[field.name]
			text, ok := "", expr != nil
			if ok {
				text, ok = stringValue(pass, expr)
			}
			if !ok {
				report.Reportf(pass, row.Pos(), "a row of %s whose %s field the rule cannot read as a string constant", readsCensus, field.name)
				readable = false
				break
			}
			*field.value, *field.at = text, expr.Pos()
		}
		if readable {
			reads = append(reads, read)
		}
	}
	return reads, true
}

// source is the package's non-test files as the rule reads them: every function and method in
// source order, every package-level constant, variable and type, and the names each function,
// method, constant and variable refers to.
type source struct {
	functions []packageFunction
	// values is every package-level constant and variable, by name.
	values map[string]bool
	// types is every package-level type, by name.
	types map[string]*ast.TypeSpec
	// refers is the names each function, method, constant, variable and headsStatement field a
	// literal sets (declare) refers to, by its key.
	refers map[string]map[string]bool
	// declared is the keys a name may refer to: a function, a constant or a variable of that
	// name, every method of that name, and every headsStatement field of that name a literal sets.
	declared map[string][]string
}

// packageFunction is one function or method of the package, with its key: its name, or
// Type.Method for a method.
type packageFunction struct {
	key  string
	decl *ast.FuncDecl
}

// readSource reads files, every file's types before any function or value, so declare finds the
// struct type of a literal whichever file declares it.
func readSource(files []*ast.File) *source {
	s := &source{
		values:   map[string]bool{},
		types:    map[string]*ast.TypeSpec{},
		refers:   map[string]map[string]bool{},
		declared: map[string][]string{},
	}
	for _, file := range files {
		for _, declaration := range file.Decls {
			if general, ok := declaration.(*ast.GenDecl); ok {
				for _, spec := range general.Specs {
					if spec, ok := spec.(*ast.TypeSpec); ok {
						s.types[spec.Name.Name] = spec
					}
				}
			}
		}
	}
	for _, file := range files {
		for _, declaration := range file.Decls {
			switch declaration := declaration.(type) {
			case *ast.FuncDecl:
				key := declaration.Name.Name
				if declaration.Recv != nil && len(declaration.Recv.List) > 0 {
					key = receiverName(declaration.Recv.List[0].Type) + "." + declaration.Name.Name
				}
				s.functions = append(s.functions, packageFunction{key: key, decl: declaration})
				s.declare(declaration.Name.Name, key, declaration.Body)
			case *ast.GenDecl:
				for _, spec := range declaration.Specs {
					spec, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for _, name := range spec.Names {
						if name.Name == "_" {
							continue
						}
						s.values[name.Name] = true
						s.declare(name.Name, name.Name, spec)
					}
				}
			}
		}
	}
	return s
}

// declare records key, which name refers to, and the names node refers to as key's: every
// identifier in it, but the field and the value of a headsStatement field a literal sets, which
// is a declaration of its own, keyed Type.field under the field's name.
func (s *source) declare(name, key string, node ast.Node) {
	s.declared[name] = append(s.declared[name], key)
	refers := map[string]bool{}
	if node != nil {
		var visit func(ast.Node) bool
		visit = func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.Ident:
				refers[node.Name] = true
			case *ast.CompositeLit:
				typeName, named := node.Type.(*ast.Ident)
				if !named {
					return true
				}
				refers[typeName.Name] = true
				for _, element := range node.Elts {
					if field, keyed := element.(*ast.KeyValueExpr); keyed {
						if fieldName, isIdent := field.Key.(*ast.Ident); isIdent && s.holdsHeadsStatement(typeName.Name, fieldName.Name) {
							s.declare(fieldName.Name, typeName.Name+"."+fieldName.Name, field.Value)
							continue
						}
					}
					ast.Inspect(element, visit)
				}
				return false
			}
			return true
		}
		ast.Inspect(node, visit)
	}
	s.refers[key] = refers
}

// holdsHeadsStatement is whether typeName is a struct type of the package that declares field a
// headsStatement.
func (s *source) holdsHeadsStatement(typeName, field string) bool {
	spec, declared := s.types[typeName]
	if !declared {
		return false
	}
	structure, isStruct := spec.Type.(*ast.StructType)
	if !isStruct {
		return false
	}
	for _, declaredField := range structure.Fields.List {
		fieldType, named := declaredField.Type.(*ast.Ident)
		if named && fieldType.Name == headsStatementType && slices.Contains(fieldNames(declaredField), field) {
			return true
		}
	}
	return false
}

// function is the function or method of the package whose key is key, or nil.
func (s *source) function(key string) *packageFunction {
	for index := range s.functions {
		if s.functions[index].key == key {
			return &s.functions[index]
		}
	}
	return nil
}

// reaches is whether from refers to target, directly or through the package's functions,
// methods, constants, variables and the headsStatement fields its literals set (declare), never
// through the declaration keyed avoid ("" avoids none). A name is read as every declaration of the
// package it could refer to: the rule asks whether the statement is run at all, not by which path.
func (s *source) reaches(from, target, avoid string) bool {
	seen := map[string]bool{from: true, avoid: true}
	next := []string{from}
	for len(next) > 0 {
		key := next[0]
		next = next[1:]
		for name := range s.refers[key] {
			for _, referred := range s.declared[name] {
				if referred == target {
					return true
				}
				if !seen[referred] {
					seen[referred] = true
					next = append(next, referred)
				}
			}
		}
	}
	return false
}

// keepingTypes is every type of the package but the answer shapes whose fields hold an answer
// shape, directly or through another such type, each with the shape or the type it holds.
func (s *source) keepingTypes(answerShapes []named) map[string]string {
	keeping := map[string]string{}
	shapes := map[string]bool{}
	for _, shape := range answerShapes {
		shapes[shape.name] = true
	}
	names := slices.Sorted(maps.Keys(s.types))
	for changed := true; changed; {
		changed = false
		for _, name := range names {
			if shapes[name] || keeping[name] != "" {
				continue
			}
			for _, held := range slices.Sorted(maps.Keys(typeMentions(s.types[name].Type))) {
				if shapes[held] || keeping[held] != "" {
					keeping[name], changed = held, true
					break
				}
			}
		}
	}
	return keeping
}

// takes is the first of names that a parameter of the function mentions in its type, or its
// receiver where receiver is true, and "" where none does.
func (f packageFunction) takes(names map[string]string, receiver bool) string {
	fields := slices.Clone(f.decl.Type.Params.List)
	if receiver && f.decl.Recv != nil {
		fields = append(fields, f.decl.Recv.List...)
	}
	for _, field := range fields {
		for _, mentioned := range slices.Sorted(maps.Keys(typeMentions(field.Type))) {
			if _, named := names[mentioned]; named {
				return mentioned
			}
		}
	}
	return ""
}

// typeMentions is every name a type expression mentions, the names of a struct's fields left out:
// the types it is made of, a pointer, a slice, a map and a type argument read through.
func typeMentions(expr ast.Expr) map[string]bool {
	mentioned := map[string]bool{}
	ast.Inspect(expr, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.Field:
			maps.Copy(mentioned, typeMentions(node.Type))
			return false
		case *ast.Ident:
			mentioned[node.Name] = true
		}
		return true
	})
	return mentioned
}

// receiverName is the name of a method's receiver type, without its pointer or its type
// parameters.
func receiverName(expr ast.Expr) string {
	switch expr := expr.(type) {
	case *ast.StarExpr:
		return receiverName(expr.X)
	case *ast.IndexExpr:
		return receiverName(expr.X)
	case *ast.IndexListExpr:
		return receiverName(expr.X)
	case *ast.Ident:
		return expr.Name
	}
	return ""
}

// fieldNames is the names a struct field declares: its names, or for an embedded field the name
// of its type.
func fieldNames(field *ast.Field) []string {
	if len(field.Names) > 0 {
		names := make([]string, len(field.Names))
		for index, name := range field.Names {
			names[index] = name.Name
		}
		return names
	}
	embedded := field.Type
	if pointer, isPointer := embedded.(*ast.StarExpr); isPointer {
		embedded = pointer.X
	}
	if selector, isSelector := embedded.(*ast.SelectorExpr); isSelector {
		return []string{selector.Sel.Name}
	}
	return []string{receiverName(embedded)}
}
