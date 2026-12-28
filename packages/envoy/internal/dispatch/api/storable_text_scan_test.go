package api

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// TestUnstorableTextReaderAnswersAsReadRuneDoes holds unstorableTextReader, which reads the runes a
// bufio.Reader already holds in place, to the answers of the scan it replaced, one ReadRune per
// rune (unstorableTextByRunes): the same refusal at the same character, the same error, the same
// reads of the source, both up to the answer and through the drain a multipart part gets after it,
// and the same answers to UnreadRune and UnreadByte after it. It reads texts chosen for the edges
// of the buffer, then texts drawn from fragments of each kind the scan tells apart. It is a test
// and not a fuzz target because rules_go hands each fuzz target to every shard of api_test, and
// api_test_shards_test refuses a case that more than one shard lists.
func TestUnstorableTextReaderAnswersAsReadRuneDoes(t *testing.T) {
	t.Parallel()
	boundary := strings.Repeat("a", 4095)
	cases := []scanCase{
		{text: "", buffer: 4096, failAt: -1},
		{text: "plain words", buffer: 4096, failAt: -1},
		{text: boundary + "😀 after", buffer: 4096, failAt: -1},
		{text: boundary[:4094] + "€ after", buffer: 4096, failAt: -1},
		{text: boundary[:4093] + "é\x00", buffer: 4096, failAt: -1},
		{text: "fourteen bytes😀 and on", buffer: 16, failAt: -1},
		{text: "fifteen bytes..é", buffer: 16, failAt: -1},
		{text: "split 😀 across reads", buffer: 16, reads: []byte{1}, failAt: -1},
		{text: "\x00 first", buffer: 4096, failAt: -1},
		{text: boundary + "\x00", buffer: 4096, failAt: -1},
		{text: "😀\x00 after a two-unit character", buffer: 4096, failAt: -1},
		{text: "a 😀 two-unit character held in the buffer before \x00", buffer: 4096, failAt: -1},
		{text: "a 😀 two-unit character held in the buffer before \xff", buffer: 4096, failAt: -1},
		{text: "a \uFFFD written in UTF-8 is no refusal \x00", buffer: 4096, failAt: -1},
		{text: "lone continuation \x80", buffer: 4096, failAt: -1},
		{text: "truncated at the end \xc3", buffer: 4096, failAt: -1},
		{text: boundary + "\xe2\x82", buffer: 4096, failAt: -1},
		{text: "truncated inside \xe2\x82x", buffer: 4096, failAt: -1},
		{text: "overlong \xc0\xaf", buffer: 4096, failAt: -1},
		{text: "surrogate \xed\xa0\x80", buffer: 4096, failAt: -1},
		{text: "past U+10FFFF \xf4\x90\x80\x80", buffer: 4096, failAt: -1},
		{text: "never UTF-8 \xff and \xf5", buffer: 16, reads: []byte{3, 1, 7}, failAt: -1},
		{text: "the source fails inside the text", buffer: 16, reads: []byte{5}, failAt: 11},
		{text: "the source fails with the bytes it gives", buffer: 16, reads: []byte{6}, failAt: 9, together: true},
		{text: "the source ends with the bytes it gives", buffer: 16, reads: []byte{6}, failAt: -1, together: true},
		{text: "the source fails inside é", buffer: 16, failAt: 25, together: true},
		{text: "a source that only stalls", buffer: 16, reads: []byte{0}, failAt: -1},
		{text: "a source that stalls between reads", buffer: 16, reads: []byte{0, 0, 3}, failAt: -1},
		{text: boundary + "é and the source fails", buffer: 4096, failAt: 4096},
		{text: strings.Repeat("t", 11<<20-1) + "\x00", buffer: 4096, failAt: -1},
	}
	fragments := []string{"a", "plain words ", "é", "€", "😀", "\uFFFD"}
	refused := []string{"\x00", "\x80", "\xc3", "\xe2\x82", "\xc0\xaf", "\xed\xa0\x80", "\xf4\x90\x80\x80", "\xff", "\xf5"}
	random := rand.New(rand.NewPCG(9347, 1))
	for range 2000 {
		var text strings.Builder
		for range random.IntN(48) {
			if random.IntN(24) == 0 {
				text.WriteString(refused[random.IntN(len(refused))])
			} else {
				text.WriteString(fragments[random.IntN(len(fragments))])
			}
		}
		drawn := scanCase{text: text.String(), buffer: 16 + random.IntN(48), failAt: -1, together: random.IntN(2) == 0}
		for range random.IntN(4) {
			drawn.reads = append(drawn.reads, byte(random.IntN(25)))
		}
		if random.IntN(3) == 0 {
			drawn.failAt = random.IntN(len(drawn.text) + 1)
		}
		cases = append(cases, drawn)
	}
	for _, c := range cases {
		unreads := []string{"", "UnreadRune", "UnreadByte"}
		if len(c.text) >= scanLongText {
			unreads = unreads[:1]
		}
		for _, unread := range unreads {
			if failure := c.compare(unread); failure != "" {
				t.Fatalf("%q in a buffer of %d, reads %v, failing at %d (with its bytes: %t): %s", c.text, c.buffer, c.reads, c.failAt, c.together, failure)
			}
		}
	}
}

