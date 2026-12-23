package mentions

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type headRefsRow struct {
	Name     string `json:"name"`
	Text     string `json:"text"`
	Limit    int    `json:"limit"`
	Ellipsis string `json:"ellipsis"`
	Origin   string `json:"origin"`
	Head     string `json:"head"`
	Note     string `json:"note"`
}

var linkTails = strings.Repeat("](dispatch://CORE-1)", (1<<20)/len("](dispatch://CORE-1)"))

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
		if got := HeadRefs(row.Text, row.Limit, row.Ellipsis, text.NewOrigins(row.Origin)); got != row.Head {
			t.Errorf("%s: HeadRefs(%.80q, %d, %q, %q) = %.200q, want %.200q",
				row.Name, row.Text, row.Limit, row.Ellipsis, row.Origin, got, row.Head)
		}
	}
}

func TestHeadRefsReadsAWindowOfTheText(t *testing.T) {
	longAddress := "dispatch://CORE-1/artifact/" + strings.Repeat("x", 200)
	unit := "](dispatch://CORE-1)"
	for _, row := range []headRefsRow{
		{Name: "an address longer than the window is cut by runes", Text: "Read " + longAddress + strings.Repeat("x", 1000) + " now",
			Limit: 160, Ellipsis: "…", Head: ("Read " + longAddress + strings.Repeat("x", 1000))[:159] + "…"},
		{Name: "a code span whose closing backtick ends the window counts as crossing the cut",
			Text: "See `" + strings.Repeat("x", 1028) + "`` and more", Limit: 10, Ellipsis: "…", Head: "See…"},
		{Name: "a line of 1 MiB cut as a first line", Text: linkTails, Limit: 160, Ellipsis: "…", Head: strings.Repeat(unit, 7) + "](…"},
		{Name: "a line of 1 MiB cut as an excerpt", Text: linkTails, Limit: 240, Head: strings.Repeat(unit, 12)},
	} {
		if got := HeadRefs(row.Text, row.Limit, row.Ellipsis, text.NewOrigins(row.Origin)); got != row.Head {
			t.Errorf("%s: HeadRefs(%.80q, %d, %q, %q) = %.200q, want %.200q",
				row.Name, row.Text, row.Limit, row.Ellipsis, row.Origin, got, row.Head)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestLinkRangesDropOneLeadingByteOrderMark(t *testing.T) {
	const body = "[w]: https://x\n\n[w] and [v](dispatch://CORE-1)"
	plain := linkRanges(body)
	if len(plain) != 2 {
		t.Fatalf("linkRanges(%q) = %+v, want the reference link and the inline link", body, plain)
	}
	want := make([]linkRange, len(plain))
	for index, link := range plain {
		want[index] = linkRange{open: link.open + 3, words: link.words + 3, close: link.close + 3}
	}
	if got := linkRanges("\ufeff" + body); !slices.Equal(got, want) {
		t.Errorf("linkRanges(%q) = %+v, want %+v", "\ufeff"+body, got, want)
	}
	inline := linkRange{open: plain[1].open + 6, words: plain[1].words + 6, close: plain[1].close + 6}
	if got := linkRanges("\ufeff\ufeff" + body); !slices.Equal(got, []linkRange{inline}) {
		t.Errorf("linkRanges(%q) = %+v, want %+v alone", "\ufeff\ufeff"+body, got, inline)
	}
}

func TestHeadRefsOfPieceReadsTheLeadingMarkAsText(t *testing.T) {
	address := "dispatch://CORE-1/artifact/" + strings.Repeat("a", 600)
	for _, row := range []struct {
		piece    string
		limit    int
		ellipsis string
		head     string
		whole    bool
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
		if got := HeadRefsOfPiece(row.piece, row.limit, row.ellipsis, text.Origins{}); got != row.head {
			t.Errorf("HeadRefsOfPiece(%.80q, %d, %q) = %.200q, want %.200q", row.piece, row.limit, row.ellipsis, got, row.head)
		}
		if whole := HeadRefs(row.piece, row.limit, row.ellipsis, text.Origins{}); (whole != row.head) != row.whole {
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
		if strings.HasPrefix(row.Text, text.ByteOrderMark) {
			continue
		}
		origins := text.NewOrigins(row.Origin)
		if got, want := HeadRefsOfPiece(row.Text, row.Limit, row.Ellipsis, origins), HeadRefs(row.Text, row.Limit, row.Ellipsis, origins); got != want {
			t.Errorf("%s: HeadRefsOfPiece(%.80q, %d, %q, %q) = %.200q, want HeadRefs' %.200q",
				row.Name, row.Text, row.Limit, row.Ellipsis, row.Origin, got, want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestHeadRefsCostsTheSameOnABodyOfAnyLength(t *testing.T) {
	keys := strings.Repeat("CORE-1 ", (1<<20)/len("CORE-1 "))
	const link = "[x](dispatch://CORE-1)"
	links := strings.Repeat(link, (1<<20)/len(link))
	if got, want := HeadRefs(links, 160, "…", text.Origins{}), strings.Repeat(link, 7)+"…"; got != want {
		t.Fatalf("the first cut of a line of links = %q, want %q: the cut did not read the links", got, want)
	}
	origins := text.NewOrigins("https://dispatch.example")
	for _, body := range []struct{ name, text string }{{"links", links}, {"link tails", linkTails}, {"keys", keys}} {
		short := body.text[:4<<10]
		for cut := range 50 {
			limit, ellipsis := 160+cut*7, []string{"…", ""}[cut%2]
			before := headWork()
			HeadRefs(short, limit, ellipsis, origins)
			want := headWork() - before
			before = headWork()
			HeadRefs(body.text, limit, ellipsis, origins)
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
