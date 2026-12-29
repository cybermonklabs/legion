package docs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygws "github.com/reearth/ygo/provider/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const formattingRun = "xxxxy"

var markOn = map[string]any{}

var formattingMarks = []string{"strong", "emphasis", "strike_through"}

var formattingWords = strings.Fields("one two three alpha beta gamma")

// TestRenderReuseAReplicaReplaysTheRoomsFormattingExactly holds that a copy replaying the room's
// commits (newDocumentCopy) carries exactly the formatting the room committed, under writes of both
// kinds: the room's own local transactions, which it never cleans up after, and its browsers'
// updates, which it does.
func TestRenderReuseAReplicaReplaysTheRoomsFormattingExactly(t *testing.T) {
	t.Parallel()
	seeds, steps := []uint64{1, 2, 3, 4}, 160
	if raceEnabled || testing.Short() {
		seeds, steps = []uint64{1, 2}, 60
	}
	t.Run("a plain run between two marked ones", testAReplicaKeepsARunTheRoomLeftPlain)
	t.Run("local writes and browser edits interleaved", func(t *testing.T) {
		testAReplicaReplaysInterleavedFormatting(t, seeds, steps)
	})
}

func testAReplicaKeepsARunTheRoomLeftPlain(t *testing.T) {
	service, artifactID, sh, live, rendering := newFormattingRoom(t)

	writeInRoom(t, service, artifactID, "unitalicise the tail", serviceWrite, func(fragment *crdt.YXmlFragment) func(*crdt.Transaction) {
		text := xmlTextWithPrefix(t, fragment, formattingRun)
		return func(txn *crdt.Transaction) {
			text.Format(txn, 2, 3, crdt.Attributes{"emphasis": nil})
		}
	})
	shadowHoldsTheRoom(t, sh, live, rendering, "the tail lost its italics")

	writeInRoom(t, service, artifactID, "insert a bold character", serviceWrite, func(fragment *crdt.YXmlFragment) func(*crdt.Transaction) {
		text := xmlTextWithPrefix(t, fragment, formattingRun)
		return func(txn *crdt.Transaction) {
			text.Insert(txn, 0, "x", crdt.Attributes{"strong": markOn})
		}
	})
	shadowHoldsTheRoom(t, sh, live, rendering, "a bold character was inserted")

	writeInRoom(t, service, artifactID, "delete the character after it", serviceWrite, func(fragment *crdt.YXmlFragment) func(*crdt.Transaction) {
		text := xmlTextWithPrefix(t, fragment, "x")
		return func(txn *crdt.Transaction) { text.Delete(txn, 1, 1) }
	})
	shadowHoldsTheRoom(t, sh, live, rendering, "the character after it was deleted")

	writeInRoom(t, service, artifactID, "unmark the second character", serviceWrite, func(fragment *crdt.YXmlFragment) func(*crdt.Transaction) {
		text := xmlTextWithPrefix(t, fragment, "x")
		return func(txn *crdt.Transaction) {
			text.Format(txn, 1, 1, crdt.Attributes{"strong": nil, "emphasis": nil})
		}
	})
	shadowHoldsTheRoom(t, sh, live, rendering, "the second character was unmarked")

	const want = `"x"+strong=map[] "x" "xxy"+strong=map[marker:*] `
	if got := textRuns(roomText(t, live, "x")); got != want {
		t.Fatalf("the room's run is %s, and the review's shape is %s", got, want)
	}
	waitForLandedAppends(t, service, artifactID)
	sh.check(t)
}

func testAReplicaReplaysInterleavedFormatting(t *testing.T, seeds []uint64, steps int) {
	for _, seed := range seeds {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) { formattingRound(t, seed, steps) })
	}
}

