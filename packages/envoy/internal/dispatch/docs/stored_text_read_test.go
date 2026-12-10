package docs

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// storedTextReadRenders is how often a text read of a document a room holds renders it: not at
// all. The version written from that very state stored its markdown and its document token beside
// what they were rendered from, and the read answers them without reading the document
// (TextWithToken, storedText). The base this measurement records was one: the read took the
// room's tree (heldTree) and rendered it, though the version held that rendering already.
const storedTextReadRenders = 0

// storedTextReadRendersUnserved is how often a read that the stored version cannot serve
// renders the document: not at all in these tests.
// residentRead renders the tree only when the replica has no whole rendering for that version.
// In each of these tests, the room's last fragment commit left a whole rendering.
const storedTextReadRendersUnserved = 0

// seedSettledDocument seeds markdown as the document's text and settles it, so the document's
// latest version was written from the state its room still holds, and the room holds it.
func seedSettledDocument(t *testing.T, service *Service, artifactID, markdown string) {
	t.Helper()
	seedServiceText(t, service, artifactID, markdown)
	// The settlement writes the version from the room's document, and nothing edits the room
	// afterwards, so the room holds the state the version was written from.
	settleCurrentGeneration(t, service, artifactID)
	requireLatestVersionMarkdown(t, service, artifactID, markdown)
	if tree := liveTree(t, service, artifactID); tree == nil {
		t.Fatal("the room holds no document to read")
	}
	if service.srv.GetDoc(artifactID) == nil {
		t.Fatal("no room holds the document, so the read would be a cold one")
	}
}

// A text read of a document whose room still holds the state its latest version was written from
// renders the document storedTextReadRenders times, and answers the version's stored markdown.
func TestStoredTextReadCountsTheRendersOfAReadOfAVersionedDocument(t *testing.T) {
	// Not parallel: it records every document render the process makes in the package variable
	// documentRenders (countRenders), which refuses a second recorder and would count the renders of
	// the tests beside it.
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	const written = "The quick brown fox.\n"
	seedSettledDocument(t, service, artifactID, written)
	stored := latestVersionMarkdown(t, service, artifactID)

	renders := countRenders(t)
	markdown, token, err := service.TextWithToken(context.Background(), artifactID)
	counted := len(renders())
	if err != nil {
		t.Fatalf("read the document's text: %v", err)
	}
	t.Logf("a text read of a document its room holds costs %d renders of it", counted)
	if markdown != written {
		t.Fatalf("the read answered %q, want the version's markdown %q", markdown, written)
	}
	// The read answers the very bytes the version stored, not a rendering that agrees with them.
	if markdown != stored {
		t.Fatalf("the read answered %q, want the version's stored markdown %q, byte for byte", markdown, stored)
	}
	// The token is the live document's own, so a guarded edit holding it means what it meant
	// when the read rendered the document itself.
	live, err := nodeToken(liveTree(t, service, artifactID))
	if err != nil {
		t.Fatalf("take the live document's token: %v", err)
	}
	if token == "" || token != live {
		t.Fatalf("the read answered token %q, want the live document's %q", token, live)
	}
	if counted != storedTextReadRenders {
		t.Fatalf("the read rendered the document %d times, want %d", counted, storedTextReadRenders)
	}
}

