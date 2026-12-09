package docs

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A write may not leave a document's markdown past either of an upload's limits and bigger than it
// was by that measure: longer than 1 MiB and longer than before, or making more than 65,536
// elements and more than before. Text that makes next to no elements - prose, or a code block's
// lines - is held by its bytes; text that makes many by its elements. A document already past a
// limit can still be trimmed or rewritten as long, and front matter, which an upload's parse does
// not count, is not counted here either.
func TestAWriteMayNotGrowADocumentPastWhatOneUploadMayHold(t *testing.T) {
	t.Parallel()
	prose := func(bytes int) string { return strings.Repeat("word ", bytes/5) + "\n" }
	code := func(bytes int) string {
		return "```\n" + strings.Repeat("a line of code, forty bytes long; more\n", bytes/40) + "```\n"
	}
	headings := func(count int) string { return strings.Repeat("# a\n", count) }
	underscores := func(units int) string { return strings.Repeat(")_", units) }
	frontMatter := "---\ntitle: a spec\n---\n\n"
	tooLong := func(before, after string) string {
		return fmt.Sprintf("a markdown document is at most 1 MiB (1048576 bytes), and this change would make the document's markdown %d bytes (it was %d)", len(after), len(before))
	}
	for _, test := range []struct {
		name, before, after string
		refusal             string
	}{
		{"900 KB of prose onto 900 KB", prose(900_000), prose(900_000) + "\n" + prose(900_000), ""},
		{"900 KB of code onto 900 KB", code(900_000), code(1_800_000), ""},
		{"a heading onto 16,384, which weigh the limit", headings(16_384), headings(16_384) + "\nMore.\n",
			"make 65540 elements, past the 65536 one document may hold (it made 65536)"},
		{"front matter and 16,384 headings, new", "", frontMatter + headings(16_384), "-"},
		{"front matter and 16,385 headings, new", "", frontMatter + headings(16_385),
			"make 65540 elements, past the 65536 one document may hold (it made 0)"},
		{"more )_ than the guard reads, onto )_ it read whole", "Before.\n", underscores(150_000),
			"make more than 65536 elements, past the 65536 one document may hold (it made 4)"},
		{"more )_ onto more than the guard reads", underscores(150_000), underscores(160_000),
			"make more than 65536 elements, past the 65536 one document may hold (it made more than 65536)"},
		{"less )_ than a document past the guard held", underscores(160_000), underscores(150_000), "-"},
		{"trimming prose past 1 MiB", prose(1_800_000), prose(1_700_000), "-"},
		{"rewriting prose past 1 MiB as long", prose(1_800_000), "w" + prose(1_800_000)[1:], "-"},
		{"trimming headings past the limit", headings(17_001), headings(17_000), "-"},
		{"a heading's text rewritten as heavy past the limit", headings(17_001), headings(17_000) + "# b\n", "-"},
	} {
		t.Run(test.name, func(t *testing.T) {
			want := test.refusal
			if want == "" {
				want = tooLong(test.before, test.after)
			}
			err := weighRendering(test.before, false, test.after, false)
			if want == "-" {
				if err != nil {
					t.Fatalf("refused: %v, want it taken", err)
				}
				return
			}
			if !errors.Is(err, ErrDocumentTooLarge) || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "shorten the change, or split the document") {
				t.Fatalf("got %v, want ErrDocumentTooLarge saying %q and what to do", err, want)
			}
		})
	}
}

func TestDocumentBoundMeasuresExistingFormulaSourceAsMath(t *testing.T) {
	// Not parallel: seedRebuildableMath uses pmdoc.CreateStagedForTest to seed existing math.
	service, artifactID, _, _, _ := seedRebuildableMath(t, "$$\nx\n$$\n")
	// A `)_` pair weighs about 1.5 elements in the base read, so one pair per element of the bound
	// puts the source past it there, while the math read keeps the whole source as one formula.
	source := strings.Repeat(")_", pmdoc.MaxDocumentElements)
	markdown := "$$\n" + source + "\n$$\n"
	if size := pmdoc.MeasureDocument(markdown, false); !size.TooHeavy() {
		t.Fatalf("the wrong grammar measures %+v, want source past the document's element bound", size)
	}
	actor := model.Actor{Kind: "user", ID: "alice"}
	if _, err := joinedReplaceText(service, artifactID, markdown, actor); err != nil {
		t.Fatalf("grow an existing formula whose source is opaque to the document bound: %v", err)
	}
	written, _, math, err := service.TextWithBlocks(context.Background(), artifactID)
	if err != nil || !math || written != markdown {
		t.Fatalf("the replacement serves %q in math %t (%v), want the formula source unchanged", written, math, err)
	}
	// The same source sent as fresh input still spends the input grammar's write budget.
	if _, err := SeedRendering(source); !errors.Is(err, pmdoc.ErrTooManyElements) {
		t.Fatalf("fresh source-shaped text = %v, want ErrTooManyElements rather than a math read", err)
	}
}

