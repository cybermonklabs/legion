package docs

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestSparseBatchReadsEachTouchedBlockOnceAndSeesEarlierOperations(t *testing.T) {
	t.Parallel()
	service := &Service{}
	service.startBlockWork()
	write := &liveWrite{}
	write.scope = &blockWorkScope{service: service, write: write}
	doc := documentOf(t, "First paragraph.\n\nSecond paragraph.\n\nUntouched paragraph.\n")
	fragment := doc.GetXmlFragment(fragmentName)
	whole, err := treeOf(doc)
	if err != nil { t.Fatal(err) }
	markdown, _, layout, err := pmdoc.RenderWithLayout(whole)
	if err != nil { t.Fatal(err) }
	if err := layout.MeasureBlocks(markdown, func(index int)(*pmdoc.Node,error){ return whole.Children[index],nil }); err != nil { t.Fatal(err) }
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		batch, err := service.newSparseBatch(write, txn, fragment, pmdoc.ServedSchema(), layout, markdown, false)
		if err != nil { return err }
		current := batch.doc
		for _, step := range []struct{ find, with string }{
			{"First paragraph.", "First changed."},
			{"First changed.", "First changed again."},
			{"Second paragraph.", "Second changed."},
		} {
			locator := batch.locator(current)
			r, err := locator.FindWritten(step.find, nil)
			if err != nil { return err }
			if err := batch.fillRange(current, r); err != nil { return err }
			valid, err := batch.layout.ValidateSparseDocument(current, "sparse batch test")
			if err != nil { return err }
			fragment, err := batch.layout.ParseSparseFragment(step.with, false, "", pmdoc.NewWriteBudget(), current)
			if err != nil { return err }
			current, err = valid.Splice(r, fragment)
			if err != nil { return err }
		}
		if _, read := batch.doc.Block(2); read { t.Fatal("the batch decoded an untouched block") }
		if err := batch.fillWritten(current); err != nil { return err }
		valid, err := batch.layout.ValidateSparseDocument(current, "UpdateDocumentBlocks")
		if err != nil { return err }
		runs, _ := batch.runs(current)
		if err := pmdoc.UpdateDocumentBlocks(txn, fragment, valid, runs); err != nil { return err }
		_, err = batch.token()
		return err
	}); err != nil { t.Fatal(err) }
	got, err := renderFragmentMarkdown(fragment)
	if err != nil || got != "First changed again.\n\nSecond changed.\n\nUntouched paragraph.\n" {
		t.Fatalf("written markdown=%q error=%v",got,err)
	}
	var work blockWorkJSON
	if err := json.Unmarshal(service.BlockWorkForTest(), &work); err != nil { t.Fatal(err) }
	if len(work.Read) != 2 || work.Read[whole.Children[0].ID()] != 1 || work.Read[whole.Children[1].ID()] != 1 || work.Read[whole.Children[2].ID()] != 0 || write.forkTreeReads != 1 {
		t.Fatalf("read counts=%v tree reads=%d",work.Read,write.forkTreeReads)
	}
}

func TestSparseBatchMissingBlockIsARealMissAndKeepsBlocksUnread(t *testing.T) {
	t.Parallel()
	service := &Service{}
	doc := documentOf(t, "First.\n\nSecond.\n")
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		batch, err := service.newSparseBatch(nil, txn, txn.GetXmlFragment(fragmentName), pmdoc.ServedSchema(), nil, "", false)
		if err != nil { return err }
		if err := batch.fillBlock(batch.doc, "no-such-block", false); !errors.Is(err,pmdoc.ErrTargetNotFound) {
			t.Fatalf("missing block=%v",err)
		}
		if len(batch.doc.Unread()) != 2 { t.Fatal("a block miss decoded live blocks") }
		if err := batch.fill(-1); !errors.Is(err,pmdoc.ErrStandIn) { t.Fatalf("invalid block=%v",err) }
		return nil
	}); err != nil { t.Fatal(err) }
}

