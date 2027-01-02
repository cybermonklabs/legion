//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestACommitSaysWhetherTheContentChanged(t *testing.T) {
	t.Parallel()
	const question = ":::ask{#scope urgency=\"high\" multiple=\"false\"}\nWhich?\n:::\n"
	setAttribute := func(id, name, value string) blockEdit {
		return func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
			element, _, err := elementOfBlock(fragment, id)
			if err != nil {
				return err
			}
			element.SetAttribute(txn, name, value)
			return nil
		}
	}
	typeInto := func(id, letters string) blockEdit {
		return func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
			text, err := textOfBlock(fragment, id)
			if err != nil {
				return err
			}
			text.Insert(txn, 0, letters, nil)
			return nil
		}
	}
	for _, row := range []struct {
		name    string
		edit    blockEdit
		changes bool
	}{
		{"a typed letter", typeInto("blk-2", "x"), true},
		{"the mark of a comment", markQuote("First words", pmdoc.Mark{Type: string(MarkComment), Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some("c1"), By: pmdoc.Some("user:alice")}}}), false},
		{"the mark of a suggestion", markQuote("First words", pmdoc.Mark{Type: string(MarkSuggestion), Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some("s1"), By: pmdoc.Some("user:alice")}}}), false},
		{"bold words", formatText("blk-2", 0, len("First"), crdt.Attributes{"strong": map[string]any{}}), true},
		{"the id of a paragraph", renameBlock("blk-2", "another"), false},
		{"the id of a question", renameBlock("scope", "another"), true},
		{"an attribute that no writer writes", setAttribute("blk-1", "id", "title"), false},
		{"an unknown attribute", setAttribute("blk-2", "future", "value"), false},
		{"a moved block", moveParagraphToEnd("blk-2", "First words"), true},
		{"an added block", insertParagraph(1, "added", "Added words"), true},
		{"an added empty paragraph", insertParagraph(1, "added", ""), true},
		{"a deleted block", deleteBlock("blk-2"), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			room := newClassifiedRoom(t, identifiedFixture(t, "# Title\n\nFirst words\n\n- one\n- two\n\n"+question+"\nLast words\n"))
			notes := watchCommitNotes(t, room.service, room.artifactID)
			room.load(t)
			if err := room.apply(row.edit); err != nil {
				t.Fatalf("change the document: %v", err)
			}
			note, err := decodeCommitNote(testwait.Receive(t, "the note of the commit", notes))
			if err != nil {
				t.Fatal(err)
			}
			if note.ContentChanged != row.changes || note.Verdict != "inside" {
				t.Errorf("the commit says that the content changed: %t, with the verdict %s, want %t inside the schema", note.ContentChanged, note.Verdict, row.changes)
			}
			waitForLandedAppends(t, room.service, room.artifactID)
			var stored bool
			if err := room.database.Pool.QueryRow(t.Context(), `
				select content_changed from doc_updates where artifact_id = $1 order by version desc limit 1
			`, room.artifactID).Scan(&stored); err != nil {
				t.Fatalf("read what the commit stored: %v", err)
			}
			if stored != row.changes {
				t.Errorf("the stored update says that the content changed: %t, want %t", stored, row.changes)
			}
		})
	}
}

type codecCalls struct {
	mu     sync.Mutex
	given  int
	calls  int
	during func()
}

func (c *codecCalls) note(bytes int) {
	c.mu.Lock()
	c.given += bytes
	c.calls++
	during := c.during
	c.mu.Unlock()
	if during != nil {
		during()
	}
}

func (c *codecCalls) start(during func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.given, c.calls, c.during = 0, 0, during
}

func (c *codecCalls) taken() (given, calls int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.given, c.calls
}

func (c *codecCalls) codec(answers doctext.Codec) doctext.Codec {
	return doctexttest.Codec{
		WriterNumber: answers.Writer(),
		ReadFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
			given := 0
			for _, piece := range pieces {
				given += len(piece.Markdown)
			}
			c.note(given)
			return answers.Read(ctx, pieces)
		},
		WriteFunc: func(ctx context.Context, runs []doctext.Run) ([]doctext.Writing, error) {
			written, err := answers.Write(ctx, runs)
			given := 0
			for _, writing := range written {
				given += len(writing.Markdown)
			}
			c.note(given)
			return written, errors.Join(err, ctx.Err())
		},
	}
}

func newRoomOnCodec(t *testing.T, calls *codecCalls, markdown string) (*Service, *roomPeer) {
	t.Helper()
	database := storetest.Open(t)
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	service.codec = calls.codec(editorsCopy(t))
	holdRoomsResident(t, service)
	document := createDocument(t, database, "# First")
	seedServiceText(t, service, document, markdown)
	peer := newRoomPeer(t, service, document, 1, reuseAlice, nil)
	waitForLandedAppends(t, service, document)
	return service, peer
}

