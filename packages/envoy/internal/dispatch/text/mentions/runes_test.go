package mentions

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/plain"
)

// headRefsRow is one cut HeadRefs is held to: text cut at limit runes with ellipsis, read against
// the deployment at origin ("" where the caller knows none), is head. Note says why, where a row
// needs saying, and is read by no test.
type headRefsRow struct {
	Name     string `json:"name"`
	Text     string `json:"text"`
	Limit    int    `json:"limit"`
	Ellipsis string `json:"ellipsis"`
	Origin   string `json:"origin"`
	Head     string `json:"head"`
	Note     string `json:"note"`
}

// linkTails is a single line of 1 MiB that is nothing but link tails, `](dispatch://CORE-1)`: a
// body every one of whose addresses stands where a link's would, and none of which a `[` opens.
var linkTails = strings.Repeat("](dispatch://CORE-1)", (1<<20)/len("](dispatch://CORE-1)"))

// TestHeadRefsMatchesTheSharedHeadTable holds HeadRefs to its rule through the table the
// dashboard's headRefs is held to as well (text's `testdata/head-refs.json`, which
// `packages/dispatch/web/src/features/refs/head-refs.test.ts` reads), so the two copies cut every
// row alike: a reference or a code span that crosses the cut moves the cut back to its start, and
// so does a reference the head would read that the text does not write, while a text with no
// reference at the cut, a URL of anywhere else, and a reference no cut can keep whole are cut as
// text.HeadRunes cuts them, with the link or the code span that cut lands in closed after it. A
// text that starts with a byte order mark is cut as the text without it, behind the mark, and one
// that starts with two is cut as a text whose first character is the second mark.
func TestHeadRefsMatchesTheSharedHeadTable(t *testing.T) {
	raw, err := os.ReadFile("../testdata/head-refs.json")
	if err != nil {
		t.Fatalf("read table: %v", err)
	}
	var rows []headRefsRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("parse table: %v", err)
	}
	if len(rows) == 0 {
		t.Fatal("the shared head table is empty")
	}
	for _, row := range rows {
		if got := mustHeadRefs(t, row.Text, row.Limit, row.Ellipsis, text.NewOrigins(row.Origin)); got != row.Head {
			t.Errorf("%s: HeadRefs(%.80q, %d, %q, %q) = %.200q, want %.200q",
				row.Name, row.Text, row.Limit, row.Ellipsis, row.Origin, got, row.Head)
		}
	}
}

// TestHeadRefsReadsAWindowOfTheText holds HeadRefs to the window it reads with texts the shared
// table does not hold: a line of 1 MiB, which would make the table's file megabytes long, an
// address longer than the window, and a code span whose closing backtick is the window's last
// character, which needs the window's length counted out. The dashboard's copy reads the same
// window, holds the last of these too (`head-refs.test.ts`), and the table's own window rows, a
// link whose `)` stands past the window and code spans closing past it, hold both copies to it.
func TestHeadRefsReadsAWindowOfTheText(t *testing.T) {
	longAddress := "dispatch://CORE-1/artifact/" + strings.Repeat("x", 200)
	unit := "](dispatch://CORE-1)"
	for _, row := range []headRefsRow{
		{Name: "an address longer than the window is cut by runes", Text: "Read " + longAddress + strings.Repeat("x", 1000) + " now",
			Limit: 160, Ellipsis: "…", Head: ("Read " + longAddress + strings.Repeat("x", 1000))[:159] + "…"},
		// The window is the bound and 1,024 runes past it, so its last rune is the backtick after
		// the 1,028 x's. The window reads a span that closes there, but the text's run of two
		// backticks there may close nothing, so the span may run past the window: it counts as
		// crossing the cut, which moves back to its backtick rather than leaving it open.
		{Name: "a code span whose closing backtick ends the window counts as crossing the cut",
			Text: "See `" + strings.Repeat("x", 1028) + "`` and more", Limit: 10, Ellipsis: "…", Head: "See…"},
		// The `](` before the ellipsis is text, and stays: the line holds no `[`, so it opens no
		// link and the cut splits none. A link that crosses the cut moves it back to the link's
		// `[`, so a head can end in a `](` only where the text writes no link there.
		{Name: "a line of 1 MiB cut as a first line", Text: linkTails, Limit: 160, Ellipsis: "…", Head: strings.Repeat(unit, 7) + "](…"},
		{Name: "a line of 1 MiB cut as an excerpt", Text: linkTails, Limit: 240, Head: strings.Repeat(unit, 12)},
	} {
		if got := mustHeadRefs(t, row.Text, row.Limit, row.Ellipsis, text.NewOrigins(row.Origin)); got != row.Head {
			t.Errorf("%s: HeadRefs(%.80q, %d, %q, %q) = %.200q, want %.200q",
				row.Name, row.Text, row.Limit, row.Ellipsis, row.Origin, got, row.Head)
		}
	}
}

