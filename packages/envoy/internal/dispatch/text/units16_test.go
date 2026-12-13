package text

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf16"
)

// units16Case is one row of testdata/cases/units16.json: a text, a position in UTF-16 units and
// an offset in bytes, with the answer of each meaning of a position. Each reader's test reads the
// columns of its own meaning from the same file, by a path relative to its package:
//   - text is written as Go writes the inside of a string literal, so a byte that is not UTF-8
//     stands in it as \xff, which JSON cannot hold;
//   - display: where the position falls as a display position (DisplayByte16), which clamps: the
//     byte offset, and whether the position falls between the two units of a surrogate pair;
//   - write: the position as a write range's offset (WriteByte16), a byte offset or "refused";
//   - write_units: the byte offset as a write range's offset (WriteOffset16), a count of units or
//     "refused";
//   - units: the text's length in units (Units16).
type units16Case struct {
	Text     string `json:"text"`
	Position int    `json:"position"`
	Offset   int    `json:"offset"`
	Display  struct {
		Offset int  `json:"offset"`
		Inside bool `json:"inside"`
	} `json:"display"`
	Write      json.RawMessage `json:"write"`
	WriteUnits json.RawMessage `json:"write_units"`
	Units      int             `json:"units"`
}

// units16Columns is every column a row of the table holds, each with a value.
var units16Columns = []string{"text", "position", "offset", "display", "write", "write_units", "units"}

// units16Texts are the texts the table holds rows of: empty, ASCII, a character of two bytes, two
// of three, one above U+FFFF, that one between two ASCII characters, a byte that is not UTF-8, and
// a mix of them all.
var units16Texts = []string{"", "abc", "é", "日本", "😀", "a😀b", "\xff", "aé\xff日😀b"}

