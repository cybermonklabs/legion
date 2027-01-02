//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	unseenSeed     = "Keep this.\n\nThe red fox.\n"
	unseenWithWord = "Keep this.\n\nThe red wooden fox.\n"
)

func blocksOf(t *testing.T, doc *crdt.Doc) []*pmdoc.Node {
	t.Helper()
	tree, err := pmdoc.Read(doc.GetXmlFragment(fragmentName))
	if err != nil {
		t.Fatalf("read the page's document: %v", err)
	}
	return tree.Children
}

func typeAsPage(t *testing.T, page *docstest.Peer, block, at int, letters string) *crdt.IDSet {
	t.Helper()
	var text *crdt.YXmlText
	page.Doc.GetXmlFragment(fragmentName).EachChild(func(index int, node crdt.XMLNode) bool {
		if element, ok := node.(*crdt.YXmlElement); ok && index == block {
			text = crafted.FirstText(&element.YXmlFragment)
		}
		return index < block
	})
	if text == nil {
		t.Fatalf("the page's block %d holds no text", block)
	}
	update := docspeer.Transact(page.Doc, func(txn *crdt.Transaction) { text.Insert(txn, at, letters, nil) })
	ids, err := crdt.ContentIDsFromUpdateV1(update)
	if err != nil {
		t.Fatalf("read the page's update: %v", err)
	}
	sendRaw(t, page, update)
	return ids.Inserts
}

func waitForRoomText(t *testing.T, service *Service, artifactID, want string) {
	t.Helper()
	waitFor(t, roomWait(t), fmt.Sprintf("the room to read %q", want), func() bool {
		return liveMarkdownOf(t, service, artifactID) == want
	})
}

func waitForUnaskedText(t *testing.T, page *docstest.Peer, want string) {
	t.Helper()
	waitFor(t, roomWait(t), fmt.Sprintf("the page, which asks for nothing, to read %q", want), func() bool {
		return peerMarkdown(page) == want
	})
}

func requireOwnUpdateFirst(t *testing.T, page *docstest.Peer, letters *crdt.IDSet, seen bool) {
	t.Helper()
	var named []bool
	for _, update := range page.ReceivedUpdates() {
		ids, err := crdt.ContentIDsFromUpdateV1(update)
		if err != nil {
			t.Fatalf("read a frame the page got: %v", err)
		}
		if !ids.Deletes.IsEmpty() {
			named = append(named, !crdt.IntersectIDSets(ids.Deletes, letters).IsEmpty())
		}
	}
	want := []bool{false, true}
	if seen {
		want = []bool{true}
	}
	if first := named[:min(len(want), len(named))]; fmt.Sprint(first) != fmt.Sprint(want) {
		t.Fatalf("the frames that delete name the page's letters: %v, want %v first", named, want)
	}
}

func requireUnseenLogged(t *testing.T, logs *storetest.LockedLog, letters, absent int) {
	t.Helper()
	got := linesHolding(logs.String(), unseenLettersRemoved)
	want := 1
	if letters == 0 {
		want = 0
	}
	fields := fmt.Sprintf("letters=%d letters_of_absent_pages=%d\n", letters, absent)
	if strings.Count(got, "\n") != want || strings.Count(got, fields) != want {
		t.Fatalf("the log of unseen letters = %q, want %d line(s) that end %q", got, want, fields)
	}
}

func presentAs(t *testing.T, service *Service, artifactID string, page *docstest.Peer) {
	t.Helper()
	client := uint64(page.Doc.ClientID())
	if err := page.SetAwareness(client, map[string]any{"name": "alice"}); err != nil {
		t.Fatalf("send the page's awareness state: %v", err)
	}
	waitFor(t, roomWait(t), "the room to hold the page's awareness state", func() bool {
		aw, resident := service.roomAwareness(artifactID)
		if !resident {
			return false
		}
		_, holds := aw.GetStates()[client]
		return holds
	})
}

var unseenAgent = model.Actor{Kind: "session", ID: "session-0123456789abcdef"}

