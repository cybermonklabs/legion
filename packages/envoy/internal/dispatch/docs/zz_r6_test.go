//go:build testhooks && !race

package docs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const zzR6Text = "Opening line.\n\nThe red fox walks over the old bridge. A second sentence stays here.\n\nClosing line.\n"

// zzPage is what a person does in the page: each call is one keystroke's or one command's change.
type zzPage func(t *testing.T, page *roomPeer)

func zzSwap(prefix, was, now string) zzPage {
	return func(t *testing.T, page *roomPeer) {
		text := page.text(prefix)
		at := strings.Index(text.ToString(), was)
		if at < 0 {
			t.Fatalf("the page shows %q, which holds no %q", text.ToString(), was)
		}
		page.send(func(txn *crdt.Transaction) {
			if was != "" {
				text.Delete(txn, at, len(was))
			}
			if now != "" {
				text.Insert(txn, at, now, nil)
			}
		})
	}
}

func zzTypeBefore(prefix, before, word string) zzPage {
	return func(t *testing.T, page *roomPeer) {
		text := page.text(prefix)
		at := strings.Index(text.ToString(), before)
		if at < 0 {
			t.Fatalf("the page shows %q, which holds no %q", text.ToString(), before)
		}
		for offset, letter := range word {
			page.send(func(txn *crdt.Transaction) { text.Insert(txn, at+offset, string(letter), nil) })
		}
	}
}

func zzAddParagraph(after int, words string) zzPage {
	return func(t *testing.T, page *roomPeer) {
		page.editTree(func(tree *pmdoc.Node) *pmdoc.Node {
			added := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: words}}}
			children := append([]*pmdoc.Node{}, tree.Children[:after]...)
			children = append(append(children, added), tree.Children[after:]...)
			tree.Children = children
			return tree
		})
	}
}

func zzReplace(find, with string) model.EditOp {
	return model.EditOp{Op: "replace", Find: find, With: with}
}

