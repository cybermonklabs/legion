package filetext_test

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/filetext"
)

// textCase is one file's bytes and what the text test answers for them: whether they are a text
// file, and its file text where they are.
type textCase struct {
	name    string
	content []byte
	text    bool
	want    string
}

// mib is filetext.TextLimit, the 1 MiB a file text holds at most.
const mib = 1 << 20

// textCases are the files the text test is read against. Each row that is text past 1 MiB, or
// that holds a character across that point, has a control beside it whose cut falls elsewhere,
// so a test that cut at 1 MiB with no care for characters, or that never cut, fails a row.
func textCases() []textCase {
	ascii := strings.Repeat("abcdefgh", mib/8)
	return []textCase{
		{name: "ASCII", content: []byte("SELECT 1;\n-- whose project label differs from its owner\n"), text: true,
			want: "SELECT 1;\n-- whose project label differs from its owner\n"},
		{name: "multi-byte text", content: []byte("naïve café — 東京 🙂\n"), text: true, want: "naïve café — 東京 🙂\n"},
		{name: "empty", content: []byte{}, text: true, want: ""},
		// Go's http.DetectContentType reads 512 bytes, so a NUL after them is what it misses.
		{name: "a NUL after byte 512", content: []byte("a phrase before the NUL " + strings.Repeat("x", 600) + "\x00tail"), text: false},
		{name: "a Latin-1 byte", content: []byte("caf\xe9 au lait, a phrase in Latin-1\n"), text: false},
		{name: "a character cut short at the end", content: []byte("ends inside \xe6\x9d"), text: false},
		{name: "exactly 1 MiB", content: []byte(ascii), text: true, want: ascii},
		{name: "2 MiB", content: []byte(ascii + strings.Repeat("after the first MiB ", mib/20)), text: true, want: ascii},
		// The whole file is read for the test, not its first 1 MiB alone.
		{name: "a NUL after 1 MiB", content: []byte(ascii + "past it \x00"), text: false},
		{name: "a Latin-1 byte after 1 MiB", content: []byte(ascii + "past it \xe9"), text: false},
		{name: "a 2-byte character across the 1 MiB point", content: []byte(ascii[:mib-1] + "é and on"), text: true, want: ascii[:mib-1]},
		{name: "a 3-byte character across the 1 MiB point", content: []byte(ascii[:mib-2] + "東 and on"), text: true, want: ascii[:mib-2]},
		{name: "a 4-byte character across the 1 MiB point", content: []byte(ascii[:mib-3] + "🙂 and on"), text: true, want: ascii[:mib-3]},
		// The control of the three above: a character that ends at the 1 MiB point is kept.
		{name: "a 2-byte character ending at the 1 MiB point", content: []byte(ascii[:mib-2] + "é and on"), text: true, want: ascii[:mib-2] + "é"},
	}
}

// TestATextFileIsValidUTF8WithNoNULAndItsTextIsItsFirstMiBCutAtACharacter: a file is text when
// all of its bytes are valid UTF-8 and none is NUL, and its file text is its first 1 MiB, cut back
// to the last whole character.
func TestATextFileIsValidUTF8WithNoNULAndItsTextIsItsFirstMiBCutAtACharacter(t *testing.T) {
	t.Parallel()
	if filetext.TextLimit != mib {
		t.Fatalf("filetext.TextLimit = %d, want 1 MiB (%d)", filetext.TextLimit, mib)
	}
	for _, row := range textCases() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			text, isText := filetext.Text(row.content)
			requireText(t, "Text", row, text, isText)
		})
	}
}

// TestReadTextAnswersAsTextDoesWhateverPiecesTheBytesArriveIn: the text test of a stream (a file
// read from the file store) answers what the test of its bytes answers, whether the reader hands
// the bytes over at once, one at a time, so that every character arrives split, half a buffer at
// a time, or with its end of file beside its last bytes.
func TestReadTextAnswersAsTextDoesWhateverPiecesTheBytesArriveIn(t *testing.T) {
	t.Parallel()
	readers := []struct {
		name string
		of   func([]byte) io.Reader
	}{
		{"whole", func(b []byte) io.Reader { return bytes.NewReader(b) }},
		{"one byte at a time", func(b []byte) io.Reader { return iotest.OneByteReader(bytes.NewReader(b)) }},
		{"half at a time", func(b []byte) io.Reader { return iotest.HalfReader(bytes.NewReader(b)) }},
		{"end of file with the last bytes", func(b []byte) io.Reader { return iotest.DataErrReader(bytes.NewReader(b)) }},
	}
	for _, row := range textCases() {
		for _, reader := range readers {
			t.Run(row.name+"/"+reader.name, func(t *testing.T) {
				t.Parallel()
				text, isText, err := filetext.ReadText(reader.of(row.content), int64(len(row.content)))
				if err != nil {
					t.Fatalf("ReadText: %v", err)
				}
				requireText(t, "ReadText", row, text, isText)
			})
		}
	}
}

// TestReadTextAnswersTheReadersFailure: a read that fails is no answer about the file, text or
// not, so ReadText answers the failure.
func TestReadTextAnswersTheReadersFailure(t *testing.T) {
	t.Parallel()
	failure := errors.New("the bucket went away")
	reader := io.MultiReader(strings.NewReader("a text file's first bytes "), iotest.ErrReader(failure))
	text, isText, err := filetext.ReadText(reader, 64)
	if !errors.Is(err, failure) || isText || text != "" {
		t.Fatalf("ReadText of a reader that fails = (%d bytes, %v, %v), want (0 bytes, false, %v)", len(text), isText, err, failure)
	}
}

// requireText fails t where text and isText, the answer of the test named by, are not row's.
func requireText(t *testing.T, by string, row textCase, text string, isText bool) {
	t.Helper()
	if isText != row.text {
		t.Fatalf("%s says text=%v, want %v", by, isText, row.text)
	}
	if text != row.want {
		t.Fatalf("%s answered %d bytes of text ending %q, want %d bytes ending %q", by, len(text), tail(text), len(row.want), tail(row.want))
	}
}

// tail is the last 16 bytes of s, what a failure prints of a text of a MiB.
func tail(s string) string {
	if len(s) <= 16 {
		return s
	}
	return s[len(s)-16:]
}
