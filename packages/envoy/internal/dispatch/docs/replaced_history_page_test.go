package docs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docspeer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest/schemapage"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func joinPage(t *testing.T, serverURL, artifactID string, page *crdt.Doc) *docstest.Peer {
	t.Helper()
	return joinPageOf(t, serverURL, artifactID, schemapage.Query(), page)
}

func joinPageOf(t *testing.T, serverURL, artifactID, query string, page *crdt.Doc) *docstest.Peer {
	t.Helper()
	url := "ws" + strings.TrimPrefix(serverURL, "http") + "/ws/doc/" + artifactID + "?" + query
	return docstest.Dial(t, url, http.Header{"X-Dispatch-User": []string{"alice"}}, artifactID, page)
}

func admitPage(t *testing.T, peer *docstest.Peer) {
	t.Helper()
	if _, err := peer.AwaitAuthentication(t, strconv.Itoa(pmdoc.SchemaVersion())); err != nil {
		t.Fatalf("admit the page: %v", err)
	}
}

func breakStoredUpdate(t *testing.T, database *store.Store, artifactID string, version int64) {
	t.Helper()
	broken, err := database.Pool.Exec(context.Background(), `
		update doc_updates set update = '\xff'::bytea where artifact_id = $1 and version = $2
	`, artifactID, version)
	if err != nil || broken.RowsAffected() != 1 {
		t.Fatalf("break stored update %d: %d rows, %v", version, broken.RowsAffected(), err)
	}
}

func requireOnce(t *testing.T, where, text, sentence string) {
	t.Helper()
	if count := strings.Count(text, sentence); count != 1 {
		t.Fatalf("%s holds %q %d times, want once:\n%s", where, sentence, count, text)
	}
}

func requireClosedAsRebuilt(t *testing.T, peer *docstest.Peer) {
	t.Helper()
	testwait.Receive(t, "the server to close the page, which is still connected", peer.Ended)
	if code := peer.CloseCode(); code != documentSchemaCloseCode {
		t.Fatalf("%s, want the close code %d", peer.Ending(), documentSchemaCloseCode)
	}
	var closed *gws.CloseError
	if _, err := peer.ReaderGaveUp(); !errors.As(err, &closed) || closed.Text != contracts.DocumentRebuiltCloseReason {
		t.Fatalf("the page ended with %v, want the reason %q", err, contracts.DocumentRebuiltCloseReason)
	}
}

func TestAPageOfAReplacedHistoryIsClosedBeforeItsTextArrives(t *testing.T) {
	t.Parallel()
	const first, sentence, unsent = "First words.\n", "Words of the old history.", "Typed and never sent."
	for _, test := range []struct {
		name             string
		texts            []string
		broken           int64
		unsent, readOnly bool
	}{
		{"one update, which does not decode", []string{sentence + "\n"}, 1, false, false},
		{"three updates, the second of which does not decode", []string{first, first + "\nMore.\n", first + "\n" + sentence + "\n"}, 2, false, false},
		{"the same, and the page holds an edit that it has not sent", []string{first, first + "\nMore.\n", first + "\n" + sentence + "\n"}, 2, true, false},
		{"the same, and the page can only read", []string{first, first + "\nMore.\n", first + "\n" + sentence + "\n"}, 2, false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			newest := test.texts[len(test.texts)-1]
			artifactID := createDocument(t, database, newest)
			writer := newProofHistory(t, 7)
			for _, text := range test.texts {
				appendUpdates(t, NewPgVersioned(database), artifactID, writer.write(text))
			}
			page := newProofHistory(t, 8, crdt.EncodeStateAsUpdateV1(writer.doc, nil)).doc
			if test.unsent {
				page.Transact(typeParagraph(page, unsent))
			}
			breakStoredUpdate(t, database, artifactID, test.broken)
			service, server := newTestServiceInstance(t, database)
			if _, _, err := rebuildDocument(t, service, artifactID, nil); err != nil {
				t.Fatalf("rebuild the document: %v", err)
			}

			query := schemapage.Query()
			if test.readOnly {
				query = "schema_version=" + strconv.Itoa(pmdoc.SchemaVersion())
				current := joinPageOf(t, server.URL, artifactID, query, crdt.New())
				if scope, err := current.AwaitAuthentication(t, strconv.Itoa(pmdoc.SchemaVersion())); err != nil || scope != "readonly" {
					t.Fatalf("the server admits a page of the rebuilt document as %q (%v), want it to read only", scope, err)
				}
			}
			peer := joinPageOf(t, server.URL, artifactID, query, page)
			answered := testwait.Until(t, "the room to answer the page or to close it", func() (bool, bool) {
				select {
				case <-peer.Ended:
					return false, true
				case <-peer.Answers:
					return true, true
				default:
					return false, false
				}
			})
			if answered && !test.readOnly {
				admitPage(t, peer)
				if err := peer.Write(ygsync.EncodeUpdate(crdt.EncodeStateAsUpdateV1(page, nil))); err != nil {
					t.Fatalf("send the page's whole document: %v", err)
				}
				if err := peer.AskForDocument(); err != nil {
					t.Fatalf("ask the room for the document: %v", err)
				}
				testwait.Receive(t, "the room's answer after the page's document", peer.Answers)
			}

			text, err := service.Text(context.Background(), artifactID)
			if err != nil {
				t.Fatalf("read the rebuilt document: %v", err)
			}
			requireOnce(t, "the rebuilt document", text, sentence)
			if strings.Contains(text, unsent) {
				t.Fatalf("the rebuilt document holds the edit that the page never sent:\n%s", text)
			}
			if test.readOnly {
				shown, err := renderDocument(page)
				if err != nil {
					t.Fatalf("read the page: %v", err)
				}
				requireOnce(t, "the page", shown, sentence)
			}
			requireClosedAsRebuilt(t, peer)
		})
	}
}

