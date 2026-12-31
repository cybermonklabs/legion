package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const parcelsDocument = "Context\n\n" +
	":::ask{#parcels urgency=\"med\" multiple=\"false\"}\n" +
	"**Decision:** which train carries the parcels?\n\n" +
	"See the [timetable](https://trains.example/timetable) and ![the platform map](https://trains.example/map.png) before you answer.\n\n" +
	"Run `parcels --count` first.\n\n" +
	"Both trains stop at the mill.\n\n" +
	"**Both trains stop at the mill.**\n\n" +
	"- Morning: Leaves at eight from [platform two](https://trains.example/platforms).\n" +
	"- Evening: Leaves at six.\n" +
	":::\n\n" +
	"Closing words.\n"

var typist = model.Actor{Kind: "user", ID: "bob"}

func openParcels(t *testing.T, service *Service, document, markdown string) string {
	t.Helper()
	service.settle = time.Hour
	holdRoomsResident(t, service)
	seedServiceText(t, service, document, markdown)
	settleCurrentGeneration(t, service, document)
	return blockAskOn(t, service, document, "parcels").ID
}

func decideParcels(t *testing.T, service *Service, document string, answered bool) {
	t.Helper()
	var answer *model.AskAnswer
	if answered {
		answer = &model.AskAnswer{User: "alice", Selected: []string{"Morning"}, At: time.Now().UTC()}
	}
	if err := closeSource(context.Background(), service, document, "parcels", blockAskOn(t, service, document, "parcels"), answer, nil); err != nil {
		t.Fatal(err)
	}
}

func answeredParcels(t *testing.T) (service *Service, document, ask string) {
	t.Helper()
	return answeredParcelsIn(t, parcelsDocument)
}

func answeredParcelsIn(t *testing.T, markdown string) (service *Service, document, ask string) {
	t.Helper()
	service, document = newTestService(t)
	ask = openParcels(t, service, document, markdown)
	decideParcels(t, service, document, true)
	settleCurrentGeneration(t, service, document)
	return service, document, ask
}

type askContent struct {
	markdown string
	ids      []string
}

func askContentIn(t *testing.T, tree *pmdoc.Node) askContent {
	t.Helper()
	ask := firstAsk(tree)
	markdown, err := renderBlock(ask)
	if err != nil {
		t.Fatalf("render the ask: %v", err)
	}
	content := askContent{markdown: markdown}
	pmdoc.Walk(ask, func(node *pmdoc.Node) bool {
		if id := node.ID(); id != "" {
			content.ids = append(content.ids, node.Type+" "+id)
		}
		return true
	})
	return content
}

func storedAsk(t *testing.T, service *Service, document string) askContent {
	t.Helper()
	return askContentIn(t, persistedProofTree(t, service.store, document))
}

func requireAskContent(t *testing.T, what string, got, want askContent) {
	t.Helper()
	if got.markdown != want.markdown {
		t.Errorf("%s reads\n%s\nwant\n%s", what, got.markdown, want.markdown)
	}
	if !slices.Equal(got.ids, want.ids) {
		t.Errorf("%s holds the blocks\n%s\nwant\n%s", what, strings.Join(got.ids, "\n"), strings.Join(want.ids, "\n"))
	}
}

func eventCount(t *testing.T, service *Service) int {
	t.Helper()
	var count int
	if err := service.store.Pool.QueryRow(context.Background(), `select count(*) from events`).Scan(&count); err != nil {
		t.Fatalf("count the events: %v", err)
	}
	return count
}

func settleTwiceBackTo(t *testing.T, service *Service, document string, want askContent) {
	t.Helper()
	settleCurrentGeneration(t, service, document)
	requireAskContent(t, "the settled ask", storedAsk(t, service, document), want)
	requireAskContent(t, "the settled ask of the room", askContentIn(t, liveTree(t, service, document)), want)
	events, versions := eventCount(t, service), latestVersionNumber(t, service, document)
	settleCurrentGeneration(t, service, document)
	requireAskContent(t, "the ask settled again", storedAsk(t, service, document), want)
	if after := eventCount(t, service); after != events {
		t.Errorf("the second settlement wrote %d events, want none", after-events)
	}
	if after := latestVersionNumber(t, service, document); after != versions {
		t.Errorf("the second settlement left version %d, want the %d of the first", after, versions)
	}
}

func settleTwiceWithANewBlock(t *testing.T, service *Service, document string, want askContent, at ...int) {
	t.Helper()
	stood := blockIDsUnder(liveTree(t, service, document))
	for _, block := range want.ids {
		_, id, _ := strings.Cut(block, " ")
		stood[id] = true
	}
	settleCurrentGeneration(t, service, document)
	settled := storedAsk(t, service, document)
	if len(settled.ids) == len(want.ids) {
		want.ids = slices.Clone(want.ids)
		for _, at := range at {
			if _, id, _ := strings.Cut(settled.ids[at], " "); stood[id] {
				t.Errorf("the settled ask holds %s at %d, an id that stood before, want a new one", settled.ids[at], at)
			}
			want.ids[at] = settled.ids[at]
		}
	}
	settleTwiceBackTo(t, service, document, want)
}

func typeWord(peer *roomPeer, run, old, word string) {
	peer.t.Helper()
	text := peer.text(run)
	at := strings.Index(text.ToString(), old)
	if at < 0 {
		peer.t.Fatalf("the text starting %q holds no %q", run, old)
	}
	peer.send(func(txn *crdt.Transaction) {
		text.Delete(txn, at, len(old))
		if word != "" {
			text.Insert(txn, at, word, nil)
		}
	})
}

func onAsk(change func(ask *pmdoc.Node)) func(*roomPeer) {
	return func(peer *roomPeer) {
		peer.editTree(func(tree *pmdoc.Node) *pmdoc.Node {
			change(firstAsk(tree))
			return tree
		})
	}
}

func plainParagraph(text string) *pmdoc.Node {
	return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: text}}}
}

func TestAnAnsweredAskGetsBackWhatTypingTook(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(peer *roomPeer){
		"a word beside the link and the picture": func(peer *roomPeer) { typeWord(peer, " before you answer", "before", "after") },
		"the bold word deleted":                  func(peer *roomPeer) { typeWord(peer, "Decision:", "Decision:", "") },
		"a word of the label":                    func(peer *roomPeer) { typeWord(peer, "Morning:", "Morning", "Noon") },
		"a word of the description":              func(peer *roomPeer) { typeWord(peer, "Morning:", "eight", "nine") },
		"Enter inside a paragraph": onAsk(func(ask *pmdoc.Node) {
			first := ask.Children[0]
			rest := first.Children[1]
			head, tail, _ := strings.Cut(rest.Text, " carries")
			rest.Text = head
			ask.Children = slices.Insert(ask.Children, 1, plainParagraph("carries"+tail))
		}),
		"the paragraph with the picture deleted": onAsk(func(ask *pmdoc.Node) { ask.Children = slices.Delete(ask.Children, 1, 2) }),
		"one of two paragraphs of the same words changed": func(peer *roomPeer) {
			peer.editTree(func(tree *pmdoc.Node) *pmdoc.Node {
				bold := firstAsk(tree).Children[4]
				bold.Children[0].Text = "Both trains stop at the ford."
				return tree
			})
		},
		"a paragraph added before the first": onAsk(func(ask *pmdoc.Node) {
			ask.Children = slices.Insert(ask.Children, 0, plainParagraph("Read this first."))
		}),
		"the options in each other's place": onAsk(func(ask *pmdoc.Node) { slices.Reverse(ask.Children[len(ask.Children)-1].Children) }),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, document, _ := answeredParcels(t)
			before := storedAsk(t, service, document)
			peer := newRoomPeer(t, service, document, 1, typist, nil)
			change(peer)
			if typed := askContentIn(t, liveTree(t, service, document)); typed.markdown == before.markdown {
				t.Fatalf("the typing left the ask as it was:\n%s", typed.markdown)
			}
			settleTwiceBackTo(t, service, document, before)
		})
	}
}

