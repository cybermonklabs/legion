package eventidtest

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"go/ast"
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestSQLWalkMatchesFullDecode(t *testing.T) {
	t.Parallel()
	defer walkProfile.whole(t)()
	projection := sourceFile(t, projectionCaller)
	store := sourceFile(t, functionCaller)
	kinds := projectionSQLKinds(t, projection)
	migrations := migrationWalkInputs(t)
	operands := map[string]string{}
	t.Run("fixtures", func(t *testing.T) {
		defer walkProfile.subtest(t)()
		inputs := projectionWalkFixtures(t, projection, migrations)
		inputs = append(inputs, storeWalkFixtures(t, store)...)
		seen := checkWalks(t, inputs, kinds, operands)
		for _, kind := range kinds {
			if seen[kind] == 0 {
				t.Errorf("the fixtures did not exercise the %s handler", kind)
			}
		}
	})
	t.Run("migrations", func(t *testing.T) {
		defer walkProfile.subtest(t)()
		checkWalks(t, migrations, kinds, operands)
	})
	t.Run("catalogue", func(t *testing.T) {
		defer walkProfile.subtest(t)()
		fixtures := declaration(t, store, "TestAFunctionMadeByAnExecuteDiffersFromTheList")
		checkWalks(t, catalogueWalkInputs(t, fixtures), kinds, operands)
	})
	t.Run("dynamic PL/pgSQL", func(t *testing.T) {
		defer walkProfile.subtest(t)()
		checkFixedWalks(t, dynamicPLpgSQLWalkInputs, dynamicPLpgSQLInventory, kinds, operands)
	})
	t.Run("SQL text in function calls", func(t *testing.T) {
		defer walkProfile.subtest(t)()
		checkFixedWalks(t, functionTextWalkInputs, functionTextInventory, kinds, operands)
	})
	t.Run("operand queries", func(t *testing.T) {
		defer walkProfile.subtest(t)()
		inputs := canonicalOperandFixtures(t, projection)
		if len(operands) == 0 {
			t.Fatal("no operand queries were read from PL/pgSQL")
		}
		for _, sql := range slices.Sorted(maps.Keys(operands)) {
			inputs = append(inputs, walkInput{operands[sql], sql})
		}
		checkWalks(t, inputs, kinds, nil)
	})
}

func projectionSQLKinds(t *testing.T, file *ast.File) []string {
	t.Helper()
	var names []string
	ast.Inspect(declaration(t, file, "inspectProjectionSQL"), func(n ast.Node) bool {
		field, ok := n.(*ast.KeyValueExpr)
		if !ok {
			return true
		}
		if id, ok := field.Key.(*ast.Ident); ok && id.Name == "SQLNodes" {
			for _, handler := range field.Value.(*ast.CompositeLit).Elts {
				names = append(names, fixtureString(t, handler.(*ast.KeyValueExpr).Key, nil))
			}
			return false
		}
		return true
	})
	if len(names) == 0 {
		t.Fatal("no SQL node handlers were read from the projection guard")
	}
	return names
}