// A document's margin - the record of every comment and suggestion it has had, which a browser
// shows beside the document and every load builds - is weighed with the document. One record may
// hold 256 KiB of text and the margin 1 MiB; a write that leaves either past its bound and bigger
// than it was is refused, naming the bound and both sizes. The state the server keeps beside a
// record's text (a suggestion's status) is not text a caller writes, so an accept rewrites a full
// margin's record; and a margin already past its bound, as a peer can leave one, can be trimmed but
// not grown. Without the bound, thirty-two suggestions of 900 KB took one cold websocket load of
// their document to 296 MiB.
func TestAMarginMayNotGrowPastWhatADocumentMayHold(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "Text.\n")
	alice := model.Actor{Kind: "user", ID: "alice"}
	// A suggestion's record holds its author's reference, "user:alice", and its replacement.
	suggestion := func(replacement int, replies ...MarkReply) MarkRecord {
		return MarkRecord{Kind: "replace", By: "user:alice", CreatedAt: "2026-10-03T00:00:00Z", Content: strings.Repeat("a", replacement), Status: "pending", Replies: replies}
	}
	refused := func(err error, want string) {
		t.Helper()
		if !errors.Is(err, ErrDocumentTooLarge) || !strings.Contains(err.Error(), want) {
			t.Fatalf("got %v, want ErrDocumentTooLarge saying %q", err, want)
		}
	}
	refused(joinedProjectMark(service, artifactID, "too-big", suggestion(300_000), alice),
		"holds at most 256 KiB (262144 bytes) of text, and this change would make one hold 300010 bytes (it held 0)")
	for index := range 4 {
		if err := joinedProjectMark(service, artifactID, fmt.Sprintf("s%d", index), suggestion(250_000), alice); err != nil {
			t.Fatalf("suggestion %d of four that fit the margin: %v", index+1, err)
		}
	}
	refused(joinedProjectMark(service, artifactID, "s4", suggestion(250_000), alice),
		"a document's margin holds at most 1 MiB (1048576 bytes) of comment and suggestion text, and this change would make it hold 1250050 bytes (it held 1000040)")
	accepted := suggestion(250_000)
	accepted.Status = "accepted"
	if err := joinedProjectMark(service, artifactID, "s0", accepted, alice); err != nil {
		t.Fatalf("accepting a suggestion in a margin that holds 1,000,040 bytes: %v", err)
	}
	refused(joinedProjectMark(service, artifactID, "s1", suggestion(250_000, MarkReply{By: "user:alice", Text: strings.Repeat("r", 20_000)}), alice),
		"holds at most 256 KiB (262144 bytes) of text, and this change would make one hold 270020 bytes (it held 250010)")

	// A peer's record takes the margin past its bound outside any server write.
	if err := service.srv.Apply(context.Background(), artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		marks := doc.GetMap(marksMapName)
		transact(func(txn *crdt.Transaction) {
			marks.Set(txn, "peer", map[string]any{"text": strings.Repeat("p", 300_000)})
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := joinedProjectMark(service, artifactID, "s1", suggestion(100), alice); err != nil {
		t.Fatalf("trimming a suggestion in a margin past its bound: %v", err)
	}
	refused(joinedProjectMark(service, artifactID, "s2", suggestion(250_001), alice),
		"this change would make it hold 1050141 bytes (it held 1050140)")
}

// seedByWriter writes artifactID's first live state, markdown's tree, as the writer client.
func seedByWriter(t *testing.T, service *Service, artifactID string, client crdt.ClientID, markdown string) {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	doc := crdt.New(crdt.WithClientID(client))
	fragment := doc.GetXmlFragment(fragmentName)
	doc.GetMap(marksMapName)
	if err := doc.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, tree) }); err != nil {
		t.Fatal(err)
	}
	if err := joinedWrite(service, func(ctx context.Context) error {
		tx, _ := txFromContext(ctx)
		_, err := service.persistence.AppendUpdateTx(ctx, tx, artifactID, crdt.EncodeStateAsUpdateV1(doc, nil), true)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// The asks of a document already past what one upload may hold - stored before the bound, or grown
// by a browser - can still be answered and resolved, and none of it adds an answer's words to the
// document: an answer, a choice and its words, and a resolution are held on the ask's node and its
// row (asks.Settle), and on a fleet of one build the routes write into each block only what a
// version keeps of its ask - its state, and for an answer who answered and when (keptAskState) -
// never the words or the selection, which no write weighs against the bound. An agent reads each
// ask's state and answer beside the text, in the asks member of the text routes (TextWithAsks),
// whole: no answer is text of the document's, so none is weighed against what one upload may hold.
func TestTheAsksOfADocumentPastTheBoundCanStillBeAnsweredAndResolved(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	service.settle = time.Hour
	alice := model.Actor{Kind: "user", ID: "alice"}
	ask := func(id string) string {
		return fmt.Sprintf(":::ask{#%s urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: now\n- No: later\n:::\n", id)
	}
	artifactID := createDocument(t, service.store, "One line.\n")
	seedByWriter(t, service, artifactID, 1, strings.Repeat("word ", 230_000)+"\n\n"+ask("chosen")+"\n"+ask("resolved")+"\n"+ask("worded"))
	settleCurrentGeneration(t, service, artifactID)
	before, _, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatal(err)
	}
	if len(before) <= pmdoc.MaxDocumentBytes {
		t.Fatalf("the document holds %d bytes, want it past the %d one upload may hold, so this test would prove nothing", len(before), pmdoc.MaxDocumentBytes)
	}
	at := time.Date(2026, 10, 3, 0, 0, 0, 0, time.UTC)
	words := "Ship it now."
	for block, change := range map[string]asks.Change{
		"chosen":   asks.Answered(model.AskAnswer{User: "alice", Selected: []string{"Yes"}, At: at}),
		"resolved": asks.Resolved(model.AskResolution{Kind: "resolved", Reason: "Waived.", Actor: alice, At: at}),
		"worded":   asks.Answered(model.AskAnswer{User: "alice", Selected: []string{"Yes"}, Text: &words, At: at}),
	} {
		change.Who, change.At = alice, at
		settleAskAs(t, service, artifactID, block, blockAskOn(t, service, artifactID, block).ID, alice, change)
	}
	settleCurrentGeneration(t, service, artifactID)
	after, _, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatal(err)
	}
	if same, err := renderedWithoutAskServerAttributes(before, after); err != nil || !same ||
		strings.Contains(after, "selected=") || strings.Contains(after, ` answer="`) ||
		strings.Count(after, ` state="answered" answered_by="alice" answered_at="2026-10-03T00:00:00Z"}`) != 2 ||
		!strings.Contains(after, `#resolved urgency="med" multiple="false" state="resolved"}`) {
		t.Fatalf("answering and resolving left the document %d bytes (%v), want the %d it held but for the kept state of each ask, and no answer's words or selection", len(after), err, len(before))
	}
	text, err := service.TextWithAsks(context.Background(), artifactID, false)
	if err != nil {
		t.Fatal(err)
	}
	requireNoAskServerAttributes(t, artifactID, text.Markdown)
	const want = `#chosen state="answered" answered_by="alice" answered_at="2026-10-03T00:00:00Z" selected=["Yes"]` + "\n" +
		`#resolved state="resolved"` + "\n" +
		`#worded state="answered" answered_by="alice" answered_at="2026-10-03T00:00:00Z" selected=["Yes"] answer="Ship it now."` + "\n"
	if got := askLines(text.Asks); got != want {
		t.Errorf("the %d-byte document's asks as an agent reads them are\n%s\nwant\n%s", len(text.Markdown), got, want)
	}
	wordsOf := func(text *string) string {
		if text == nil {
			return "none"
		}
		return fmt.Sprintf("%q", *text)
	}
	for block, text := range map[string]*string{"chosen": nil, "worded": &words} {
		held := blockAskOn(t, service, artifactID, block)
		answer := held.Answer
		if held.State != "answered" || answer == nil || answer.User != "alice" || !answer.At.Equal(at) ||
			!slices.Equal(answer.Selected, []string{"Yes"}) || !reflect.DeepEqual(answer.Text, text) {
			t.Errorf("the ask of %s = %s %+v, want answered by alice at %s choosing Yes, with the words %s", block, held.State, answer, at, wordsOf(text))
		}
	}
	if held := blockAskOn(t, service, artifactID, "resolved"); held.State != "resolved" || held.Resolution == nil ||
		held.Resolution.Kind != "resolved" || held.Resolution.Reason != "Waived." {
		t.Errorf("the ask of resolved = %s %+v, want resolved with the reason Waived.", held.State, held.Resolution)
	}
}