// A paragraph that comes back brings the link around its picture, whether or not the document holds
// another linked picture by then. An option that still has its decided words stays as it stands,
// also where somebody took the link off its picture.
func TestAnAnsweredAskGetsALinkedPictureBackWithItsLink(t *testing.T) {
	t.Parallel()
	const (
		platformMap = "![the platform map](https://trains.example/map.png)"
		yard        = "![the yard](https://trains.example/yard.png)"
		linkedYard  = "[" + yard + "](https://trains.example/yard)"
	)
	markdown := strings.NewReplacer(platformMap, "["+platformMap+"](https://trains.example/platforms)", "Leaves at six.", "Leaves at six: "+linkedYard).Replace(parcelsDocument)
	withoutTheMap := func(ask *pmdoc.Node) { ask.Children = slices.Delete(ask.Children, 1, 2) }
	for name, test := range map[string]struct {
		change func(ask *pmdoc.Node)
		stands string
	}{
		"the document holds no other": {
			change: func(ask *pmdoc.Node) {
				unlinked, _ := pmdoc.WithoutImageLinks(ask)
				ask.Children = unlinked.Children
				withoutTheMap(ask)
			},
			stands: yard,
		},
		"the document holds another": {change: withoutTheMap, stands: linkedYard},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, document, _ := answeredParcelsIn(t, markdown)
			want := storedAsk(t, service, document)
			want.markdown = strings.Replace(want.markdown, linkedYard, test.stands, 1)
			onAsk(test.change)(newRoomPeer(t, service, document, 1, typist, nil))
			settleTwiceBackTo(t, service, document, want)
		})
	}
}

func TestAnAnsweredAskGetsBackADeletedOptionUnderANewItem(t *testing.T) {
	t.Parallel()
	service, document, _ := answeredParcels(t)
	want := storedAsk(t, service, document)
	onAsk(func(ask *pmdoc.Node) {
		list := ask.Children[len(ask.Children)-1]
		list.Children = slices.Delete(list.Children, 0, 1)
	})(newRoomPeer(t, service, document, 1, typist, nil))
	settleTwiceWithANewBlock(t, service, document, want, slices.IndexFunc(want.ids, func(id string) bool { return strings.HasPrefix(id, "list_item ") }))
}

func TestAnAnsweredAsksParagraphTakesItsOldIDOnlyWhereItIsCertain(t *testing.T) {
	t.Parallel()
	twiceInTheAsk := strings.Replace(parcelsDocument, "**Both trains stop at the mill.**", "Both trains stop at the mill.", 1)
	onceElsewhere := strings.Replace(parcelsDocument, "Closing words.", "Both trains stop at the mill.", 1)
	changeWord := func(paragraph int) func(*testing.T, *Service, string) {
		return func(t *testing.T, service *Service, document string) {
			onAsk(func(ask *pmdoc.Node) { ask.Children[paragraph].Children[0].Text = "Both trains stop at the ford." })(
				newRoomPeer(t, service, document, 1, typist, nil))
		}
	}
	upload := func(pairs ...string) func(*testing.T, *Service, string) {
		return func(t *testing.T, service *Service, document string) {
			uploadVersion(t, service, document, replacing(pairs...))
		}
	}
	for name, test := range map[string]struct {
		markdown string
		change   func(t *testing.T, service *Service, document string)
		newAt    []int
	}{
		"words that stand once, uploaded":          {markdown: parcelsDocument, change: upload("**Both trains stop at the mill.**", "**Both trains stop at the ford.**")},
		"words that stand twice in the ask, typed": {markdown: twiceInTheAsk, change: changeWord(4)},
		"words that stand twice in the ask, uploaded": {
			markdown: twiceInTheAsk, change: upload("mill.\n\n- Morning", "ford.\n\n- Morning"), newAt: []int{5},
		},
		"words that stand elsewhere too, typed": {markdown: onceElsewhere, change: changeWord(3)},
		"words that stand elsewhere too, uploaded": {
			markdown: onceElsewhere, change: upload("mill.\n\n**Both", "ford.\n\n**Both"), newAt: []int{4},
		},
		"two paragraphs of the same words, one deleted and the other changed": {
			markdown: twiceInTheAsk, newAt: []int{4, 5},
			change: func(t *testing.T, service *Service, document string) {
				onAsk(func(ask *pmdoc.Node) {
					ask.Children = slices.Delete(ask.Children, 3, 4)
					ask.Children[3].Children[0].Text = "Both trains stop at the ford."
				})(newRoomPeer(t, service, document, 1, typist, nil))
			},
		},
		"two paragraphs of the same words, both changed": {
			markdown: twiceInTheAsk,
			change: func(t *testing.T, service *Service, document string) {
				onAsk(func(ask *pmdoc.Node) {
					ask.Children[3].Children[0].Text = "Both trains stop at the ford."
					ask.Children[4].Children[0].Text = "Both trains stop at the bridge."
				})(newRoomPeer(t, service, document, 1, typist, nil))
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, document, _ := answeredParcelsIn(t, test.markdown)
			before := storedAsk(t, service, document)
			test.change(t, service, document)
			if len(test.newAt) > 0 {
				settleTwiceWithANewBlock(t, service, document, before, test.newAt...)
			} else {
				settleTwiceBackTo(t, service, document, before)
			}
		})
	}
}

const (
	eveningOption  = "- Evening: Leaves at six.\n"
	taskUnderIt    = "\n  :::plan_task{#load}\n  Load the parcels.\n  :::\n"
	openAskUnderIt = "\n  :::ask{#crew urgency=\"med\" multiple=\"false\"}\n  Which crew loads them?\n  :::\n"
)

func parcelsWithUnderEvening(under string) string {
	return strings.NewReplacer(":::ask{#parcels", ":::::ask{#parcels", eveningOption+":::\n", eveningOption+under+":::::\n").Replace(parcelsDocument)
}

func requireUnderEvening(t *testing.T, service *Service, document string, want ...string) {
	t.Helper()
	if under := typedBlocksIn(optionsOf(liveTree(t, service, document)).Children[1]); !slices.Equal(under, want) {
		t.Fatalf("under the second option stand %q, want %q", under, want)
	}
}

func detached(node *pmdoc.Node, id string) *pmdoc.Node {
	for index, child := range node.Children {
		if child.ID() == id {
			node.Children = slices.Delete(node.Children, index, index+1)
			return child
		}
		if found := detached(child, id); found != nil {
			return found
		}
	}
	return nil
}

func optionsOf(tree *pmdoc.Node) *pmdoc.Node {
	ask := firstAsk(tree)
	return ask.Children[len(ask.Children)-1]
}

func typedBlocksIn(tree *pmdoc.Node) []string {
	var blocks []string
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if pmdoc.IsTypedBlock(node.Type) {
			blocks = append(blocks, node.Type+" "+node.ID())
		}
		return true
	})
	return blocks
}

func openAsksOf(t *testing.T, service *Service, document string) (blocks []string) {
	t.Helper()
	if err := service.store.Pool.QueryRow(context.Background(),
		`select coalesce(array_agg(block_id order by block_id), '{}') from asks where block_artifact_id = $1 and state = 'open'`, document).Scan(&blocks); err != nil {
		t.Fatalf("read the document's open asks: %v", err)
	}
	return blocks
}