func projectionWalkFixtures(t *testing.T, file *ast.File, migrations []walkInput) []walkInput {
	t.Helper()
	semantic := declaration(t, file, "TestSQLProjectionGuardSemanticRules")
	var inputs []walkInput
	for _, name := range []string{"rejected", "allowed"} {
		for _, row := range fixtureRows(t, assignment(t, semantic, name), "sql") {
			inputs = append(inputs, walkInput{row["name"], row["sql"]})
		}
	}
	fn := declaration(t, file, "TestSQLProjectionGuardAccountsForDynamicOperands")
	var selected []string
	var extra []ast.Expr
	ast.Inspect(fn, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.RangeStmt:
			if xs, ok := node.X.(*ast.CompositeLit); ok {
				for _, el := range xs.Elts {
					selected = append(selected, fixtureString(t, el, nil))
				}
			}
		case *ast.CallExpr:
			if id, ok := node.Fun.(*ast.Ident); ok && id.Name == "append" {
				if dst, ok := node.Args[0].(*ast.Ident); ok && dst.Name == "mutations" {
					extra = append(extra, node.Args[1:]...)
				}
			}
		}
		return true
	})
	if len(selected) == 0 || len(extra) == 0 {
		t.Fatal("missing operand migration paths or conditional mutations")
	}
	common := assignment(t, fn, "mutations").(*ast.CompositeLit).Elts
	if len(common) == 0 {
		t.Fatal("missing common operand mutations")
	}
	byName := map[string]string{}
	for _, input := range migrations {
		byName[input.name] = input.sql
	}
	for _, scope := range [][]ast.Expr{common, extra} {
		for _, element := range scope {
			row := element.(*ast.CompositeLit).Elts
			name, before, after := fixtureString(t, row[0], nil), fixtureString(t, row[1], nil), fixtureString(t, row[2], nil)
			matched := 0
			for _, file := range selected {
				original, ok := byName[file]
				if !ok {
					t.Fatalf("missing operand migration %s", file)
				}
				if strings.Count(original, before) == 1 {
					inputs = append(inputs, walkInput{file + " " + name, strings.Replace(original, before, after, 1)})
					matched++
				}
			}
			if matched == 0 {
				t.Fatalf("no operand migration matches %s", name)
			}
		}
	}
	return inputs
}

func canonicalOperandFixtures(t *testing.T, file *ast.File) []walkInput {
	t.Helper()
	var inputs []walkInput
	ast.Inspect(file, func(n ast.Node) bool {
		value, ok := n.(*ast.ValueSpec)
		if !ok || len(value.Names) != 1 || value.Names[0].Name != "textTreeOperandQueries" {
			return true
		}
		for _, pair := range value.Values[0].(*ast.CompositeLit).Elts {
			kv := pair.(*ast.KeyValueExpr)
			name := fixtureString(t, kv.Key, nil)
			for _, sql := range kv.Value.(*ast.CompositeLit).Elts {
				inputs = append(inputs, walkInput{"canonical operand " + name, fixtureString(t, sql, nil)})
			}
		}
		return false
	})
	if len(inputs) == 0 {
		t.Fatal("no canonical operand queries were read")
	}
	return inputs
}

type sqlVisit struct {
	kind, body string
}

type statementLocation struct {
	text string
	at   int
}

type observedDynamic struct {
	reason, query, expr, tree string
	execute                   bool
	statementLocation
}

type visitTrace struct {
	named   map[sqlVisit]int
	all     map[statementLocation][]sqlVisit
	dynamic map[observedDynamic]int
	err     string
}

func observeWalk(t *testing.T, walk func(string, *Visitor, func(string) (string, error)) error, input walkInput, kinds []string, parse func(string) (string, error)) visitTrace {
	t.Helper()
	trace := visitTrace{
		named:   map[sqlVisit]int{},
		all:     map[statementLocation][]sqlVisit{},
		dynamic: map[observedDynamic]int{},
	}
	visitor := Visitor{DynamicSQL: func(e DynamicEvent) error {
		visit := observedDynamic{e.Reason, e.Query, string(e.Expr), string(e.PLpgSQLTree), e.Execute, statementLocation{e.Statement, e.Location}}
		trace.dynamic[visit]++
		return nil
	}}
	if kinds == nil {
		visitor.SQLNode = func(kind string, raw json.RawMessage, statement string, at int) error {
			defer walkProfile.enterBase("visitor", len(raw))(0)
			node := sqlVisit{kind, string(raw)}
			location := statementLocation{statement, at}
			trace.all[location] = append(trace.all[location], node)
			return nil
		}
	} else {
		visitor.SQLNodes = make(map[string]func(json.RawMessage) error, len(kinds))
		for _, kind := range kinds {
			visitor.SQLNodes[kind] = func(raw json.RawMessage) error {
				defer walkProfile.enterBase("named visitor", len(raw))(0)
				trace.named[sqlVisit{kind, string(raw)}]++
				return nil
			}
		}
	}
	if err := walk(input.sql, &visitor, parse); err != nil {
		if isFatalParserError(err) {
			t.Fatalf("%s: %v", input.name, err)
		}
		trace.err = err.Error()
	}
	return trace
}