func TestAPageOpenedAfterARebuildIsNeverClosedAsRebuilt(t *testing.T) {
	t.Parallel()
	const online, offline = "Typed while connected.", "Typed while away."
	for _, test := range []struct {
		name, text string
		rebuilds   int
	}{
		{"a document with text", "Words that stay.\n", 1},
		{"a document with no text", "", 1},
		{"a document rebuilt twice", "Words that stay.\n", 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, test.text)
			appendUpdates(t, NewPgVersioned(database), artifactID, newProofHistory(t, 7).write(test.text))
			service := newBuslessService(t, database)
			server := newTestServer(t, service)
			for range test.rebuilds {
				breakStoredUpdate(t, database, artifactID, storedHead(t, database, artifactID))
				if _, _, err := rebuildDocument(t, service, artifactID, nil); err != nil {
					t.Fatalf("rebuild the document: %v", err)
				}
			}
			if rebuilt := loadDocument(t, NewPgVersioned(database), artifactID); len(rebuilt.Doc.StateVector()) == 0 {
				t.Fatal("the rebuilt document holds no item")
			}
			awaitStored := func(peer *docstest.Peer, sentence string) {
				t.Helper()
				testwait.Until(t, "the document to hold "+strconv.Quote(sentence)+" with the page connected", func() (string, bool) {
					select {
					case <-peer.Ended:
						t.Fatalf("the room closed a page opened after the rebuild: %s", peer.Ending())
					default:
					}
					text, err := service.Text(context.Background(), artifactID)
					if err != nil {
						t.Fatalf("read the document: %v", err)
					}
					return text, strings.Contains(text, sentence)
				})
			}

			page := crdt.New()
			peer := joinPage(t, server.URL, artifactID, page)
			testwait.Receive(t, "the room's answer to the new page", peer.Answers)
			admitPage(t, peer)
			if _, err := peer.Send(typeParagraph(page, online)); err != nil {
				t.Fatalf("type on the page: %v", err)
			}
			awaitStored(peer, online)
			peer.Close()

			docspeer.Transact(page, typeParagraph(page, offline))
			peer = joinPage(t, server.URL, artifactID, page)
			admitPage(t, peer)
			if err := peer.Write(ygsync.EncodeUpdate(crdt.EncodeStateAsUpdateV1(page, nil))); err != nil {
				t.Fatalf("send the page's whole document: %v", err)
			}
			awaitStored(peer, offline)

			text, err := service.Text(context.Background(), artifactID)
			if err != nil {
				t.Fatalf("read the document: %v", err)
			}
			sentences := []string{online, offline}
			if test.text != "" {
				sentences = append(sentences, strings.TrimSpace(test.text))
			}
			for _, sentence := range sentences {
				requireOnce(t, "the document", text, sentence)
			}
		})
	}
}

func commentOnQuote(t *testing.T, service *Service, artifactID, commentID, quote, body string) {
	t.Helper()
	alice := model.Actor{Kind: "user", ID: "alice"}
	if err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkComment, ID: commentID, By: alice}, quote, nil); err != nil {
			return err
		}
		snapshot, err := service.SnapshotVersion(ctx, artifactID, alice)
		if err != nil {
			return err
		}
		anchor, err := json.Marshal(model.Anchor{ArtifactID: artifactID, MarkID: commentID, Version: snapshot.Version.Number, Quote: quote})
		if err != nil {
			return err
		}
		tx, _ := txFromContext(ctx)
		if _, err := tx.Exec(ctx, `
			insert into comments (id, issue_key, author, body, anchor)
			values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', $2, $3)
		`, commentID, body, anchor); err != nil {
			return err
		}
		return service.ProjectMark(ctx, artifactID, commentID, MarkRecord{Kind: "comment", By: "user:alice", Text: body}, alice)
	}); err != nil {
		t.Fatalf("comment on %q: %v", quote, err)
	}
}

func requireCommentKept(t *testing.T, service *Service, artifactID, commentID, quote, body string) {
	t.Helper()
	kept := loadDocument(t, NewPgVersioned(service.store), artifactID)
	tree, err := treeOf(kept.Doc)
	if err != nil {
		t.Fatalf("read the document's tree: %v", err)
	}
	if anchored, err := readAnchored(tree, MarkComment, commentID); err != nil || anchored.Quote != quote {
		t.Fatalf("the comment stands on %q (%v), want %q", anchored.Quote, err, quote)
	}
	record, _ := kept.Doc.GetMap(marksMapName).Get(commentID)
	if fields, ok := record.(map[string]any); !ok || fields["text"] != body {
		t.Fatalf("the document's record of the comment is %#v, want its text %q", record, body)
	}
	if anchor := loadCommentAnchor(t, service, commentID); anchor.Orphaned || anchor.MarkID != commentID || anchor.Quote != quote {
		t.Fatalf("the comment's anchor is %+v, want its mark on %q", anchor, quote)
	}
}
