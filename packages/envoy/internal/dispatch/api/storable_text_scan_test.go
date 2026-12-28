package api

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// FuzzUnstorableTextReaderAnswersAsReadRuneDoes holds unstorableTextReader, which reads the runes a
// bufio.Reader already holds in place, to the answers of the scan it replaced, one ReadRune per
// rune (unstorableTextByRunes): the same refusal at the same character, the same error, and the
// same reads of the source, both up to the answer and through the drain a multipart part gets
// after it. The source answers reads of the sizes reads names, in turn, and fails at failAt when
// failAt falls inside the text. Its seeds run as a test in every run of the no-database part.
func FuzzUnstorableTextReaderAnswersAsReadRuneDoes(f *testing.F) {
	boundary := strings.Repeat("a", 4095)
	for _, seed := range []struct {
		text   string
		buffer uint16
		reads  []byte
		failAt int32
	}{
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
		{text: "lone continuation \x80", buffer: 4096, failAt: -1},
		{text: "truncated at the end \xc3", buffer: 4096, failAt: -1},
		{text: boundary + "\xe2\x82", buffer: 4096, failAt: -1},
		{text: "truncated inside \xe2\x82x", buffer: 4096, failAt: -1},
		{text: "overlong \xc0\xaf", buffer: 4096, failAt: -1},
		{text: "surrogate \xed\xa0\x80", buffer: 4096, failAt: -1},
		{text: "past U+10FFFF \xf4\x90\x80\x80", buffer: 4096, failAt: -1},
		{text: "never UTF-8 \xff and \xf5", buffer: 16, reads: []byte{3, 1, 7}, failAt: -1},
		{text: "the source fails inside the text", buffer: 16, reads: []byte{5}, failAt: 11},
		{text: boundary + "é and the source fails", buffer: 4096, failAt: 4096},
		{text: strings.Repeat("t", 11<<20-1) + "\x00", buffer: 4096, failAt: -1},
	} {
		f.Add([]byte(seed.text), seed.buffer, seed.reads, seed.failAt)
	}
	f.Fuzz(func(t *testing.T, data []byte, buffer uint16, reads []byte, failAt int32) {
		size := max(16, int(buffer)%4097)
		old := &scanSource{data: data, reads: reads, failAt: int(failAt)}
		bulk := &scanSource{data: data, reads: reads, failAt: int(failAt)}
		oldReader, bulkReader := bufio.NewReaderSize(old, size), bufio.NewReaderSize(bulk, size)
		wantRefusal, wantErr := unstorableTextByRunes("metadata", oldReader)
		gotRefusal, gotErr := unstorableTextReader("metadata", bulkReader)
		if !reflect.DeepEqual(gotRefusal, wantRefusal) || gotErr != wantErr {
			t.Fatalf("buffer %d: the scan answers %v, %v; one ReadRune per rune answers %v, %v", size, gotRefusal, gotErr, wantRefusal, wantErr)
		}
		if !reflect.DeepEqual(bulk.log, old.log) {
			t.Fatalf("buffer %d: up to its answer the scan read the source as %v; one ReadRune per rune read it as %v", size, bulk.log, old.log)
		}
		wantDrained, wantDrainErr := io.Copy(io.Discard, oldReader)
		gotDrained, gotDrainErr := io.Copy(io.Discard, bulkReader)
		if gotDrained != wantDrained || gotDrainErr != wantDrainErr || !reflect.DeepEqual(bulk.log, old.log) {
			t.Fatalf("buffer %d: after the answer the drain read %d bytes (%v) through %v; after one ReadRune per rune it read %d (%v) through %v",
				size, gotDrained, gotDrainErr, bulk.log, wantDrained, wantDrainErr, old.log)
		}
	})
}

var errScanSource = errors.New("the source fails")

// scanSource answers reads of data in the sizes reads names, in turn (each size at least 1; no
// sizes means as much as the caller asks), and fails with errScanSource once it reaches failAt,
// when 0 <= failAt < len(data). log keeps each read: what the caller asked, what it got, and the
// error.
type scanSource struct {
	data   []byte
	reads  []byte
	failAt int
	at     int
	turn   int
	log    []string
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
		want = min(want, max(1, int(s.reads[s.turn%len(s.reads)])))
		s.turn++
	}
	n := copy(p[:want], s.data[s.at:end])
	s.at += n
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
