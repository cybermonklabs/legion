//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A paragraph whose only text item is a string embed reads as that string (pmdoc.Read), but the
// writer refuses to write over it (pmdoc.UpdateDocument), and the write of a heading after the
// requirement reaches it. The refused insert names no anchor there: it answers the writer's
// refusal and changes nothing, on both entry paths - an apply refused the ordinary batch, and the
// table check refused the conditional one (prevalidateLiveOperations).
func TestPlacementAdviceNamesNoAnchorTheWriterRefuses(t *testing.T) {
	t.Parallel()
	for _, path := range []struct {
		name        string
		conditional bool
	}{
		{name: "ordinary"},
		{name: "conditional_table_prevalidation", conditional: true},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			markdown := ":::requirement{#r1}\nRule.\n:::\n\nCarried.\n"
			if path.conditional {
				markdown = "| Key | Value |\n| --- | --- |\n| delete | row |\n| retain | row |\n\n" + markdown
			}
			document := createDocument(t, database, markdown)
			seeder := New(testServiceDeps(database))
			seeder.SetFormGate(formKept)
			seedServiceText(t, seeder, document, markdown)
			if err := seeder.Shutdown(ctx); err != nil {
				t.Fatal(err)
			}
			if err := AppendStoredChangeForTest(ctx, database, document, func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
				children := fragment.Children()
				paragraph, isElement := children[len(children)-1].(*crdt.YXmlElement)
				if !isElement {
					return fmt.Errorf("the document's last block is %T, want the paragraph", children[len(children)-1])
				}
				text := crafted.FirstText(&paragraph.YXmlFragment)
				if text == nil {
					return errors.New("the paragraph holds no text")
				}
				text.Delete(transaction, 0, len("Carried."))
				text.InsertEmbed(transaction, 0, "Carried.", nil)
				return nil
			}); err != nil {
				t.Fatal(err)
			}

			service := newTestServiceOnTo(t, database, nil)
			service.settle = time.Hour
			prior, err := service.storedTree(ctx, document)
			if err != nil {
				t.Fatal(err)
			}
			if text := pmdoc.TextContent(prior.Children[len(prior.Children)-1]); text != "Carried." {
				t.Fatalf("the embed paragraph reads %q, want its string as text", text)
			}
			history := historyCountOf(t, service, document)

			actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
			var ops []model.EditOp
			var precondition *model.EditPrecondition
			if path.conditional {
				precondition = liveDocumentToken(t, service, document)
				ops = append(ops, model.EditOp{Op: "delete_row", Block: prior.Children[0].ID(), Index: []byte("1")})
			}
			ops = append(ops, model.EditOp{Op: "insert", After: "Rule.", Markdown: "## H"})
			_, err = joinedApplyOps(service, document, ops, actor, precondition)
			var placement *ErrInsertDoesNotFit
			if !errors.Is(err, pmdoc.ErrSchema) || errors.As(err, &placement) || namedAnchor.MatchString(err.Error()) {
				t.Fatalf("the refused insert = %T %v, want the writer's schema refusal and no anchor", err, err)
			}
			after, err := service.storedTree(ctx, document)
			if err != nil || !after.Equal(prior) {
				t.Fatalf("the refused insert changed the stored document: %v", err)
			}
			if now := historyCountOf(t, service, document); now != history {
				t.Fatalf("the refused insert left the stored history %+v, want it as it was, %+v", now, history)
			}
		})
	}
}

// A document only the renderer refuses - a callout with no block id
// (AppendRenderOnlySchemaViolationForTest) - is repaired by any edit that writes over it, and that
// edit stamps the callout's id before its batch runs. An insert refused there keeps
// INSERT_DOES_NOT_FIT and its operation index on each edit path, and names no anchor while the
// document holds a block without an id, giving that as each anchor's cause.
func TestPlacementAdviceOnADocumentOnlyTheRendererRefuses(t *testing.T) {
	t.Parallel()
	for _, path := range []struct {
		name           string
		guarded, table bool
	}{
		{name: "unguarded"},
		{name: "guarded", guarded: true},
		{name: "guarded_table_prevalidation", guarded: true, table: true},
	} {
		t.Run(path.name, func(t *testing.T) {
			ctx := context.Background()
			database := storetest.Open(t)
			document := createDocument(t, database, "")
			markdown := "::::decision{#d1}\nWe ship.\n\n:::reading{#r1}\nThe agent reads it as Friday.\n:::\n::::"
			if path.table {
				markdown = "| Key | Value |\n| --- | --- |\n| delete | row |\n| retain | row |\n\n" + markdown
			}
			// The hook appends its tree while no room holds the document, so the seeding
			// service stops first.
			seeder := New(testServiceDeps(database))
			seeder.SetFormGate(formKept)
			seedServiceText(t, seeder, document, markdown)
			if err := seeder.Shutdown(ctx); err != nil {
				t.Fatal(err)
			}
			if err := AppendRenderOnlySchemaViolationForTest(ctx, database, document); err != nil {
				t.Fatal(err)
			}
			service := newTestServiceOnTo(t, database, nil)
			// A settlement stamps the callout's id, which repairs the document.
			service.settle = time.Hour
			if _, err := service.Text(ctx, document); !errors.Is(err, ErrDocOutsideSchema) {
				t.Fatalf("a read of the fixture = %v, want the renderer's refusal", err)
			}
			prior := liveTree(t, service, document)
			actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
			var ops []model.EditOp
			if path.table {
				table := slices.IndexFunc(prior.Children, func(block *pmdoc.Node) bool { return block.Type == "table" })
				if table < 0 {
					t.Fatal("the table prevalidation fixture holds no table")
				}
				ops = append(ops, model.EditOp{Op: "delete_row", Block: prior.Children[table].ID(), Index: []byte("1")})
			}
			index := len(ops)
			ops = append(ops, model.EditOp{Op: "insert", After: "block:r1", Markdown: "More context."})
			var precondition *model.EditPrecondition
			if path.guarded {
				// No read answers this document's token; a stale guard's refusal names it.
				_, err := joinedApplyOps(service, document, nil, actor, &model.EditPrecondition{Document: "sha256:" + strings.Repeat("0", 64)})
				var stale *ErrPreconditionFailed
				if !errors.As(err, &stale) || stale.CurrentDocument == "" {
					t.Fatalf("a stale guard = %T %v, want the current token", err, err)
				}
				precondition = &model.EditPrecondition{Document: stale.CurrentDocument}
			}
			_, err := joinedApplyOps(service, document, ops, actor, precondition)
			var placement *ErrInsertDoesNotFit
			if !errors.As(err, &placement) || !strings.Contains(err.Error(), fmt.Sprintf("operation %d:", index)) {
				t.Fatalf("the refused insert = %T %v, want INSERT_DOES_NOT_FIT at operation %d", err, err, index)
			}
			var ahead, outside *ErrUnkeptBlockIDs
			if offered := namedAnchor.FindAllStringSubmatch(err.Error(), -1); len(offered) != 0 ||
				!errors.As(placement.AheadRefused, &ahead) || !errors.As(placement.OutsideRefused, &outside) {
				t.Fatalf("the refusal offers %v with the causes %v and %v, want no anchor and the unkept ids as each anchor's cause: %v", offered, placement.AheadRefused, placement.OutsideRefused, err)
			}
			if !liveTree(t, service, document).Equal(prior) {
				t.Fatal("a refused edit changed the document")
			}
		})
	}
}

