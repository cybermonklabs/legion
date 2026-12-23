// Package units16cases is what the tests of text and of every package that counts a text in
// UTF-16 units share of text/testdata/cases/units16.json, the table text's functions and each of
// their readers answer alike: one row's schema (Case), the table's decoder (Read), the reader of
// a write column (RefusedOr), and the strings whose UTF-16 length is easy to get wrong, which the
// fuzz tests seed from (Seeds). No production code imports it, and it imports no package of the
// module, so text's own tests can use it.
package units16cases

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"slices"
	"strconv"
	"testing"
	"unicode/utf16"
)

// Case is one row of the table: a text, a position in UTF-16 units and an offset in bytes, with
// the answer of each meaning of a position. Each reader's test reads the columns of its own
// meaning:
//   - Text, written in the file as Go writes the inside of a string literal, so a byte that is not
//     UTF-8 stands in it as \xff, which JSON cannot hold, and unquoted by Read;
//   - Display: where the position falls as a display position (DisplayByte16), which clamps: the
//     byte offset, and whether the position falls between the two units of a surrogate pair;
//   - Write: the position as a write range's offset (WriteByte16), a byte offset or "refused";
//   - WriteUnits: the byte offset as a write range's offset (WriteOffset16), a count of units or
//     "refused";
//   - Units: the text's length in units (Units16).
type Case struct {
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

// Columns is every column a row of the table holds, each with a value.
var Columns = []string{"text", "position", "offset", "display", "write", "write_units", "units"}

// Texts are the texts the table holds rows of: empty, ASCII, a character of two bytes, two of
// three, one above U+FFFF, that one between two ASCII characters, a byte that is not UTF-8, and a
// mix of them all.
var Texts = []string{"", "abc", "é", "日本", "😀", "a😀b", "\xff", "aé\xff日😀b"}

// Seeds are strings whose UTF-16 length is easy to get wrong: characters of every UTF-8
// width, the edges of the Basic Multilingual Plane and of Unicode, characters above U+FFFF whose
// UTF-16 pairs agree on one unit, and bytes that are not UTF-8 at all. text's FuzzUnits16 counts
// them and pmdoc's FuzzContext16MatchesFrozen cuts them.
var Seeds = []string{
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

// Read reads the table at path, which the calling test names relative to its own package
// directory, and holds its shape: every row holds each column and no other, with a value, and its
// text unquoted; the rows' texts are Texts, and each text has a row at every position from -1 to
// one past its last unit (0, inside each character above U+FFFF, between characters, the end,
// one past it, and -1) and rows at the byte offsets -1, 0, its end and one past it.
func Read(t testing.TB, path string) []Case {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the UTF-16 cases: %v", err)
	}
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("read the UTF-16 cases as rows: %v", err)
	}
	for index, row := range rows {
		if columns := slices.Sorted(maps.Keys(row)); !slices.Equal(columns, slices.Sorted(slices.Values(Columns))) {
			t.Errorf("row %d holds the columns %q, want %q", index, columns, Columns)
		}
		for column, value := range row {
			if bytes.Equal(value, []byte("null")) {
				t.Errorf("row %d holds null in %s, want a value", index, column)
			}
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var cases []Case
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
	if texts := slices.Sorted(maps.Keys(positions)); !slices.Equal(texts, slices.Sorted(slices.Values(Texts))) {
		t.Errorf("the rows hold the texts %q, want %q", texts, Texts)
	}
	for _, text := range Texts {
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

// RefusedOr reads a write column: refused, or the number it holds.
func RefusedOr(t testing.TB, column json.RawMessage) (int, bool) {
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
