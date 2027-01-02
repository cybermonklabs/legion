//go:build testhooks

package docs

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const openedDocument = "First [a] words.\n\n- one\n\n  more of one\n- two\n\n> quoted [b]\n\n:::callout{#call kind=\"note\"}\nInside [c].\n\n- deep\n:::\n\nLast [d] words.\n"

type savedDocument struct {
	database   *store.Store
	artifactID string
	markdown   string
	blocks     []model.ArtifactBlock
	versions   int
}

func saveDocument(t *testing.T, writer doctext.Codec, markdown string, edit blockEdit) savedDocument {
	t.Helper()
	saved := savedDocument{database: storetest.Open(t)}
	service := newTestServiceOn(t, saved.database)
	service.settle, service.codec = time.Hour, writer
	holdRoomsResident(t, service)
	saved.artifactID = createDocument(t, saved.database, "# First")
	seedServiceText(t, service, saved.artifactID, markdown)
	peer := newRoomPeer(t, service, saved.artifactID, 1, reuseAlice, nil)
	if edit != nil {
		peer.send(func(txn *crdt.Transaction) {
			if err := edit(txn, peer.fragment); err != nil {
				t.Errorf("change the document before it is saved: %v", err)
			}
		})
	}
	waitForLandedAppends(t, service, saved.artifactID)
	settleCurrentGeneration(t, service, saved.artifactID)
	var err error
	if saved.markdown, saved.blocks, err = service.TextWithBlocks(t.Context(), saved.artifactID); err != nil {
		t.Fatalf("read the document that was saved: %v", err)
	}
	if latest := saved.latest(t); latest != saved.markdown {
		t.Fatalf("the version holds %q, and the document reads %q", latest, saved.markdown)
	}
	saved.versions = storedVersions(t, saved.database, saved.artifactID)
	return saved
}

