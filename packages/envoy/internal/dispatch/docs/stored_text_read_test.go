//go:build testhooks

package docs

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// storedTextReadRenders is how often a text read of a document a room holds renders it: not at
// all. The version written from that very state stored its markdown and its document token beside
// what they were rendered from, and the read answers them without reading the document
// (TextWithToken, storedText). The base this measurement records was one: the read took the
// room's tree (heldTree) and rendered it, though the version held that rendering already.
const storedTextReadRenders = 0

// storedTextReadRendersUnserved is how often a read that the stored version cannot serve
// renders the document: not at all in these tests.
// residentRead renders the tree only when the room holds no rendering of that version, and each
// commit's note leaves the room the rendering of the state that commit left.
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
//
//nolint:paralleltest // it records every document render the process makes in the package variable documentRenders (countRenders), which refuses a second recorder and would count the renders of the tests beside it.
func TestStoredTextReadCountsTheRendersOfAReadOfAVersionedDocument(t *testing.T) {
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
// (pmdoc.HoldsWaitingOpener). A plan document's `:::plan_task{` opener contains `ask{` but is not
// an ask opener. For a document with an ask block, the routes use the room's current rendering and
// read its asks from the room's tree (textAsks). In both cases, both forms return the version's
// markdown and the live document's token without rendering.
//
//nolint:paralleltest // it records every document render the process makes in the package variable documentRenders (countRenders), which refuses a second recorder and would count the renders of the tests beside it.
func TestStoredTextReadServesAPlanDocumentToTheTextRoutesWithNoRender(t *testing.T) {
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
//
//nolint:paralleltest // it records every document render the process makes in the package variable documentRenders (countRenders), which refuses a second recorder and would count the renders of the tests beside it.
func TestStoredTextReadReadsARoomHoldingAnUnstoredUpdate(t *testing.T) {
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
//
//nolint:paralleltest // it records every document render the process makes in the package variable documentRenders (countRenders), which refuses a second recorder and would count the renders of the tests beside it.
func TestStoredTextReadReadsTheRoomAfterAnAnchorWriteMovedTheStamp(t *testing.T) {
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
//
//nolint:paralleltest // it records every document render the process makes in the package variable documentRenders (countRenders), which refuses a second recorder and would count the renders of the tests beside it. Its subtests run one after the other, each with a service of its own and a recorder that its cleanup takes away when the subtest ends.
func TestStoredTextReadReadsTheRoomForAVersionOfAnotherRendererVersion(t *testing.T) {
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

// rendererOfTheSizeStoredForm is the renderer version that the shipped builds of block schema 16
// to 18 stamp, such as legion-envoy-v37.0.0, each of which writes a plan task's size in its stored
// form, its minutes and one `m` (size="90m"). A build of 19 creates size and writes the plain
// integer (size="90").
const rendererOfTheSizeStoredForm = 10

// A plan a build of 16 to 18 last versioned holds its task's size as size="90m", stamped with that
// build's renderer version. This build writes the same task as size="90", which is a change to what
// the renderer writes, so its renderer version is another: the read does not serve the stored
// "90m" text, which a write of this build refuses, and answers this build's rendering of the room,
// whose size a write built on the read gives again as this build creates it.
//
//nolint:paralleltest // it records every document render the process makes in the package variable documentRenders (countRenders), which refuses a second recorder and would count the renders of the tests beside it.
func TestStoredTextReadRendersAStoredUnitFormSizeAsThePlainInteger(t *testing.T) {
	const written = ":::plan_task{#a size=\"90\"}\nDraft the plan.\n:::\n"
	const stored = ":::plan_task{#a size=\"90m\"}\nDraft the plan.\n:::\n"
	if pmdoc.RendererVersion == rendererOfTheSizeStoredForm {
		t.Errorf("RendererVersion is %d, the version builds that write size=\"90m\" stamp, while this build writes size=\"90\"", pmdoc.RendererVersion)
	}
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedSettledDocument(t, service, artifactID, written)
	respellLatestVersion(t, service.store, artifactID, stored, rendererOfTheSizeStoredForm)

	renders := countRenders(t)
	markdown, token, err := service.TextWithToken(context.Background(), artifactID)
	counted := len(renders())
	if err != nil {
		t.Fatalf("read the document's text: %v", err)
	}
	if markdown != written {
		t.Fatalf("the read answered %q, want this build's rendering %q rather than the stored %q", markdown, written, stored)
	}
	if token == "" {
		t.Fatal("the read answered no document token")
	}
	if counted != storedTextReadRendersUnserved {
		t.Fatalf("the read rendered the document %d times, want %d", counted, storedTextReadRendersUnserved)
	}
	if _, err := joinedReplaceText(service, artifactID, strings.Replace(markdown, "Draft the plan.", "Draft the whole plan.", 1), model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Errorf("the upload built on the read = %v, want it taken", err)
	}
}

//nolint:paralleltest // it records every document render the process makes in the package variable documentRenders (countRenders), which refuses a second recorder and would count the renders of the tests beside it.
func TestStoredTextReadReadsTheRoomForAVersionWhoseRendererWroteADirectiveLikeLineAsItIs(t *testing.T) {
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

// A browser's commit is in the room's document, and so in every read of the room (Text), before
// the room counts it among the updates it has not stored (queueUpdateClass): ygo runs the room's
// update observer once the commit has released the document's lock, and the observer's drain of
// the room's update log takes the commit out of the log before it hands it to the room's
// classifier (roomRendering.takeEntries, classifyDrained). A text read in either half of that
// moment - the commit still in the log, or taken out of it by a drain that has not classified it
// yet - answers the room's text and the room's token, not the version's: a caller that had read
// the edit in the room and was then answered the version's token had its guarded write refused
// as one over a changed document. The observer is held at each half in turn, so no row turns on
// how fast it ran.
func TestStoredTextReadReadsARoomWhoseCommitNoDrainHasClassified(t *testing.T) {
	t.Parallel()
	for _, moment := range []struct {
		name string
		// hold has the update observer of the service's one document call held at the moment
		// the row names.
		hold func(service *Service, held func())
		// logged is how many commits the room's update log holds at that moment.
		logged int
	}{
		{
			name: "the commit is still in the room's update log",
			hold: func(service *Service, held func()) {
				service.beforeObserveUpdate = func(string) { held() }
			},
			logged: 1,
		},
		{
			name: "a drain has taken the commit out of the log and not classified it",
			hold: func(service *Service, held func()) {
				// A drain holds the room's deliver from the log it empties until it has handed
				// every entry it took to the room's classifier, and runs the delivery hook under
				// it for each entry before it hands it over (takeEntries).
				delivered := func(string, *roomCursor, uint64, crdt.LoggedUpdate, *commitNote) { held() }
				service.commitHooks.afterClassDelivered.Store(&delivered)
			},
		},
	} {
		t.Run(moment.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedSettledDocument(t, service, artifactID, "The quick brown fox.\n")
			ctx := context.Background()
			_, versioned, err := service.TextWithToken(ctx, artifactID)
			if err != nil {
				t.Fatalf("read the settled document's token: %v", err)
			}
			room := service.srv.GetDoc(artifactID)
			rendering := service.renderingOf(room)
			if rendering == nil {
				t.Fatal("the room keeps no rendering state, so no observer of it can be held")
			}

			reached := make(chan struct{})
			proceed := make(chan struct{})
			release := sync.OnceFunc(func() { close(proceed) })
			testcleanup.Add(t, release)
			var holding atomic.Bool
			holding.Store(true)
			moment.hold(service, func() {
				if holding.CompareAndSwap(true, false) {
					close(reached)
					<-proceed
				}
			})
			_, update := peerEdit(t, room, replaceRun("fox.", "dog."))
			applied := commitAsPeer(room, update)
			testwait.Receive(t, "the browser edit's update observer to be held where "+moment.name, reached)

			// What makes this the moment under test: the room holds the edit, its log holds what
			// the row says, and neither count knows of the edit yet.
			if logged := rendering.log.Pending(); logged != moment.logged {
				t.Fatalf("the room's update log holds %d commits, want %d, so the observer is not held where the row says", logged, moment.logged)
			}
			if service.hasPendingUpdates(artifactID) || service.hasDurableAppend(artifactID) {
				t.Fatal("the room already counts the edit among the updates it has not stored, so nothing here is tested")
			}
			tree, err := service.liveTree(room)
			if err != nil {
				t.Fatalf("read the room: %v", err)
			}
			live, err := nodeToken(tree)
			if err != nil {
				t.Fatalf("take the room's token: %v", err)
			}
			if live == versioned {
				t.Fatalf("the room's token is still the version's, %s, so the edit is not in the room and nothing here is tested", versioned)
			}

			const edited = "The quick brown dog.\n"
			for _, form := range []struct {
				name string
				read func() (markdown, token string, err error)
			}{
				{"TextWithToken", func() (string, string, error) { return service.TextWithToken(ctx, artifactID) }},
				{"TextWithAsks", func() (string, string, error) {
					text, err := service.TextWithAsks(ctx, artifactID, false)
					return text.Markdown, text.Token, err
				}},
			} {
				markdown, token, err := form.read()
				if err != nil {
					t.Errorf("%s: read the document's text: %v", form.name, err)
					continue
				}
				if markdown != edited || token != live {
					t.Errorf("%s answered %q with token %s, want the room's text %q and the room's token %s; the version's token is %s",
						form.name, markdown, token, edited, live, versioned)
				}
			}

			release()
			if err := testwait.Receive(t, "the held edit to finish applying", applied); err != nil {
				t.Fatalf("apply the browser's edit to the room: %v", err)
			}
		})
	}
}

// A drain that classifies a browser's edit after a read found every commit classified raises the
// room's unstored counts before that read checks them. Reading the counts first would miss the
// edit in both checks and serve the version's text and token instead of the room's.
func TestStoredTextReadChecksUnstoredCountsAfterClassification(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		name string
		read func(context.Context, *Service, string) (markdown, token string, err error)
	}{
		{"TextWithToken", func(ctx context.Context, service *Service, artifactID string) (string, string, error) {
			return service.TextWithToken(ctx, artifactID)
		}},
		{"TextWithAsks", func(ctx context.Context, service *Service, artifactID string) (string, string, error) {
			text, err := service.TextWithAsks(ctx, artifactID, false)
			return text.Markdown, text.Token, err
		}},
	} {
		t.Run(form.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			classified := make(chan struct{})
			persist := make(chan struct{})
			releaseObserver := sync.OnceFunc(func() { close(persist) })
			testcleanup.Add(t, releaseObserver)
			var holding atomic.Bool
			// Install this non-atomic observer hook before the room loads; arm it only for
			// the browser edit, which must stay counted but not handed to persistence.
			service.afterCreditUpdate = func(room string) {
				if room == artifactID && holding.CompareAndSwap(true, false) {
					close(classified)
					<-persist
				}
			}
			seedSettledDocument(t, service, artifactID, "The quick brown fox.\n")
			ctx := context.Background()
			_, versioned, err := service.TextWithToken(ctx, artifactID)
			if err != nil {
				t.Fatalf("read the settled document's token: %v", err)
			}
			room := service.srv.GetDoc(artifactID)
			rendering := service.renderingOf(room)
			if rendering == nil {
				t.Fatal("the room keeps no rendering state, so no classification check can be held")
			}

			reached := make(chan struct{})
			proceed := make(chan struct{})
			releaseRead := sync.OnceFunc(func() { close(proceed) })
			testcleanup.Add(t, releaseRead)
			var reading atomic.Bool
			reading.Store(true)
			beforeCounts := func(room string) {
				if room == artifactID && reading.CompareAndSwap(true, false) {
					close(reached)
					<-proceed
				}
			}
			service.commitHooks.beforeStoredTextCounts.Store(&beforeCounts)
			testcleanup.Add(t, func() { service.commitHooks.beforeStoredTextCounts.Store(nil) })
			type answer struct {
				markdown, token string
				err             error
			}
			done := make(chan answer, 1)
			go func() {
				markdown, token, err := form.read(ctx, service, artifactID)
				done <- answer{markdown, token, err}
			}()
			testwait.Receive(t, "the text read to stop between classification and the unstored counts", reached)

			_, update := peerEdit(t, room, replaceRun("fox.", "dog."))
			holding.Store(true)
			applied := commitAsPeer(room, update)
			testwait.Receive(t, "the browser edit to be classified before persistence receives it", classified)
			if !service.hasPendingUpdates(artifactID) && !service.hasDurableAppend(artifactID) {
				t.Fatal("the room does not count the edit among the updates it has not stored, so nothing here is tested")
			}
			if !rendering.allClassified() {
				t.Fatal("the drain has not classified every commit, so nothing here is tested")
			}
			tree, err := service.liveTree(room)
			if err != nil {
				t.Fatalf("read the room: %v", err)
			}
			live, err := nodeToken(tree)
			if err != nil {
				t.Fatalf("take the room's token: %v", err)
			}
			if live == versioned {
				t.Fatalf("the room's token is still the version's, %s, so the edit is not in the room and nothing here is tested", versioned)
			}

			releaseRead()
			read := testwait.Receive(t, "the held text read to finish", done)
			const edited = "The quick brown dog.\n"
			if read.err != nil {
				t.Errorf("%s: read the document's text: %v", form.name, read.err)
			} else if read.markdown != edited || read.token != live {
				t.Errorf("%s answered %q with token %s, want the room's text %q and the room's token %s; the version's token is %s",
					form.name, read.markdown, read.token, edited, live, versioned)
			}
			releaseObserver()
			if err := testwait.Receive(t, "the held edit to finish applying", applied); err != nil {
				t.Fatalf("apply the browser's edit to the room: %v", err)
			}
		})
	}
}
