//go:build !race && testhooks

package documents_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func rowText(row int) string { return fmt.Sprintf("open %03d", row) }

func rowLine(row int) string {
	return fmt.Sprintf("| row %03d %s| %s |\n", row, strings.Repeat("of equal words ", 7), rowText(row))
}

func rowsDocument(rows int) string {
	var document strings.Builder
	fmt.Fprintf(&document, "# Rows\n\n| Row %s| State |\n| --- | --- |\n", strings.Repeat("under a long header ", 200))
	for row := range rows {
		document.WriteString(rowLine(row + 1))
	}
	document.WriteString("\nThe end.\n")
	return document.String()
}

func (s *editServer) innermostWith(t *testing.T, document editedDocument, text string) string {
	t.Helper()
	innermost := ""
	pmdoc.Walk(treeOf(t, decodedState(t, s.stored(t, document))), func(node *pmdoc.Node) bool {
		if node.ID() != "" && strings.Contains(pmdoc.TextContent(node), text) {
			innermost = node.ID()
		}
		return true
	})
	if innermost == "" {
		t.Fatalf("the stored document has no block with the text %q", text)
	}
	return innermost
}

func (s *editServer) guardInTable(t *testing.T, document editedDocument, op model.EditOp, block string) []model.EditBlockPrecondition {
	t.Helper()
	stale := []model.EditBlockPrecondition{{ID: block, Token: "sha256:" + strings.Repeat("0", 64)}}
	refused := apitest.DispatchRequest(t, s.handler, http.MethodPost, "/api/v1/artifacts/"+document.id+"/edits", map[string]any{
		"ops": []model.EditOp{op}, "precondition": map[string]any{"blocks": stale},
	}, "alice")
	if !refusedStale(t, refused, block) {
		t.Fatalf("an edit with a stale token of the block %s: status=%d body=%s", block, refused.Code, refused.Body.String())
	}
	current := apitest.DecodeBody[documentPreconditionConflict](t, refused).Mismatches[0].Current
	if current == nil {
		t.Fatalf("the refusal names no current token of the block %s", block)
	}
	return []model.EditBlockPrecondition{{ID: block, Token: *current}}
}

//nolint:paralleltest // it counts the block renders and parses of the whole process, which a test beside it would add to.
func TestOneCellCostsTheSameInALongTable(t *testing.T) {
	const shortRows, longRows = 86, 687
	rig := newEditRig(t, storetest.Open(t))
	short := rig.upload(t, "short.md", rowsDocument(shortRows))
	long := rig.upload(t, "long.md", rowsDocument(longRows))
	rig.index(t)
	edits := []struct {
		name string
		edit func(document editedDocument, row int) (op model.EditOp, block string)
	}{
		{"a cell changes", func(document editedDocument, row int) (model.EditOp, string) {
			return model.EditOp{Op: "replace", Find: rowText(row), With: fmt.Sprintf("done %03d", row)}, rig.innermostWith(t, document, rowText(row))
		}},
		{"a row is added", func(document editedDocument, row int) (model.EditOp, string) {
			return model.EditOp{Op: "insert", After: rowText(row + 1), Markdown: rowLine(0)}, rig.innermostWith(t, document, rowText(row+1))
		}},
		{"a row is deleted", func(document editedDocument, row int) (model.EditOp, string) {
			table := rig.blockWith(t, document, rowText(row+1))
			return model.EditOp{Op: "delete_row", Block: table, Index: json.RawMessage(strconv.Itoa(row))}, table
		}},
	}
	for index, guarded := range []bool{false, true} {
		for _, edit := range edits {
			workIn := func(document editedDocument) int {
				op, block := edit.edit(document, 40+10*index)
				request := editRequest{ops: []model.EditOp{op}}
				if guarded || op.Op == "delete_row" {
					request.guard = rig.guardInTable(t, document, op, block)
				}
				return rig.edit(t, document, request).allBytes(workBlock)
			}
			inShort, inLong := workIn(short), workIn(long)
			t.Logf("%s, guarded=%t: %d bytes of blocks in a table of %d rows, %d in one of %d", edit.name, guarded, inShort, shortRows, inLong, longRows)
			if inShort == 0 || inLong == 0 || 10*inLong > 11*inShort || 10*inLong < 9*inShort {
				t.Errorf("%s, guarded=%t: the edit renders and parses %d bytes of blocks in the long table and %d in the short one, want some, within 10%%",
					edit.name, guarded, inLong, inShort)
			}
		}
	}
}