func TestZZR6(t *testing.T) {
	const sentence = "The red fox walks over the old bridge."
	const boats = "Seven grey boats cross a quiet harbour."
	for _, row := range []struct {
		name string
		ops  []model.EditOp
		// second is a second edit of the same transaction. The page's change comes before it.
		second []model.EditOp
		page   zzPage
	}{
		{name: "a  sentence replaced; page swaps a word in it", ops: []model.EditOp{zzReplace(sentence, boats)}, page: zzSwap("The red", "old", "new")},
		{name: "a2 sentence partly reworded; page swaps a word in it", ops: []model.EditOp{zzReplace(sentence, "The red fox runs under the old bridge.")}, page: zzSwap("The red", "red", "brown")},
		{name: "a3 same, the word stands inside the changed part", ops: []model.EditOp{zzReplace(sentence, "The quick fox walks over the stone bridge.")}, page: zzSwap("The red", "walks", "jumps")},
		{name: "b  sentence replaced; page types a word in it", ops: []model.EditOp{zzReplace(sentence, boats)}, page: zzTypeBefore("The red", "bridge", "wooden ")},
		{name: "c  sentence replaced; page deletes it", ops: []model.EditOp{zzReplace(sentence, boats)}, page: zzSwap("The red", sentence+" ", "")},
		{name: "d  one word each, same paragraph", ops: []model.EditOp{zzReplace("fox", "wolf")}, page: zzSwap("The red", "bridge", "tunnel")},
		{name: "d2 one word each, the same word", ops: []model.EditOp{zzReplace("fox", "wolf")}, page: zzSwap("The red", "fox", "hare")},
		{name: "d3 page types a letter inside the agent's word", ops: []model.EditOp{zzReplace("fox", "wolf")}, page: zzTypeBefore("The red", "ox walks", "l")},
		{name: "e  both add a paragraph after the first", ops: []model.EditOp{{Op: "insert", After: "Opening line.", Markdown: "The agent's new paragraph."}}, page: zzAddParagraph(1, "The person's new paragraph.")},
		{name: "f  two operations of one edit; page between their words", ops: []model.EditOp{zzReplace("red", "blue"), zzReplace("bridge", "tunnel")}, page: zzSwap("The red", "walks", "jumps")},
		{name: "f2 same, page types a word between", ops: []model.EditOp{zzReplace("red", "blue"), zzReplace("bridge", "tunnel")}, page: zzTypeBefore("The red", "walks", "slowly ")},
		{name: "f3 two edits of one transaction, page between them", ops: []model.EditOp{zzReplace("red", "blue")}, second: []model.EditOp{zzReplace("bridge", "tunnel")}, page: zzSwap("The red", "walks", "jumps")},
		{name: "f4 two edits, page swaps the second's word", ops: []model.EditOp{zzReplace("red", "blue")}, second: []model.EditOp{zzReplace("bridge", "tunnel")}, page: zzSwap("The red", "bridge", "ladder")},
		{name: "g  paragraph deleted; page types in it", ops: []model.EditOp{{Op: "delete", Find: sentence + " A second sentence stays here."}}, page: zzTypeBefore("The red", "bridge", "wooden ")},
		{name: "h  paragraph replaced by a list; page types in it", ops: []model.EditOp{zzReplace(sentence+" A second sentence stays here.", "- first item\n- second item")}, page: zzTypeBefore("The red", "bridge", "wooden ")},
	} {
		for _, moment := range []string{"before the lock", "after the read", "before the commit"} {
			if row.second != nil && moment != "after the read" {
				continue
			}
			t.Run(strings.ReplaceAll(row.name, " ", "_")+"/"+strings.ReplaceAll(moment, " ", "_"), func(t *testing.T) {
				service, database, _, id := newPreloadService(t, zzR6Text)
				service.srv.RoomIdleTimeout = heldRoomIdleTimeout
				page := newRoomPeer(t, service, id, 7, model.Actor{Kind: "user", ID: "bob"}, nil)
				out := func(what, text string) {
					fmt.Printf("R6 | %-56s | %-17s | %-14s | %s\n", row.name, moment, what, strings.ReplaceAll(strings.TrimSpace(text), "\n\n", " // "))
				}
				types := func() { row.page(t, page) }

				loaded, err := loadEdit(context.Background(), service, id)
				if err != nil {
					t.Fatal(err)
				}
				if moment == "before the lock" {
					types()
				}
				if moment == "after the read" && row.second == nil {
					done := false
					service.afterForkRead = func(string) {
						if !done {
							done = true
							types()
						}
					}
				}
				var ledger *Ledger
				err = joinedWriteContext(loaded, service, func(joined context.Context) error {
					ledger = ledgerFrom(joined)
					if _, err := service.ApplyOps(joined, id, row.ops, preloadedAgent, nil); err != nil {
						return err
					}
					if row.second != nil {
						types()
						if _, err := service.ApplyOps(joined, id, row.second, preloadedAgent, nil); err != nil {
							return err
						}
					}
					if _, err := service.SnapshotVersion(joined, id, preloadedAgent); err != nil {
						return err
					}
					if moment == "before the commit" {
						types()
					}
					return nil
				})
				service.afterForkRead = nil
				if err != nil {
					out("answer", fmt.Sprintf("REFUSED (503: %t): %v", errors.Is(err, ErrServiceUnavailable), err))
				} else {
					lost, whole := ledger.LostOps(id)
					out("answer", fmt.Sprintf("accepted; lost operations %v, whole %t", lost, whole))
				}
				waitForLandedAppends(t, service, id)
				version, _ := latestVersionOf(t, database, id)
				out("stored version", version)
				live, err := service.Text(context.Background(), id)
				if err != nil {
					t.Fatal(err)
				}
				out("open document", live)
				page.sync()
				tree, err := treeOf(page.doc)
				if err != nil {
					t.Fatal(err)
				}
				shown, err := renderTree(tree)
				if err != nil {
					t.Fatal(err)
				}
				if shown != live {
					out("PAGE DIFFERS", shown)
				}
				if stored := storedMarkdown(t, database, id); stored != live {
					out("HISTORY DIFFERS", stored)
				}
			})
		}
	}
}