func checkWalks(t *testing.T, inputs []walkInput, kinds []string, operands map[string]string) map[string]int {
	t.Helper()
	var parses ParseCache
	accepted := 0
	walkProfile.own(&parses, nil, inputs)
	seenKinds := map[string]int{}
	for _, input := range inputs {
		want, seen := compareWalk(t, &parses, input, kinds, operands)
		if want.err == "" {
			accepted++
		}
		for kind, count := range seen {
			seenKinds[kind] += count
		}
	}
	if len(inputs) == 0 || accepted == 0 {
		t.Fatalf("no readable input observed among %d SQL texts", len(inputs))
	}
	t.Logf("compared %d SQL texts, %d readable, named nodes by kind %v", len(inputs), accepted, seenKinds)
	return seenKinds
}

func compareWalk(t *testing.T, parses *ParseCache, input walkInput, kinds []string, operands map[string]string) (visitTrace, map[string]int) {
	t.Helper()
	walkProfile.at("top-level parse")
	raw, err := parseSQLJSON(input.sql)
	parse := func(string) (string, error) { return raw, err }
	walkProfile.at("reference walk")
	want := observeWalk(t, referenceWalk, input, nil, parse)
	walkProfile.at("bookkeeping")
	if operands != nil {
		for event := range want.dynamic {
			if event.reason == "execute" && event.execute && event.tree != "" {
				collectOperandQueries(t, input.name, json.RawMessage(event.tree), operands)
			}
		}
	}
	wanted := map[sqlVisit]int{}
	seen := map[string]int{}
	for _, statement := range want.all {
		for _, node := range statement {
			if slices.Contains(kinds, node.kind) {
				wanted[node]++
				seen[node.kind]++
			}
		}
	}
	walkProfile.at("walker walk")
	all := observeWalk(t, parses.walkSQL, input, nil, parse)
	walkProfile.at("compare")
	if diff := cmp.Or(eventDifference(all, want), visitDifference(all.all, want.all)); diff != "" {
		t.Fatalf("%s: the walk of every node and the full decode differ: %s", input.name, diff)
	}
	walkProfile.at("walker named walk")
	named := observeWalk(t, parses.walkSQL, input, kinds, parse)
	walkProfile.at("compare")
	if diff := cmp.Or(eventDifference(named, want), namedDifference(named.named, wanted)); diff != "" {
		t.Fatalf("%s: the walk of named nodes and the full decode differ: %s", input.name, diff)
	}
	walkProfile.at("other")
	return want, seen
}

var dynamicPLpgSQLStatements = map[string]bool{
	"PLpgSQL_stmt_dynexecute": true, "PLpgSQL_stmt_dynfors": true, "PLpgSQL_stmt_forc": true,
	"PLpgSQL_stmt_open": true, "PLpgSQL_stmt_return_query": true,
}

func checkFixedWalks(t *testing.T, inputs []fixedWalkInput, inventory fixedWalkInventory, kinds []string, operands map[string]string) {
	t.Helper()
	var parses ParseCache
	total := fixedWalkInventory{writes: map[string]int{}, reasons: map[string]int{}, functions: map[string]int{}, statements: map[string]int{}}
	for _, input := range inputs {
		walkProfile.own(&parses, nil, []walkInput{input.walkInput})
		want, seen := compareWalk(t, &parses, input.walkInput, kinds, operands)
		walkProfile.at("bookkeeping inventory")
		reasons := map[string]int{}
		for event, count := range want.dynamic {
			reasons[event.reason] += count
		}
		statements := plpgsqlStatementKinds(t, input.walkInput)
		if want.err != "" {
			t.Errorf("%s: the full decode returned the error %q", input.name, want.err)
		}
		if !maps.Equal(seen, input.writes) {
			t.Errorf("%s: the full decode read the writes %v, want %v", input.name, seen, input.writes)
		}
		if !maps.Equal(reasons, input.reasons) {
			t.Errorf("%s: the full decode reported the dynamic SQL %v, want %v", input.name, reasons, input.reasons)
		}
		if input.statement != "" && statements[input.statement] != 1 {
			t.Errorf("%s: the PL/pgSQL tree holds the statements %v, want one %s", input.name, statements, input.statement)
		}
		for kind, count := range seen {
			total.writes[kind] += count
		}
		for reason, count := range reasons {
			total.reasons[reason] += count
		}
		for name, count := range calledFunctions(t, input.name, want) {
			total.functions[name] += count
		}
		for kind, count := range statements {
			if dynamicPLpgSQLStatements[kind] {
				total.statements[kind] += count
			}
		}
	}
	for _, check := range []struct {
		name      string
		got, want map[string]int
	}{
		{"writes", total.writes, inventory.writes},
		{"dynamic SQL", total.reasons, inventory.reasons},
		{"function calls", total.functions, inventory.functions},
		{"PL/pgSQL statements that run SQL", total.statements, inventory.statements},
	} {
		if !maps.Equal(check.got, check.want) {
			t.Errorf("the %d fixed inputs hold the %s %v, want %v", len(inputs), check.name, check.got, check.want)
		}
	}
}