func TestATypedBlockThatStandsElsewhereDoesNotComeBackWithItsOptionASecondTime(t *testing.T) {
	t.Parallel()
	typed := func(place func(tree, task, ask *pmdoc.Node)) func(*testing.T, *Service, string) {
		return func(t *testing.T, service *Service, document string) {
			newRoomPeer(t, service, document, 1, typist, nil).editTree(func(tree *pmdoc.Node) *pmdoc.Node {
				task, ask := detached(tree, "load"), detached(tree, "crew")
				options := optionsOf(tree)
				options.Children = options.Children[:1]
				place(tree, task, ask)
				return tree
			})
		}
	}
	atTheEnd := []string{"ask parcels", "plan_task load", "ask crew"}
	for name, move := range map[string]func(t *testing.T, service *Service, document string){
		"moved to the end by typing": typed(func(tree, task, ask *pmdoc.Node) { tree.Children = append(tree.Children, task, ask) }),
		"moved under the other option by typing": typed(func(tree, task, ask *pmdoc.Node) {
			morning := optionsOf(tree).Children[0]
			morning.Children = append(morning.Children, task, ask)
		}),
		"moved to the end by an agent's edit": func(t *testing.T, service *Service, document string) {
			if _, err := joinedApplyOps(service, document, []model.EditOp{
				{Op: "move", Block: "load", After: "Closing words."},
				{Op: "move", Block: "crew", After: "block:load"},
				{Op: "delete", Block: optionsOf(liveTree(t, service, document)).Children[1].ID()},
			}, editingSession, nil); err != nil {
				t.Fatalf("move both blocks and delete their option: %v", err)
			}
		},
		"moved to the end by an upload": func(t *testing.T, service *Service, document string) {
			uploadVersion(t, service, document, func(markdown string) string {
				before, rest, _ := strings.Cut(markdown, eveningOption)
				rest, _, _ = strings.Cut(rest, "\n\nClosing words.")
				fence := strings.LastIndex(rest, "\n") + 1
				return before + rest[fence:] + "\n\nClosing words.\n" + strings.ReplaceAll(rest[:fence], "\n  ", "\n")
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, document, _ := answeredParcelsIn(t, parcelsWithUnderEvening(taskUnderIt+openAskUnderIt))
			requireUnderEvening(t, service, document, "plan_task load", "ask crew")
			asked := blockAskOn(t, service, document, "crew").ID
			move(t, service, document)
			if moved := typedBlocksIn(liveTree(t, service, document)); !slices.Equal(moved, atTheEnd) {
				t.Fatalf("after the move the document holds %q, want %q", moved, atTheEnd)
			}
			settled := func(when string) {
				t.Helper()
				tree := persistedProofTree(t, service.store, document)
				if holds := typedBlocksIn(tree); !slices.Equal(holds, atTheEnd) {
					t.Errorf("%s the document holds %q, want each block once: %q", when, holds, atTheEnd)
				}
				if items := optionsOf(tree).Children; len(items) != 2 || pmdoc.TextContent(items[1]) != "Evening: Leaves at six." || len(items[1].Children) != 1 {
					t.Errorf("%s the ask's list holds %d options, want the second one back with its words alone", when, len(items))
				}
				if open := openAsksOf(t, service, document); !slices.Equal(open, []string{"crew"}) || blockAskOn(t, service, document, "crew").ID != asked {
					t.Errorf("%s the document's open asks stand on %q, want the one on \"crew\" as it was", when, open)
				}
			}
			settleCurrentGeneration(t, service, document)
			settled("after the settlement")
			loaded := newTestServiceOn(t, service.store)
			holdRoomsResident(t, loaded)
			typeWord(newRoomPeer(t, loaded, document, 2, typist, nil), "Closing words.", "words", "lines")
			settleCurrentGeneration(t, loaded, document)
			settled("once the room is loaded again and settled")
		})
	}
}

func TestADecidedOptionComesBackWithoutTheEmptyShellOfAMovedBlock(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		under string
		holds []string
		left  []string
	}{
		"a quote":                       {under: "\n  > :::plan_task{#load}\n  > Load the parcels.\n  > :::\n"},
		"a list of one item":            {under: "\n  - :::plan_task{#load}\n    Load the parcels.\n    :::\n"},
		"an item of a longer list":      {under: "\n  - By hand.\n  - :::plan_task{#load}\n    Load the parcels.\n    :::\n", left: []string{"bullet_list", "list_item", "paragraph By hand."}},
		"a quote with words of its own": {under: "\n  > Mind the step.\n  >\n  > :::plan_task{#load}\n  > Load the parcels.\n  > :::\n", left: []string{"blockquote", "paragraph Mind the step."}},
		"a typed block that is gone":    {under: "\n  ::::callout{#note kind=\"note\"}\n  :::plan_task{#load}\n  Load the parcels.\n  :::\n  ::::\n", holds: []string{"callout note"}, left: []string{"callout note", "paragraph "}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, document, _ := answeredParcelsIn(t, parcelsWithUnderEvening(test.under))
			requireUnderEvening(t, service, document, append(test.holds, "plan_task load")...)
			newRoomPeer(t, service, document, 1, typist, nil).editTree(func(tree *pmdoc.Node) *pmdoc.Node {
				task := detached(tree, "load")
				options := optionsOf(tree)
				options.Children = options.Children[:1]
				tree.Children = append(tree.Children, task)
				return tree
			})
			settleCurrentGeneration(t, service, document)
			tree := persistedProofTree(t, service.store, document)
			items := optionsOf(tree).Children
			if len(items) != 2 {
				t.Fatalf("the settled ask has %d options, want both", len(items))
			}
			var left []string
			for _, block := range items[1].Children[1:] {
				pmdoc.Walk(block, func(node *pmdoc.Node) bool {
					switch {
					case node.Type == "text":
					case node.Type == "paragraph":
						left = append(left, "paragraph "+pmdoc.TextContent(node))
					case pmdoc.IsTypedBlock(node.Type):
						left = append(left, node.Type+" "+node.ID())
					default:
						left = append(left, node.Type)
					}
					return true
				})
			}
			if !slices.Equal(left, test.left) {
				t.Errorf("under the option that came back stand %q, want %q", left, test.left)
			}
			if last := tree.Children[len(tree.Children)-1]; last.Type != "plan_task" || last.ID() != "load" {
				t.Errorf("the document ends with the %s %q, want the task that was moved there", last.Type, last.ID())
			}
			settleTwiceBackTo(t, service, document, storedAsk(t, service, document))
		})
	}
}

func parsedBlockOf(t *testing.T, markdown string) *pmdoc.Node {
	t.Helper()
	tree, err := parseInput(markdown)
	if err != nil {
		t.Fatal(err)
	}
	return tree.Children[0]
}

const crewAsk = ":::ask{#crew urgency=\"med\" multiple=\"false\"}\nWhich crew loads them?\n:::\n"

func typedInto(change func(tree *pmdoc.Node)) func(*testing.T, *Service, string) {
	return func(t *testing.T, service *Service, document string) {
		newRoomPeer(t, service, document, 1, typist, nil).editTree(func(tree *pmdoc.Node) *pmdoc.Node {
			change(tree)
			return tree
		})
	}
}

func uploadedInto(change func(tree *pmdoc.Node)) func(*testing.T, *Service, string) {
	return func(t *testing.T, service *Service, document string) {
		uploadVersion(t, service, document, func(string) string {
			tree := liveTree(t, service, document)
			change(tree)
			pmdoc.EnsureBlockIDs(tree)
			markdown, err := renderTree(tree)
			if err != nil {
				t.Fatal(err)
			}
			return markdown
		})
	}
}