func TestSparseBatchIDRepairIsNotAContentTouch(t *testing.T) {
	t.Parallel()
	service := &Service{}
	doc := documentOf(t, "First.\n\nSecond.\n")
	fragment := doc.GetXmlFragment(fragmentName)
	doc.Transact(func(txn *crdt.Transaction) {
		fragment.EachChild(func(_ int, child crdt.XMLNode) bool {
			if element, ok := child.(*crdt.YXmlElement); ok { element.DeleteAttribute(txn,pmdoc.BlockIDAttr) }
			return true
		})
	})
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		batch, err := service.newSparseBatch(nil, txn, fragment, pmdoc.ServedSchema(), nil, "", false)
		if err != nil { return err }
		if err := batch.fillAll(); err != nil { return err }
		after, count, err := pmdoc.EnsureBlockIDsSparse(batch.doc,batch.census)
		if err != nil { return err }
		if count != 2 { t.Fatalf("ID repairs=%d",count) }
		runs, _ := batch.runs(after)
		touched := batch.touchedBlocks(after,runs)
		if len(touched.ids) != 0 || touched.children || len(touched.renamed) != 2 {
			t.Fatalf("ID-only repair touches=%+v",touched)
		}
		for id, held := range touched.renamed { if strings.TrimSpace(id)=="" || !held.placed { t.Fatalf("unplaced rename %q=%+v",id,held) } }
		return nil
	}); err != nil { t.Fatal(err) }
}

func TestSparseBatchOperationsSeeTheirOwnWritesAndKeepOtherBlocksUnread(t *testing.T) {
	t.Parallel()
	service := &Service{}
	service.startBlockWork()
	write := &liveWrite{}
	write.scope = &blockWorkScope{service: service, write: write}
	doc := documentOf(t, "First paragraph.\n\nSecond paragraph.\n\nUntouched paragraph.\n")
	whole, err := treeOf(doc)
	if err != nil {
		t.Fatal(err)
	}
	markdown, _, layout, err := pmdoc.RenderWithLayout(whole)
	if err != nil {
		t.Fatal(err)
	}
	if err := layout.MeasureBlocks(markdown, func(index int) (*pmdoc.Node, error) {
		return whole.Children[index], nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		fragment := txn.GetXmlFragment(fragmentName)
		sparse, err := service.newSparseBatch(write, txn, fragment, pmdoc.ServedSchema(), layout.ForEdit(), markdown, false)
		if err != nil {
			return err
		}
		before, err := sparse.token()
		if err != nil {
			return err
		}
		batch, err := applyBatch(sparseBatchTree(sparse), []model.EditOp{
			{Op: "replace", Find: "First paragraph.", With: "First changed."},
			{Op: "replace", Find: "First changed.", With: "First changed again."},
			{Op: "replace", Find: "Second paragraph.", With: "Second changed."},
		}, nil, before)
		if err != nil {
			return err
		}
		if _, read := sparse.doc.Block(2); read {
			t.Fatal("an operation decoded an untouched block")
		}
		if _, err := applyBatch(sparseBatchTree(sparse), []model.EditOp{{Op: "delete", Block: "no-such-block"}}, nil, before); !errors.Is(err, pmdoc.ErrTargetNotFound) {
			t.Fatalf("missing block answered %v", err)
		}
		valid, err := sparse.layout.ValidateSparseDocument(batch.tree, "UpdateDocumentBlocks")
		if err != nil {
			return err
		}
		runs, _ := sparse.runs(batch.tree)
		return pmdoc.UpdateDocumentBlocks(txn, fragment, valid, runs)
	}); err != nil {
		t.Fatal(err)
	}
	got, err := renderFragmentMarkdown(doc.GetXmlFragment(fragmentName))
	if err != nil || got != "First changed again.\n\nSecond changed.\n\nUntouched paragraph.\n" {
		t.Fatalf("written markdown=%q error=%v", got, err)
	}
	var work blockWorkJSON
	if err := json.Unmarshal(service.BlockWorkForTest(), &work); err != nil {
		t.Fatal(err)
	}
	if len(work.Read) != 2 || work.Read[whole.Children[0].ID()] != 1 || work.Read[whole.Children[1].ID()] != 1 || write.forkTreeReads != 1 {
		t.Fatalf("read counts=%v tree reads=%d", work.Read, write.forkTreeReads)
	}
}
