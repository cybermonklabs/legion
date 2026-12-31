//go:build testhooks

package docs

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

//nolint:paralleltest // It swaps the process-wide block schema and claims the swap with t.Setenv.
func TestABrowserCommitAfterASchemaInstallUsesTheDocumentContextForContent(t *testing.T) {
	const callouts = ":::callout{#c1}\nInside the first callout.\n:::\n\nOutside paragraph.\n\n" +
		":::callout{#c2}\nInside the second callout.\n:::\n\nLast paragraph.\n"
	for _, row := range []struct {
		name      string
		markdown  string
		wantWhole string
		changes   bool
		respells  bool
		touched   []string
		edit      func(t *testing.T, peer *roomPeer)
	}{
		{
			name:      "a literal footnote label beside its kept definition changes content",
			markdown:  "See [^a].\n\n[^a]: Alpha.\n",
			wantWhole: "See \\[^a].\n\n[^a]: Alpha.\n",
			changes:   true,
			touched:   []string{"changed"},
			edit: func(t *testing.T, peer *roomPeer) {
				t.Helper()
				paragraph, ok := peer.fragment.Children()[0].(*crdt.YXmlElement)
				if !ok || len(paragraph.Children()) != 3 {
					t.Fatal("the referring paragraph does not hold text, a reference and text")
				}
				if _, ok := paragraph.Children()[1].(*crdt.YXmlElement); !ok {
					t.Fatal("the referring paragraph holds no inline reference element")
				}
				peer.send(func(tx *crdt.Transaction) {
					paragraph.Delete(tx, 1, 1)
					literal := crdt.NewYXmlText()
					paragraph.InsertText(tx, 1, literal)
					literal.Insert(tx, 0, "[^a]", nil)
				})
			},
		},
		{
			name:     "an identical paragraph replacement beside respelled callouts changes no content",
			markdown: callouts,
			respells: true,
			touched:  []string{"deleted", "inserted"},
			edit: func(t *testing.T, peer *roomPeer) {
				t.Helper()
				peer.send(func(tx *crdt.Transaction) {
					peer.fragment.Delete(tx, 1, 1)
					insertParagraphIn(tx, peer.fragment, 1, "outside-again", "Outside paragraph.")
				})
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			service, id, install := schemaContentContextRoom(t, row.markdown)
			peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
			settleCurrentGeneration(t, service, id)
			before := latestVersionNumber(t, service, id)
			beforeMarkdown := latestVersionMarkdown(t, service, id)
			beforeAuthors := latestVersionAuthors(t, service, id)
			if pending := pendingAuthorRows(t, service.store, id); len(pending) != 0 {
				t.Fatalf("the settled document still credits pending authors %+v", pending)
			}
			var through int64
			var versions int
			if err := service.store.Pool.QueryRow(t.Context(), `
				select coalesce((select max(version) from doc_updates where artifact_id = $1), 0),
				       (select count(*) from artifact_versions where artifact_id = $1)
			`, id).Scan(&through, &versions); err != nil {
				t.Fatalf("read the document's stored boundary: %v", err)
			}
			tree, err := service.liveTree(peer.room())
			if err != nil {
				t.Fatalf("read the tree before the install: %v", err)
			}
			if !row.respells && (len(tree.Children[0].Children) != 3 || tree.Children[0].Children[1].Type != "footnote_reference") {
				t.Fatal("the document holds no footnote reference to replace")
			}
			peer.sync()
			install()
			afterInstall, err := pmdoc.Render(tree)
			if err != nil {
				t.Fatalf("render the unchanged tree after the install: %v", err)
			}
			if row.respells {
				if strings.Contains(beforeMarkdown, ` kind="note"`) || strings.Count(afterInstall, ` kind="note"`) != 2 ||
					strings.ReplaceAll(afterInstall, ` kind="note"`, "") != beforeMarkdown {
					t.Fatalf("the install changed more than the callout spelling: before %q, after %q", beforeMarkdown, afterInstall)
				}
			} else if afterInstall != beforeMarkdown {
				t.Fatalf("the unrelated install changed the footnote document from %q to %q", beforeMarkdown, afterInstall)
			}

			notes := schemaContentContextNotes(t, service, id)
			row.edit(t, peer)
			note, err := decodeCommitNote(testwait.Receive(t, "the browser commit's note", notes))
			if err != nil {
				t.Fatal(err)
			}
			var touched []string
			for _, block := range note.Touched {
				touched = append(touched, block.Kind)
			}
			if !slices.Equal(touched, row.touched) {
				t.Fatalf("the browser commit touched %v, want %v", touched, row.touched)
			}
			if note.ContentChanged != row.changes {
				t.Errorf("the browser commit's contentChanged is %t, want %t", note.ContentChanged, row.changes)
			}
			afterTree, err := service.liveTree(peer.room())
			if err != nil {
				t.Fatalf("read the browser commit's tree: %v", err)
			}
			wantWhole := row.wantWhole
			if row.respells {
				wantWhole = afterInstall
			}
			if whole, err := pmdoc.Render(afterTree); err != nil || whole != wantWhole {
				t.Fatalf("the browser commit renders whole as %q (%v), want %q", whole, err, wantWhole)
			}
			waitForLandedAppends(t, service, id)
			var appended, changed int
			if err := service.store.Pool.QueryRow(t.Context(), `
				select count(*), count(*) filter (where content_changed)
				from doc_updates where artifact_id = $1 and version > $2
			`, id, through).Scan(&appended, &changed); err != nil {
				t.Fatalf("read the stored browser commit: %v", err)
			}
			wantChanged := 0
			var wantPending []model.Actor
			if row.changes {
				wantChanged, wantPending = 1, []model.Actor{reuseAlice}
			}
			if appended != 1 || changed != wantChanged {
				t.Errorf("the browser commit stored %d updates and %d content changes, want one update and %d content changes", appended, changed, wantChanged)
			}
			if pending := pendingAuthorRows(t, service.store, id); !slices.Equal(pending, wantPending) {
				t.Errorf("the browser commit credits pending authors %+v, want %+v", pending, wantPending)
			}

			settleCurrentGeneration(t, service, id)
			wantNumber, wantMarkdown, wantAuthors := before, beforeMarkdown, beforeAuthors
			if row.changes {
				wantNumber, wantMarkdown, wantAuthors = before+1, row.wantWhole, []model.Actor{reuseAlice}
			}
			var storedVersions int
			if err := service.store.Pool.QueryRow(t.Context(), `select count(*) from artifact_versions where artifact_id = $1`, id).Scan(&storedVersions); err != nil {
				t.Fatalf("count the settled document's versions: %v", err)
			}
			if storedVersions != versions+wantChanged {
				t.Errorf("settlement stored %d versions, want %d", storedVersions, versions+wantChanged)
			}
			if number, markdown := latestVersionNumber(t, service, id), latestVersionMarkdown(t, service, id); number != wantNumber || markdown != wantMarkdown {
				t.Errorf("settlement leaves version %d with %q, want version %d with %q", number, markdown, wantNumber, wantMarkdown)
			}
			if authors := latestVersionAuthors(t, service, id); !slices.Equal(authors, wantAuthors) {
				t.Errorf("the latest version credits %+v, want %+v", authors, wantAuthors)
			}
			if pending := pendingAuthorRows(t, service.store, id); len(pending) != 0 {
				t.Errorf("settlement leaves pending authors %+v, want none", pending)
			}
		})
	}
}