func TestOnlyTheLineOfADecidedOptionThatStillStandsComesBack(t *testing.T) {
	t.Parallel()
	write := func(morning, evening string) func(tree *pmdoc.Node) {
		return func(tree *pmdoc.Node) {
			ask := detached(tree, "crew")
			options := optionsOf(tree).Children
			options[0].Children[0].Children[0].Text = morning
			options[0].Children = append(options[0].Children, plainParagraph("Bring the long ladder."))
			options[1].Children[0].Children[0].Text = evening
			options[1].Children = append(options[1].Children, ask)
		}
	}
	const morning, evening = "Morning: Leaves at eight from ", "Evening: Leaves at six."
	words := write("Morning: Leaves at nine from ", "Evening: Leaves at seven.")
	label := write("Noon: Leaves at eight from ", evening)
	for name, change := range map[string]func(*testing.T, *Service, string){
		"a word of each description, typed":    typedInto(words),
		"a word of each description, uploaded": uploadedInto(words),
		"the label of one, typed":              typedInto(label),
		"the label of one, uploaded":           uploadedInto(label),
		"the labels in each other's place":     typedInto(write("Evening: Leaves at eight from ", "Morning: Leaves at six.")),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, document, _ := answeredParcelsIn(t, parcelsDocument+"\n"+crewAsk)
			asked, lines := blockAskOn(t, service, document, "crew").ID, optionsOf(liveTree(t, service, document)).Children
			change(t, service, document)
			settleCurrentGeneration(t, service, document)
			items := optionsOf(persistedProofTree(t, service.store, document)).Children
			if len(items) != 2 {
				t.Fatalf("the settled ask has %d options, want two", len(items))
			}
			for index, want := range []string{morning + "platform two.", evening} {
				line := items[index].Children[0]
				if pmdoc.TextContent(line) != want || line.ID() != lines[index].Children[0].ID() || !pmdoc.StripAnchorMarks(line).Equal(pmdoc.StripAnchorMarks(lines[index].Children[0])) {
					t.Errorf("option %d reads %q in block %s, want %q with its formatting in block %s", index+1, pmdoc.TextContent(line), line.ID(), want, lines[index].Children[0].ID())
				}
			}
			if under := items[0].Children[1:]; len(under) != 1 || pmdoc.TextContent(under[0]) != "Bring the long ladder." {
				t.Errorf("under the first option stand %d blocks, want the new paragraph alone", len(under))
			}
			if under := typedBlocksIn(items[1]); !slices.Equal(under, []string{"ask crew"}) {
				t.Errorf("under the second option stand %q, want the ask that was moved there", under)
			}
			if open := openAsksOf(t, service, document); !slices.Equal(open, []string{"crew"}) || blockAskOn(t, service, document, "crew").ID != asked {
				t.Errorf("the document's open asks stand on %q, want the one on \"crew\" as it was", open)
			}
		})
	}
}

func TestAQuestionWrittenUnderADecidedOptionStaysOpenWhenTheOptionsLineChanges(t *testing.T) {
	t.Parallel()
	service, document, _ := answeredParcels(t)
	uploadVersion(t, service, document, func(markdown string) string {
		return strings.Replace(markdown, eveningOption, eveningOption+openAskUnderIt, 1)
	})
	typeWord(newRoomPeer(t, service, document, 1, typist, nil), "Evening: Leaves at six.", "six", "seven")
	settleCurrentGeneration(t, service, document)
	if markdown := storedMarkdown(t, service.store, document); !strings.Contains(markdown, eveningOption+openAskUnderIt) {
		t.Errorf("the settled document reads\n%s\nwant in it\n%s", markdown, eveningOption+openAskUnderIt)
	}
	if open := openAsksOf(t, service, document); !slices.Equal(open, []string{"crew"}) {
		t.Errorf("the document's open asks stand on %q, want the question that was written", open)
	}
}

func TestAParagraphDeletedUnderAnOptionThatAnUploadRelabelsStaysDeleted(t *testing.T) {
	t.Parallel()
	const under = "\n  Bring the long ladder.\n"
	service, document, _ := answeredParcelsIn(t, parcelsWithUnderEvening(under))
	uploadVersion(t, service, document, func(markdown string) string {
		if !strings.Contains(markdown, eveningOption+under) {
			t.Fatalf("the decided document reads\n%s\nwant in it\n%s", markdown, eveningOption+under)
		}
		return strings.Replace(markdown, eveningOption+under, "- Dusk: Leaves at six.\n", 1)
	})
	settleCurrentGeneration(t, service, document)
	if markdown := storedMarkdown(t, service.store, document); !strings.Contains(markdown, eveningOption) || strings.Contains(markdown, "ladder") {
		t.Errorf("the settled document reads\n%s\nwant the label back and the deleted paragraph gone", markdown)
	}
}

func TestAnItemWithTheDescriptionIsTheOptionBeforeOneWithItsBlockIDAlone(t *testing.T) {
	t.Parallel()
	const ladder = "\n  Bring the long ladder.\n"
	service, document, _ := answeredParcelsIn(t, parcelsWithUnderEvening(ladder+taskUnderIt))
	typedInto(func(tree *pmdoc.Node) {
		evening := optionsOf(tree).Children[1]
		entered := *evening
		entered.Attrs.BlockID = pmdoc.Attr[string]{}
		entered.Children = append([]*pmdoc.Node{plainParagraph("Dusk: Leaves at six.")}, evening.Children[1:]...)
		evening.Children = evening.Children[:1:1]
		evening.Children[0].Children = plainParagraph("Noon: Leaves at noon.").Children
		optionsOf(tree).Children = append(optionsOf(tree).Children, &entered)
	})(t, service, document)
	settleCurrentGeneration(t, service, document)
	markdown := storedMarkdown(t, service.store, document)
	if !strings.Contains(markdown, eveningOption+ladder+taskUnderIt) || strings.Count(markdown, "ladder") != 1 {
		t.Errorf("the settled document reads\n%s\nwant in it, once\n%s", markdown, eveningOption+ladder+taskUnderIt)
	}
}

func TestAQuestionThatComesBackWithItsOptionIsAskedInTheSameSettlement(t *testing.T) {
	t.Parallel()
	service, document, _ := answeredParcels(t)
	uploadVersion(t, service, document, func(markdown string) string {
		return strings.Replace(markdown, eveningOption, eveningOption+openAskUnderIt, 1)
	})
	typedInto(func(tree *pmdoc.Node) { optionsOf(tree).Children = optionsOf(tree).Children[:1] })(t, service, document)
	settleCurrentGeneration(t, service, document)
	if holds := typedBlocksIn(persistedProofTree(t, service.store, document)); !slices.Equal(holds, []string{"ask parcels", "ask crew"}) {
		t.Fatalf("the settled document holds %q, want the option back with its question", holds)
	}
	if open := openAsksOf(t, service, document); !slices.Equal(open, []string{"crew"}) {
		t.Errorf("the document's open asks stand on %q, want the question that came back", open)
	}
}

