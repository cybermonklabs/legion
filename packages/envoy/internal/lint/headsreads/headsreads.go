package headsreads

import (
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

var Analyzer = &analysis.Analyzer{
	Name:      "headsreads",
	Doc:       "reports stale delivery head-read inventories, request answers retained across requests, and reads that bypass their declared service or owner-store operation",
	Run:       run,
	FactTypes: []analysis.Fact{new(storeGraph)},
}

const (
	deliveryPackage    = "github.com/sjawhar/envoy/internal/dispatch/delivery"
	storePackage       = deliveryPackage + "/deliverystore"
	requestAnswers     = "HeadAnswers"
	headsStatementType = "headsStatement"
	readsCensus        = "resultsHeadsReads"
	answeredCensus     = "answeredReads"
	shapesCensus       = "answerShapes"
	holdsCensus        = "processHolds"
)

var censusNames = []string{readsCensus, answeredCensus, shapesCensus, holdsCensus}

type headsRead struct {
	read, function, operation, statement string
	readAt, functionAt, statementAt      token.Pos
}

type named struct {
	name string
	at   token.Pos
}

type processHold struct {
	named
	fields []named
}

type storeGraph struct {
	Values    map[string]bool
	Refers    map[string]map[string]bool
	Declared  map[string][]string
	Functions map[string]bool
}

func (*storeGraph) AFact() {}

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() == storePackage {
		var files []*ast.File
		for _, file := range pass.Files {
			if !strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
				files = append(files, file)
			}
		}
		source := readSource(files)
		functions := make(map[string]bool, len(source.functions))
		for _, function := range source.functions {
			functions[function.key] = token.IsExported(function.decl.Name.Name)
		}
		pass.ExportPackageFact(&storeGraph{Values: source.values, Refers: source.refers, Declared: source.declared, Functions: functions})
		return nil, nil
	}
	if pass.Pkg.Path() != deliveryPackage {
		return nil, nil
	}
	var files, tests []*ast.File
	for _, file := range pass.Files {
		if !strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			files = append(files, file)
			continue
		}
		tests = append(tests, file)
	}
	if len(tests) == 0 {
		return nil, nil
	}
	censuses := map[string]ast.Expr{}
	missing := false
	for _, name := range censusNames {
		censuses[name] = astread.Value(tests, name)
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
	var storeFunctions map[string]bool
	for _, imported := range pass.Pkg.Imports() {
		if imported.Path() != storePackage {
			continue
		}
		var graph storeGraph
		if !pass.ImportPackageFact(imported, &graph) {
			report.Absence(pass, token.NoPos, "the heads-read rule cannot read the owner-store declarations and call graph")
			return nil, nil
		}
		storeFunctions = graph.Functions
		source.includeStore(graph)
	}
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
		if read.operation == "" && source.function(read.read) == nil && !source.values[read.read] {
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
		if read.operation != "" {
			operation := "deliverystore." + read.operation
			if !strings.HasPrefix(read.statement, "deliverystore.") {
				report.Reportf(pass, read.statementAt, "the read %s must name its owner-store SQL declaration as deliverystore.<name>", read.read)
			}
			if _, found := storeFunctions[read.operation]; !found {
				report.Reportf(pass, read.functionAt, "the read %s names owner-store operation %s, which the owner store does not declare", read.read, operation)
			} else {
				if function != nil && !source.reaches(read.function, operation, "") {
					report.Reportf(pass, function.decl.Pos(), "%s does not call %s, the owner-store operation of the read %s", read.function, operation, read.read)
				}
				if !source.reaches(operation, read.statement, "") {
					report.Reportf(pass, read.statementAt, "%s does not run %s, the statement of the read %s", operation, read.statement, read.read)
				}
				for _, other := range slices.Sorted(maps.Keys(storeFunctions)) {
					exported := storeFunctions[other]
					from := "deliverystore." + other
					if exported && from != operation && source.reaches(from, read.statement, operation) {
						report.Reportf(pass, read.statementAt, "%s runs %s without the read's owner-store operation %s", from, read.statement, operation)
					}
				}
			}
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

func stringList(pass *analysis.Pass, census string, value ast.Expr) ([]named, bool) {
	literal, ok := astread.Composite(pass, value, census, "the names it holds")
	if !ok {
		return nil, false
	}
	var names []named
	for _, element := range literal.Elts {
		name, ok := astread.StringValue(pass, element)
		if !ok {
			report.Reportf(pass, element.Pos(), "an entry of %s the rule cannot read as a string constant", census)
			continue
		}
		names = append(names, named{name: name, at: element.Pos()})
	}
	return names, true
}

func holdEntries(pass *analysis.Pass, value ast.Expr) ([]processHold, bool) {
	literal, ok := astread.Composite(pass, value, holdsCensus, "the names it holds")
	if !ok {
		return nil, false
	}
	var holds []processHold
	for _, element := range literal.Elts {
		pair, ok := element.(*ast.KeyValueExpr)
		var name string
		if ok {
			name, ok = astread.StringValue(pass, pair.Key)
		}
		if !ok {
			report.Reportf(pass, element.Pos(), "an entry of %s whose type the rule cannot read as a string constant", holdsCensus)
			continue
		}
		fields, ok := stringList(pass, holdsCensus+"'s fields of "+name, pair.Value)
		if !ok {
			continue
		}
		holds = append(holds, processHold{named: named{name: name, at: pair.Key.Pos()}, fields: fields})
	}
	return holds, true
}

func readRows(pass *analysis.Pass, value ast.Expr) ([]headsRead, bool) {
	literal, ok := astread.Composite(pass, value, readsCensus, "the names it holds")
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
				text, ok = astread.StringValue(pass, expr)
			}
			if !ok {
				report.Reportf(pass, row.Pos(), "a row of %s whose %s field the rule cannot read as a string constant", readsCensus, field.name)
				readable = false
				break
			}
			*field.value, *field.at = text, expr.Pos()
		}
		if expression := fields["operation"]; expression != nil {
			operation, ok := astread.StringValue(pass, expression)
			if !ok {
				report.Reportf(pass, expression.Pos(), "a row of %s whose operation field is no string constant", readsCensus)
				readable = false
			}
			read.operation = operation
		}
		if readable {
			reads = append(reads, read)
		}
	}
	return reads, true
}

