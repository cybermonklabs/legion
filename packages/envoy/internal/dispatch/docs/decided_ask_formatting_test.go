package docs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

func settleTwiceWithANewBlock(t *testing.T, service *Service, document string, want askContent, at int) {
	t.Helper()
	stood := blockIDsUnder(liveTree(t, service, document))
	for _, block := range want.ids {
		_, id, _ := strings.Cut(block, " ")
		stood[id] = true
	}
	settleCurrentGeneration(t, service, document)
	settled := storedAsk(t, service, document)
	if len(settled.ids) == len(want.ids) {
		if _, id, _ := strings.Cut(settled.ids[at], " "); stood[id] {
			t.Errorf("the settled ask holds %s at %d, an id that stood before, want a new one", settled.ids[at], at)
		}
		want.ids = slices.Clone(want.ids)
		want.ids[at] = settled.ids[at]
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
		newAt    int
	}{
		"words that stand once, uploaded":          {markdown: parcelsDocument, change: upload("**Both trains stop at the mill.**", "**Both trains stop at the ford.**")},
		"words that stand twice in the ask, typed": {markdown: twiceInTheAsk, change: changeWord(4)},
		"words that stand twice in the ask, uploaded": {
			markdown: twiceInTheAsk, change: upload("mill.\n\n- Morning", "ford.\n\n- Morning"), newAt: 5,
		},
		"words that stand elsewhere too, typed": {markdown: onceElsewhere, change: changeWord(3)},
		"words that stand elsewhere too, uploaded": {
			markdown: onceElsewhere, change: upload("mill.\n\n**Both", "ford.\n\n**Both"), newAt: 4,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, document, _ := answeredParcelsIn(t, test.markdown)
			before := storedAsk(t, service, document)
			test.change(t, service, document)
			if test.newAt > 0 {
				settleTwiceWithANewBlock(t, service, document, before, test.newAt)
			} else {
				settleTwiceBackTo(t, service, document, before)
			}
		})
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

func TestAnAnsweredAskGetsPlainWordsWhereTheContentPutBackReadsOtherwise(t *testing.T) {
	t.Parallel()
	parse := func(question string) *pmdoc.Node {
		tree, err := parseInput(":::ask{#parcels urgency=\"med\" multiple=\"false\"}\n" + question + "\n:::\n")
		if err != nil {
			t.Fatal(err)
		}
		return firstAsk(tree)
	}
	node := parse("Which train, now?")
	ask := asks.Ask{Question: "Which train?", Options: []model.AskOption{}, Urgency: "med"}
	if changed, err := putDecidedWordingBack(node, parse("Which *cart*?"), ask); err != nil || !changed {
		t.Fatalf("putDecidedWordingBack = %t, %v, want the decided words written", changed, err)
	}
	if block, err := parseAskBlock(node); err != nil || !block.asks(ask.Previous()) {
		t.Errorf("the block asks %q (%v), want %q", block.question, err, ask.Question)
	}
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

func TestOnlyAChangedDecidedAskReadsAnEarlierVersion(t *testing.T) {
	t.Parallel()
	const (
		blockIDs = "from document_block_history b"
		version  = "v.artifact_id = $1::uuid and v.number = $2"
	)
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
	none := map[string]int{blockIDs: 0, version: 0}
	reads("an edit beside the answered ask", edit("Closing words.", "Closing lines."), none)
	reads("the settlement of that edit", settle, none)
	reads("an edit of the ask's formatting", edit("carries", "**carries**"), none)
	reads("the settlement of the formatting", settle, none)
	peer := newRoomPeer(t, service, document, 1, typist, nil)
	reads("the settlement of a typed word", func() {
		typeWord(peer, " before you answer", "before", "after")
		settle()
	}, map[string]int{blockIDs: 1, version: 0})
	reads("the settlement of an upload", func() {
		uploadVersion(t, service, document, replacing("before you answer", "after you answer"))
		settle()
	}, map[string]int{blockIDs: 1, version: 1})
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
	settleCurrentGeneration(t, service, document)
	typeWord(newRoomPeer(t, service, document, 1, typist, nil), "Closing words.", "words", "lines")
	since := tracer.mark()
	settleCurrentGeneration(t, service, document)
	if sent := tracer.sentSince(since, "v.artifact_id = $1::uuid and v.number = $2"); sent != 0 {
		t.Errorf("the second settlement read %d earlier versions, want none", sent)
	}
	requireAskContent(t, "the ask whose decided words no block can hold", storedAsk(t, service, document), before)
	if markdown := storedMarkdown(t, database, document); !strings.Contains(markdown, "Closing lines.") {
		t.Errorf("the settled document reads\n%s\nwant the typing outside the ask kept", markdown)
	}
}