// scanLongText is the size from which a text is read once, as the multipart part reads it: the
// unread answers depend only on how the text ends, which the short texts cover, and both scans
// read a strings.Reader one ReadRune per rune, so the 11 MiB text would add time and no case.
const scanLongText = 64 << 10

// scanCase is one text the scan reads through a bufio.Reader of buffer bytes over a scanSource.
type scanCase struct {
	text     string
	buffer   int
	reads    []byte
	failAt   int
	together bool
}

// compare reads c with both scans and answers how they differ, or nothing. After the answer it
// calls unread, if any, on both readers and reads back what it put back, then drains them (see
// drainScanned). With no unread it also reads c from a strings.Reader, for a text under
// scanLongText.
func (c scanCase) compare(unread string) string {
	if unread == "" && len(c.text) < scanLongText {
		wantRefusal, wantErr := unstorableTextByRunes("metadata", strings.NewReader(c.text))
		gotRefusal, gotErr := unstorableTextReader("metadata", strings.NewReader(c.text))
		if !reflect.DeepEqual(gotRefusal, wantRefusal) || gotErr != wantErr {
			return fmt.Sprintf("from a strings.Reader the scan answers %v, %v; one ReadRune per rune answers %v, %v", gotRefusal, gotErr, wantRefusal, wantErr)
		}
	}
	old := &scanSource{data: []byte(c.text), reads: c.reads, failAt: c.failAt, together: c.together}
	bulk := &scanSource{data: []byte(c.text), reads: c.reads, failAt: c.failAt, together: c.together}
	oldReader, bulkReader := bufio.NewReaderSize(old, c.buffer), bufio.NewReaderSize(bulk, c.buffer)
	wantRefusal, wantErr := unstorableTextByRunes("metadata", oldReader)
	gotRefusal, gotErr := unstorableTextReader("metadata", bulkReader)
	if !reflect.DeepEqual(gotRefusal, wantRefusal) || gotErr != wantErr {
		return fmt.Sprintf("the scan answers %v, %v; one ReadRune per rune answers %v, %v", gotRefusal, gotErr, wantRefusal, wantErr)
	}
	if !reflect.DeepEqual(bulk.log, old.log) {
		return fmt.Sprintf("up to its answer the scan read the source as %v; one ReadRune per rune read it as %v", bulk.log, old.log)
	}
	var wantUnread, gotUnread error
	var wantBack, gotBack string
	switch unread {
	case "UnreadRune":
		wantUnread, gotUnread = oldReader.UnreadRune(), bulkReader.UnreadRune()
		wantBack, gotBack = readBackRune(oldReader), readBackRune(bulkReader)
	case "UnreadByte":
		wantUnread, gotUnread = oldReader.UnreadByte(), bulkReader.UnreadByte()
		wantBack, gotBack = readBackByte(oldReader), readBackByte(bulkReader)
	}
	if gotUnread != wantUnread || gotBack != wantBack {
		return fmt.Sprintf("after the scan %s answers %v and reads back %s; after one ReadRune per rune it answers %v and reads back %s",
			unread, gotUnread, gotBack, wantUnread, wantBack)
	}
	wantDrained, wantDrainErr := drainScanned(oldReader, unread == "")
	gotDrained, gotDrainErr := drainScanned(bulkReader, unread == "")
	if gotDrained != wantDrained || gotDrainErr != wantDrainErr || !reflect.DeepEqual(bulk.log, old.log) {
		return fmt.Sprintf("after the answer the drain read %s (%v) through %v; after one ReadRune per rune it read %s (%v) through %v",
			gotDrained, gotDrainErr, bulk.log, wantDrained, wantDrainErr, old.log)
	}
	return ""
}

