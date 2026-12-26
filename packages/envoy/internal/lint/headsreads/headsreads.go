package headsreads

import (
	"go/ast"
	"go/constant"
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
	Name: "headsreads",
	Doc:  "reports, in the non-test files of internal/dispatch/delivery, a type that keeps a request's answers past it, a field of a process-held type processHolds does not name, a function taking HeadAnswers that resultsHeadsReads and answeredReads do not name, a stale entry of those censuses, a read resultsHeadsReads names in more than one row, two reads whose SQL is byte for byte the same, and a heads read whose statement its one function does not reach or another exported function reaches",
	Run:  run,
}

const (
	deliveryPackage    = "github.com/sjawhar/envoy/internal/dispatch/delivery"
	requestAnswers     = "HeadAnswers"
	headsStatementType = "headsStatement"
	readsCensus        = "resultsHeadsReads"
	answeredCensus     = "answeredReads"
	shapesCensus       = "answerShapes"
	holdsCensus        = "processHolds"
)

var censusNames = []string{readsCensus, answeredCensus, shapesCensus, holdsCensus}

type headsRead struct {
	read, function, statement       string
	readAt, functionAt, statementAt token.Pos
}

type named struct {
	name string
	at   token.Pos
}

type processHold struct {
	named
	fields []named
}