func calledFunctions(t *testing.T, name string, trace visitTrace) map[string]int {
	t.Helper()
	calls := map[string]int{}
	for _, statement := range trace.all {
		for _, node := range statement {
			if node.kind != "FuncCall" {
				continue
			}
			var call struct {
				Funcname []struct {
					String struct {
						Sval string `json:"sval"`
					} `json:"String"`
				} `json:"funcname"`
			}
			if err := json.Unmarshal([]byte(node.body), &call); err != nil || len(call.Funcname) == 0 {
				t.Fatalf("%s: read the function call %s: %v", name, node.body, err)
			}
			calls[strings.ToLower(call.Funcname[len(call.Funcname)-1].String.Sval)]++
		}
	}
	return calls
}

func plpgsqlStatementKinds(t *testing.T, input walkInput) map[string]int {
	t.Helper()
	tree, err := parseSQLJSON(input.sql)
	if err != nil {
		t.Fatalf("%s: parse: %v", input.name, err)
	}
	nodes, err := fullDecodeNodes(json.RawMessage(tree))
	if err != nil {
		t.Fatalf("%s: decode: %v", input.name, err)
	}
	var sources []string
	for _, node := range nodes {
		switch node.kind {
		case "CreateFunctionStmt":
			if !slices.Contains(sources, input.sql) {
				sources = append(sources, input.sql)
			}
		case "DoStmt":
			var block struct {
				Args []struct {
					DefElem struct {
						Defname string `json:"defname"`
						Arg     struct {
							String struct {
								Sval string `json:"sval"`
							} `json:"String"`
						} `json:"arg"`
					} `json:"DefElem"`
				} `json:"args"`
			}
			if err := json.Unmarshal(node.body, &block); err != nil {
				t.Fatalf("%s: read the DO block: %v", input.name, err)
			}
			for _, arg := range block.Args {
				if arg.DefElem.Defname == "as" {
					sources = append(sources, "create function plpgsql_statement_kinds() returns void language plpgsql as $kinds$"+arg.DefElem.Arg.String.Sval+"$kinds$")
				}
			}
		}
	}
	statements := map[string]int{}
	for _, source := range sources {
		routine, err := parsePLpgSQLJSON(source)
		if err != nil {
			t.Fatalf("%s: parse the PL/pgSQL routine: %v", input.name, err)
		}
		routineNodes, err := fullDecodeNodes(json.RawMessage(routine))
		if err != nil {
			t.Fatalf("%s: decode the PL/pgSQL routine: %v", input.name, err)
		}
		for _, routineNode := range routineNodes {
			if strings.HasPrefix(routineNode.kind, "PLpgSQL_stmt_") {
				statements[routineNode.kind]++
			}
		}
	}
	return statements
}

func eventDifference(got, want visitTrace) string {
	if got.err != want.err {
		return fmt.Sprintf("walk error %q, full decode error %q", got.err, want.err)
	}
	if maps.Equal(got.dynamic, want.dynamic) {
		return ""
	}
	event := firstDifference(got.dynamic, want.dynamic, sameCount, func(a, b observedDynamic) int {
		return strings.Compare(fmt.Sprint(a), fmt.Sprint(b))
	})
	return fmt.Sprintf("%d %q dynamic-SQL events for %q in statement %q at %d, full decode %d",
		got.dynamic[event], event.reason, event.query, event.text, event.at, want.dynamic[event])
}