// The text routes serve the stored version when it matches the room and has no ask opener
// (holdsAskOpener). A plan document's `:::plan_task{` opener contains `ask{` but is not an ask
// opener. For a document with an ask block, the routes use the room's current rendering and
// read its asks from the room's tree (textAsks). In both cases, both forms return the version's
// markdown and the live document's token without rendering.
func TestStoredTextReadServesAPlanDocumentToTheTextRoutesWithNoRender(t *testing.T) {
	// Not parallel: it records every document render the process makes in the package variable
	// documentRenders (countRenders), which refuses a second recorder and would count the renders of
	// the tests beside it.
	for _, document := range []struct {
		name, markdown string
		renders        int
		asks           []string
	}{
		{name: "a plan document", markdown: ":::plan_task{#t1}\nRead the version.\n:::\n", renders: storedTextReadRenders},
		{
			name: "a document holding an ask block", markdown: ":::ask{#a1 urgency=\"med\" multiple=\"false\"}\nShip it?\n:::\n",
			renders: storedTextReadRendersUnserved, asks: []string{"a1"},
		},
	} {
		t.Run(document.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedSettledDocument(t, service, artifactID, document.markdown)
			live, err := nodeToken(liveTree(t, service, artifactID))
			if err != nil {
				t.Fatalf("take the live document's token: %v", err)
			}
			renders := countRenders(t)
			for _, form := range []struct {
				name string
				read func(context.Context, string, bool) (AskedText, error)
			}{
				{"the text a reader of asks reads", service.TextWithAsks},
				{"the kept form", service.KeptText},
			} {
				before := len(renders())
				text, err := form.read(context.Background(), artifactID, false)
				counted := len(renders()) - before
				if err != nil {
					t.Fatalf("%s: read the document's text: %v", form.name, err)
				}
				if text.Markdown != document.markdown || text.Token != live {
					t.Errorf("%s: the read answered %q with token %q, want the version's markdown %q and the live document's token %q",
						form.name, text.Markdown, text.Token, document.markdown, live)
				}
				var asks []string
				for _, entry := range text.Asks {
					asks = append(asks, entry.BlockID)
				}
				if !slices.Equal(asks, document.asks) {
					t.Errorf("%s: the read answered asks for the blocks %q, want %q", form.name, asks, document.asks)
				}
				if counted != document.renders {
					t.Errorf("%s: the read rendered the document %d times, want %d", form.name, counted, document.renders)
				}
			}
		})
	}
}

// A browser update that has not been stored leaves the room holding text no stored version has.
// The read returns the room's markdown and token without rendering because the room already has
// a whole rendering of the edited version.
func TestStoredTextReadReadsARoomHoldingAnUnstoredUpdate(t *testing.T) {
	// Not parallel: it records every document render the process makes in the package variable
	// documentRenders (countRenders), which refuses a second recorder and would count the renders of
	// the tests beside it.
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedSettledDocument(t, service, artifactID, "The quick brown fox.\n")
	// The peer's update is applied to the room and counted among the updates it has not stored
	// (queueUpdateClass), and its observer is held before persistence is handed it.
	release := holdPeerEdit(t, service, artifactID, &service.afterCreditUpdate, replaceRun("fox.", "dog."))
	defer release()

	renders := countRenders(t)
	markdown, token, err := service.TextWithToken(context.Background(), artifactID)
	counted := len(renders())
	if err != nil {
		t.Fatalf("read the document's text: %v", err)
	}
	if markdown != "The quick brown dog.\n" {
		t.Fatalf("the read answered %q, want the room's unstored text", markdown)
	}
	if token == "" {
		t.Fatal("the read answered no document token")
	}
	if counted != storedTextReadRendersUnserved {
		t.Fatalf("the read rendered the document %d times, want %d", counted, storedTextReadRendersUnserved)
	}
}

// An anchor write appends an update without storing a version, so the room's stamp advances
// past the stored version's stamp. The read returns the room's markdown and token without
// rendering: the write changes only the margin, which leaves the fragment's generation, and the
// room's whole rendering of it, as they were.
func TestStoredTextReadReadsTheRoomAfterAnAnchorWriteMovedTheStamp(t *testing.T) {
	// Not parallel: it records every document render the process makes in the package variable
	// documentRenders (countRenders), which refuses a second recorder and would count the renders of
	// the tests beside it.
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	const written = "The quick brown fox.\n"
	seedSettledDocument(t, service, artifactID, written)
	spec := MarkSpec{Kind: MarkComment, ID: "comment-1", By: model.Actor{Kind: "session", ID: "session-0123456789abcdef"}}
	if _, err := joinedMarkQuote(service, artifactID, spec, "brown", nil); err != nil {
		t.Fatalf("anchor a comment: %v", err)
	}

	renders := countRenders(t)
	markdown, token, err := service.TextWithToken(context.Background(), artifactID)
	counted := len(renders())
	if err != nil {
		t.Fatalf("read the document's text: %v", err)
	}
	// A mark renders nothing, so the text is the version's all the same; the stamp is not.
	if markdown != written {
		t.Fatalf("the read answered %q, want %q", markdown, written)
	}
	if token == "" {
		t.Fatal("the read answered no document token")
	}
	if counted != storedTextReadRendersUnserved {
		t.Fatalf("the read rendered the document %d times, want %d", counted, storedTextReadRendersUnserved)
	}
}