func run(pass *analysis.Pass) (any, error) {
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

	source := readSource(pass, files)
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

	source.reportRepeats(pass, reads)

	compositions := map[string]map[string]bool{}
	for _, read := range reads {
		function := source.function(read.function)
		if function == nil {
			continue
		}
		derived := false
		for _, other := range reads {
			if other.statement != read.statement && source.reaches(read.statement, other.statement, "", nil) {
				derived = true
				break
			}
		}
		if !derived {
			continue
		}
		if !source.composed[read.statement] {
			report.Reportf(pass, read.statementAt, "the read %s registers %s, which reaches another inventoried statement without a distinct SQL composition", read.read, read.statement)
			continue
		}
		if source.indirectlyReaches(read.function, read.statement) {
			report.Reportf(pass, function.decl.Pos(), "%s reaches its composed statement %s indirectly, so it cannot own that composition. "+
				"Refer to the statement directly, with no indirect path", read.function, read.statement)
			continue
		}
		if source.refers[read.function][read.statement] {
			if compositions[read.function] == nil {
				compositions[read.function] = map[string]bool{}
			}
			compositions[read.function][read.statement] = true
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
		if function != nil && !source.reaches(read.function, read.statement, "", compositions) {
			report.Absence(pass, function.decl.Pos(), "%s does not run %s, the one statement of the read %s", read.function, read.statement, read.read)
		}
		for _, other := range source.functions {
			if other.key == read.function || !token.IsExported(other.decl.Name.Name) {
				continue
			}
			if source.reaches(other.key, read.statement, read.function, compositions) {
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
		if readable {
			reads = append(reads, read)
		}
	}
	return reads, true
}

type source struct {
	functions []packageFunction
	values    map[string]bool
	texts     map[string]string
	composed  map[string]bool
	types     map[string]*ast.TypeSpec
	refers    map[string]map[string]bool
	declared  map[string][]string
}

type packageFunction struct {
	key  string
	decl *ast.FuncDecl
}

func readSource(pass *analysis.Pass, files []*ast.File) *source {
	s := &source{
		values:   map[string]bool{},
		composed: map[string]bool{},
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
				key := astread.FuncName(declaration)
				s.functions = append(s.functions, packageFunction{key: key, decl: declaration})
				s.declare(declaration.Name.Name, key, declaration.Body)
			case *ast.GenDecl:
				var inherited *ast.ValueSpec
				for _, spec := range declaration.Specs {
					spec, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					initializers := spec
					if declaration.Tok == token.CONST {
						if len(spec.Values) > 0 {
							inherited = spec
						} else if inherited != nil {
							initializers = inherited
						}
					}
					for index, name := range spec.Names {
						node := ast.Node(initializers)
						if len(spec.Names) == len(initializers.Values) {
							node = ast.Unparen(initializers.Values[index])
						}
						if name.Name == "_" {
							s.inspect(node, nil)
							continue
						}
						s.values[name.Name] = true
						if binary, ok := node.(*ast.BinaryExpr); ok && binary.Op == token.ADD {
							s.composed[name.Name] = hasSQLText(binary)
						}
						s.declare(name.Name, name.Name, node)
					}
				}
			}
		}
	}
	s.texts = valueTexts(pass, files, s.values)
	return s
}

func valueTexts(pass *analysis.Pass, files []*ast.File, values map[string]bool) map[string]string {
	initializers := map[types.Object]ast.Expr{}
	for name, value := range astread.Vars(files) {
		initializers[pass.TypesInfo.Defs[name]] = value
	}
	var textOf func(ast.Expr) (string, bool)
	textOf = func(expr ast.Expr) (string, bool) {
		if text, ok := astread.StringValue(pass, expr); ok {
			return text, true
		}
		switch expr := ast.Unparen(expr).(type) {
		case *ast.Ident:
			if initializer, ok := initializers[pass.TypesInfo.Uses[expr]]; ok {
				return textOf(initializer)
			}
		case *ast.BinaryExpr:
			if expr.Op != token.ADD {
				return "", false
			}
			left, leftOK := textOf(expr.X)
			right, rightOK := textOf(expr.Y)
			return left + right, leftOK && rightOK
		}
		return "", false
	}
	texts := map[string]string{}
	for name := range values {
		object := pass.Pkg.Scope().Lookup(name)
		if declared, ok := object.(*types.Const); ok {
			if declared.Val().Kind() == constant.String {
				texts[name] = constant.StringVal(declared.Val())
			}
			continue
		}
		if initializer, ok := initializers[object]; ok {
			if text, ok := textOf(initializer); ok {
				texts[name] = text
			}
		}
	}
	return texts
}

func (s *source) reportRepeats(pass *analysis.Pass, reads []headsRead) {
	type sqlRun struct {
		row   int
		value string
	}
	names := map[string]bool{}
	runs := map[string]sqlRun{}
	for row, read := range reads {
		if names[read.read] {
			report.Reportf(pass, read.readAt, "%s names the read %s in more than one row. "+
				"A read has one function and one statement, so give it one row", readsCensus, read.read)
		}
		names[read.read] = true
		repeated := false
		for _, value := range s.forms(read, reads) {
			text, ok := s.texts[value]
			if !ok {
				continue
			}
			earlier, held := runs[text]
			if !held {
				runs[text] = sqlRun{row: row, value: value}
				continue
			}
			if earlier.row == row || repeated {
				continue
			}
			repeated = true
			report.Reportf(pass, read.statementAt, "the read %s runs %s, whose SQL is byte for byte that of %s, which the read %s runs. "+
				"Register one read of the statement, and run it through that read's one function",
				read.read, value, earlier.value, reads[earlier.row].read)
		}
	}
}

func (s *source) forms(read headsRead, reads []headsRead) []string {
	seen := map[string]bool{read.function: true}
	for _, other := range reads {
		if other.function == read.function {
			seen[other.statement] = true
		} else {
			seen[other.function] = true
		}
	}
	var composed []string
	next := []string{read.function}
	for len(next) > 0 {
		key := next[0]
		next = next[1:]
		for name := range s.refers[key] {
			for _, referred := range s.declared[name] {
				if seen[referred] {
					continue
				}
				seen[referred] = true
				next = append(next, referred)
				if _, ok := s.texts[referred]; ok && s.reaches(referred, read.statement, "", nil) {
					composed = append(composed, referred)
				}
			}
		}
	}
	slices.Sort(composed)
	return append([]string{read.statement}, composed...)
}

func hasSQLText(expr ast.Expr) bool {
	leading, read := leadingLiteral(expr)
	return read && startsSQLStatement(leading) && namedOperands(expr)
}

func leadingLiteral(expr ast.Expr) (string, bool) {
	for {
		switch leading := ast.Unparen(expr).(type) {
		case *ast.BinaryExpr:
			if leading.Op != token.ADD {
				return "", false
			}
			expr = leading.X
		case *ast.BasicLit:
			if leading.Kind != token.STRING {
				return "", false
			}
			text, err := strconv.Unquote(leading.Value)
			return text, err == nil
		default:
			return "", false
		}
	}
}

func namedOperands(expr ast.Expr) bool {
	switch operand := ast.Unparen(expr).(type) {
	case *ast.BinaryExpr:
		return operand.Op == token.ADD && namedOperands(operand.X) && namedOperands(operand.Y)
	case *ast.BasicLit:
		return operand.Kind == token.STRING
	case *ast.Ident:
		return true
	}
	return false
}

func startsSQLStatement(text string) bool {
	for {
		text = strings.TrimLeft(text, " \t\r\n\f;()")
		switch {
		case strings.HasPrefix(text, "--"):
			_, text, _ = strings.Cut(text, "\n")
		case strings.HasPrefix(text, "/*"):
			text = text[2:]
			depth := 1
			for len(text) > 0 && depth > 0 {
				switch {
				case strings.HasPrefix(text, "/*"):
					depth++
					text = text[2:]
				case strings.HasPrefix(text, "*/"):
					depth--
					text = text[2:]
				default:
					text = text[1:]
				}
			}
			if depth != 0 {
				return false
			}
		default:
			end := 0
			for end < len(text) && ((text[end] >= 'a' && text[end] <= 'z') || (text[end] >= 'A' && text[end] <= 'Z')) {
				end++
			}
			switch strings.ToLower(text[:end]) {
			case "select", "with", "values", "table":
				return true
			}
			return false
		}
	}
}

func (s *source) declare(name, key string, node ast.Node) {
	if !slices.Contains(s.declared[name], key) {
		s.declared[name] = append(s.declared[name], key)
	}
	refers := s.refers[key]
	if refers == nil {
		refers = map[string]bool{}
		s.refers[key] = refers
	}
	s.inspect(node, refers)
}

func (s *source) inspect(node ast.Node, refers map[string]bool) {
	if node == nil {
		return
	}
	var visit func(ast.Node) bool
	visit = func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.Ident:
			if refers != nil {
				refers[node.Name] = true
			}
		case *ast.CompositeLit:
			typeName, named := node.Type.(*ast.Ident)
			if !named {
				return true
			}
			if refers != nil {
				refers[typeName.Name] = true
			}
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

func (s *source) indirectlyReaches(from, target string) bool {
	for name := range s.refers[from] {
		for _, referred := range s.declared[name] {
			if referred != from && referred != target && s.reaches(referred, target, from, nil) {
				return true
			}
		}
	}
	return false
}

func (s *source) reaches(from, target, avoid string, compositions map[string]map[string]bool) bool {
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
				if compositions[key][referred] {
					continue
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