func TestAPageHearsAnEditsOwnUpdateBeforeTheRoomsRecord(t *testing.T) {
	t.Parallel()
	for name, seen := range map[string]bool{"a word between the commit and the publish": false, "a word the edit had read": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			logs, logger := testLogger(slog.LevelInfo)
			database := storetest.Open(t)
			service, server := newTestServiceInstanceTo(t, database, logger)
			service.settle = time.Hour
			artifactID := createDocument(t, database, unseenSeed)
			seedServiceText(t, service, artifactID, unseenSeed)
			page := connectWriter(t, server.URL, artifactID, "alice")
			if err := page.AwaitText(t, peerMarkdown, unseenSeed); err != nil {
				t.Fatal(err)
			}
			presentAs(t, service, artifactID, page)
			gone := blocksOf(t, page.Doc)[1].ID()
			page.RecordUpdates()
			var letters *crdt.IDSet
			types := func() {
				letters = typeAsPage(t, page, 1, len("The red "), "wooden ")
				waitForRoomText(t, service, artifactID, unseenWithWord)
			}
			if seen {
				types()
				waitForLandedAppends(t, service, artifactID)
			} else {
				service.beforePublish = func(*liveWrite) {
					if letters == nil {
						types()
					}
				}
			}
			joined(t, service, func(ctx context.Context, _ pgx.Tx) error {
				_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "delete", Block: gone}}, unseenAgent, nil)
				return err
			})
			waitForUnaskedText(t, page, "Keep this.\n")
			waitForRoomText(t, service, artifactID, "Keep this.\n")
			fenceFrames(t, service, artifactID, page)
			requireOwnUpdateFirst(t, page, letters, seen)
			if seen {
				requireUnseenLogged(t, logs, 0, 0)
			} else {
				requireUnseenLogged(t, logs, len("wooden "), 0)
			}
		})
	}
}

func fenceFrames(t *testing.T, service *Service, artifactID string, page *docstest.Peer) {
	t.Helper()
	editLiveTree(t, service, artifactID, appendBlocks(t, "The fence.\n"))
	waitForUnaskedText(t, page, "Keep this.\n\nThe fence.\n")
}

func TestAPageOnAnotherProcessHearsTheStoredRowsBeforeTheRoomsRecord(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelInfo)
	pair := newSeededProcessPairTo(t, unseenSeed, logger)
	settleCurrentGeneration(t, pair.taskA, pair.artifactID)
	page := pair.openReader(t, pair.serverB, "alice")
	away := pair.openReader(t, pair.serverB, "bob")
	presentAs(t, pair.taskB, pair.artifactID, page)
	blocks := blocksOf(t, page.Doc)
	kept, gone := blocks[0].ID(), blocks[1].ID()
	page.RecordUpdates()
	pair.gateB.hold()
	letters := typeAsPage(t, page, 1, len("The red "), "wooden ")
	typeAsPage(t, away, 1, len("The red "), "old ")
	waitFor(t, roomWait(t), "task B's room to hold the letters of both pages", func() bool {
		return len(liveMarkdownOf(t, pair.taskB, pair.artifactID)) == len(unseenWithWord)+len("old ")
	})

	for _, op := range []model.EditOp{
		{Op: "insert", After: "block:" + kept, Markdown: "The first new paragraph.\n"},
		{Op: "delete", Block: gone},
		{Op: "insert", After: "block:" + kept, Markdown: "The second new paragraph.\n"},
	} {
		joined(t, pair.taskA, func(ctx context.Context, _ pgx.Tx) error {
			_, err := pair.taskA.ApplyOps(ctx, pair.artifactID, []model.EditOp{op}, unseenAgent, nil)
			return err
		})
	}
	room := pair.taskB.srv.GetDoc(pair.artifactID)
	if outcome, err := pair.taskB.catchUpRoom(context.Background(), pair.database.Pool, pair.artifactID, room); err != nil || outcome != catchUpApplied {
		t.Fatalf("catch task B's room up = %v, %v, want catchUpApplied", outcome, err)
	}
	pair.gateB.release()
	after := "Keep this.\n\nThe second new paragraph.\n\nThe first new paragraph.\n"
	waitForUnaskedText(t, page, after)
	waitFor(t, roomWait(t), "the page to get the room's own record too", func() bool { return len(page.ReceivedUpdates()) >= 2 })
	requireOwnUpdateFirst(t, page, letters, false)
	requireUnseenLogged(t, logs, len("wooden old "), len("old "))

	waitForLandedAppends(t, pair.taskB, pair.artifactID)
	if outcome, err := pair.taskA.catchUpRoom(context.Background(), pair.database.Pool, pair.artifactID, pair.taskA.srv.GetDoc(pair.artifactID)); err != nil || outcome != catchUpApplied {
		t.Fatalf("catch task A's room up with the pages' letters = %v, %v, want catchUpApplied", outcome, err)
	}
	requireUnseenLogged(t, logs, len("wooden old "), len("old "))
}

