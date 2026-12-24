package cuts

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// records is the directory of the cut records the repository keeps.
const records = "../../testnats/testdata/hooked/cuts"

// A cut's record says whether the cut carries the fix's member and whether its base carries the
// fix, each once, in either order, and nothing else. A record that lacks a statement, so that it
// would pass by saying nothing, repeats one, or holds any other line is refused, and so are a
// missing record and a commit that is not the seven-character name a record takes.
func TestACutRecordStatesTheMemberAndTheBaseOnceEach(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, text string
		want       Record
		fails      string
	}{
		{"a cut with the member on a base without the fix", "member: yes\nbase: no\n", Record{Member: true}, ""},
		{"a cut without the member on a base with the fix, the base first", "base: yes\nmember: no\n", Record{Base: true}, ""},
		{"a record with no line feed at its end", "member: no\nbase: no", Record{}, ""},
		{"a record that lacks its member statement", "base: no\n", Record{}, "whether the cut carries the fix's member"},
		{"a record that lacks its base statement", "member: yes\n", Record{}, "whether its base carries the fix"},
		{"an empty record", "", Record{}, "whether the cut carries the fix's member"},
		{"a statement made twice", "member: no\nbase: no\nmember: no\n", Record{}, "more than once"},
		{"a statement made again with the other answer", "member: no\nbase: no\nmember: yes\n", Record{}, "more than once"},
		{"a line that states the base release", "member: no\nbase: no\nversion: 2.15.4\n", Record{}, "holds the line"},
		{"an answer other than yes or no", "member: true\nbase: no\n", Record{}, "holds the line"},
		{"a blank line", "member: no\n\nbase: no\n", Record{}, "holds the line"},
		{"a line that ends in a carriage return", "member: no\r\nbase: no\n", Record{}, "holds the line"},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "abc1234"), []byte(row.text), 0o644); err != nil {
			t.Fatal(err)
		}
		got, err := Read(dir, "abc1234")
		switch {
		case row.fails == "" && (err != nil || got != row.want):
			t.Errorf("%s: Read answered %+v, %v, want %+v", row.name, got, err, row.want)
		case row.fails != "" && (err == nil || !strings.Contains(err.Error(), row.fails)):
			t.Errorf("%s: Read answered %+v, %v, want an error naming %q", row.name, got, err, row.fails)
		}
	}

	dir := t.TempDir()
	if _, err := Read(dir, "0123456"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a cut with no record: Read answered %v, want an error wrapping fs.ErrNotExist", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "9e6ca93"), []byte("member: no\nbase: no\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, commit := range []string{"9e6ca93e0c1f", "9E6CA93", "9e6ca9", "../cuts"} {
		if _, err := Read(dir, commit); err == nil || !strings.Contains(err.Error(), "seven lowercase hex digits") {
			t.Errorf("the commit %q: Read answered %v, want an error naming the seven lowercase hex digits a record's name takes", commit, err)
		}
	}
}

// Every record the repository keeps is named for its cut's seven-character commit and reads.
func TestEveryCutRecordReads(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(records)
	if err != nil {
		t.Fatalf("read the directory of cut records: %v", err)
	}
	for _, entry := range entries {
		if _, err := Read(records, entry.Name()); err != nil {
			t.Error(err)
		}
	}
}