// readUnits16Cases reads the table and holds its shape: every row holds each column and no other,
// with a value, and its text unquoted; the rows' texts are units16Texts, and each text has a row
// at every position from -1 to one past its last unit (0, inside each character above U+FFFF,
// between characters, the end, one past it, and -1) and rows at the byte offsets -1, 0, its end
// and one past it.
func readUnits16Cases(t *testing.T) []units16Case {
	t.Helper()
	raw, err := os.ReadFile("testdata/cases/units16.json")
	if err != nil {
		t.Fatalf("read the UTF-16 cases: %v", err)
	}
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("read the UTF-16 cases as rows: %v", err)
	}
	for index, row := range rows {
		if columns := slices.Sorted(maps.Keys(row)); !slices.Equal(columns, slices.Sorted(slices.Values(units16Columns))) {
			t.Errorf("row %d holds the columns %q, want %q", index, columns, units16Columns)
		}
		for column, value := range row {
			if bytes.Equal(value, []byte("null")) {
				t.Errorf("row %d holds null in %s, want a value", index, column)
			}
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var cases []units16Case
	if err := decoder.Decode(&cases); err != nil {
		t.Fatalf("decode the UTF-16 cases: %v", err)
	}
	positions, offsets := map[string]map[int]bool{}, map[string]map[int]bool{}
	for index := range cases {
		text, err := strconv.Unquote(`"` + cases[index].Text + `"`)
		if err != nil {
			t.Fatalf("row %d: the text %q is not the inside of a Go string literal: %v", index, cases[index].Text, err)
		}
		cases[index].Text = text
		if positions[text] == nil {
			positions[text], offsets[text] = map[int]bool{}, map[int]bool{}
		}
		positions[text][cases[index].Position] = true
		offsets[text][cases[index].Offset] = true
	}
	if texts := slices.Sorted(maps.Keys(positions)); !slices.Equal(texts, slices.Sorted(slices.Values(units16Texts))) {
		t.Errorf("the rows hold the texts %q, want %q", texts, units16Texts)
	}
	for _, text := range units16Texts {
		for at := -1; at <= len(utf16.Encode([]rune(text)))+1; at++ {
			if !positions[text][at] {
				t.Errorf("no row of %q stands at the position %d", text, at)
			}
		}
		for _, at := range []int{-1, 0, len(text), len(text) + 1} {
			if !offsets[text][at] {
				t.Errorf("no row of %q stands at the byte offset %d", text, at)
			}
		}
	}
	return cases
}

// refusedOr reads a write column: refused, or the number it holds.
func refusedOr(t *testing.T, column json.RawMessage) (int, bool) {
	t.Helper()
	if string(column) == `"refused"` {
		return 0, true
	}
	number, err := strconv.Atoi(string(column))
	if err != nil {
		t.Fatalf("the write column %s is neither a number nor \"refused\"", column)
	}
	return number, false
}

// Each function of units16.go answers every row of the shared UTF-16 cases by its meaning: the
// counts (RuneUnits16 over each character, RunesUnits16, Units16) and the encoding (Encode16)
// answer the row's units, the display position (DisplayByte16) and the cut at it (HeadUnits16)
// answer its display column, and the two directions of a write range answer its write column
// (WriteByte16, from the position) and its write_units column (WriteOffset16, from the offset).
func TestEveryUTF16CaseHasOneAnswerForEachMeaning(t *testing.T) {
	for _, c := range readUnits16Cases(t) {
		name := strconv.Quote(c.Text) + " at " + strconv.Itoa(c.Position) + " and byte " + strconv.Itoa(c.Offset)
		t.Run(name, func(t *testing.T) {
			if got := Units16(c.Text); got != c.Units {
				t.Errorf("Units16 = %d, want units %d", got, c.Units)
			}
			if got := RunesUnits16([]rune(c.Text)); got != c.Units {
				t.Errorf("RunesUnits16 = %d, want units %d", got, c.Units)
			}
			each := 0
			for _, r := range c.Text {
				each += RuneUnits16(r)
			}
			if each != c.Units {
				t.Errorf("RuneUnits16 over each character sums to %d, want units %d", each, c.Units)
			}
			if got, want := Encode16(c.Text), utf16.Encode([]rune(c.Text)); !slices.Equal(got, want) || len(got) != c.Units {
				t.Errorf("Encode16 = %x, want utf16.Encode's %x, units %d", got, want, c.Units)
			}

			if offset, inside := DisplayByte16(c.Text, c.Position); offset != c.Display.Offset || inside != c.Display.Inside {
				t.Errorf("DisplayByte16 = %d, %t, want display %d, %t", offset, inside, c.Display.Offset, c.Display.Inside)
			}
			head, cut := HeadUnits16(c.Text, c.Position)
			if wantHead := c.Text[:c.Display.Offset]; head != wantHead || cut != (len(wantHead) < len(c.Text)) {
				t.Errorf("HeadUnits16 = %q, %t, want the text before the display offset, %q, cut %t", head, cut, wantHead, len(wantHead) < len(c.Text))
			}

			want, refused := refusedOr(t, c.Write)
			if got, err := WriteByte16(c.Text, c.Position); refused != (err != nil) || !refused && got != want {
				t.Errorf("WriteByte16 = %d, %v, want write %s", got, err, c.Write)
			}
			want, refused = refusedOr(t, c.WriteUnits)
			if got, err := WriteOffset16(c.Text, c.Offset); refused != (err != nil) || !refused && got != want {
				t.Errorf("WriteOffset16 = %d, %v, want write_units %s", got, err, c.WriteUnits)
			}
		})
	}
}

// units16Seeds are strings whose UTF-16 length is easy to get wrong: characters of every UTF-8
// width, the edges of the Basic Multilingual Plane and of Unicode, characters above U+FFFF whose
// UTF-16 pairs agree on one unit, and bytes that are not UTF-8 at all.
var units16Seeds = []string{
	"",
	"abc",
	"\x00",
	"\u00e9",           // two bytes in UTF-8
	"\u26A1",           // three bytes in UTF-8
	"\uFFFD",           // written literally, not standing for an invalid byte
	"\uFFFF",           // the last character of one unit
	"\U00010000",       // the first character of two units
	"\U0010FFFF",       // the last character of Unicode
	"\U0001F4CA",       // D83D DCCA
	"\U0001F4CB",       // D83D DCCB, the same high surrogate
	"\U0001F60A",       // D83D DE0A
	"\U0001FA0A",       // D83E DE0A, the same low surrogate under another high one
	"\xff",             // a lone invalid byte
	"\xed\xa0\x80",     // an encoded surrogate, three invalid bytes
	"\xf4\x90\x80\x80", // above U+10FFFF, four invalid bytes
	"\xc3",             // a truncated two-byte sequence
	"\xe2\x9a",         // a truncated three-byte sequence
	"\xf0\x9f\x93",     // a truncated four-byte sequence
	"a\u00e9\u26A1\U0001F4CA\x00z",
	"\xff\U0001F60A\xe2\x9ab\uFFFD\xf4\x90\x80\x80",
	"\U0001FA0A\xc3\U0010FFFF\xed\xa0\x80",
}

// Units16, RunesUnits16 and Encode16 agree with utf16.Encode on any string, valid UTF-8 or not,
// invalid bytes (one U+FFFD each) included. Plain go test runs the seeds, every one of
// units16Seeds and of the shared cases' texts.
func FuzzUnits16(f *testing.F) {
	for _, value := range append(slices.Clone(units16Seeds), units16Texts...) {
		f.Add(value)
	}
	f.Fuzz(func(t *testing.T, value string) {
		reference := utf16.Encode([]rune(value))
		if got := Units16(value); got != len(reference) {
			t.Errorf("Units16(%q) = %d, want %d", value, got, len(reference))
		}
		if got := RunesUnits16([]rune(value)); got != len(reference) {
			t.Errorf("RunesUnits16(%q) = %d, want %d", value, got, len(reference))
		}
		if got := Encode16(value); !slices.Equal(got, reference) {
			t.Errorf("Encode16(%q) = %x, want %x", value, got, reference)
		}
	})
}

// units16Sink keeps Units16's result alive so the compiler cannot drop the call being measured.
var units16Sink int

// Units16 runs on every text a walk passes, so it must count without building a slice to count.
func TestUnits16DoesNotAllocate(t *testing.T) {
	for _, value := range []string{"plain ascii text", "a\u00e9\u26A1\U0001F4CA", "a\xff\xed\xa0\x80b"} {
		if allocs := testing.AllocsPerRun(100, func() { units16Sink = Units16(value) }); allocs != 0 {
			t.Errorf("Units16(%q) allocates %v times per call, want 0", value, allocs)
		}
	}
}

// BenchmarkUnits16 counts a mebibyte of prose with accented and astral characters in it, the
// length of a long document's paragraph. A CPU profile of it names the frame the load test's
// codepaths reads the UTF-16 count by (codepaths.go, the write-path row len16).
func BenchmarkUnits16(b *testing.B) {
	const sentence = "The reader writes a comment between blocks: naïve café 𝔸lpha 😀 quote. "
	value := strings.Repeat(sentence, (1<<20)/len(sentence)+1)
	b.SetBytes(int64(len(value)))
	for b.Loop() {
		units16Sink = Units16(value)
	}
}

func TestOffsetsCountUTF16Units(t *testing.T) {
	for _, tc := range []struct {
		name  string
		body  string
		bytes []int // byte offsets between characters
		units []int // the same offsets in UTF-16 units
	}{
		// The emoji is outside the Basic Multilingual Plane: four bytes, two units.
		{"an astral character", "a😀b", []int{0, 1, 5, 6}, []int{0, 1, 3, 4}},
		{"a two-byte character", "é.", []int{0, 2, 3}, []int{0, 1, 2}},
		// A CR LF is two bytes and two units: the offsets are into the body as stored.
		{"a CR LF body", "a\r\n\r\nb", []int{0, 1, 2, 3, 5, 6}, []int{0, 1, 2, 3, 5, 6}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for index, byteOffset := range tc.bytes {
				units, err := WriteOffset16(tc.body, byteOffset)
				if err != nil || units != tc.units[index] {
					t.Errorf("WriteOffset16(%q, %d) = %d, %v; want %d", tc.body, byteOffset, units, err, tc.units[index])
				}
				back, err := WriteByte16(tc.body, tc.units[index])
				if err != nil || back != byteOffset {
					t.Errorf("WriteByte16(%q, %d) = %d, %v; want %d", tc.body, tc.units[index], back, err, byteOffset)
				}
			}
		})
	}

	// An offset inside a character, or past either end, is refused.
	body := "a😀é"
	for _, byteOffset := range []int{2, 3, 4, 6, -1, 8} {
		if units, err := WriteOffset16(body, byteOffset); err == nil {
			t.Errorf("WriteOffset16(%q, %d) = %d, want refused", body, byteOffset, units)
		}
	}
	// Unit 2 falls between the two halves of the emoji's surrogate pair.
	for _, units := range []int{2, -1, 5} {
		if byteOffset, err := WriteByte16(body, units); err == nil {
			t.Errorf("WriteByte16(%q, %d) = %d, want refused", body, units, byteOffset)
		}
	}
	if byteOffset, err := WriteByte16(body, 4); err != nil || byteOffset != len(body) {
		t.Errorf("WriteByte16(%q, 4) = %d, %v; want the body's end, %d", body, byteOffset, err, len(body))
	}
}
