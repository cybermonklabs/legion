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

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const storedTextReadRenders = 0

const storedTextReadRendersUnserved = 0

func seedSettledDocument(t *testing.T, service *Service, artifactID, markdown string) {
	t.Helper()
	seedServiceText(t, service, artifactID, markdown)
	settleCurrentGeneration(t, service, artifactID)
	requireLatestVersionMarkdown(t, service, artifactID, markdown)
	if tree := liveTree(t, service, artifactID); tree == nil {
		t.Fatal("the room holds no document to read")
	}
	if service.srv.GetDoc(artifactID) == nil {
		t.Fatal("no room holds the document, so the read would be a cold one")
	}
}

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
	if markdown != stored {
		t.Fatalf("the read answered %q, want the version's stored markdown %q, byte for byte", markdown, stored)
	}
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

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it records every document render the process makes in the package variable documentRenders (countRenders), which refuses a second recorder and would count the renders of the tests beside it.
func TestStoredTextReadReadsARoomHoldingAnUnstoredUpdate(t *testing.T) {
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedSettledDocument(t, service, artifactID, "The quick brown fox.\n")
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it records every document render the process makes in the package variable documentRenders (countRenders), which refuses a second recorder and would count the renders of the tests beside it. Its subtests run one after the other, each with a service of its own and a recorder that its cleanup takes away when the subtest ends.
func TestStoredTextReadReadsTheRoomForAVersionOfAnotherRendererVersion(t *testing.T) {
	editors := doctexttest.Renumbered(doctext.EditorWriter)
	for _, version := range []struct {
		name     string
		codec    doctext.Codec
		renderer int
	}{
		{"an older renderer version stored the version", doctext.Go(), pmdoc.RendererVersion - 1},
		{"a newer renderer version stored the version", doctext.Go(), pmdoc.RendererVersion + 1},
		{"the editor stored the version, and the Go code reads it", doctext.Go(), doctext.EditorWriter},
		{"the Go code stored the version, and the editor reads it", editors, pmdoc.RendererVersion},
	} {
		t.Run(version.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.codec = version.codec
			service.settle = time.Hour
			seedSettledDocument(t, service, artifactID, looseList)
			if markdown, _, err := service.TextWithToken(context.Background(), artifactID); err != nil || markdown != looseList {
				t.Fatalf("with this build's renderer version the read answered %q (%v), want %q", markdown, err, looseList)
			}
			for _, stored := range []struct {
				renderer int
				served   bool
			}{{version.codec.Writer(), true}, {version.renderer, false}} {
				respellLatestVersion(t, service.store, artifactID, looseList, stored.renderer)
				if _, _, served, err := service.storedText(context.Background(), artifactID); err != nil || served != stored.served {
					t.Fatalf("the text that renderer version %d stored is served %t (%v), want %t", stored.renderer, served, err, stored.served)
				}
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

// A version of a newer schema, and a room that holds an element this build cannot read, have no
// rendering of this build to be compared with.
func TestStoredTextReadKeepsAVersionThisBuildCannotRender(t *testing.T) {
	t.Parallel()
	const written, newer = "The quick brown fox.\n", "The quick brown fox jumps.\n"
	for _, row := range []struct {
		name     string
		declares int
		unread   bool
		served   bool
	}{
		{name: "a version of this build's schema that the room disproves", declares: pmdoc.SchemaVersion()},
		{name: "a version that declares a newer schema", declares: pmdoc.SchemaVersion() + 1, served: true},
		{name: "a room that holds a newer build's element", declares: pmdoc.SchemaVersion(), unread: true, served: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedSettledDocument(t, service, artifactID, written)
			if row.unread {
				if err := service.InjectUnknownElementForTest(t.Context(), artifactID); err != nil {
					t.Fatalf("write a newer build's element: %v", err)
				}
				waitForLandedAppends(t, service, artifactID)
			}
			respellLatestVersion(t, service.store, artifactID, newer, pmdoc.RendererVersion)
			if _, err := service.store.Pool.Exec(t.Context(), `
				with latest as (
					select id, artifact_id from artifact_versions where artifact_id = $1 order by number desc limit 1
				), head as (
					update artifact_versions stored set head_version = head.version, doc_update_row = head.xmin::text
					from latest, (select version, xmin from doc_updates where artifact_id = $1 order by version desc limit 1) head
					where stored.id = latest.id
				)
				insert into artifact_version_forms (version_id, schema_version) select id, $2 from latest
				on conflict (version_id) do update set schema_version = excluded.schema_version`,
				artifactID, row.declares); err != nil {
				t.Fatalf("store the version's declaration: %v", err)
			}
			stored, _, served, err := service.storedText(t.Context(), artifactID)
			if err != nil || served != row.served || served && stored.Text != newer {
				t.Fatalf("the stored text is served %t as %q (%v), want %t", served, stored.Text, err, row.served)
			}
		})
	}
}

const rendererOfTheSizeStoredForm = 10

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it records every document render the process makes in the package variable documentRenders (countRenders), which refuses a second recorder and would count the renders of the tests beside it.
func TestStoredTextReadReadsTheRoomForAVersionWhoseRendererWroteADirectiveLikeLineAsItIs(t *testing.T) {
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	const written = "\u00a0\\:0{x}\n"
	seedSettledDocument(t, service, artifactID, written)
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

func TestStoredTextReadReadsARoomWhoseCommitNoDrainHasClassified(t *testing.T) {
	t.Parallel()
	for _, moment := range []struct {
		name   string
		hold   func(service *Service, held func())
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