// drainScanned reads the rest of reader. Like the multipart part, it copies to io.Discard, whose
// read sizes the source log keeps, and answers the count; else it answers the bytes it read.
func drainScanned(reader *bufio.Reader, likeThePart bool) (string, error) {
	if likeThePart {
		drained, err := io.Copy(io.Discard, reader)
		return fmt.Sprintf("%d bytes", drained), err
	}
	var drained bytes.Buffer
	_, err := io.Copy(&drained, reader)
	return fmt.Sprintf("%q", drained.Bytes()), err
}

func readBackRune(reader *bufio.Reader) string {
	char, width, err := reader.ReadRune()
	return fmt.Sprintf("%q (%d bytes, %v)", char, width, err)
}

func readBackByte(reader *bufio.Reader) string {
	read, err := reader.ReadByte()
	return fmt.Sprintf("0x%02X (%v)", read, err)
}

var errScanSource = errors.New("the source fails")

// scanSource answers reads of data in the sizes reads names, in turn (no sizes means as much as the
// caller asks). A size of 0 answers an empty read, which bufio refuses with io.ErrNoProgress after
// 100 in a row; after 200 empty reads in all a 0 reads one byte, so a drain that never gives up
// still ends. It fails with errScanSource once it reaches failAt,
// when 0 <= failAt < len(data). With together, the read that reaches the end or failAt answers its
// bytes with io.EOF or errScanSource, as a multipart part may. log keeps each read: what the caller
// asked, what it got, and the error.
type scanSource struct {
	data     []byte
	reads    []byte
	failAt   int
	together bool
	at       int
	turn     int
	empty    int
	log      []string
}

func (s *scanSource) Read(p []byte) (int, error) {
	n, err := s.read(p)
	s.log = append(s.log, fmt.Sprintf("%d:%d:%v", len(p), n, err))
	return n, err
}

func (s *scanSource) read(p []byte) (int, error) {
	end := len(s.data)
	if s.failAt >= 0 && s.failAt < end {
		end = s.failAt
	}
	if s.at >= end {
		if end < len(s.data) {
			return 0, errScanSource
		}
		return 0, io.EOF
	}
	want := len(p)
	if len(s.reads) > 0 {
		want = min(want, int(s.reads[s.turn%len(s.reads)]))
		s.turn++
		if want == 0 && s.empty < 200 {
			s.empty++
			return 0, nil
		}
		want = max(1, want)
	}
	n := copy(p[:want], s.data[s.at:end])
	s.at += n
	if s.together && s.at == end {
		if end < len(s.data) {
			return n, errScanSource
		}
		return n, io.EOF
	}
	return n, nil
}

// unstorableTextByRunes is unstorableTextReader as it read every value before it read a
// bufio.Reader's held runes in place: one ReadRune per rune.
func unstorableTextByRunes(field string, value interface {
	io.RuneScanner
	io.ByteReader
}) (*apiError, error) {
	units := 0
	for {
		char, width, err := value.ReadRune()
		if err == io.EOF {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		switch {
		case char == 0:
			return errorf(apicode.NULCharacter,
				"%s holds a NUL character (U+0000) at character %d, which Dispatch cannot store", field, units+1), nil
		case char == utf8.RuneError && width == 1:
			if err := value.UnreadRune(); err != nil {
				return nil, err
			}
			invalid, err := value.ReadByte()
			if err != nil {
				return nil, err
			}
			return errorf(apicode.InvalidUTF8,
				"%s holds a byte that is not UTF-8 (0x%02X) at character %d, which Dispatch cannot store", field, invalid, units+1), nil
		}
		units += text.RuneUnits16(char)
	}
}