func TestWhatStandsUnderAnAddedOptionGoesToTheOptionBesideIt(t *testing.T) {
	t.Parallel()
	added := func(at int) func(tree *pmdoc.Node) {
		return func(tree *pmdoc.Node) {
			ask := detached(tree, "crew")
			noon := *optionsOf(tree).Children[1]
			noon.Attrs.BlockID = pmdoc.Attr[string]{}
			noon.Children = []*pmdoc.Node{plainParagraph("Noon: Leaves at noon."), plainParagraph("Bring the long ladder."), ask}
			optionsOf(tree).Children = slices.Insert(optionsOf(tree).Children, at, &noon)
		}
	}
	enter := func(typed, first, second string) func(tree *pmdoc.Node) {
		return func(tree *pmdoc.Node) {
			options := optionsOf(tree)
			evening := options.Children[1]
			entered := *evening
			entered.Attrs.BlockID = pmdoc.Attr[string]{}
			entered.Children = append([]*pmdoc.Node{plainParagraph(second)}, evening.Children[1:]...)
			evening.Children = evening.Children[:1:1]
			evening.Children[0].Children = plainParagraph(typed + first).Children
			options.Children = append(options.Children, &entered)
		}
	}
	const atTheEnd = parcelsDocument + "\n" + crewAsk
	withBoth := parcelsWithUnderEvening(taskUnderIt + openAskUnderIt)
	for name, test := range map[string]struct {
		markdown string
		change   func(*testing.T, *Service, string)
		option   int
		want     []string
	}{
		"between two options, typed":    {markdown: atTheEnd, change: typedInto(added(1)), option: 0, want: []string{"paragraph Bring the long ladder.", "ask crew"}},
		"between two options, uploaded": {markdown: atTheEnd, change: uploadedInto(added(1)), option: 0, want: []string{"paragraph Bring the long ladder.", "ask crew"}},
		"before the first, typed":       {markdown: atTheEnd, change: typedInto(added(0)), option: 0, want: []string{"paragraph Bring the long ladder.", "ask crew"}},
		"after the last, uploaded":      {markdown: atTheEnd, change: uploadedInto(added(2)), option: 1, want: []string{"paragraph Bring the long ladder.", "ask crew"}},
		"Enter in the middle of a line": {markdown: withBoth, change: typedInto(enter("", "Evening: Leaves", " at six.")), option: 1, want: []string{"plan_task load", "ask crew"}},
		"Enter at the start of a line, and words typed there": {
			markdown: withBoth, change: typedInto(enter("Noon: Leaves at noon.", "", "Evening: Leaves at six.")), option: 1, want: []string{"plan_task load", "ask crew"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, document, _ := answeredParcelsIn(t, test.markdown)
			if test.markdown == withBoth {
				requireUnderEvening(t, service, document, test.want...)
			}
			asked := blockAskOn(t, service, document, "crew").ID
			blockID := anchorOn(t, service, document, MarkComment, "loads", 0)
			test.change(t, service, document)
			settleCurrentGeneration(t, service, document)
			tree := persistedProofTree(t, service.store, document)
			var lines []string
			for index, item := range optionsOf(tree).Children {
				lines = append(lines, pmdoc.TextContent(item.Children[0]))
				var under []string
				for _, block := range item.Children[1:] {
					if block.Type == "paragraph" {
						under = append(under, "paragraph "+pmdoc.TextContent(block))
						continue
					}
					under = append(under, block.Type+" "+block.ID())
				}
				if want := map[int][]string{test.option: test.want}[index]; !slices.Equal(under, want) {
					t.Errorf("under option %d stand %q, want %q", index+1, under, want)
				}
			}
			if want := []string{"Morning: Leaves at eight from platform two.", "Evening: Leaves at six."}; !slices.Equal(lines, want) {
				t.Errorf("the settled ask offers %q, want %q", lines, want)
			}
			if open := openAsksOf(t, service, document); !slices.Equal(open, []string{"crew"}) || blockAskOn(t, service, document, "crew").ID != asked {
				t.Errorf("the document's open asks stand on %q, want the one on \"crew\" as it was", open)
			}
			key := pmdoc.MarkRef{Type: string(MarkComment), ID: anchorRowID}
			if found := pmdoc.FindMarks(tree, []pmdoc.MarkRef{key})[key]; found.Quote != "loads" {
				t.Errorf("the comment stands on %q, want it on its word", found.Quote)
			}
			requireAnchorRow(t, service, MarkComment, "loads", blockID, false)
		})
	}
}

func TestWhatStandsUnderAnOptionAddedToAnAskWithoutOptionsGoesBehindTheAsk(t *testing.T) {
	t.Parallel()
	service, document, _ := answeredParcelsIn(t, strings.Replace(crewAsk, "#crew", "#parcels", 1)+"\n"+crewAsk+"\nClosing words.\n")
	typedInto(func(tree *pmdoc.Node) {
		list := parsedBlockOf(t, "- At night.\n")
		list.Children[0].Children = append(list.Children[0].Children, plainParagraph("Bring the long ladder."), detached(tree, "crew"), parsedBlockOf(t, strings.Replace(crewAsk, "#crew", "#late", 1)))
		firstAsk(tree).Children = append(firstAsk(tree).Children, list)
	})(t, service, document)
	settleCurrentGeneration(t, service, document)
	tree := persistedProofTree(t, service.store, document)
	var holds []string
	for _, block := range tree.Children {
		if block.Type == "paragraph" {
			holds = append(holds, pmdoc.TextContent(block))
			continue
		}
		holds = append(holds, block.Type+" "+block.ID())
	}
	if want := []string{"ask parcels", "Bring the long ladder.", "ask crew", "ask late", "Closing words."}; !slices.Equal(holds, want) || len(typedBlocksIn(tree)) != 3 {
		t.Fatalf("the settled document holds %q, want %q", holds, want)
	}
	if open := openAsksOf(t, service, document); !slices.Equal(open, []string{"crew", "late"}) {
		t.Errorf("the document's open asks stand on %q, want both questions", open)
	}
}

func TestAnOpenAskThatBecomesADecisionUnderItsOwnIDIsRetracted(t *testing.T) {
	t.Parallel()
	service, document, _ := answeredParcelsIn(t, parcelsDocument+"\n"+crewAsk)
	if open := openAsksOf(t, service, document); !slices.Equal(open, []string{"crew"}) {
		t.Fatalf("the document's open asks stand on %q, want \"crew\"", open)
	}
	typedInto(func(tree *pmdoc.Node) {
		tree.Children[len(tree.Children)-1] = parsedBlockOf(t, ":::decision{#crew}\nThe night crew loads them.\n:::\n")
	})(t, service, document)
	settleCurrentGeneration(t, service, document)
	if holds := typedBlocksIn(persistedProofTree(t, service.store, document)); !slices.Equal(holds, []string{"ask parcels", "decision crew"}) {
		t.Fatalf("the settled document holds %q, want the decision in the question's place", holds)
	}
	if ask := blockAskOn(t, service, document, "crew"); !settlementRetracted(ask) {
		t.Errorf("the ask is %s with the resolution %+v, want the settlement's retraction", ask.State, ask.Resolution)
	}
}

func settleOnceWithAnEditBeforeItsWrite(t *testing.T, service *Service, document string, edit func(tree *pmdoc.Node)) {
	t.Helper()
	delay := testServiceDeps(service.store).Settle
	var edited atomic.Bool
	service.afterSettleReconcile = func(room string) {
		if room == document && edited.CompareAndSwap(false, true) {
			service.settle = delay
			editAsPeer(t, service, document, func(tree *pmdoc.Node) *pmdoc.Node {
				edit(tree)
				pmdoc.EnsureBlockIDs(tree)
				return tree
			})
		}
	}
	settleCurrentGeneration(t, service, document)
	if !edited.Load() {
		t.Fatal("the settlement never reached the window between its read and its write")
	}
}

func TestAnEditBetweenASettlementsReadAndItsWriteLosesAndDoublesNothing(t *testing.T) {
	t.Parallel()
	changeTheLine := func(tree *pmdoc.Node) {
		optionsOf(tree).Children[1].Children[0].Children[0].Text = "Evening: Leaves at seven."
	}
	for name, test := range map[string]struct {
		before, between func(tree *pmdoc.Node)
		evening         []string
		reads           string
		comment         string
	}{
		"the paragraph beside the changed one, on which a comment stands, gets a word": {
			before: func(tree *pmdoc.Node) {
				question := firstAsk(tree).Children[0].Children
				last := question[len(question)-1]
				last.Text = strings.Replace(last.Text, "which train", "which cart", 1)
			},
			between: func(tree *pmdoc.Node) {
				second := firstAsk(tree).Children[1].Children
				second[len(second)-1].Text = " today."
			},
			evening: []string{"plan_task load", "ask crew"}, reads: "which train carries the parcels?", comment: "before you answer",
		},
		"the option whose line changed is deleted": {
			before:  changeTheLine,
			between: func(tree *pmdoc.Node) { optionsOf(tree).Children = optionsOf(tree).Children[:1] },
			evening: []string{"plan_task load", "ask crew"}, reads: eveningOption,
		},
		"what stood under a deleted option is put back elsewhere": {
			before: func(tree *pmdoc.Node) { optionsOf(tree).Children = optionsOf(tree).Children[:1] },
			between: func(tree *pmdoc.Node) {
				under := parsedBlockOf(t, parcelsWithUnderEvening(taskUnderIt + openAskUnderIt)[len("Context\n\n"):])
				tree.Children = append(tree.Children, detached(under, "load"), detached(under, "crew"))
			},
			reads: eveningOption,
		},
		"a second list is added to the ask": {
			before: changeTheLine,
			between: func(tree *pmdoc.Node) {
				firstAsk(tree).Children = append(firstAsk(tree).Children, parsedBlockOf(t, "- At night: Leaves at ten.\n"))
			},
			evening: []string{"plan_task load", "ask crew"}, reads: "At night: Leaves at ten.",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, document, _ := answeredParcelsIn(t, parcelsWithUnderEvening(taskUnderIt+openAskUnderIt))
			requireUnderEvening(t, service, document, "plan_task load", "ask crew")
			blockID := ""
			if test.comment != "" {
				blockID = anchorOn(t, service, document, MarkComment, test.comment, 0)
			}
			service.settle = time.Hour
			typedInto(test.before)(t, service, document)
			settleOnceWithAnEditBeforeItsWrite(t, service, document, test.between)
			testwait.Until(t, "the settlement that the edit owes to leave each block once, in its place, and asked", func() (string, bool) {
				tree, markdown := persistedProofTree(t, service.store, document), storedMarkdown(t, service.store, document)
				options, open := listItems(askBlockLists(firstAsk(tree))), openAsksOf(t, service, document)
				if len(options) < 2 {
					return "one option alone", false
				}
				under := typedBlocksIn(options[1])
				settled := slices.Equal(typedBlocksIn(tree), []string{"ask parcels", "plan_task load", "ask crew"}) &&
					slices.Equal(under, test.evening) && strings.Contains(markdown, test.reads) && slices.Equal(open, []string{"crew"})
				return fmt.Sprintf("open asks on %q, under the second option %q, and the text\n%s", open, under, markdown), settled
			})
			if test.comment != "" {
				requireAnchorRow(t, service, MarkComment, test.comment, blockID, false)
			}
		})
	}
}