func (d savedDocument) latest(t *testing.T) (markdown string) {
	t.Helper()
	if err := d.database.Pool.QueryRow(t.Context(), `
		select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, d.artifactID).Scan(&markdown); err != nil {
		t.Fatalf("read the latest version: %v", err)
	}
	return markdown
}

func (d savedDocument) respell(t *testing.T, markdown string, renderer int) {
	t.Helper()
	if _, err := d.database.Pool.Exec(t.Context(), `
		update artifact_versions set markdown = $2, renderer_version = $3
		where artifact_id = $1 and number = (select max(number) from artifact_versions where artifact_id = $1)
	`, d.artifactID, markdown, renderer); err != nil {
		t.Fatalf("store another text as the latest version: %v", err)
	}
}

func (d savedDocument) open(t *testing.T, reader doctext.Codec) (*Service, *roomPeer) {
	t.Helper()
	service := newTestServiceOn(t, d.database)
	service.settle, service.codec = time.Hour, reader
	holdRoomsResident(t, service)
	return service, newRoomPeer(t, service, d.artifactID, 2, reuseAlice, nil)
}

func (d savedDocument) assertNoNewVersion(t *testing.T, service *Service) {
	t.Helper()
	settleCurrentGeneration(t, service, d.artifactID)
	if versions := storedVersions(t, d.database, d.artifactID); versions != d.versions {
		t.Errorf("the document has %d versions, want the %d from before it was opened", versions, d.versions)
	}
}

func assertNothingWritten(t *testing.T, service *Service) {
	t.Helper()
	if whole, spliced := service.renderPaths.textWhole.Load(), service.renderPaths.textSpliced.Load(); whole != 0 || spliced != 0 {
		t.Errorf("%d texts were written whole and %d in part, want none", whole, spliced)
	}
}

func bothCopies() map[string]doctext.Codec {
	return map[string]doctext.Codec{"the Go copy": doctext.Go(), "the editor's spelling": doctexttest.Respelled()}
}

func TestOpeningAnUneditedDocumentWritesNoBlocks(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		edit blockEdit
		from string
		to   string
	}{
		{name: "each block reads as it is"},
		{name: "an empty paragraph", edit: insertParagraph(1, "empty", "")},
		{name: "an empty paragraph at each end", edit: func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
			insertParagraphIn(txn, fragment, 0, "first", "")
			insertParagraphIn(txn, fragment, len(fragment.Children()), "last", "")
			return nil
		}},
		{name: "a block that reads otherwise", from: "more of one", to: "less of one"},
	} {
		for writer, wrote := range bothCopies() {
			for reader, codec := range bothCopies() {
				if codec == doctext.Go() && wrote == doctext.Go() {
					continue
				}
				t.Run(row.name+", written by "+writer+", opened by "+reader, func(t *testing.T) {
					t.Parallel()
					saved := saveDocument(t, wrote, openedDocument, row.edit)
					if row.from != "" {
						saved.markdown = strings.Replace(saved.markdown, row.from, row.to, 1)
						saved.respell(t, saved.markdown, wrote.Writer())
					}
					service, peer := saved.open(t, codec)
					markdown, blocks, err := service.TextWithBlocks(t.Context(), saved.artifactID)
					if err != nil || markdown != saved.markdown {
						t.Fatalf("the opened document reads\n%s\n(%v), want the saved text\n%s", markdown, err, saved.markdown)
					}
					if row.from == "" && !reflect.DeepEqual(blocks, saved.blocks) {
						t.Errorf("the blocks are\n%+v\nwant those from before\n%+v", blocks, saved.blocks)
					}
					assertNothingWritten(t, service)
					saved.assertNoNewVersion(t, service)
					assertNothingWritten(t, service)

					text := peer.text("Last ")
					peer.send(func(txn *crdt.Transaction) { text.Insert(txn, 0, "Typed. ", nil) })
					last := map[bool]string{true: "Typed. Last [d] words.\n", false: "Typed. Last \\[d] words.\n"}[codec == doctext.Go()]
					at := strings.Index(saved.markdown, "Last ")
					rest := saved.markdown[at+strings.Index(saved.markdown[at:], "\n")+1:]
					want := saved.markdown[:at] + last + rest
					if markdown, _, err := service.TextWithBlocks(t.Context(), saved.artifactID); err != nil || markdown != want {
						t.Errorf("after a change of the last words the document reads\n%s\n(%v), want\n%s", markdown, err, want)
					}
					if whole := service.renderPaths.textWhole.Load(); whole != 0 {
						t.Errorf("%d texts were written whole after the change, want none", whole)
					}
				})
			}
		}
	}
}

func TestALoadOfAnOlderWritersTextServesWhatItServesToday(t *testing.T) {
	t.Parallel()
	const unescapedColonRenderer = 5
	for _, row := range []struct {
		name, written, stored string
		renderer              int
		kept                  bool
	}{
		{"a size with its unit", ":::plan_task{#a size=\"90\"}\nDraft the plan.\n:::\n", ":::plan_task{#a size=\"90m\"}\nDraft the plan.\n:::\n", rendererOfTheSizeStoredForm, true},
		{"a line like a directive", "\u00a0\\:0{x}\n", "\u00a0:0{x}\n", unescapedColonRenderer, false},
	} {
		for reader, codec := range bothCopies() {
			t.Run(row.name+", opened by "+reader, func(t *testing.T) {
				t.Parallel()
				saved := saveDocument(t, doctext.Go(), row.written, nil)
				saved.respell(t, row.stored, row.renderer)
				service, _ := saved.open(t, codec)
				want := row.written
				if row.kept && codec != doctext.Go() {
					want = row.stored
				}
				if markdown, _, err := service.TextWithBlocks(t.Context(), saved.artifactID); err != nil || markdown != want {
					t.Errorf("the opened document reads %q (%v), want %q", markdown, err, want)
				}
				saved.assertNoNewVersion(t, service)
				if latest := saved.latest(t); latest != row.stored {
					t.Errorf("the latest version holds %q, want the stored %q", latest, row.stored)
				}
			})
		}
	}
}

func TestADocumentWithChangesAfterItsVersionWritesOnlyThose(t *testing.T) {
	t.Parallel()
	saved := saveDocument(t, doctext.Go(), openedDocument, nil)
	writer, peer := saved.open(t, doctext.Go())
	text := peer.text("quoted ")
	peer.send(func(txn *crdt.Transaction) { text.Insert(txn, 0, "typed ", nil) })
	waitForLandedAppends(t, writer, saved.artifactID)

	service, _ := saved.open(t, doctexttest.Respelled())
	markdown, _, err := service.TextWithBlocks(t.Context(), saved.artifactID)
	if want := strings.Replace(saved.markdown, "quoted ", "typed quoted ", 1); err != nil || markdown != want {
		t.Errorf("the document reads\n%s\n(%v), want\n%s", markdown, err, want)
	}
	if whole, read := service.renderPaths.textWhole.Load(), service.renderPaths.textRead.Load(); whole != 0 || read != 1 {
		t.Errorf("%d texts were written whole and %d read, want none and one", whole, read)
	}
}
