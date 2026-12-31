//go:build testhooks

package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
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
	if err != nil {
		t.Fatal(err)
	}
	markdown, _, layout, err := pmdoc.RenderWithLayout(whole)
	if err != nil {
		t.Fatal(err)
	}
	if err := layout.MeasureBlocks(markdown, func(index int) (*pmdoc.Node, error) { return whole.Children[index], nil }); err != nil {
		t.Fatal(err)
	}
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		batch, err := service.newSparseBatch(write, txn, fragment, pmdoc.ServedSchema(), layout, markdown, false)
		if err != nil {
			return err
		}
		current := batch.doc
		for _, step := range []struct{ find, with string }{
			{"First paragraph.", "First changed."},
			{"First changed.", "First changed again."},
			{"Second paragraph.", "Second changed."},
		} {
			locator := batch.locator(current)
			r, err := locator.FindWritten(step.find, nil)
			if err != nil {
				return err
			}
			if err := batch.fillRange(current, r); err != nil {
				return err
			}
			valid, err := batch.layout.ValidateSparseDocument(current, "sparse batch test")
			if err != nil {
				return err
			}
			fragment, err := batch.layout.ParseSparseFragment(step.with, false, "", pmdoc.NewWriteBudget(), current)
			if err != nil {
				return err
			}
			current, err = valid.Splice(r, fragment)
			if err != nil {
				return err
			}
		}
		if _, read := batch.doc.Block(2); read {
			t.Fatal("the batch decoded an untouched block")
		}
		if err := batch.fillWritten(current); err != nil {
			return err
		}
		valid, err := batch.layout.ValidateSparseDocument(current, "UpdateDocumentBlocks")
		if err != nil {
			return err
		}
		runs, _ := batch.runs(current)
		if err := pmdoc.UpdateDocumentBlocks(txn, fragment, batch.doc, runs, valid); err != nil {
			return err
		}
		marks, _ := anchorMarkSum()
		_, err = batch.tokenWithMarks(marks)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	got, err := renderFragmentMarkdown(fragment)
	if err != nil || got != "First changed again.\n\nSecond changed.\n\nUntouched paragraph.\n" {
		t.Fatalf("written markdown=%q error=%v", got, err)
	}
	var work blockWorkJSON
	if err := json.Unmarshal(service.BlockWorkForTest(), &work); err != nil {
		t.Fatal(err)
	}
	if len(work.Read) != 2 || work.Read[whole.Children[0].ID()] != 1 || work.Read[whole.Children[1].ID()] != 1 || work.Read[whole.Children[2].ID()] != 0 || write.forkTreeReads != 1 {
		t.Fatalf("read counts=%v tree reads=%d", work.Read, write.forkTreeReads)
	}
}