func TestAPagesChangeGivesTheCodecItsPartsOnly(t *testing.T) {
	t.Parallel()
	var markdown strings.Builder
	markdown.WriteString("| Name | State |\n| --- | --- |\n")
	for row := range 300 {
		fmt.Fprintf(&markdown, "| Row %03d of the table | waits for its turn |\n", row)
	}
	markdown.WriteString("\n:::callout{#large kind=\"note\" title=\"Large\"}\n")
	for paragraph := range 300 {
		fmt.Fprintf(&markdown, "Callout paragraph %03d holds "+spelledByGo+".\n\n", paragraph)
	}
	markdown.WriteString(":::\n\n")
	for paragraph := range 300 {
		fmt.Fprintf(&markdown, "Document paragraph %03d holds "+spelledByGo+".\n\n", paragraph)
	}
	calls := &codecCalls{}
	service, peer := newRoomOnCodec(t, calls, markdown.String())
	if _, _, err := service.TextWithBlocks(t.Context(), peer.artifactID); err != nil {
		t.Fatalf("read the document before the changes: %v", err)
	}
	for _, row := range []struct{ name, words, want string }{
		{"a row of a large table", "Row 150", "| typed Row 150 of the table | waits for its turn |\n"},
		{"a child of a large typed block", "Callout paragraph 150", "typed Callout paragraph 150 holds " + spelledByEditor + ".\n"},
		{"a paragraph among many", "Document paragraph 150", "typed Document paragraph 150 holds " + spelledByEditor + ".\n"},
	} {
		calls.start(func() {
			testwait.Returns(t, "a View of the room during a call to the codec", func() {
				peer.room().View(func(*crdt.ApplyView) {})
			})
		})
		text := peer.text(row.words)
		peer.send(func(txn *crdt.Transaction) { text.Insert(txn, 0, "typed ", nil) })
		if _, asked := calls.taken(); asked != 0 {
			t.Errorf("%s: the commit called the codec %d times, want none", row.name, asked)
		}
		got, blocks, err := service.TextWithBlocks(t.Context(), peer.artifactID)
		if err != nil || !strings.Contains(got, row.want) {
			t.Errorf("%s: the read answered %d bytes (%v) without %q", row.name, len(got), err, row.want)
		}
		given, asked := calls.taken()
		if asked == 0 || given == 0 || given > 1000 {
			t.Errorf("%s: %d calls gave the codec %d bytes of a document of %d, want between 1 and 1000 bytes", row.name, asked, given, len(got))
		}
		if len(blocks) < 300 {
			t.Errorf("%s: the read answered %d blocks, want each of the document", row.name, len(blocks))
		}
		calls.start(nil)
		if again, _, err := service.TextWithBlocks(t.Context(), peer.artifactID); err != nil || again != got {
			t.Errorf("%s: the same read again answered another text (%v)", row.name, err)
		}
		if _, asked := calls.taken(); asked != 0 {
			t.Errorf("%s: the same read again called the codec %d times, want none", row.name, asked)
		}
	}
}

func TestAReaderWhoLeavesEndsNoOthersRead(t *testing.T) {
	t.Parallel()
	calls := &codecCalls{}
	service, peer := newRoomOnCodec(t, calls, "First words.\n\nLast words.\n")
	text := peer.text("First words")
	peer.send(func(txn *crdt.Transaction) { text.Insert(txn, 0, "Typed. ", nil) })
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	calls.start(func() {
		once.Do(func() { close(entered) })
		<-release
	})
	type answer struct {
		markdown string
		err      error
	}
	read := func(ctx context.Context) chan answer {
		answered := make(chan answer, 1)
		go func() {
			markdown, _, err := service.TextWithBlocks(ctx, peer.artifactID)
			answered <- answer{markdown, err}
		}()
		return answered
	}
	leaving, leave := context.WithCancel(t.Context())
	first := read(leaving)
	testwait.Receive(t, "the first reader's call to the codec", entered)
	second := read(t.Context())
	testwait.Eventually(t, "the second reader to wait for the same call", func() bool { return service.renderPaths.residentReadJoins.Load() == 1 })
	leave()
	if left := testwait.Receive(t, "the answer to the reader who left", first); !errors.Is(left.err, context.Canceled) {
		t.Errorf("the reader who left got %q (%v), want the end of its own context", left.markdown, left.err)
	}
	close(release)
	if stayed := testwait.Receive(t, "the answer to the other reader", second); stayed.err != nil || stayed.markdown != "Typed. First words.\n\nLast words.\n" {
		t.Errorf("the other reader got %q (%v), want the text with the typed words", stayed.markdown, stayed.err)
	}
	if _, asked := calls.taken(); asked != 1 {
		t.Errorf("both readers together called the codec %d times, want once", asked)
	}
}

func TestAReaderAndASettlementEndWhileSomebodyTypes(t *testing.T) {
	t.Parallel()
	calls := &codecCalls{}
	service, peer := newRoomOnCodec(t, calls, "First words.\n\nLast words.\n")
	text := peer.text("First words")
	typed := 0
	typeLetter := func() {
		peer.sync()
		peer.send(func(txn *crdt.Transaction) { text.Insert(txn, 0, "x", nil) })
		typed++
	}
	typeLetter()
	calls.start(typeLetter)
	markdown, _, err := service.TextWithBlocks(t.Context(), peer.artifactID)
	if err != nil || !strings.HasPrefix(markdown, "xFirst words.") {
		t.Errorf("a read while somebody types answered %q (%v), want the text with the first letter", markdown, err)
	}
	given, asked := calls.taken()
	if asked == 0 || asked > 2 {
		t.Errorf("a read while somebody types called the codec %d times with %d bytes, want once or twice", asked, given)
	}
	calls.start(typeLetter)
	settleCurrentGeneration(t, service, peer.artifactID)
	if _, asked := calls.taken(); asked == 0 || asked > 6 {
		t.Errorf("a settlement while somebody types called the codec %d times, want between 1 and 6", asked)
	}
	var version string
	if err := service.store.Pool.QueryRow(t.Context(), `
		select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, peer.artifactID).Scan(&version); err != nil || !strings.HasPrefix(version, "xx") || !strings.HasSuffix(version, "First words.\n\nLast words.\n") {
		t.Errorf("the settlement saved %q (%v), want a version with what was typed before it", version, err)
	}
	calls.start(nil)
	markdown, _, err = service.TextWithBlocks(t.Context(), peer.artifactID)
	if want := strings.Repeat("x", typed) + "First words.\n\nLast words.\n"; err != nil || markdown != want {
		t.Errorf("the read after the typing answered %q (%v), want %q", markdown, err, want)
	}
}