func TestAnOptionThatOnlyItsBlockIDTellsKeepsNothingFromComingBack(t *testing.T) {
	t.Parallel()
	const red, ladder = "- Red\n", "\n  Bring the long ladder.\n"
	enterAndDelete := func(tree *pmdoc.Node) {
		optionsOf(tree).Children[1].Children = []*pmdoc.Node{withChildren(optionsOf(tree).Children[1].Children[0], plainParagraph("Noon: Leaves at noon.").Children)}
	}
	rename := func(tree *pmdoc.Node) {
		optionsOf(tree).Children[1].Children[0].Children = plainParagraph("Rot").Children
	}
	for name, change := range map[string]func(tree *pmdoc.Node){
		"Enter at its start, words typed there, and the option deleted": enterAndDelete,
		"another label, and all under it as it was":                     rename,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, document, _ := answeredParcelsIn(t, strings.Replace(parcelsWithUnderEvening(ladder+taskUnderIt), eveningOption, red, 1))
			requireUnderEvening(t, service, document, "plan_task load")
			typedInto(change)(t, service, document)
			settleCurrentGeneration(t, service, document)
			markdown := storedMarkdown(t, service.store, document)
			if !strings.Contains(markdown, red+ladder+taskUnderIt) || strings.Count(markdown, "ladder") != 1 || strings.Count(markdown, "#load") != 1 {
				t.Errorf("the settled document reads\n%s\nwant in it, once\n%s", markdown, red+ladder+taskUnderIt)
			}
		})
	}
}

func TestThePlainWordsComeBackWithEachQuestionUnderAnOptionOnce(t *testing.T) {
	t.Parallel()
	service, document := newTestService(t)
	twins := strings.Replace(parcelsWithUnderEvening(openAskUnderIt), "- Morning: Leaves at eight from [platform two](https://trains.example/platforms).\n", eveningOption, 1)
	ask := openParcels(t, service, document, twins)
	decideParcels(t, service, document, false)
	settleCurrentGeneration(t, service, document)
	if _, err := service.store.Pool.Exec(context.Background(), `update asks set question = replace(question, 'which train', 'which cart') where id = $1`, ask); err != nil {
		t.Fatalf("change the ask's row: %v", err)
	}
	typeWord(newRoomPeer(t, service, document, 1, typist, nil), "Closing words.", "words", "lines")
	settleCurrentGeneration(t, service, document)
	if markdown := storedMarkdown(t, service.store, document); !strings.Contains(markdown, "which cart") || !strings.Contains(markdown, "Closing lines.") {
		t.Errorf("the settled document reads\n%s\nwant the decided words and the typing", markdown)
	}
	if holds := typedBlocksIn(persistedProofTree(t, service.store, document)); !slices.Equal(holds, []string{"ask parcels", "ask crew"}) {
		t.Errorf("the settled document holds %q, want each block once", holds)
	}
}

func TestATaskUnderAnUncertainOptionComesBackBesideANewOneOfTheSameWords(t *testing.T) {
	t.Parallel()
	service, document, _ := answeredParcelsIn(t, parcelsWithUnderEvening(taskUnderIt))
	uploadVersion(t, service, document, func(markdown string) string {
		return strings.NewReplacer(eveningOption, "- Dusk: Nobody rides after ten tonight.\n", "#load", "#reload").Replace(markdown)
	})
	settleCurrentGeneration(t, service, document)
	if holds := typedBlocksIn(persistedProofTree(t, service.store, document)); !slices.Equal(holds, []string{"ask parcels", "plan_task load", "plan_task reload"}) {
		t.Errorf("the settled document holds %q, want the old task and the new one", holds)
	}
}

func TestAListOfOptionsThatWasDeletedWholeComesBackUnderItsID(t *testing.T) {
	t.Parallel()
	service, document, _ := answeredParcels(t)
	want := optionsOf(liveTree(t, service, document)).ID()
	typedInto(func(tree *pmdoc.Node) {
		ask := firstAsk(tree)
		ask.Children = ask.Children[:len(ask.Children)-1]
	})(t, service, document)
	settleCurrentGeneration(t, service, document)
	if got := optionsOf(persistedProofTree(t, service.store, document)).ID(); got != want {
		t.Errorf("the list came back as %s, want %s", got, want)
	}
}

