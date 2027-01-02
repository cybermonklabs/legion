// Package filetext is the text test of an uploaded file: whether its bytes are a text file, and
// the file text Dispatch keeps of it for its search. It imports nothing beyond the standard
// library, so the store, which packages/envoy/infra builds as a module of its own, can run it
// without linking the S3 and Cloud Storage clients of the file store's package (files).
package filetext

import (
	"bytes"
	"io"
	"unicode/utf8"
)

// TextLimit is the most bytes of a text file that Dispatch keeps in file_text, its file text: 1 MiB,
// the cap on a Markdown document (MARKDOWN_DOCUMENT_MAX_BYTES).
const TextLimit = 1 << 20

// SearchLimit is the most bytes of a file text that a search reads: 64 KiB. Every searchable text of
// a file has to fit into the database server's memory beside the other items, and a file is many
// times as long as they are. store.SearchedFileText cuts the text there.
const SearchLimit = 64 << 10

// Text says whether content is a text file and answers its file text where it is. A file is text
// when all of its bytes are valid UTF-8 and none is NUL, whatever type its client declared: a
// declared type misses .jsonl, .py and files with no extension, and http.DetectContentType reads 512
// bytes only and calls Latin-1 text. The file text is the
// first TextLimit bytes, cut back to the end of the last whole character, so a character that
// crosses the limit is left out whole. An empty file is text, with an empty text.
func Text(content []byte) (string, bool) {
	if bytes.IndexByte(content, 0) >= 0 || !utf8.Valid(content) {
		return "", false
	}
	return string(content[:textEnd(content)]), true
}

// textReadBuffer is how much of a stream ReadText reads at once.
const textReadBuffer = 32 << 10

// ReadText is Text of the bytes r holds, read to their end: the text test of a file read from the
// file store, which holds no more of the file than its first TextLimit bytes and one read's
// buffer, where reading the whole file first would hold up to files.MaxObjectSize. size is the
// length the store declares (files.Object.Size), which sizes the text's buffer and nothing else.
//
// It stops at the first NUL byte or invalid character and answers not text without reading the
// rest, so for such a file the reader's own check of the whole body against its hash
// (files.VerifyingReader) never runs, and the answer rests on the bytes read. That is accepted: the text
// test checks no file's integrity, and every download of the file still checks its hash. A read
// that fails answers its error, which is no answer about the file.
func ReadText(r io.Reader, size int64) (string, bool, error) {
	head := make([]byte, 0, min(max(size, 0), TextLimit+1))
	buffer := make([]byte, textReadBuffer)
	// carried is the bytes of a character the last read cut short, kept at buffer's start for
	// the read that completes it: never more than utf8.UTFMax - 1.
	carried := 0
	for {
		n, err := r.Read(buffer[carried:])
		read := buffer[carried : carried+n]
		if bytes.IndexByte(read, 0) >= 0 {
			return "", false, nil
		}
		// One byte past the limit is kept, so textEnd can tell a character that crosses it.
		if room := TextLimit + 1 - len(head); room > 0 {
			head = append(head, read[:min(room, n)]...)
		}
		pending := buffer[:carried+n]
		whole := wholeCharacters(pending)
		if !utf8.Valid(pending[:whole]) {
			return "", false, nil
		}
		carried = copy(buffer, pending[whole:])
		if err == io.EOF {
			if carried > 0 {
				return "", false, nil
			}
			return string(head[:textEnd(head)]), true, nil
		}
		if err != nil {
			return "", false, err
		}
	}
}

// wholeCharacters is the length of the longest start of p that does not end inside a character:
// all of p, or p less the first bytes of a character the read cut short. A start byte in its last
// utf8.UTFMax - 1 bytes that heads no whole character is such a character; bytes that are not
// UTF-8 at all are left in, for utf8.Valid to refuse.
func wholeCharacters(p []byte) int {
	for i := len(p) - 1; i >= 0 && i > len(p)-utf8.UTFMax; i-- {
		if utf8.RuneStart(p[i]) {
			if utf8.FullRune(p[i:]) {
				return len(p)
			}
			return i
		}
	}
	return len(p)
}

// textEnd is where the file text of valid, which is valid UTF-8, ends: at its end where it holds
// no more than TextLimit bytes, and otherwise at the start of the character that holds byte
// TextLimit, which is TextLimit itself where a character starts there.
func textEnd(valid []byte) int {
	if len(valid) <= TextLimit {
		return len(valid)
	}
	end := TextLimit
	for !utf8.RuneStart(valid[end]) {
		end--
	}
	return end
}