func schemaContentContextRoom(t *testing.T, markdown string) (*Service, string, func()) {
	t.Helper()
	var schema pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &schema); err != nil {
		t.Fatalf("read the served block schema: %v", err)
	}
	pmdoctest.UseBlockSchema(t, schema)
	database := storetest.Open(t)
	if tag, err := database.Pool.Exec(t.Context(), `
		update graph_nodes set attributes = attributes || jsonb_build_object('creatable_since', $1::int)
		where kind = $2 and id = 'callout/kind' and state = 'live'
	`, pmdoc.BuiltSchemaVersion()+1, schemanodes.KindAttribute); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("make the callout kind uncreatable: %v, %v", tag, err)
	}
	if err := schemanodes.InstallFromStore(t.Context(), database.Pool); err != nil {
		t.Fatalf("install the initial block schema: %v", err)
	}
	service, _ := newTestServiceInstance(t, database)
	holdRoomsResident(t, service)
	id := createDocument(t, database, "# First")
	seedServiceText(t, service, id, markdown)
	return service, id, func() {
		t.Helper()
		if tag, err := database.Pool.Exec(t.Context(), `
			update graph_nodes set attributes = attributes - 'creatable_since'
			where kind = $1 and id = 'callout/kind' and state = 'live'
		`, schemanodes.KindAttribute); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("make the callout kind creatable: %v, %v", tag, err)
		}
		before := bytes.Clone(pmdoc.SchemaJSON())
		switched, stopped := make(chan struct{}, 1), make(chan struct{})
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			defer close(stopped)
			(&schemanodes.Installer{Store: database.Pool, OnSwitch: func() {
				service.CloseDocumentSockets()
				select {
				case switched <- struct{}{}:
				default:
				}
			}}).Run(ctx)
		}()
		testcleanup.Add(t, func() {
			cancel()
			<-stopped
		})
		testwait.Receive(t, "the runtime schema install", switched)
		if bytes.Equal(before, pmdoc.SchemaJSON()) {
			t.Fatal("the runtime install left the served schema unchanged")
		}
	}
}

func schemaContentContextNotes(t *testing.T, service *Service, id string) <-chan []byte {
	t.Helper()
	notes := make(chan []byte, 8)
	service.OnCommitNoteForTest(func(room string, note []byte) {
		if room == id {
			notes <- bytes.Clone(note)
		}
	})
	testcleanup.Add(t, func() { service.OnCommitNoteForTest(nil) })
	return notes
}