func formattingRound(t *testing.T, seed uint64, steps int) {
	t.Helper()
	service, artifactID, sh, live, rendering := newFormattingRoom(t)
	bob := newRoomPeer(t, service, artifactID, 2, reuseBob, nil)
	rng := rand.New(rand.NewPCG(644, seed))
	word := func() string { return formattingWords[rng.IntN(len(formattingWords))] }
	flipped := func(text *crdt.YXmlText, index int) crdt.Attributes {
		mark := formattingMarks[rng.IntN(len(formattingMarks))]
		if _, held := marksAt(text, index)[mark]; held {
			return crdt.Attributes{mark: nil}
		}
		return crdt.Attributes{mark: markOn}
	}
	textOp := func(text *crdt.YXmlText) (string, func(txn *crdt.Transaction)) {
		length := text.Len()
		switch rng.IntN(5) {
		case 0, 1:
			at := rng.IntN(length + 1)
			var typed crdt.Attributes
			if rng.IntN(2) == 0 {
				typed = flipped(text, at)
			}
			return "type", func(txn *crdt.Transaction) { text.Insert(txn, at, word(), typed) }
		case 2:
			if length < 4 {
				return "", nil
			}
			at := rng.IntN(length - 3)
			run := 1 + rng.IntN(min(4, length-at))
			marks := flipped(text, at)
			return "format", func(txn *crdt.Transaction) { text.Format(txn, at, run, marks) }
		default:
			if length < 4 {
				return "", nil
			}
			at, run := rng.IntN(length-3), 1+rng.IntN(2)
			if marked, markedRun, ok := markedRunOf(rng, text); ok && markedRun < length && rng.IntN(2) == 0 {
				at, run = marked, markedRun
			}
			return "delete", func(txn *crdt.Transaction) { text.Delete(txn, at, run) }
		}
	}

	focus := 0
	focused := func(texts []*crdt.YXmlText) *crdt.YXmlText {
		if len(texts) == 0 {
			return nil
		}
		if rng.IntN(4) == 0 {
			focus = rng.IntN(len(texts))
		}
		return texts[focus%len(texts)]
	}

	kinds := map[string]int{}
	bolded := false
	for step := range steps {
		made := ""
		switch kind := rng.IntN(10); {
		case kind < 5:
			writeInRoom(t, service, artifactID, "the storm's local write", serviceWrite, func(fragment *crdt.YXmlFragment) func(*crdt.Transaction) {
				text := focused(textsUnder(fragment, true))
				if text == nil {
					return nil
				}
				name, change := textOp(text)
				if change == nil {
					return nil
				}
				made = "local " + name
				return change
			})
		case kind < 9:
			bob.sync()
			text := focused(bob.markableTexts())
			if text == nil {
				break
			}
			name, change := textOp(text)
			if change == nil {
				break
			}
			made = "browser " + name
			bob.send(change)
		default:
			find, with := "iota", "**iota**"
			if bolded {
				find, with = "**iota**", "iota"
			}
			if strings.Count(roomMarkdown(t, service, artifactID), find) != 1 {
				break
			}
			if _, err := joinedApplyOps(service, artifactID,
				[]model.EditOp{{Op: "replace", Find: find, With: with}}, reuseAgent, nil); err != nil {
				t.Fatalf("step %d: the document API's replace of %q: %v", step, find, err)
			}
			bolded, made = !bolded, "api replace"
		}
		if made == "" {
			kinds["skipped"]++
			continue
		}
		kinds[made]++
		shadowHoldsTheRoom(t, sh, live, rendering, fmt.Sprintf("step %d, %s", step, made))
	}

	waitForLandedAppends(t, service, artifactID)
	sh.check(t)
	t.Logf("seed %d: %v", seed, kinds)
	if kinds["local format"] == 0 || kinds["browser format"] == 0 {
		t.Errorf("seed %d wrote no formatting of one of the two kinds (%v): the round proved nothing", seed, kinds)
	}
}

func formattingDocument() string {
	return "# Formatting\n\n**_" + formattingRun + "_**\n\nAlpha beta gamma.\n\n- Delta epsilon\n- Zeta eta\n\n```\ncode stays plain\n```\n\nTheta iota kappa.\n"
}

