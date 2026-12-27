package docs

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
	"github.com/sjawhar/envoy/internal/metrics"
)

const guardedDocument = "- one\n- two\n- three\n\n1. first\n\n   inner\n2. second\n\nAlpha **bold words** omega.\n\n" +
	"Beta and https://u.test/page end.\n\n" +
	"| A | B |\n| --- | --- |\n| c1 | c2 |\n| d1 | d2 |\n\nLast.\n"

type guardedEdit struct {
	name    string
	before  []model.EditOp
	op      model.EditOp
	refused bool
}

func guardedEdits(id func(kind, text string) string) map[string][]guardedEdit {
	at := func(kind, text string) string { return "block:" + id(kind, text) }
	return map[string][]guardedEdit{
		"replace": {
			{name: "words", op: model.EditOp{Find: "omega", With: "end"}},
			{name: "a paragraph with blocks", op: model.EditOp{Find: "Last.", With: "Next.\n\n- four"}},
			{name: "a paragraph with a link definition", op: model.EditOp{Find: "Last.", With: "[Last][l]\n\n[l]: https://u.test/last"}},
			{name: "words that cut an address and hold a searched node", op: model.EditOp{Find: "Beta and https://u.test/pa", With: "x"}, refused: true},
		},
		"delete": {
			{name: "words", op: model.EditOp{Find: "omega"}},
			{name: "marked words", op: model.EditOp{Find: "bold words"}},
			{name: "a list item", op: model.EditOp{Block: id("list_item", "two")}},
			{name: "a list item keeping an inserted block", before: []model.EditOp{{Op: "insert", Into: at("list_item", "first"), Markdown: "Kept."}}, op: model.EditOp{Block: id("list_item", "first")}},
			{name: "words that cut an address and hold a searched node", op: model.EditOp{Find: "Beta and https://u.test/pa"}, refused: true},
		},
		"insert": {
			{name: "at the end", op: model.EditOp{After: "end", Markdown: "New."}},
			{name: "a list item", op: model.EditOp{After: at("list_item", "two"), Markdown: "- new"}},
			{name: "into a list item", op: model.EditOp{Into: at("list_item", "first"), Markdown: "New."}},
			{name: "after a paragraph of a list item", op: model.EditOp{After: at("paragraph", "inner"), Markdown: "New."}},
			{name: "a table row", op: model.EditOp{After: "c1", Markdown: "| e1 | e2 |"}},
		},
		"retype": {
			{name: "a paragraph", op: model.EditOp{Block: id("paragraph", "Last."), Type: "callout"}},
		},
		"move": {
			{name: "a list item in its list", op: model.EditOp{Block: id("list_item", "one"), After: at("list_item", "three")}},
			{name: "a paragraph out of a list item", op: model.EditOp{Block: id("paragraph", "inner"), After: at("paragraph", "Last.")}},
			{name: "a paragraph into a list item", op: model.EditOp{Block: id("paragraph", "Last."), After: at("paragraph", "inner")}},
			{name: "a paragraph", op: model.EditOp{Block: id("paragraph", "Last."), Before: "start"}},
		},
		"delete_row":    {{name: "a row", op: model.EditOp{Block: id("table", "A"), Index: json.RawMessage("1")}}},
		"delete_column": {{name: "a column", op: model.EditOp{Block: id("table", "A"), Index: json.RawMessage("1")}}},
	}
}

func documentEditOps(t *testing.T) []string {
	t.Helper()
	for _, tool := range toolspec.DispatchTools {
		if tool.Name != "dispatch_doc_edit" {
			continue
		}
		for _, argument := range tool.Arguments {
			if argument.Name != "ops" {
				continue
			}
			for _, field := range argument.Item.Fields {
				if field.Name == "op" && len(field.Values) > 0 {
					return field.Values
				}
			}
		}
	}
	t.Fatal("the document edit tool states no operations")
	return nil
}