func TestAPageGetsWhatTheRoomHeldBackWithAnUpdateThatDeletesUnseenLetters(t *testing.T) {
	t.Parallel()
	_, logger := testLogger(slog.LevelInfo)
	database := storetest.Open(t)
	service, server := newTestServiceInstanceTo(t, database, logger)
	service.settle = time.Hour
	artifactID := createDocument(t, database, unseenSeed)
	seedServiceText(t, service, artifactID, unseenSeed)
	page := connectWriter(t, server.URL, artifactID, "alice")
	if err := page.AwaitText(t, peerMarkdown, unseenSeed); err != nil {
		t.Fatal(err)
	}
	other := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(page.Doc, nil), 72)
	blocks := other.GetXmlFragment(fragmentName)
	kept := crafted.FirstText(blocks)
	early := docspeer.Transact(other, func(txn *crdt.Transaction) { kept.Insert(txn, len("Keep "), "all ", nil) })
	late := docspeer.Transact(other, func(txn *crdt.Transaction) { kept.Insert(txn, len("Keep all "), "of ", nil) })
	deletes := docspeer.Transact(other, func(txn *crdt.Transaction) { blocks.Delete(txn, 1, 1) })
	typeAsPage(t, page, 1, len("The red "), "wooden ")
	waitForRoomText(t, service, artifactID, unseenWithWord)
	waitForLandedAppends(t, service, artifactID)

	room := service.srv.GetDoc(artifactID)
	catchUp := func(holdsBack bool, updates ...[]byte) {
		t.Helper()
		appendUpdates(t, NewPgVersioned(database), artifactID, updates...)
		if outcome, err := service.catchUpRoom(context.Background(), database.Pool, artifactID, room); err != nil || outcome != catchUpApplied {
			t.Fatalf("catch the room up = %v, %v, want catchUpApplied", outcome, err)
		}
		if got := parks(room); got != holdsBack {
			t.Fatalf("the room holds an update back: %t, want %t", got, holdsBack)
		}
	}
	catchUp(true, late)
	catchUp(false, early, deletes)

	waitForUnaskedText(t, page, "Keep all of this.\n")
}

func TestALetterThatArrivesWithItsDeletionIsNoLossOfThisRoom(t *testing.T) {
	t.Parallel()
	holding := func(client crdt.ClientID, updates ...[]byte) *crdt.Doc {
		doc := crdt.New(crdt.WithClientID(client))
		for _, update := range updates {
			if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
				t.Fatal(err)
			}
		}
		return doc
	}
	base := crdt.New(crdt.WithClientID(1))
	body := base.GetXmlFragment(fragmentName)
	seed := docspeer.Transact(base, func(txn *crdt.Transaction) {
		paragraph, text := crdt.NewYXmlElement("paragraph"), crdt.NewYXmlText()
		body.Insert(txn, 0, paragraph)
		paragraph.Insert(txn, 0, text)
		text.Insert(txn, 0, "The red fox.", nil)
	})
	page, agent := holding(7, seed), holding(9, seed)
	typed := crafted.FirstText(page.GetXmlFragment(fragmentName))
	word := docspeer.Transact(page, func(txn *crdt.Transaction) { typed.Insert(txn, len("The red "), "wooden ", nil) })
	blocks := agent.GetXmlFragment(fragmentName)
	edit := docspeer.Transact(agent, func(txn *crdt.Transaction) { blocks.Delete(txn, 0, 1) })

	for name, held := range map[string]bool{"the room held them": true, "they came with the edit": false} {
		room, rows, want := holding(11, seed), [][]byte{edit, word}, uint64(0)
		if held {
			room, rows, want = holding(11, seed, word), [][]byte{edit}, uint64(len("wooden "))
		}
		batch, err := mergeUpdates(rows)
		if err != nil {
			t.Fatal(err)
		}
		origin := &remoteUpdateOrigin{unseen: lettersUnseenBy(batch)}
		room.SetCommitFacts(true)
		room.SetCommitNote(func(txn *crdt.Transaction, view *crdt.ApplyView) any {
			noteUnseenLetters(txn, view)
			return nil
		})
		if err := crdt.ApplyUpdateV1(room, batch, origin); err != nil {
			t.Fatal(err)
		}
		if got := unitsOf(origin.unseen.found()); got != want {
			t.Errorf("%s: %d unseen letters, want %d", name, got, want)
		}
	}
}
