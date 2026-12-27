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

func TestTheDocumentAnUploadReplacedGoesWhenItsRequestEnds(t *testing.T) {
	t.Parallel()
	for _, ending := range []struct {
		name   string
		commit bool
	}{
		{name: "committed", commit: true},
		{name: "rolled back", commit: false},
	} {
		t.Run(ending.name, func(t *testing.T) {
			t.Parallel()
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
			if write == nil || write.readAskBlocks == nil {
				t.Fatal("the upload kept nothing of the document it read, so this test guards nothing")
			}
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
			if write.readAskBlocks != nil {
				t.Fatalf("the write still holds the ask blocks %v of the document the upload replaced once its request ended", write.readAskBlocks)
			}
			runtime.KeepAlive(joined)
		})
	}
}