func runGuardedEdits(t *testing.T, op string) {
	t.Helper()
	service, artifactID, _ := roundTripService(t)
	holdRoomsResident(t, service)
	beside, err := pmdoc.Parse(guardedDocument)
	if err != nil {
		t.Fatal(err)
	}
	doc := &pmdoc.Node{Type: "doc", Children: slices.Concat([]*pmdoc.Node{pmdoctest.CraftedParagraph()}, beside.Children)}
	registry := metrics.New()
	service.RegisterSpellingEvents(registry)
	for _, block := range doc.Children {
		if strings.HasPrefix(pmdoc.TextContent(block), "Beta") {
			block.Children = slices.Insert(block.Children, 1, htmlNode("a\n:::callout"))
		}
	}
	pmdoc.EnsureBlockIDs(doc)
	id := func(kind, text string) string {
		found := ""
		pmdoc.Walk(doc, func(node *pmdoc.Node) bool {
			if found == "" && node.Type == kind && strings.HasPrefix(pmdoc.TextContent(node), text) {
				found = node.ID()
			}
			return true
		})
		if found == "" {
			t.Fatalf("the document holds no %s that starts with %q", kind, text)
		}
		return found
	}
	edits := guardedEdits(id)
	if len(edits[op]) == 0 {
		t.Fatalf("no case runs the operation %q beside a paragraph that is searched", op)
	}
	for _, edit := range edits[op] {
		t.Run(edit.name, func(t *testing.T) {
			seedRoom(t, service, artifactID, "Start.\n", doc)
			edit.op.Op = op
			ops := append(slices.Clone(edit.before), edit.op)
			before := spellingEventCounts(t, registry)
			pmdoc.SearchViolations()
			var tryErr error
			err := service.SpellingTries(context.Background(), func(ctx context.Context) {
				service.SpellEditBeforeLock(ctx, artifactID, ops, nil)
			}, func(ctx context.Context) {
				tryErr = editInTry(ctx, service, artifactID, ops)
			})
			var refusal *ErrFindCrossesSpan
			if err != nil || edit.refused != errors.As(tryErr, &refusal) || !edit.refused && tryErr != nil {
				t.Errorf("the edit ended with %v, its last try with %v, want it refused for the span it cuts: %t", err, tryErr, edit.refused)
			}
			if violations := pmdoc.SearchViolations(); len(violations) > 0 {
				t.Errorf("%d searches ran under a lock or with no place, the first:\n%s", len(violations), violations[0])
			}
			if underLock := spellingEventCounts(t, registry)[spellingEventUnderLock] - before[spellingEventUnderLock]; underLock != 0 {
				t.Errorf("%d searches ran under the owner lock with nobody else writing; want 0", underLock)
			}
		})
	}
}

//nolint:paralleltest // pmdoc.SearchViolations records process-wide searches.
func TestReplaceEditsSearchBeforeTheirLock(t *testing.T) {
	runGuardedEdits(t, "replace")
}

//nolint:paralleltest // pmdoc.SearchViolations records process-wide searches.
func TestDeleteEditsSearchBeforeTheirLock(t *testing.T) {
	runGuardedEdits(t, "delete")
}

//nolint:paralleltest // pmdoc.SearchViolations records process-wide searches.
func TestInsertEditsSearchBeforeTheirLock(t *testing.T) {
	runGuardedEdits(t, "insert")
}

//nolint:paralleltest // pmdoc.SearchViolations records process-wide searches.
func TestRetypeEditsSearchBeforeTheirLock(t *testing.T) {
	runGuardedEdits(t, "retype")
}

//nolint:paralleltest // pmdoc.SearchViolations records process-wide searches.
func TestMoveEditsSearchBeforeTheirLock(t *testing.T) {
	runGuardedEdits(t, "move")
}

//nolint:paralleltest // pmdoc.SearchViolations records process-wide searches.
func TestDeleteRowEditsSearchBeforeTheirLock(t *testing.T) {
	runGuardedEdits(t, "delete_row")
}

//nolint:paralleltest // pmdoc.SearchViolations records process-wide searches.
func TestDeleteColumnEditsSearchBeforeTheirLock(t *testing.T) {
	runGuardedEdits(t, "delete_column")
}

func TestEveryDocumentEditOperationHasExactlyOneSearchGuard(t *testing.T) {
	t.Parallel()
	file, err := parser.ParseFile(token.NewFileSet(), "edit_ops_spellguard_test.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string][]string{}
	for _, declaration := range file.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok || function.Body == nil || !strings.HasPrefix(function.Name.Name, "Test") {
			continue
		}
		ast.Inspect(function.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			name, ok := call.Fun.(*ast.Ident)
			if !ok || name.Name != "runGuardedEdits" {
				return true
			}
			if len(call.Args) != 2 {
				t.Errorf("%s: runGuardedEdits needs one operation", function.Name.Name)
				return true
			}
			operation, ok := call.Args[1].(*ast.BasicLit)
			if !ok || operation.Kind != token.STRING {
				t.Errorf("%s: the guarded operation must be a string literal", function.Name.Name)
				return true
			}
			op, err := strconv.Unquote(operation.Value)
			if err != nil {
				t.Fatal(err)
			}
			seen[op] = append(seen[op], function.Name.Name)
			return true
		})
	}
	for _, op := range documentEditOps(t) {
		if len(seen[op]) != 1 {
			t.Errorf("operation %s has guards %v; want exactly one", op, seen[op])
		}
		delete(seen, op)
	}
	for op, tests := range seen {
		t.Errorf("guards %v name operation %s, which the document edit tool does not offer", tests, op)
	}
}
