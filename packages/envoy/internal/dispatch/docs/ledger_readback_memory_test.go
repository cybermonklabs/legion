package docs

import (
	"context"
	"runtime"
	"testing"
	"time"
	"weak"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const uploadedReadBackText = `# Uploaded

The first paragraph of the upload.

## A section

- one item
- another item

| Requirement | Note |
| --- | --- |
| The first | holds |
| The second | holds too |

A closing paragraph.
`

func TestAnAgentEditKeepsItsPositionedStoredReadForIndexing(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "# First\n\nSecond.\n")
	ctx := t.Context()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{
		{Op: "replace", Find: "Second.", With: "Edited by the agent."},
	}, actor, nil); err != nil {
		t.Fatal(err)
	}
	const written = "# First\n\nEdited by the agent.\n"
	placed := ledger.positionedReadOf(artifactID, written)
	if placed == nil {
		t.Fatal("the index has no positioned read of the agent's accepted Markdown")
	}
	if len(placed.Blocks) != 2 || placed.Blocks[1].Type != "paragraph" ||
		placed.Blocks[1].From != 9 || placed.Blocks[1].To != len(written)-1 {
		t.Fatalf("the accepted Markdown held these block ranges: %+v", placed.Blocks)
	}
	if ledger.positionedReadOf(artifactID, "# First\n\nSecond.\n") != nil {
		t.Fatal("the edit's positioned read was reused for different bytes")
	}
}

//nolint:paralleltest // it forces collections of the whole process (runtime.GC) and holds the upload's read-back tree to going in them.
func TestAnUploadsReadBackTreeGoesWhenItsRequestEnds(t *testing.T) {
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "# First\n\nSecond.\n")

	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the upload's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	if _, err := service.ReplaceText(joined, artifactID, uploadedReadBackText, model.Actor{Kind: "user", ID: "alice"}, liveDocumentToken(t, service, artifactID)); err != nil {
		t.Fatalf("upload the document: %v", err)
	}
	read, kept := ledger.readBacks[artifactID]
	if !kept || read.Tree == nil {
		t.Fatal("the upload kept no read-back of what it stored, so this test guards nothing")
	}
	blocks := len(read.Tree.Children)
	tree := weak.Make(read.Tree)
	read = pmdoc.WrittenReadBack{}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the upload: %v", err)
	}
	ledger.Discard()

	for range 5 {
		runtime.GC()
		if tree.Value() == nil {
			break
		}
	}
	if held := tree.Value(); held != nil {
		t.Fatalf("the upload's read-back, a parsed tree of %d blocks, is still reachable once its request ended: the ledger the request's context carries is holding it",
			len(held.Children))
	}
	if blocks == 0 {
		t.Fatal("the upload's read-back was an empty tree, which proves nothing about what a document's parse retains")
	}
	runtime.KeepAlive(joined)
}

func TestComparisonReadsRequireTheSameVersionArtifactAndStoredBytes(t *testing.T) {
	t.Parallel()
	const stored = "# Earlier\n\n- first\n- **second**\n"
	read, err := pmdoc.ReadVersion(stored)
	if err != nil || read == nil || len(read.Blocks) == 0 {
		t.Fatalf("read fixture: %v, %v", read, err)
	}
	cache := newDocumentReads(ColdReadBudgetMin)
	cache.keepPositioned("one", 1, read)
	if cached := cache.positioned("one", 1); cached != read || cached.ForMarkdown(stored) != read {
		t.Fatal("an adjacent comparison lost its exact stored read")
	}
	if cache.positioned("two", 1) != nil || cache.positioned("one", 2) != nil ||
		cache.positioned("one", 1).ForMarkdown(stored+"\r\n") != nil {
		t.Fatal("a different document, version or spelling reused the positioned read")
	}
	weight := cache.figures().Bytes
	if weight <= int64(len(stored)) {
		t.Fatal("the cache charged no bytes for positions or parsed content")
	}
	small := newDocumentReads(weight - 1)
	small.keepPositioned("one", 1, read)
	if small.positioned("one", 1) != nil || small.figures().Bytes != 0 {
		t.Fatal("an oversized read escaped the document cache budget")
	}
	cache.keepPositioned("one", 2, read)
	if cache.positioned("one", 1) != nil || cache.positioned("one", 2) != read || cache.figures().Bytes != weight {
		t.Fatal("replacing a document's positioned read retained an earlier version")
	}
}

//nolint:paralleltest // it forces collections of the whole process (runtime.GC) and holds the tree the upload read of the document it replaced to going in them.
func TestTheDocumentAnUploadReplacedGoesWhenItsRequestEnds(t *testing.T) {
	for _, ending := range []struct {
		name   string
		commit bool
	}{
		{name: "committed", commit: true},
		{name: "rolled back", commit: false},
	} {
		t.Run(ending.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "# First\n\nSecond.\n")

			ctx := context.Background()
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the upload's transaction: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			joined, ledger := service.Join(ctx, tx)
			if _, err := service.ReplaceText(joined, artifactID, uploadedReadBackText, model.Actor{Kind: "user", ID: "alice"}, liveDocumentToken(t, service, artifactID)); err != nil {
				t.Fatalf("upload the document: %v", err)
			}
			write := ledger.live[artifactID]
			if write == nil || write.readTree == nil {
				t.Fatal("the upload kept no tree of the document it read, so this test guards nothing")
			}
			if len(write.readTree.Children) == 0 {
				t.Fatal("the upload read an empty tree of the document it replaced, which proves nothing about what a write retains")
			}
			replaced := weak.Make(write.readTree)
			if ending.commit {
				if err := ledger.Commit(ctx); err != nil {
					t.Fatalf("commit the upload: %v", err)
				}
			}
			ledger.Discard()
			if !ending.commit {
				if err := tx.Rollback(ctx); err != nil {
					t.Fatalf("roll the upload back: %v", err)
				}
			}

			for range 5 {
				runtime.GC()
				if replaced.Value() == nil {
					break
				}
			}
			if held := replaced.Value(); held != nil {
				t.Fatalf("the tree the upload read of the document it replaced, %d blocks, is still reachable once its request ended: the write the request's ledger holds is keeping it",
					len(held.Children))
			}
			runtime.KeepAlive(joined)
		})
	}
}