func TestSparseBatchMissingBlockIsARealMissAndKeepsBlocksUnread(t *testing.T) {
	t.Parallel()
	service := &Service{}
	doc := documentOf(t, "First.\n\nSecond.\n")
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		batch, err := service.newSparseBatch(nil, txn, txn.GetXmlFragment(fragmentName), pmdoc.ServedSchema(), nil, "", false)
		if err != nil {
			return err
		}
		if err := batch.fillBlock(batch.doc, "no-such-block", false); !errors.Is(err, pmdoc.ErrTargetNotFound) {
			t.Fatalf("missing block=%v", err)
		}
		if len(batch.doc.Unread()) != 2 {
			t.Fatal("a block miss decoded live blocks")
		}
		if err := batch.fill(-1); !errors.Is(err, pmdoc.ErrStandIn) {
			t.Fatalf("invalid block=%v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSparseBatchIDRepairIsNotAContentTouch(t *testing.T) {
	t.Parallel()
	service := &Service{}
	doc := documentOf(t, "First.\n\nSecond.\n")
	fragment := doc.GetXmlFragment(fragmentName)
	doc.Transact(func(txn *crdt.Transaction) {
		fragment.EachChild(func(_ int, child crdt.XMLNode) bool {
			if element, ok := child.(*crdt.YXmlElement); ok {
				element.DeleteAttribute(txn, pmdoc.BlockIDAttr)
			}
			return true
		})
	})
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		batch, err := service.newSparseBatch(nil, txn, fragment, pmdoc.ServedSchema(), nil, "", false)
		if err != nil {
			return err
		}
		if err := batch.fillAll(); err != nil {
			return err
		}
		after, count, err := pmdoc.EnsureBlockIDsSparse(batch.doc, batch.census)
		if err != nil {
			return err
		}
		if count != 2 {
			t.Fatalf("ID repairs=%d", count)
		}
		runs, _ := batch.runs(after)
		touched := batch.touchedBlocks(after, runs)
		if len(touched.ids) != 0 || touched.children || len(touched.renamed) != 2 {
			t.Fatalf("ID-only repair touches=%+v", touched)
		}
		for id, held := range touched.renamed {
			if strings.TrimSpace(id) == "" || !held.placed {
				t.Fatalf("unplaced rename %q=%+v", id, held)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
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
		marks, _ := anchorMarkSum()
		before, err := sparse.tokenWithMarks(marks)
		if err != nil {
			return err
		}
		batch, err := applyBatch(sparseBatchTree(sparse), []model.EditOp{
			{Op: "replace", Find: "First paragraph.", With: "First changed."},
			{Op: "replace", Find: "First changed.", With: "First changed again."},
			{Op: "replace", Find: "Second paragraph.", With: "Second changed."},
		}, nil, before, func() error { return nil })
		if err != nil {
			return err
		}
		if _, read := sparse.doc.Block(2); read {
			t.Fatal("an operation decoded an untouched block")
		}
		if _, err := applyBatch(sparseBatchTree(sparse), []model.EditOp{{Op: "delete", Block: "no-such-block"}}, nil, before, func() error { return nil }); !errors.Is(err, pmdoc.ErrTargetNotFound) {
			t.Fatalf("missing block answered %v", err)
		}
		valid, err := sparse.layout.ValidateSparseDocument(batch.tree, "UpdateDocumentBlocks")
		if err != nil {
			return err
		}
		runs, _ := sparse.runs(batch.tree)
		return pmdoc.UpdateDocumentBlocks(txn, fragment, sparse.doc, runs, valid)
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

func TestSparseBatchVersionKeepsUnreadTasksAndSourceState(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service := newTestServiceOn(t, database)
	id := taskCountDocument(t, database, "TASKS-1", 1)
	service.settle = time.Hour
	actor := model.Actor{Kind: "user", ID: "alice"}
	const original = "Lead paragraph.\n\nTarget paragraph.\n\n:::plan_task{#steady steps=\"tester\"}\nKeep testing.\n:::\n\n- [x] Already done\n"
	for _, text := range []struct {
		markdown string
		created  bool
	}{{"# First\n", true}, {original, false}} {
		if err := joinedWrite(service, func(ctx context.Context) error {
			_, err := WriteDocumentText(ctx, service, id, text.markdown, actor, nil, text.created, nil)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	reconcileBlockIndex(t, service, "")
	if err := service.warmLiveDocument(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	service.startBlockWork()
	if err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.ApplyOps(ctx, id, []model.EditOp{
			{Op: "replace", Find: "Target paragraph.", With: "Changed paragraph."},
			{Op: "replace", Find: "Changed paragraph.", With: "Final paragraph."},
		}, actor, nil); err != nil {
			return err
		}
		_, err := service.SnapshotVersion(ctx, id, actor)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var work blockWorkJSON
	if err := json.Unmarshal(service.BlockWorkForTest(), &work); err != nil {
		t.Fatal(err)
	}
	if work.Read["steady"] != 0 {
		t.Fatalf("version decoded the untouched plan task: %+v", work)
	}
	for _, whole := range work.Whole {
		switch whole.Site {
		case "ReadInTransaction", "ReadUnshared", "batch rendering", "writtenRendering":
			t.Fatalf("the edit read or rendered the document whole: %+v", work.Whole)
		}
	}
	var markdown string
	var starts []byte
	var digest string
	var number int
	if err := service.store.Pool.QueryRow(t.Context(), `
		select `+versions.TextOf("v")+`, f.task_run_starts, s.schema_digest, s.version
		from artifact_versions v
		join artifact_version_forms f on f.version_id=v.id
		join document_version_states s on s.artifact_id=v.artifact_id and s.version=v.number
		where v.artifact_id=$1 order by v.number desc limit 1`, id).Scan(&markdown, &starts, &digest, &number); err != nil {
		t.Fatal(err)
	}
	if want := strings.Replace(original, "Target paragraph.", "Final paragraph.", 1); markdown != want {
		t.Fatalf("stored text=%q, want %q", markdown, want)
	}
	var tasks map[string]int
	if err := json.Unmarshal(starts, &tasks); err != nil {
		t.Fatal(err)
	}
	if tasks["steady"] != 2 || len(tasks) != 1 || number != 3 || digest != pmdoc.ServedSchema().Digest() {
		t.Fatalf("version=%d tasks=%v schema=%s", number, tasks, digest)
	}
	totals, held, err := readStoredTotals(t.Context(), service.store.Pool, id, markdown, pmdoc.ServedSchema())
	if err != nil || !held || totals.Tasks != 1 || totals.Checked != 1 {
		t.Fatalf("stored totals=%+v held=%t error=%v", totals, held, err)
	}
}

func TestAnOwedIndexPaidInsideASparseEditEqualsTheWholeIndex(t *testing.T) {
	t.Parallel()
	service, id := newTestService(t)
	service.settle = time.Hour
	actor := model.Actor{Kind: "user", ID: "alice"}
	seedServiceText(t, service, id, "Lead paragraph.\n\nTarget paragraph.\n\n::::decision{#d1}\nWe ship on Friday.\n\n"+
		":::reading{#r1}\nThe agent reads it as Friday.\n:::\n::::\n\nTail paragraph.\n")
	if err := joinedWrite(service, func(ctx context.Context) error {
		written, err := service.SnapshotVersion(ctx, id, actor)
		if err != nil {
			return err
		}
		return queueRequestVersionEvent(ctx, service, id, actor, written)
	}); err != nil {
		t.Fatal(err)
	}
	reconcileBlockIndex(t, service, "")
	owe := func() {
		t.Helper()
		if _, err := service.store.Pool.Exec(t.Context(), `update document_block_versions set version = null where artifact_id = $1`, id); err != nil {
			t.Fatal(err)
		}
	}
	owe()
	service.startBlockWork()
	if err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.ApplyOps(ctx, id, []model.EditOp{{Op: "replace", Find: "Target paragraph.", With: "Target changed."}}, actor, nil); err != nil {
			return err
		}
		written, err := service.SnapshotVersion(ctx, id, actor)
		if err != nil {
			return err
		}
		return queueRequestVersionEvent(ctx, service, id, actor, written)
	}); err != nil {
		t.Fatal(err)
	}
	var work blockWorkJSON
	if err := json.Unmarshal(service.BlockWorkForTest(), &work); err != nil {
		t.Fatal(err)
	}
	owed := 0
	for _, whole := range work.Whole {
		if whole.Cause == wholeCauseOwedIndex {
			owed++
		}
	}
	if owed != 1 {
		t.Fatalf("the edit recorded %d owed-index paths, want 1: %+v", owed, work.Whole)
	}
	paid := indexHeldOf(t, service.store, id)
	if paid.at == nil || *paid.at != 3 {
		t.Fatalf("the edit indexed version %v, want 3", paid.at)
	}
	owe()
	reconcileBlockIndex(t, service, "")
	assertIndexHeldAsBefore(t, service.store, id, paid, "the whole reconciliation", "the edit's")
}

func queueRequestVersionEvent(ctx context.Context, service *Service, artifactID string, actor model.Actor, written VersionResult) error {
	if !written.Wrote {
		return nil
	}
	tx, _ := txFromContext(ctx)
	owner, _, err := lockArtifactOwner(ctx, tx, artifactID)
	if err != nil {
		return err
	}
	event := model.Event{
		IssueKey: owner.IssueKey, Type: "artifact.version", Actor: actor,
		Payload: ArtifactVersionEventPayload(artifactID, owner.Name, written.Version, nil, written.Changes),
	}
	if owner.IssueKey == nil {
		event.ArtifactID = &artifactID
	}
	return ledgerFrom(ctx).Queue(func(b *store.WriteBatch) error {
		if err := service.events.QueueAppend(b, event, func(model.Event) {}); err != nil {
			return err
		}
		refs.QueueStamp(b, "artifact", artifactID)
		graphstore.QueueCaused(b, written.Blocks, graphstore.LatestEvent)
		return nil
	})
}

func TestAnOwedIndexDeferredByASparseEditEqualsTheWholeIndex(t *testing.T) {
	t.Parallel()
	service, id := newTestService(t)
	service.settle = time.Hour
	service.blockIndexBound = 1
	actor := model.Actor{Kind: "user", ID: "alice"}
	seedServiceText(t, service, id, "Lead paragraph.\n\nTarget paragraph.\n\nUntouched paragraph.\n")
	if err := joinedWrite(service, func(ctx context.Context) error {
		_, err := service.SnapshotVersion(ctx, id, actor)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	reconcileBlockIndex(t, service, "")
	if _, err := service.store.Pool.Exec(t.Context(), `update document_block_versions set version = null where artifact_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	service.startBlockWork()
	if err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.ApplyOps(ctx, id, []model.EditOp{{Op: "replace", Find: "Target paragraph.", With: "Target changed."}}, actor, nil); err != nil {
			return err
		}
		rendered, _, err := service.captureLiveTextAndAuthors(ctx, id, nil)
		if err != nil {
			return err
		}
		tx, _ := txFromContext(ctx)
		_, err = service.writeVersionTx(ctx, tx, id, rendered, actor, &versionWrite{authors: []model.Actor{actor}, deferBlockIndex: true})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if version := blockIndexAt(t, service.store, id); version != nil {
		t.Fatalf("the deferred edit indexed version %d inline", *version)
	}
	var work blockWorkJSON
	if err := json.Unmarshal(service.BlockWorkForTest(), &work); err != nil {
		t.Fatal(err)
	}
	owed := 0
	for _, whole := range work.Whole {
		if whole.Cause == wholeCauseOwedIndex {
			owed++
		}
	}
	if owed != 1 {
		t.Fatalf("the deferred edit recorded %d owed-index paths, want 1: %+v", owed, work.Whole)
	}
	reconcileBlockIndex(t, service, "")
	drained := indexHeldOf(t, service.store, id)
	if drained.at == nil || *drained.at != 3 || len(drained.blocks) != 3 {
		t.Fatalf("the drain indexed version %v with blocks %v", drained.at, drained.blocks)
	}
	if _, err := service.store.Pool.Exec(t.Context(), `update document_block_versions set version=null where artifact_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	reconcileBlockIndex(t, service, "")
	assertIndexHeldAsBefore(t, service.store, id, drained, "the repeated whole reconciliation", "the deferred edit's")
}

func BenchmarkAgentBatchTreeRead(b *testing.B) {
	for _, size := range []int{100 << 10, 1 << 20} {
		live := benchmarkLiveDocument(b, size)
		tree, err := treeOf(live)
		if err != nil {
			b.Fatal(err)
		}
		markdown, _, layout, err := pmdoc.RenderWithLayout(tree)
		if err != nil {
			b.Fatal(err)
		}
		if err := layout.MeasureBlocks(markdown, func(index int) (*pmdoc.Node, error) { return tree.Children[index], nil }); err != nil {
			b.Fatal(err)
		}
		middle := strings.Count(markdown, "## Section ") / 2
		ops := []model.EditOp{{Op: "replace", Find: fmt.Sprintf("Paragraph %d holds", middle), With: fmt.Sprintf("Paragraph %d now holds", middle)}}
		name := fmt.Sprintf("%dKiB", size>>10)
		b.Run(name+"/whole", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if err := live.TransactE(func(txn *crdt.Transaction) error {
					valid, err := treeInTransaction(txn)
					if err != nil {
						return err
					}
					_, err = applyBatch(newBatchTree(valid.Node()), ops, nil, "", func() error { return nil })
					return err
				}); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(name+"/touched", func(b *testing.B) {
			service := &Service{}
			b.ReportAllocs()
			for b.Loop() {
				if err := live.TransactE(func(txn *crdt.Transaction) error {
					sparse, err := service.newSparseBatch(nil, txn, txn.GetXmlFragment(fragmentName), pmdoc.ServedSchema(), layout.ForEdit(), markdown, false)
					if err != nil {
						return err
					}
					marks, _ := anchorMarkSum()
					before, err := sparse.tokenWithMarks(marks)
					if err != nil {
						return err
					}
					_, err = applyBatch(sparseBatchTree(sparse), ops, nil, before, func() error { return nil })
					return err
				}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
