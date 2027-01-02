//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

const (
	windowsOfOneTransaction = 2000
	manyHeadings            = windowsOfOneTransaction + 100
	titleToWindow           = "Renamed once.md"
)

// documentOfManyWindows answers an indexed document each of whose windows is to be written again, since the
// document has another name than its stored windows hold.
func documentOfManyWindows(t *testing.T, database *store.Store, service *Service) string {
	t.Helper()
	document := writeDocumentThroughTheRequestPath(t, service, database, "many-headings", headingLines(0, manyHeadings))
	settle(t, database, document)
	passUntilWindowed(t, database, service, document)
	if err := underDocumentOwner(t.Context(), database, document, `update artifacts set name = '`+titleToWindow+`' where id = $1`); err != nil {
		t.Fatalf("rename the document: %v", err)
	}
	oweWindows(t, database, document, "the renamed document")
	return document
}

func headingLines(from, to int) string {
	var body strings.Builder
	for heading := from; heading < to; heading++ {
		fmt.Fprintf(&body, "## Heading %d\n\n", heading)
	}
	return body.String()
}

func passUntilWindowed(t *testing.T, database *store.Store, service *Service, document string) {
	t.Helper()
	for range 10 {
		if blockIndexAt(t, database, document) != nil && !owesWindows(t, database, document) {
			return
		}
		reconcileBlockIndex(t, service, "")
	}
	t.Fatal("ten passes left the document owed its blocks or its windows")
}