// A version another renderer version stored holds that renderer's spelling of the document, which
// need not be this build's: here the loose list with its first two items standing together
// (respelledLooseList), where this build renders the room's tree with every item apart
// (looseList). Stamped with this build's renderer version, that version is served as it is stored,
// since the document still stands where it was written. Stamped with an older renderer version, as
// every version stored before this renderer shipped is, or with a newer one, as a version can be
// while a release rolls or after a rollback, its markdown and token are not served (storedText):
// the read returns this build's rendering of the room and the room's token without rendering,
// because the room already has a whole rendering of the current version.
func TestStoredTextReadReadsTheRoomForAVersionOfAnotherRendererVersion(t *testing.T) {
	// Not parallel: it records every document render the process makes in the package variable
	// documentRenders (countRenders), which refuses a second recorder and would count the renders of
	// the tests beside it. Its subtests run one after the other, each with a service of its own and
	// a recorder that its cleanup takes away when the subtest ends.
	for _, version := range []struct {
		name     string
		renderer int
	}{
		{"an older renderer version stored the version", pmdoc.RendererVersion - 1},
		{"a newer renderer version stored the version", pmdoc.RendererVersion + 1},
	} {
		t.Run(version.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedSettledDocument(t, service, artifactID, looseList)
			respellLatestVersion(t, service.store, artifactID, respelledLooseList, pmdoc.RendererVersion)
			if markdown, _, err := service.TextWithToken(context.Background(), artifactID); err != nil || markdown != respelledLooseList {
				t.Fatalf("with this build's renderer version the read answered %q (%v), want the stored %q",
					markdown, err, respelledLooseList)
			}
			respellLatestVersion(t, service.store, artifactID, respelledLooseList, version.renderer)

			renders := countRenders(t)
			markdown, token, err := service.TextWithToken(context.Background(), artifactID)
			counted := len(renders())
			if err != nil {
				t.Fatalf("read the document's text: %v", err)
			}
			if markdown != looseList {
				t.Fatalf("the read answered %q, want this build's rendering %q rather than the stored %q",
					markdown, looseList, respelledLooseList)
			}
			if token == "" {
				t.Fatal("the read answered no document token")
			}
			if counted != storedTextReadRendersUnserved {
				t.Fatalf("the read rendered the document %d times, want %d", counted, storedTextReadRendersUnserved)
			}
		})
	}
}

func TestStoredTextReadReadsTheRoomForAVersionWhoseRendererWroteADirectiveLikeLineAsItIs(t *testing.T) {
	// Not parallel: it records every document render the process makes in the package variable
	// documentRenders (countRenders), which refuses a second recorder and would count the renders of
	// the tests beside it.
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	const written = "\u00a0\\:0{x}\n"
	seedSettledDocument(t, service, artifactID, written)
	// unescapedColonRenderer is the last renderer version that wrote such a colon as it is, and
	// stale is what it wrote of this document.
	const unescapedColonRenderer, stale = 5, "\u00a0:0{x}\n"
	if _, err := pmdoc.Parse(stale); err == nil {
		t.Fatalf("Parse(%q) read the stale rendering, want it refused as a directive", stale)
	}
	if _, err := service.store.Pool.Exec(context.Background(), `
		update artifact_versions set markdown = $2, renderer_version = $3
		where artifact_id = $1 and number = (select max(number) from artifact_versions where artifact_id = $1)
	`, artifactID, stale, unescapedColonRenderer); err != nil {
		t.Fatalf("store renderer version %d's rendering as the latest version: %v", unescapedColonRenderer, err)
	}

	renders := countRenders(t)
	markdown, token, err := service.TextWithToken(context.Background(), artifactID)
	counted := len(renders())
	if err != nil {
		t.Fatalf("read the document's text: %v", err)
	}
	if markdown != written {
		t.Fatalf("the read answered %q, want this build's rendering %q", markdown, written)
	}
	if _, err := pmdoc.Parse(markdown); err != nil {
		t.Fatalf("Parse(%q) = %v, want the read's answer read back", markdown, err)
	}
	if token == "" {
		t.Fatal("the read answered no document token")
	}
	if counted != storedTextReadRendersUnserved {
		t.Fatalf("the read rendered the document %d times, want %d", counted, storedTextReadRendersUnserved)
	}
}