// A document only the renderer refuses holds a callout with no block id, so a refusal there names
// no anchor and gives that as each anchor's cause, ahead of anything a trial would find: here a
// check whose serves names a missing block, which the repair write judges against no prior tree
// (applyLiveOperation), so the identical batch at each anchor is refused for the pointer too.
func TestPlacementAdviceOnADocumentOnlyTheRendererRefusesJudgesPointersAgainstNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	document := createIssueDocument(t, database, 2, "")
	if _, err := database.Pool.Exec(ctx, `update artifacts set slug = 'spec', is_primary = true where id = $1`, document); err != nil {
		t.Fatal(err)
	}
	// The check's pointer is written while its requirement stands, and stays once the requirement
	// goes, since a removal introduces no pointer.
	seeder := New(testServiceDeps(database))
	seeder.SetFormGate(formKept)
	seedServiceText(t, seeder, document, ":::requirement{#r13}\nThe read succeeds.\n:::\n\n"+
		":::check{#k9 serves=\"dispatch://DOC-2/spec#b-r13\" surface=\"cli\" run=\"go test ./x\" when=\"before_merge\"}\nProves it.\n:::\n\n"+
		"::::decision{#d1}\nWe ship.\n\n:::reading{#r1}\nThe agent reads it as Friday.\n:::\n::::")
	actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	if _, err := joinedApplyOps(seeder, document, []model.EditOp{{Op: "delete", Block: "r13"}}, actor, nil); err != nil {
		t.Fatalf("remove the check's requirement: %v", err)
	}
	if err := seeder.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if err := AppendRenderOnlySchemaViolationForTest(ctx, database, document); err != nil {
		t.Fatal(err)
	}
	service := newTestServiceOnTo(t, database, nil)
	// A settlement stamps the callout's id, which repairs the document.
	service.settle = time.Hour
	prior := liveTree(t, service, document)
	if blockByID(prior, "k9") == nil || blockByID(prior, "r13") != nil {
		t.Fatal("the fixture does not hold the check without its requirement")
	}
	ops := []model.EditOp{{Op: "insert", After: "block:r1", Markdown: "More context."}}
	_, err := joinedApplyOps(service, document, ops, actor, nil)
	var placement *ErrInsertDoesNotFit
	if !errors.As(err, &placement) || !strings.Contains(err.Error(), "operation 0:") {
		t.Fatalf("the refused insert = %T %v, want INSERT_DOES_NOT_FIT at operation 0", err, err)
	}
	var ahead, outside *ErrUnkeptBlockIDs
	if offered := namedAnchor.FindAllStringSubmatch(err.Error(), -1); len(offered) != 0 ||
		!errors.As(placement.AheadRefused, &ahead) || !errors.As(placement.OutsideRefused, &outside) {
		t.Fatalf("the refusal offers %v, want no anchor and the unkept ids as each anchor's cause: %v", offered, err)
	}
	if !liveTree(t, service, document).Equal(prior) {
		t.Fatal("a refused edit changed the document")
	}
	for _, anchor := range []struct{ field, id string }{{field: "before", id: "r1"}, {field: "after", id: "d1"}} {
		retry := slices.Clone(ops)
		retry[0].After = ""
		if anchor.field == "before" {
			retry[0].Before = "block:" + anchor.id
		} else {
			retry[0].After = "block:" + anchor.id
		}
		if _, err := joinedApplyOps(service, document, retry, actor, nil); !errors.Is(err, pmdoc.ErrBlockPointer) {
			t.Fatalf("the identical batch at %s %s = %v, want the pointer refusal", anchor.field, anchor.id, err)
		}
		if !liveTree(t, service, document).Equal(prior) {
			t.Fatalf("the refused batch at %s %s changed the document", anchor.field, anchor.id)
		}
	}
}