func TestAnAnsweredAskThatAnOlderReleaseRetractedGetsItsWordsBackAtOnce(t *testing.T) {
	t.Parallel()
	service, document, ask := answeredParcels(t)
	want := storedAsk(t, service, document)
	resolution, err := json.Marshal(model.AskResolution{Kind: "retracted", Reason: asks.SettlementRetractionReason + " 2", Actor: SettlementActor, At: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.store.Pool.Exec(context.Background(), `update asks set state = 'resolved', answer = null, resolution = $2 where id = $1`, ask, resolution); err != nil {
		t.Fatalf("retract the ask as an older release did: %v", err)
	}
	typeWord(newRoomPeer(t, service, document, 1, typist, nil), "Evening: Leaves at six.", "six", "seven")
	settleCurrentGeneration(t, service, document)
	requireAskContent(t, "the ask that is answered again", storedAsk(t, service, document), want)
	if state := blockAskOn(t, service, document, "parcels").State; state != "answered" {
		t.Errorf("the ask is %s, want it answered again", state)
	}
}

func TestADecidedAskThatComesBackWithAnOptionGetsItsOwnDecidedWords(t *testing.T) {
	t.Parallel()
	service, document, _ := answeredParcelsIn(t, parcelsWithUnderEvening(openAskUnderIt))
	crew := blockAskOn(t, service, document, "crew")
	if err := closeSource(context.Background(), service, document, "crew", crew, &model.AskAnswer{User: "alice", Selected: []string{}, Text: new("The night crew."), At: time.Now().UTC()}, nil); err != nil {
		t.Fatal(err)
	}
	settleCurrentGeneration(t, service, document)
	service.settle = time.Hour
	if _, err := service.store.Pool.Exec(context.Background(), `update asks set question = 'Which team loads them?' where id = $1`, crew.ID); err != nil {
		t.Fatalf("change the row of the ask under the option: %v", err)
	}
	typedInto(func(tree *pmdoc.Node) { optionsOf(tree).Children = optionsOf(tree).Children[:1] })(t, service, document)
	settleCurrentGeneration(t, service, document)
	want := eveningOption + strings.Replace(openAskUnderIt, "Which crew", "Which team", 1)
	room, err := renderTree(liveTree(t, service, document))
	if err != nil {
		t.Fatal(err)
	}
	for what, markdown := range map[string]string{"the stored version": storedMarkdown(t, service.store, document), "the room": room} {
		if !strings.Contains(markdown, "- Evening: Leaves at six.") || !strings.Contains(markdown, "Which team loads them?") {
			t.Errorf("%s reads\n%s\nwant in it, after one settlement\n%s", what, markdown, want)
		}
	}
}

func TestAnAskWithAReadingThatHasNoAnswerGetsNothingBack(t *testing.T) {
	t.Parallel()
	service, document := newTestService(t)
	openParcels(t, service, document, parcelsDocument)
	decideParcels(t, service, document, false)
	settleCurrentGeneration(t, service, document)
	typedInto(func(tree *pmdoc.Node) {
		withReading := parsedBlockOf(t, "::::ask{#other urgency=\"med\" multiple=\"false\"}\nWhich?\n\n:::reading{#r1}\nThe agent reads it as six.\n:::\n::::\n")
		optionsOf(tree).Children[1].Children[0].Children[0].Text = "Evening: Leaves at seven."
		firstAsk(tree).Children = append(firstAsk(tree).Children, detached(withReading, "r1"))
	})(t, service, document)
	settleCurrentGeneration(t, service, document)
	if markdown := storedMarkdown(t, service.store, document); !strings.Contains(markdown, "Evening: Leaves at seven.") {
		t.Errorf("the settled document reads\n%s\nwant the ask as it was left", markdown)
	}
}

func TestAnAskUnderADecidedOptionStaysAsItIsWhereTheOptionComesBack(t *testing.T) {
	t.Parallel()
	for name, answered := range map[string]bool{"open": false, "answered": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, document, _ := answeredParcelsIn(t, parcelsWithUnderEvening(openAskUnderIt))
			requireUnderEvening(t, service, document, "ask crew")
			if answered {
				if err := closeSource(context.Background(), service, document, "crew", blockAskOn(t, service, document, "crew"), &model.AskAnswer{User: "alice", Selected: []string{}, Text: new("The night crew."), At: time.Now().UTC()}, nil); err != nil {
					t.Fatal(err)
				}
				settleCurrentGeneration(t, service, document)
			}
			before, state := storedAsk(t, service, document), blockAskOn(t, service, document, "crew").State
			since := eventCount(t, service)
			onAsk(func(ask *pmdoc.Node) {
				options := ask.Children[len(ask.Children)-1]
				options.Children = options.Children[:1]
			})(newRoomPeer(t, service, document, 1, typist, nil))
			settleCurrentGeneration(t, service, document)
			if after := blockAskOn(t, service, document, "crew").State; after != state {
				t.Errorf("the ask under the option is %s after the settlement, want it %s as before", after, state)
			}
			if after := storedAsk(t, service, document); after.markdown != before.markdown {
				t.Errorf("the settled ask reads\n%s\nwant\n%s", after.markdown, before.markdown)
			}
			var settled int
			if err := service.store.Pool.QueryRow(context.Background(),
				`select count(*) from events where id > (select id from events order by id offset $1 - 1 limit 1) and type like 'ask.%'`, since).Scan(&settled); err != nil {
				t.Fatalf("count the settlement's ask events: %v", err)
			}
			if settled != 0 {
				t.Errorf("the settlement wrote %d events of asks, want none", settled)
			}
		})
	}
}

//nolint:paralleltest // its run alone counts allocations with testing.AllocsPerRun, which panics during a parallel test.
func TestPairingTheParagraphsOfADecidedAskCopiesEachOnce(t *testing.T) {
	paragraphs := func(count int, mark string) []*pmdoc.Node {
		alike := make([]*pmdoc.Node, count)
		for index := range alike {
			alike[index] = plainParagraph("x")
			alike[index].Children[0].Marks = []pmdoc.Mark{{Type: mark}}
		}
		return alike
	}
	allocated := func(count int) float64 {
		held, whole := paragraphs(count, "emphasis"), paragraphs(count, "strong")
		return testing.AllocsPerRun(1, func() { heldOrWhole(held, whole) })
	}
	if few, many := allocated(100), allocated(400); many > 6*few {
		t.Errorf("pairing 100 paragraphs with 100 allocates %v times, and 400 with 400 %v times, want about four times as many", few, many)
	}
}

func TestAnAnsweredAskKeepsABoldSetJustBeforeAWordOfAnotherParagraphComesBack(t *testing.T) {
	t.Parallel()
	service, document, _ := answeredParcels(t)
	before := storedAsk(t, service, document)
	peer := newRoomPeer(t, service, document, 1, typist, nil)
	onAsk(func(ask *pmdoc.Node) {
		first := ask.Children[0]
		head, tail, _ := strings.Cut(first.Children[1].Text, "parcels")
		first.Children = []*pmdoc.Node{
			first.Children[0],
			{Type: "text", Text: head},
			{Type: "text", Text: "parcels", Marks: first.Children[0].Marks},
			{Type: "text", Text: tail},
		}
	})(peer)
	typeWord(peer, "Run ", "first", "last")
	want := before
	want.markdown = strings.Replace(before.markdown, "carries the parcels?", "carries the **parcels**?", 1)
	settleTwiceBackTo(t, service, document, want)
}

func uploadVersion(t *testing.T, service *Service, document string, change func(markdown string) string) {
	t.Helper()
	text, err := service.Text(context.Background(), document)
	if err != nil {
		t.Fatal(err)
	}
	changed := change(text)
	if changed == text {
		t.Fatalf("the upload changes nothing in\n%s", text)
	}
	precondition := liveDocumentToken(t, service, document)
	if err := joinedWrite(service, func(ctx context.Context) error {
		_, err := WriteDocumentText(ctx, service, document, changed, editingSession, nil, false, precondition)
		return err
	}); err != nil {
		t.Fatalf("upload the changed document: %v", err)
	}
}

func replacing(pairs ...string) func(string) string { return strings.NewReplacer(pairs...).Replace }

func TestAnAnsweredAskGetsBackWhatUploadsTook(t *testing.T) {
	t.Parallel()
	first := replacing("before you answer", "after you answer", "at eight", "at nine", "**Decision:**", "Read this first.\n\n**Decision:**")
	for name, uploads := range map[string][]func(string) string{
		"one upload":              {first},
		"two before a settlement": {first, replacing("Closing words.", "Closing words, changed.", "which train", "which cart")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, document, _ := answeredParcels(t)
			before := storedAsk(t, service, document)
			for _, change := range uploads {
				uploadVersion(t, service, document, change)
			}
			settleTwiceBackTo(t, service, document, before)
		})
	}
}

func TestAnAskAnsweredOverUnsettledTypingGetsItsDecidedWordsBackWithTheirMarks(t *testing.T) {
	t.Parallel()
	service, document := newTestService(t)
	openParcels(t, service, document, parcelsDocument)
	opened := storedAsk(t, service, document)
	typeWord(newRoomPeer(t, service, document, 1, typist, nil), " before you answer", "before", "after")
	decideParcels(t, service, document, true)
	settleCurrentGeneration(t, service, document)
	settled := storedAsk(t, service, document)
	_, openedBody, _ := strings.Cut(opened.markdown, "\n")
	opener, settledBody, _ := strings.Cut(settled.markdown, "\n")
	if !strings.Contains(opener, `state="answered"`) {
		t.Fatalf("the settled ask opens %q, want it answered", opener)
	}
	requireAskContent(t, "the answered ask", askContent{markdown: settledBody, ids: settled.ids}, askContent{markdown: openedBody, ids: opened.ids})
}