func underDocumentOwner(ctx context.Context, database *store.Store, document string, statements ...string) error {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, _, err := lockArtifactOwner(ctx, tx, document); err != nil {
		return err
	}
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement, document); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// documentOfManyDroppedWindows answers an indexed document of one heading whose window is to be written again, and that
// still holds the windows of many blocks it lost.
func documentOfManyDroppedWindows(t *testing.T, database *store.Store, service *Service) string {
	t.Helper()
	document := writeDocumentThroughTheRequestPath(t, service, database, "many-lost", headingLines(0, 1))
	settle(t, database, document)
	passUntilWindowed(t, database, service, document)
	if err := underDocumentOwner(t.Context(), database, document, `update artifacts set name = '`+titleToWindow+`' where id = $1`); err != nil {
		t.Fatalf("rename the document: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		select embedding_windows_enqueue('document_block', $1, (
			select jsonb_agg(jsonb_build_object('suffix', 'lost-' || n, 'text', 'Lost ' || n, 'covers', jsonb_build_array('lost-' || n)))
			from generate_series(1, $2::int) n))
	`, document, manyHeadings-1); err != nil {
		t.Fatalf("store the windows of the lost blocks: %v", err)
	}
	oweWindows(t, database, document, "the document that lost blocks")
	return document
}

func windowsTitled(t *testing.T, database *store.Store, document, title string) (titled, others int) {
	t.Helper()
	for _, text := range windowTextsOf(t, database, refs.DocumentWindowKind, document) {
		if strings.HasPrefix(text, title) {
			titled++
		} else {
			others++
		}
	}
	return titled, others
}

func TestManyWindowsAreCommittedInTransactionsOfABoundedSize(t *testing.T) {
	t.Parallel()
	for _, pass := range []struct {
		name string
		run  func(*testing.T, *Service, string) (bool, error)
	}{
		{"by the window step", func(t *testing.T, service *Service, document string) (bool, error) {
			return service.windowDocument(t.Context(), document)
		}},
		{"by the repair of the windows' block IDs", func(t *testing.T, service *Service, document string) (bool, error) {
			membershipExec(t, service.store, `insert into embedding_window_membership_owed (kind, id) values ('document', $1)`, document)
			return service.repairWindowOwner(t.Context(), "document", document)
		}},
	} {
		for _, work := range []struct {
			name     string
			document func(*testing.T, *store.Store, *Service) string
			windows  int
		}{
			{"windows to write", documentOfManyWindows, manyHeadings},
			{"windows to delete", documentOfManyDroppedWindows, 1},
		} {
			t.Run(pass.name+", "+work.name, func(t *testing.T) {
				t.Parallel()
				database, service := blockIndexService(t)
				document := work.document(t, database, service)
				written, before := windowsTitled(t, database, document, titleToWindow)
				if before != manyHeadings {
					t.Fatalf("the document holds %d windows to write or delete, want %d", before, manyHeadings)
				}
				requireStep := func() {
					t.Helper()
					titled, left := windowsTitled(t, database, document, titleToWindow)
					if before-left > windowsOfOneTransaction {
						t.Errorf("one transaction wrote or deleted %d windows, want at most %d", before-left, windowsOfOneTransaction)
					}
					if titled+left < written+before && titled < work.windows {
						t.Errorf("a transaction deleted windows with %d of %d written, want the deletes last", titled, work.windows)
					}
					written, before = titled, left
				}
				service.beforeIndexCheck = func(string) {
					requireStep()
					if !owesWindows(t, database, document) {
						t.Errorf("the document owes no windows with %d of %d left", before, manyHeadings)
					}
				}

				if wrote, err := pass.run(t, service, document); err != nil || !wrote {
					t.Fatalf("the pass answered %t, %v, want the windows written", wrote, err)
				}
				requireStep()
				if titled, _ := windowsTitled(t, database, document, titleToWindow); titled != work.windows || before != 0 {
					t.Errorf("the pass left %d windows with the document's title and %d others, want %d and none", titled, before, work.windows)
				}
				if owesWindows(t, database, document) {
					t.Error("the pass left the document owed its windows")
				}
			})
		}
	}
}

func TestAChangeThatComesBetweenTwoBatchesOfWindowsIsKept(t *testing.T) {
	t.Parallel()
	const renamedAgain = "Renamed twice.md"
	for _, change := range []struct {
		name    string
		make    func(*testing.T, *store.Store, *Service, string) error
		goesOn  bool
		title   string
		windows int
		last    string
	}{
		{
			name: "a new version",
			make: func(_ *testing.T, _ *store.Store, service *Service, document string) error {
				return uploadDocumentVersionErr(service, document, headingLines(1, manyHeadings)+"## Another heading\n")
			},
			title: titleToWindow, windows: manyHeadings, last: "Another heading",
		},
		{
			name: "another name",
			make: func(t *testing.T, database *store.Store, _ *Service, document string) error {
				return underDocumentOwner(t.Context(), database, document, `update artifacts set name = '`+renamedAgain+`' where id = $1`)
			},
			goesOn: true,
			title:  renamedAgain, windows: manyHeadings, last: fmt.Sprintf("Heading %d", manyHeadings-1),
		},
		{
			name: "the same step on another server",
			make: func(t *testing.T, database *store.Store, _ *Service, document string) error {
				_, err := blockIndexProcess(t, database, "").windowDocument(t.Context(), document)
				return err
			},
			goesOn: true,
			title:  titleToWindow, windows: manyHeadings, last: fmt.Sprintf("Heading %d", manyHeadings-1),
		},
		{
			name: "a batch of a pass with another plan, which has not ended",
			make: func(t *testing.T, database *store.Store, _ *Service, document string) error {
				tx, err := database.Pool.Begin(t.Context())
				if err != nil {
					return err
				}
				defer tx.Rollback(t.Context())
				if _, _, err := lockArtifactOwner(t.Context(), tx, document); err != nil {
					return err
				}
				last, err := refs.NewDocumentWindows(document, "", nil).Write(t.Context(), tx)
				if err != nil {
					return err
				}
				if last {
					return errors.New("the other pass ended with its first batch: this test proves nothing")
				}
				return tx.Commit(t.Context())
			},
			title: titleToWindow, windows: manyHeadings, last: fmt.Sprintf("Heading %d", manyHeadings-1),
		},
		{
			name: "the removal of the document",
			make: func(t *testing.T, database *store.Store, _ *Service, document string) error {
				return underDocumentOwner(t.Context(), database, document,
					versions.DeleteVersionsOf,
					`delete from doc_updates where artifact_id = $1`,
					`delete from doc_snapshots where artifact_id = $1`,
					`delete from doc_checkpoints where artifact_id = $1`,
					`delete from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1::text`,
					`delete from embedding_queue where kind = 'document_block' and split_part(id, '#', 1) = $1::text`,
					`delete from artifacts where id = $1`)
			},
		},
	} {
		t.Run(change.name, func(t *testing.T) {
			t.Parallel()
			database, service := blockIndexService(t)
			document := documentOfManyWindows(t, database, service)
			changed := make(chan error, 1)
			startChange := sync.OnceFunc(func() {
				go func() { changed <- change.make(t, database, service, document) }()
				testwait.Until(t, "the change to wait for the document's owner", func() (int, bool) {
					var waiting int
					if err := database.Pool.QueryRow(t.Context(), lockwaittest.CountWaiting).Scan(&waiting); err != nil {
						t.Fatalf("count the waiting backends: %v", err)
					}
					waiting += database.Pool.WritersInMemoryForTest()
					return waiting, waiting > 0
				})
			})
			service.beforeIndexCheck = func(string) { startChange() }

			wrote, err := service.windowDocument(t.Context(), document)
			if err != nil {
				t.Fatalf("the pass that the change came into: %v", err)
			}
			if wrote && !change.goesOn {
				t.Error("the pass answered that it wrote the windows of a document that had changed")
			}
			if err := testwait.Receive(t, "the change", changed); err != nil {
				t.Fatalf("the change: %v", err)
			}
			if change.windows == 0 {
				if left := windowTextsOf(t, database, refs.DocumentWindowKind, document); len(left) != 0 {
					t.Errorf("the removed document has %d windows, want none", len(left))
				}
				return
			}
			settle(t, database, document)
			passUntilWindowed(t, database, service, document)

			texts := windowTextsOf(t, database, refs.DocumentWindowKind, document)
			titled, last := 0, 0
			for _, text := range texts {
				if strings.HasPrefix(text, change.title) {
					titled++
				}
				if strings.HasSuffix(text, change.last) {
					last++
				}
			}
			if len(texts) != change.windows || titled != change.windows || last != 1 {
				t.Errorf("the document has %d windows, %d under the title %q and %d of its last heading; want %d, each under it, and one",
					len(texts), titled, change.title, last, change.windows)
			}
		})
	}
}

func TestTheWindowsOfABusyIssueWaitInMemory(t *testing.T) {
	t.Parallel()
	database, service := activeMembershipService(t)
	comment, _, _ := seedItemsWithBlocks(t, database)
	document := writeDocumentThroughTheRequestPath(t, service, database, "busy", headingLines(0, 1))
	settle(t, database, document)
	passUntilWindowed(t, database, service, document)
	oweWindows(t, database, document, "the document of the busy issue")
	release := storetest.HoldInTurn(t, database, store.IssueOwner("CORE-1"))

	for _, owner := range []struct{ kind, id string }{{"document", document}, {"comment", comment}} {
		if settled, err := service.repairWindowOwner(t.Context(), owner.kind, owner.id); settled || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the repair of a %s of a busy issue answered %t, %v, want %v once its time passed", owner.kind, settled, err, context.DeadlineExceeded)
		}
	}
	type answer struct {
		wrote bool
		err   error
	}
	answered := make(chan answer, 1)
	go func() {
		wrote, err := service.windowDocument(context.Background(), document)
		answered <- answer{wrote, err}
	}()
	if got, early := storetest.AwaitWriterInMemory(t, database, "the window step", answered); early {
		t.Fatalf("the window step answered %+v while its issue was busy", got)
	}
	release()
	if got := testwait.Receive(t, "the window step to answer once its issue is free", answered); got.err != nil || !got.wrote || owesWindows(t, database, document) {
		t.Errorf("the window step answered %+v and the document owes its windows: %t, want them written", got, owesWindows(t, database, document))
	}
}
