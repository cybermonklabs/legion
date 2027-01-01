//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

func windowsTitled(t *testing.T, database *store.Store, document, title string) int {
	t.Helper()
	titled := 0
	for _, text := range windowTextsOf(t, database, refs.DocumentWindowKind, document) {
		if strings.HasPrefix(text, title) {
			titled++
		}
	}
	return titled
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
		t.Run(pass.name, func(t *testing.T) {
			t.Parallel()
			database, service := blockIndexService(t)
			document := documentOfManyWindows(t, database, service)
			before := 0
			requireStep := func() {
				t.Helper()
				committed := windowsTitled(t, database, document, titleToWindow)
				if committed-before > windowsOfOneTransaction {
					t.Errorf("one transaction wrote %d windows, want at most %d", committed-before, windowsOfOneTransaction)
				}
				before = committed
			}
			service.beforeIndexCheck = func(string) {
				requireStep()
				if !owesWindows(t, database, document) {
					t.Errorf("the document owes no windows with %d of %d committed", before, manyHeadings)
				}
			}

			if wrote, err := pass.run(t, service, document); err != nil || !wrote {
				t.Fatalf("the pass answered %t, %v, want the windows written", wrote, err)
			}
			requireStep()
			if before != manyHeadings {
				t.Errorf("the pass left %d windows with the document's title, want %d", before, manyHeadings)
			}
			if owesWindows(t, database, document) {
				t.Error("the pass left the document owed its windows")
			}
		})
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
			title: renamedAgain, windows: manyHeadings, last: fmt.Sprintf("Heading %d", manyHeadings-1),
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
			name: "the removal of the document",
			make: func(t *testing.T, database *store.Store, _ *Service, document string) error {
				return underDocumentOwner(t.Context(), database, document,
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
