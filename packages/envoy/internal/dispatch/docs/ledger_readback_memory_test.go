package docs

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"
	"weak"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

//nolint:paralleltest // it forces collections of the whole process (runtime.GC) and holds the document an edit loaded before its lock to going in them.
func TestTheDocumentAnEditLoadedGoesWhenTheEditEndsWithoutTakingIt(t *testing.T) {
	errRefused := errors.New("the opening refuses the edit")
	for _, ending := range []struct {
		name    string
		opening error
	}{
		{name: "its opening refuses it", opening: errRefused},
		{name: "it is rolled back after its opening"},
	} {
		t.Run(ending.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "# First\n\nSecond.\n")
			closeDocumentRoom(t, service, artifactID)

			owner := store.ArtifactOwner(artifactID)
			ctx, load := service.LoadBeforeLock(context.Background(), artifactID, owner)
			var loaded weak.Pointer[crdt.Doc]
			tx, err := service.store.Pool.BeginInTurnLoading(ctx, load, func(ctx context.Context, tx pgx.Tx) error {
				if err := store.LockOwner(ctx, tx, owner); err != nil {
					return err
				}
				loaded = weak.Make(ctx.Value(preloadedEditKey{}).(*preloadedEdit).loaded.Doc)
				if loaded.Value() == nil {
					t.Error("the edit loaded no document before its lock, so this test guards nothing")
				}
				return ending.opening
			})
			if !errors.Is(err, ending.opening) {
				t.Fatalf("the edit's opening answered %v, want %v", err, ending.opening)
			}
			if err == nil {
				if err := tx.Rollback(ctx); err != nil {
					t.Fatalf("roll the edit back: %v", err)
				}
			}

			for range 5 {
				runtime.GC()
				if loaded.Value() == nil {
					break
				}
			}
			if loaded.Value() != nil {
				t.Fatal("the document the edit loaded before its lock is still reachable once the edit ended: the context of the connection's last statement is holding it")
			}
			if service.store.Pool.Stat().IdleConns() == 0 {
				t.Fatal("no connection of the pool is open and idle, so this test says nothing about what one keeps")
			}
		})
	}
}
