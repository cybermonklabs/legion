package docs

import (
	"context"
	"runtime"
	"testing"
	"time"
	"weak"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// uploadedReadBackText is what the upload below stores: a document of several blocks, so the
// read-back its parse makes is a tree with children to find at the other end.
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

// An upload parses the markdown it stores back, to refuse a document that reads back otherwise,
// and hands that parse to the rest of its request (Ledger.ReadBackOf). The parse is a whole tree
// of the document, and what outlives the request is the context the request ran on: a pooled pgx
// connection keeps the context of the query it last served (pgconn's PgConn holds its last
// ResultReader and MultiResultReader, each with that query's context, until the connection serves
// another query), and that context carries the ledger. So the request's end must leave the ledger
// holding no tree (Ledger.Discard): kept, a parsed document stays resident beside its room for as
// long as its connection sits idle in the pool, which is what took the retention of an upload
// from about 1 KB to between 6 and 12 KB a write (TestUploadsToARoomInUseKeepMemoryWithinTheBound).
func TestAnUploadsReadBackTreeGoesWhenItsRequestEnds(t *testing.T) {
	// Not parallel: it forces collections of the whole process (runtime.GC) and holds the upload's
	// read-back tree to going in them.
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
	if _, err := service.ReplaceText(joined, artifactID, uploadedReadBackText, model.Actor{ActorRecord: dispatchwire.ActorRecord{Kind: "user", ID: "alice"}}, liveDocumentToken(t, service, artifactID)); err != nil {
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
	// The request ends here, as every caller of Join ends one.
	ledger.Discard()

	// What production keeps is kept here: the context the request ran on, which the pooled
	// connection holds, and through it the ledger. Nothing else holds the read-back - the tree
	// the write itself recorded is the one it parsed from the request's markdown, not this
	// reading of what it stored - so the collector must take it.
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

// A live write keeps the document as its transaction's read of it found it (liveWrite.readTree):
// the transaction's versions compare that tree with the block index for the room's removals
// (roomReadTree), and for an upload it is the whole document the upload replaces. The request's
// context outlives the request in a pooled pgx connection, as above, and carries the ledger that
// holds the write, so the write's end must let go of that tree whether its transaction committed
// (publishLiveWrite) or not (Ledger.Discard), both through finishLiveWrite: kept, a whole copy of
// the document as it stood before the request stays resident beside its room for as long as the
// connection sits idle in the pool.
func TestTheDocumentAnUploadReplacedGoesWhenItsRequestEnds(t *testing.T) {
	// Not parallel: it forces collections of the whole process (runtime.GC) and holds the tree the
	// upload read of the document it replaced to going in them.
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
			// The commit and the explicit rollback below report their errors; this one only ends a
			// transaction a failure left open.
			defer func() { _ = tx.Rollback(ctx) }()
			joined, ledger := service.Join(ctx, tx)
			if _, err := service.ReplaceText(joined, artifactID, uploadedReadBackText, model.Actor{ActorRecord: dispatchwire.ActorRecord{Kind: "user", ID: "alice"}}, liveDocumentToken(t, service, artifactID)); err != nil {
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
			// The request ends here, as every caller of Join ends one: it discards the ledger, and
			// then rolls back a transaction that did not commit.
			ledger.Discard()
			if !ending.commit {
				if err := tx.Rollback(ctx); err != nil {
					t.Fatalf("roll the upload back: %v", err)
				}
			}

			// What production keeps is kept here: the context the request ran on, and through it
			// the ledger and the write it holds. Nothing else holds the tree the upload read - the
			// tree the write left is the one it parsed from the request's markdown - so the
			// collector must take it.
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