// HeadRefsOfPiece reads a U+FEFF a piece starts with as the piece's first character: each row's
// head is the cut of a reader that reads the mark as text, where HeadRefs, reading a whole text,
// drops it. An address behind the mark is a reference that starts past the piece's first
// character, so a cut inside it moves back to the mark, where HeadRefs would cut it by length
// behind the mark it drops; so does a link behind it; the line behind it, four spaces in, is a
// paragraph holding a code span the cut moves back past, where HeadRefs reads indented code; a key
// right after the mark stands after a character and is no bare reference; a second mark is text
// to both. A limit below the ellipsis's runes keeps no rune, and a negative one cuts nothing, as
// HeadRefs answers whatever the text starts with. A piece that does not start with the mark,
// every text of the shared head table that does not, is cut as HeadRefs cuts it.
func TestHeadRefsOfPieceReadsTheLeadingMarkAsText(t *testing.T) {
	address := "dispatch://CORE-1/artifact/" + strings.Repeat("a", 600)
	for _, row := range []struct {
		piece    string
		limit    int
		ellipsis string
		head     string
		// whole is whether HeadRefs, which drops the mark, cuts the piece otherwise.
		whole bool
	}{
		{"\ufeff" + address, 480, "", "\ufeff", true},
		{"\ufeff" + address, 40, "…", "\ufeff…", true},
		{"\ufeff\ufeff" + address, 480, "", "\ufeff\ufeff", false},
		{"\ufeff[w](dispatch://CORE-1) " + strings.Repeat("x", 600), 10, "…", "\ufeff…", true},
		{"\ufeff    ab `" + strings.Repeat("c", 100) + "` tail", 20, "…", "\ufeff    ab…", true},
		{"\ufeffCORE-1234 " + strings.Repeat("y", 30), 8, "", "\ufeffCORE-12", false},
		{"\ufeffabc", 0, "…", "…", false},
		{"\ufeffabc", -1, "", "\ufeffabc", false},
	} {
		if got := mustHeadRefsOfPiece(t, row.piece, row.limit, row.ellipsis, text.Origins{}); got != row.head {
			t.Errorf("HeadRefsOfPiece(%.80q, %d, %q) = %.200q, want %.200q", row.piece, row.limit, row.ellipsis, got, row.head)
		}
		if whole := mustHeadRefs(t, row.piece, row.limit, row.ellipsis, text.Origins{}); (whole != row.head) != row.whole {
			t.Errorf("HeadRefs(%.80q, %d, %q) = %.200q: the row no longer tells the piece's cut from the whole text's as it says",
				row.piece, row.limit, row.ellipsis, whole)
		}
	}

	raw, err := os.ReadFile("../testdata/head-refs.json")
	if err != nil {
		t.Fatalf("read table: %v", err)
	}
	var rows []headRefsRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("parse table: %v", err)
	}
	for _, row := range rows {
		if strings.HasPrefix(row.Text, plain.ByteOrderMark) {
			continue
		}
		origins := text.NewOrigins(row.Origin)
		if got, want := mustHeadRefsOfPiece(t, row.Text, row.Limit, row.Ellipsis, origins), mustHeadRefs(t, row.Text, row.Limit, row.Ellipsis, origins); got != want {
			t.Errorf("%s: HeadRefsOfPiece(%.80q, %d, %q, %q) = %.200q, want HeadRefs' %.200q",
				row.Name, row.Text, row.Limit, row.Ellipsis, row.Origin, got, want)
		}
	}
}

