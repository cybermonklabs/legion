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

var Columns = []string{"text", "position", "offset", "display", "write", "write_units", "units"}

var Texts = []string{"", "abc", "é", "日本", "😀", "a😀b", "\xff", "aé\xff日😀b"}

var Seeds = []string{
	"",
	"abc",
	"\x00",
	"\u00e9",
	"\u26A1",
	"\uFFFD",
	"\uFFFF",
	"\U00010000",
	"\U0010FFFF",
	"\U0001F4CA",
	"\U0001F4CB",
	"\U0001F60A",
	"\U0001FA0A",
	"\xff",
	"\xed\xa0\x80",
	"\xf4\x90\x80\x80",
	"\xc3",
	"\xe2\x9a",
	"\xf0\x9f\x93",
	"a\u00e9\u26A1\U0001F4CA\x00z",
	"\xff\U0001F60A\xe2\x9ab\uFFFD\xf4\x90\x80\x80",
	"\U0001FA0A\xc3\U0010FFFF\xed\xa0\x80",
}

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