func visitDifference(got, want map[statementLocation][]sqlVisit) string {
	if maps.EqualFunc(got, want, slices.Equal[[]sqlVisit]) {
		return ""
	}
	at := firstDifference(got, want, slices.Equal[[]sqlVisit], func(a, b statementLocation) int {
		return cmp.Or(strings.Compare(a.text, b.text), cmp.Compare(a.at, b.at))
	})
	gotVisits, wantVisits := got[at], want[at]
	alike := 0
	for alike < len(gotVisits) && alike < len(wantVisits) && gotVisits[alike] == wantVisits[alike] {
		alike++
	}
	return fmt.Sprintf("statement %q at %d: %d SQL visits, full decode %d, the first %d alike",
		at.text, at.at, len(gotVisits), len(wantVisits), alike)
}

func namedDifference(got, want map[sqlVisit]int) string {
	if maps.Equal(got, want) {
		return ""
	}
	node := firstDifference(got, want, sameCount, func(a, b sqlVisit) int {
		return cmp.Or(strings.Compare(a.kind, b.kind), strings.Compare(a.body, b.body))
	})
	return fmt.Sprintf("named visitor saw %d %s nodes with body %s, full decode saw %d", got[node], node.kind, node.body, want[node])
}

func sameCount(a, b int) bool { return a == b }

func firstDifference[K comparable, V any](got, want map[K]V, equal func(V, V) bool, order func(K, K) int) K {
	keys := slices.Collect(maps.Keys(want))
	for key := range got {
		if _, ok := want[key]; !ok {
			keys = append(keys, key)
		}
	}
	slices.SortFunc(keys, order)
	for _, key := range keys {
		if !equal(got[key], want[key]) {
			return key
		}
	}
	var none K
	return none
}

func collectOperandQueries(t *testing.T, name string, raw json.RawMessage, queries map[string]string) {
	t.Helper()
	nodes, err := fullDecodeNodes(raw)
	if err != nil {
		t.Fatalf("%s: decode operand queries: %v", name, err)
	}
	for _, node := range nodes {
		if node.kind == "query" {
			var sql string
			if err := json.Unmarshal(node.body, &sql); err == nil && sql != "" {
				queries[sql] = "PL/pgSQL operand from " + name
			}
		}
	}
}

type fullJSONField struct {
	treeNode
	fields []fullJSONField
}

func fullDecodeNodes(raw json.RawMessage) ([]treeNode, error) {
	fields, err := decodeJSONFields(raw)
	if err != nil {
		return nil, err
	}
	var nodes []treeNode
	var walk func([]fullJSONField)
	walk = func(fields []fullJSONField) {
		for _, field := range fields {
			nodes = append(nodes, field.treeNode)
			walk(field.fields)
		}
	}
	walk(fields)
	return nodes, nil
}

func decodeJSONFields(raw json.RawMessage) ([]fullJSONField, error) {
	walkProfile.count("json values decoded", len(raw))
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil, fmt.Errorf("empty JSON tree")
	}
	var fields []fullJSONField
	switch raw[0] {
	case '{':
		decoder := json.NewDecoder(bytes.NewReader(raw))
		if _, err := decoder.Token(); err != nil {
			return nil, err
		}
		for decoder.More() {
			key, err := decoder.Token()
			if err != nil {
				return nil, err
			}
			var value json.RawMessage
			if err := decoder.Decode(&value); err != nil {
				return nil, err
			}
			children, err := decodeJSONFields(value)
			if err != nil {
				return nil, err
			}
			fields = append(fields, fullJSONField{treeNode{key.(string), value}, children})
		}
		_, err := decoder.Token()
		return fields, err
	case '[':
		var elements []json.RawMessage
		if err := json.Unmarshal(raw, &elements); err != nil {
			return nil, err
		}
		for _, element := range elements {
			children, err := decodeJSONFields(element)
			if err != nil {
				return nil, err
			}
			fields = append(fields, children...)
		}
	}
	return fields, nil
}