// TestHeadRefsCostsTheSameOnABodyOfAnyLength holds a cut to the window it reads: each of 50 cuts
// of a single line of 1 MiB - one of inline links side by side, each opening with a `[`, one of
// link tails and one of keys - reads as many bytes (headWork) as the same cut of the line's first
// 4 KiB, which holds every cut's window, where a cut that read the whole line would read all 1 MiB
// of it. Each cut reads its window at least twice over, its walk to the window's end and the head
// read from it, so a cut whose reads went uncounted, which would read as little on a line of any
// length, fails too. A window holding a `[` is read for links through the engine
// (text.ReadSyntax); the first cut of the line of links shows the parser read
// the window, since a cut inside a link moves back to the link's `[` only where the link was read,
// and the address alone would leave `[x](` before the ellipsis. It stops at the first cut that
// reads otherwise, so a cut that reads the whole line fails it in that cut's time rather than in
// all fifty's.
func TestHeadRefsCostsTheSameOnABodyOfAnyLength(t *testing.T) {
	keys := strings.Repeat("CORE-1 ", (1<<20)/len("CORE-1 "))
	const link = "[x](dispatch://CORE-1)"
	links := strings.Repeat(link, (1<<20)/len(link))
	if got, want := mustHeadRefs(t, links, 160, "…", text.Origins{}), strings.Repeat(link, 7)+"…"; got != want {
		t.Fatalf("the first cut of a line of links = %q, want %q: the cut did not read the links", got, want)
	}
	origins := text.NewOrigins("https://dispatch.example")
	for _, body := range []struct{ name, text string }{{"links", links}, {"link tails", linkTails}, {"keys", keys}} {
		short := body.text[:4<<10]
		for cut := range 50 {
			limit, ellipsis := 160+cut*7, []string{"…", ""}[cut%2]
			before := headWork()
			mustHeadRefs(t, short, limit, ellipsis, origins)
			want := headWork() - before
			before = headWork()
			mustHeadRefs(t, body.text, limit, ellipsis, origins)
			read := headWork() - before
			if read != want {
				t.Fatalf("a line of %d bytes of %s cut at %d runes: the cut read %d bytes, where the same cut of its first %d bytes read %d; want the same",
					len(body.text), body.name, limit, read, len(short), want)
			}
			if window := uint64(len(text.HeadRunes(body.text, limit+longestWholeReferenceRunes))); read < 2*window {
				t.Fatalf("a line of %d bytes of %s cut at %d runes: the cut read %d bytes; want at least %d, its %d-byte window twice over: a read the cut made is not counted",
					len(body.text), body.name, limit, read, 2*window, window)
			}
		}
	}
}

func TestHeadRefsClosesCodeWithTheSerializer(t *testing.T) {
	for _, row := range []struct {
		name, source, content string
		limit                 int
		width                 int
	}{
		{"same fence", "`abcdefghij` tail", "abcde", 8, 1},
		{"original fence", "``abcdefghij`` tail", "abcde", 10, 2},
		{"content needs two backticks", "``ab`cdefghijkl`` tail", "ab`cdefgh", 14, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := mustHeadRefs(t, row.source, row.limit, "…", text.Origins{})
			if !strings.HasSuffix(got, "…") {
				t.Fatalf("HeadRefs(%q, %d) = %q, missing ellipsis", row.source, row.limit, got)
			}
			head := strings.TrimSuffix(got, "…")
			spans, err := text.CodeRanges(head)
			if err != nil {
				t.Fatal(err)
			}
			if len(spans) != 1 || spans[0].Block || spans[0].Start != 0 || spans[0].End != len(head) || spans[0].Opener != row.width {
				t.Fatalf("HeadRefs(%q, %d) = %q, code boundaries %+v, want one whole span with fence width %d", row.source, row.limit, got, spans, row.width)
			}
			raw, err := text.ReadDocument(head)
			if err != nil {
				t.Fatal(err)
			}
			var doc headNode
			if err := json.Unmarshal(raw, &doc); err != nil {
				t.Fatal(err)
			}
			if len(doc.Content) != 1 || doc.Content[0].Type != "paragraph" || len(doc.Content[0].Content) != 1 {
				t.Fatalf("HeadRefs(%q, %d) = %q, tree %s", row.source, row.limit, got, raw)
			}
			value := doc.Content[0].Content[0]
			if value.Type != "text" || value.Text != row.content || len(value.Marks) != 1 || value.Marks[0].Type != "inlineCode" {
				t.Fatalf("HeadRefs(%q, %d) = %q, tree %s, want code text %q", row.source, row.limit, got, raw, row.content)
			}
		})
	}
}

func TestHeadRefsKeepsCodeAcrossATruncatedPartialLine(t *testing.T) {
	const limit = 10
	window := "See `" + strings.Repeat("x", limit+longestWholeReferenceRunes-len("See `\n ")) + "\n "
	source := window + "continued` tail"
	if got := mustHeadRefs(t, source, limit, "…", text.Origins{}); got != "See…" {
		t.Fatalf("HeadRefs(partial line, %d) = %q, want %q", limit, got, "See…")
	}
}
