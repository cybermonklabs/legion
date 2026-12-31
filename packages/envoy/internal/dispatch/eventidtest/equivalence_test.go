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
	projection := sourceFile(t, projectionCaller)
	store := sourceFile(t, functionCaller)
	kinds := projectionSQLKinds(t, projection)
	migrations := migrationWalkInputs(t)
	operands := map[string]string{}
	t.Run("fixtures", func(t *testing.T) {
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
		checkWalks(t, migrations, kinds, operands)
	})
	t.Run("catalogue", func(t *testing.T) {
		fixtures := declaration(t, store, "TestAFunctionMadeByAnExecuteDiffersFromTheList")
		checkWalks(t, catalogueWalkInputs(t, fixtures), kinds, operands)
	})
	t.Run("dynamic PL/pgSQL", func(t *testing.T) {
		seen := checkWalks(t, dynamicPLpgSQLWalkInputs, kinds, operands)
		if want := map[string]int{"DeleteStmt": 2, "InsertStmt": 1, "UpdateStmt": 1}; !maps.Equal(seen, want) {
			t.Errorf("the full decode read the writes %v of the dynamic PL/pgSQL forms, want %v", seen, want)
		}
		reference := ParseCache{reference: fullDecodeWalk{}}
		for _, input := range dynamicPLpgSQLWalkInputs {
			if trace := observeWalk(t, &reference, input, nil, parseSQLJSON); trace.err != "" || len(trace.dynamic) != 0 {
				t.Errorf("%s: the full decode reported the dynamic SQL %v and the error %q, want neither", input.name, trace.dynamic, trace.err)
			}
		}
	})
	t.Run("operand queries", func(t *testing.T) {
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

func observeWalk(t *testing.T, parses *ParseCache, input walkInput, kinds []string, parse func(string) (string, error)) visitTrace {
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
			node := sqlVisit{kind, string(raw)}
			location := statementLocation{statement, at}
			trace.all[location] = append(trace.all[location], node)
			return nil
		}
	} else {
		visitor.SQLNodes = make(map[string]func(json.RawMessage) error, len(kinds))
		for _, kind := range kinds {
			visitor.SQLNodes[kind] = func(raw json.RawMessage) error {
				trace.named[sqlVisit{kind, string(raw)}]++
				return nil
			}
		}
	}
	if err := parses.walkSQL(input.sql, &visitor, parse); err != nil {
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
	reference := ParseCache{reference: fullDecodeWalk{}}
	accepted := 0
	seenKinds := map[string]int{}
	for _, input := range inputs {
		raw, err := parseSQLJSON(input.sql)
		parse := func(string) (string, error) { return raw, err }
		want := observeWalk(t, &reference, input, nil, parse)
		if want.err == "" {
			accepted++
		}
		if operands != nil {
			for event := range want.dynamic {
				if event.reason == "execute" && event.execute && event.tree != "" {
					collectOperandQueries(t, input.name, json.RawMessage(event.tree), operands)
				}
			}
		}
		wanted := map[sqlVisit]int{}
		for _, statement := range want.all {
			for _, node := range statement {
				if slices.Contains(kinds, node.kind) {
					wanted[node]++
					seenKinds[node.kind]++
				}
			}
		}
		all := observeWalk(t, &parses, input, nil, parse)
		if diff := cmp.Or(eventDifference(all, want), visitDifference(all.all, want.all)); diff != "" {
			t.Fatalf("%s: the walk of every node and the full decode differ: %s", input.name, diff)
		}
		named := observeWalk(t, &parses, input, kinds, parse)
		if diff := cmp.Or(eventDifference(named, want), namedDifference(named.named, wanted)); diff != "" {
			t.Fatalf("%s: the walk of named nodes and the full decode differ: %s", input.name, diff)
		}
	}
	if len(inputs) == 0 || accepted == 0 {
		t.Fatalf("no readable input observed among %d SQL texts", len(inputs))
	}
	t.Logf("compared %d SQL texts, %d readable, named nodes by kind %v", len(inputs), accepted, seenKinds)
	return seenKinds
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

type fullDecodeWalk struct{}

func (fullDecodeWalk) walkSQLValue(w *sqlWalker, tree json.RawMessage) error {
	nodes, err := fullDecodeNodes(tree)
	if err != nil {
		return fmt.Errorf("decode PostgreSQL parse tree: %w", err)
	}
	for _, node := range nodes {
		if visit := w.visitor.SQLNode; visit != nil {
			if err := visit(node.kind, node.body, w.statement, w.location); err != nil {
				return &visitorError{err}
			}
		}
		if visit := w.visitor.SQLNodes[node.kind]; visit != nil {
			if err := visit(node.body); err != nil {
				return &visitorError{err}
			}
		}
		if err := readFullDecodeSQL(w, node); err != nil {
			return err
		}
	}
	return nil
}

func readFullDecodeSQL(w *sqlWalker, node treeNode) error {
	switch node.kind {
	case "DoStmt":
		return w.readRoutine(node.body, true)
	case "CreateFunctionStmt":
		return w.readRoutine(node.body, false)
	case "FuncCall":
		return w.readSQLFunction(node.body)
	}
	return nil
}

func (fullDecodeWalk) walkPLValue(w *sqlWalker, tree json.RawMessage) error {
	fields, err := decodeJSONFields(tree)
	if err != nil {
		return fmt.Errorf("decode PL/pgSQL parse tree: %w", err)
	}
	return readFullDecodePL(w, fields)
}

func readFullDecodePL(w *sqlWalker, fields []fullJSONField) error {
	for _, field := range fields {
		var err error
		switch field.kind {
		case "PLpgSQL_stmt_dynexecute":
			err = w.readDynamicField(field.body, "query", true)
		case "PLpgSQL_stmt_dynfors":
			err = w.readDynamicField(field.body, "query", false)
		case "PLpgSQL_stmt_open", "PLpgSQL_stmt_return_query":
			err = w.readDynamicField(field.body, "dynquery", false)
		case "PLpgSQL_expr":
			err = w.readPLExpression(field.body)
		default:
			err = readFullDecodePL(w, field.fields)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (fullDecodeWalk) cursorLoopRecords(action json.RawMessage) (map[int]bool, error) {
	loops := map[int]bool{}
	if len(action) == 0 {
		return loops, nil
	}
	nodes, err := fullDecodeNodes(action)
	if err != nil {
		return nil, err
	}
	for _, node := range nodes {
		if node.kind != "PLpgSQL_stmt_forc" {
			continue
		}
		var loop struct {
			Var struct {
				Record *struct {
					Dno int `json:"dno"`
				} `json:"PLpgSQL_rec"`
			} `json:"var"`
		}
		if err := json.Unmarshal(node.body, &loop); err != nil {
			return nil, err
		}
		if loop.Var.Record != nil {
			loops[loop.Var.Record.Dno] = true
		}
	}
	return loops, nil
}

func (fullDecodeWalk) parseSQL(sql string) (string, error) { return parseSQLJSON(sql) }

func (fullDecodeWalk) parseRoutine(source string) (string, error) { return parsePLpgSQLJSON(source) }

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