func newFormattingRoom(t *testing.T) (*Service, string, *renderShadow, *crdt.Doc, *roomRendering) {
	t.Helper()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	sh := watchRenders(t, service, artifactID)
	seedServiceText(t, service, artifactID, formattingDocument())
	editAsConnectedPeer(t, service, artifactID, 1, reuseAlice, replaceRun("Alpha beta", "Alpha beta beta"))
	waitForLandedAppends(t, service, artifactID)
	live := service.srv.GetDoc(artifactID)
	rendering := service.renderingOf(live)
	if rendering == nil || rendering.position(live) != 1 {
		t.Fatal("the warm-up edit left no rendering state at the room's one commit")
	}
	sh.check(t)
	return service, artifactID, sh, live, rendering
}

type roomCommit int

const (
	serviceWrite roomCommit = iota
	noOrigin
)

func writeInRoom(t *testing.T, service *Service, artifactID, made string, kind roomCommit, prepare func(fragment *crdt.YXmlFragment) func(*crdt.Transaction)) {
	t.Helper()
	err := service.srv.Apply(context.Background(), artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		change := prepare(doc.GetXmlFragment(fragmentName))
		if change == nil {
			return
		}
		if kind == noOrigin {
			doc.Transact(change)
			return
		}
		wrapped, release := service.serviceTransact(transact)
		defer release()
		wrapped(change)
	})
	if err != nil && !errors.Is(err, ygws.ErrNoChanges) {
		t.Fatalf("write %s into the room: %v", made, err)
	}
}

func allTextRuns(doc *crdt.Doc) []string {
	texts := textsUnder(doc.GetXmlFragment(fragmentName), false)
	runs := make([]string, len(texts))
	for index, text := range texts {
		runs[index] = textRuns(text)
	}
	return runs
}

func textRuns(text *crdt.YXmlText) string {
	var out strings.Builder
	for _, run := range text.ToDelta() {
		fmt.Fprintf(&out, "%q", fmt.Sprint(run.Insert))
		for _, mark := range slices.Sorted(maps.Keys(run.Attributes)) {
			fmt.Fprintf(&out, "+%s=%v", mark, run.Attributes[mark])
		}
		out.WriteString(" ")
	}
	return out.String()
}

func marksAt(text *crdt.YXmlText, index int) crdt.Attributes {
	at := 0
	marks := crdt.Attributes{}
	for _, run := range text.ToDelta() {
		marks = run.Attributes
		inserted, ok := run.Insert.(string)
		if !ok {
			at++
		} else {
			at += len(inserted)
		}
		if at > index {
			break
		}
	}
	return marks
}

func markedRunOf(rng *rand.Rand, text *crdt.YXmlText) (at, run int, ok bool) {
	var runs [][2]int
	for _, delta := range text.ToDelta() {
		length := 1
		if inserted, isText := delta.Insert.(string); isText {
			length = len(inserted)
		}
		if len(delta.Attributes) > 0 {
			runs = append(runs, [2]int{at, length})
		}
		at += length
	}
	if len(runs) == 0 {
		return 0, 0, false
	}
	found := runs[rng.IntN(len(runs))]
	return found[0], found[1], true
}

func roomText(t *testing.T, live *crdt.Doc, prefix string) *crdt.YXmlText {
	t.Helper()
	return xmlTextWithPrefix(t, live.GetXmlFragment(fragmentName), prefix)
}

func deleteDifference(copied, room *crdt.IDSet) string {
	clients := map[crdt.ClientID]bool{}
	for _, client := range append(copied.Clients(), room.Clients()...) {
		clients[client] = true
	}
	var out strings.Builder
	for _, client := range slices.Sorted(maps.Keys(clients)) {
		mine, theirs := fmt.Sprint(copied.Ranges(client)), fmt.Sprint(room.Ranges(client))
		if mine == theirs {
			continue
		}
		fmt.Fprintf(&out, "client %d: the copy %s, the room %s; ", client, mine, theirs)
	}
	return out.String()
}