type source struct {
	functions    []packageFunction
	values       map[string]bool
	types        map[string]*ast.TypeSpec
	refers       map[string]map[string]bool
	declared     map[string][]string
	storeAliases map[string]bool
}

type packageFunction struct {
	key  string
	decl *ast.FuncDecl
}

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
		s.storeAliases = map[string]bool{}
		for _, imported := range file.Imports {
			path, err := strconv.Unquote(imported.Path.Value)
			if err != nil || path != storePackage {
				continue
			}
			alias := "deliverystore"
			if imported.Name != nil {
				alias = imported.Name.Name
			}
			s.storeAliases[alias] = true
		}
		for _, declaration := range file.Decls {
			switch declaration := declaration.(type) {
			case *ast.FuncDecl:
				key := astread.FuncName(declaration)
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

func (s *source) declare(name, key string, node ast.Node) {
	s.declared[name] = append(s.declared[name], key)
	refers := map[string]bool{}
	if node != nil {
		var visit func(ast.Node) bool
		visit = func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.SelectorExpr:
				if identifier, ok := node.X.(*ast.Ident); ok && s.storeAliases[identifier.Name] {
					refers["deliverystore."+node.Sel.Name] = true
					return false
				}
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

func (s *source) includeStore(graph storeGraph) {
	for name, value := range graph.Values {
		s.values["deliverystore."+name] = value
	}
	for name, declared := range graph.Declared {
		key := "deliverystore." + name
		for _, target := range declared {
			s.declared[key] = append(s.declared[key], "deliverystore."+target)
		}
	}
	for name, references := range graph.Refers {
		key := "deliverystore." + name
		s.refers[key] = make(map[string]bool, len(references))
		for reference := range references {
			s.refers[key]["deliverystore."+reference] = true
		}
	}
}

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

func (s *source) function(key string) *packageFunction {
	for index := range s.functions {
		if s.functions[index].key == key {
			return &s.functions[index]
		}
	}
	return nil
}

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

func typeName(expr ast.Expr) string {
	switch expr := expr.(type) {
	case *ast.StarExpr:
		return typeName(expr.X)
	case *ast.IndexExpr:
		return typeName(expr.X)
	case *ast.IndexListExpr:
		return typeName(expr.X)
	case *ast.Ident:
		return expr.Name
	}
	return ""
}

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
	return []string{typeName(embedded)}
}