func TestAnAnsweredAskWhoseDecidedWordsNoVersionHoldsGetsThemPlain(t *testing.T) {
	t.Parallel()
	service, document, ask := answeredParcels(t)
	before := storedAsk(t, service, document)
	if _, err := service.store.Pool.Exec(context.Background(), `update asks set question = replace(question, 'which train', 'which cart') where id = $1`, ask); err != nil {
		t.Fatalf("change the ask's row: %v", err)
	}
	typeWord(newRoomPeer(t, service, document, 1, typist, nil), "Closing words.", "words", "lines")
	want := before
	want.markdown = strings.Replace(before.markdown, "**Decision:** which train", "Decision: which cart", 1)
	settleTwiceWithANewBlock(t, service, document, want, 1)
	if markdown := storedMarkdown(t, service.store, document); !strings.Contains(markdown, "Closing lines.") {
		t.Errorf("the settled document reads\n%s\nwant the typing outside the ask kept", markdown)
	}
}

func TestAnAnsweredAskTakesItsMarksFromTheTenNewestVersionsAlone(t *testing.T) {
	t.Parallel()
	for name, uploads := range map[string]int{"the tenth reads as decided": 9, "the eleventh reads as decided": 10} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, document, _ := answeredParcels(t)
			before, decidedAt := storedAsk(t, service, document), latestVersionNumber(t, service, document)
			word := "first"
			for upload := range uploads {
				next := fmt.Sprintf("at %d", upload)
				uploadVersion(t, service, document, replacing("Run `parcels --count` "+word+".", "Run `parcels --count` "+next+"."))
				word = next
			}
			if newest := latestVersionNumber(t, service, document); newest != decidedAt+uploads {
				t.Fatalf("the uploads left version %d, want %d", newest, decidedAt+uploads)
			}
			if uploads == 10 {
				want := before
				want.markdown = strings.Replace(before.markdown, "`parcels --count`", "parcels --count", 1)
				settleTwiceWithANewBlock(t, service, document, want, 3)
				return
			}
			settleTwiceBackTo(t, service, document, before)
		})
	}
}

func TestAnAnsweredAskNobodyCanReadGetsItsWordsBackOnceItReadsAgain(t *testing.T) {
	t.Parallel()
	service, document, _ := answeredParcels(t)
	before := storedAsk(t, service, document)
	peer := newRoomPeer(t, service, document, 1, typist, nil)
	onAsk(func(ask *pmdoc.Node) { ask.Children = ask.Children[len(ask.Children)-1:] })(peer)
	settleCurrentGeneration(t, service, document)
	if _, marked := firstAsk(liveTree(t, service, document)).Attrs.Block["invalid"]; !marked {
		t.Fatal("the ask without a question is not marked unreadable")
	}
	if unread := storedAsk(t, service, document); strings.Contains(unread.markdown, "parcels?") {
		t.Fatalf("the ask without a question settled as\n%s\nwant nothing put back", unread.markdown)
	}
	peer.sync()
	onAsk(func(ask *pmdoc.Node) { ask.Children = slices.Insert(ask.Children, 0, plainParagraph("Which one?")) })(peer)
	settleTwiceBackTo(t, service, document, before)
}

func TestAnAnsweredAskGetsBackAPictureThatStandsAloneInItsParagraph(t *testing.T) {
	t.Parallel()
	markdown := strings.Replace(parcelsDocument, "See the [timetable]", "![the yard](https://trains.example/yard.png)\n\nSee the [timetable]", 1)
	for name, change := range map[string]func(peer *roomPeer){
		"a word of another paragraph": func(peer *roomPeer) { typeWord(peer, "Run ", "first", "last") },
		"the picture deleted":         onAsk(func(ask *pmdoc.Node) { ask.Children = slices.Delete(ask.Children, 1, 2) }),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, document, _ := answeredParcelsIn(t, markdown)
			before := storedAsk(t, service, document)
			change(newRoomPeer(t, service, document, 1, typist, nil))
			settleTwiceBackTo(t, service, document, before)
		})
	}
}

func (t *statementTracer) sentSince(since int, holding string) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	count := 0
	for _, trip := range t.trips[since:] {
		for _, statement := range trip.statements {
			if strings.Contains(statement.sql, holding) {
				count++
			}
		}
	}
	return count
}

const earlierVersionRead = "v.artifact_id = $1::uuid and v.number = $2"

func TestOnlyAChangedDecidedAskReadsAnEarlierVersion(t *testing.T) {
	t.Parallel()
	const blockIDs = "from document_block_history b"
	tracer := &statementTracer{}
	database := storetest.TracedStore(t, storetest.Open(t), tracer)
	document := createDocument(t, database, "# First")
	service := newTestServiceOn(t, database)
	openParcels(t, service, document, parcelsDocument)
	decideParcels(t, service, document, true)
	settleCurrentGeneration(t, service, document)

	reads := func(what string, act func(), want map[string]int) {
		t.Helper()
		since := tracer.mark()
		act()
		for holding, count := range want {
			if sent := tracer.sentSince(since, holding); sent != count {
				t.Errorf("%s sent %d statements holding %q, want %d", what, sent, holding, count)
			}
		}
		t.Logf("%s sent %d statements", what, tracer.sentSince(since, ""))
	}
	edit := func(find, with string) func() {
		return func() {
			if _, err := joinedApplyOps(service, document, []model.EditOp{{Op: "replace", Find: find, With: with}}, editingSession, nil); err != nil {
				t.Fatalf("replace %q: %v", find, err)
			}
		}
	}
	settle := func() { settleCurrentGeneration(t, service, document) }
	none := map[string]int{blockIDs: 0, earlierVersionRead: 0}
	reads("an edit beside the answered ask", edit("Closing words.", "Closing lines."), none)
	reads("the settlement of that edit", settle, none)
	reads("an edit of the ask's formatting", edit("carries", "**carries**"), none)
	reads("the settlement of the formatting", settle, none)
	peer := newRoomPeer(t, service, document, 1, typist, nil)
	reads("the settlement of a typed word", func() {
		typeWord(peer, " before you answer", "before", "after")
		settle()
	}, map[string]int{blockIDs: 1, earlierVersionRead: 0})
	reads("the settlement of an upload", func() {
		uploadVersion(t, service, document, replacing("before you answer", "after you answer"))
		settle()
	}, map[string]int{blockIDs: 1, earlierVersionRead: 1})
}

func TestAnAnsweredAskWhoseDecidedWordsNoBlockCanHoldReadsNoEarlierVersionAgain(t *testing.T) {
	t.Parallel()
	tracer := &statementTracer{}
	database := storetest.TracedStore(t, storetest.Open(t), tracer)
	document := createDocument(t, database, "# First")
	service := newTestServiceOn(t, database)
	ask := openParcels(t, service, document, parcelsDocument)
	decideParcels(t, service, document, true)
	settleCurrentGeneration(t, service, document)
	before := storedAsk(t, service, document)
	if _, err := database.Pool.Exec(context.Background(), `update asks set question = $2 where id = $1`, ask, "Which train?\n\n\n\nWhich cart?"); err != nil {
		t.Fatalf("change the ask's row: %v", err)
	}
	since := tracer.mark()
	settleCurrentGeneration(t, service, document)
	if tracer.sentSince(since, earlierVersionRead) == 0 {
		t.Fatalf("the first settlement sent no statement holding %q, so none in the second proves nothing", earlierVersionRead)
	}
	typeWord(newRoomPeer(t, service, document, 1, typist, nil), "Closing words.", "words", "lines")
	since = tracer.mark()
	settleCurrentGeneration(t, service, document)
	if sent := tracer.sentSince(since, earlierVersionRead); sent != 0 {
		t.Errorf("the second settlement read %d earlier versions, want none", sent)
	}
	requireAskContent(t, "the ask whose decided words no block can hold", storedAsk(t, service, document), before)
	if markdown := storedMarkdown(t, database, document); !strings.Contains(markdown, "Closing lines.") {
		t.Errorf("the settled document reads\n%s\nwant the typing outside the ask kept", markdown)
	}
}
