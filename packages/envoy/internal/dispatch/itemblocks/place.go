package itemblocks

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"strings"
)

type Span struct{ From, To int }

// placeWork bounds what Place hashes for one body, in bytes, where a hash checked costs as much as
// hashWork bytes: each line that the first block can start on is read to the end of the body.
const placeWork, hashWork = 16 << 20, 512

// Place is where the blocks stand that body was divided into when their hashes were stored, in
// body order, also where Split divides body otherwise now. It reads no Markdown: a block starts on
// the first line with words after the block before it, and ends where the hash of its text is its
// own. ok is false where the hashes are not those of body's blocks, or finding them takes more than
// placeWork.
func Place(body string, hashes []string) (spans []Span, ok bool) {
	if spans, ok := placeFrom(body, 0, hashes); ok {
		return spans, true
	}
	lines := strings.Count(body, "\n") + strings.Count(body, "\r") + 1
	tries := 1 + placeWork/(len(body)+lines*hashWork)
	starts := startsUnderDefinitions(body)
	for _, named := range []bool{false, true} {
		for _, from := range starts {
			line := body[from:]
			if ending := strings.IndexAny(line, "\r\n"); ending >= 0 {
				line = line[:ending]
			}
			if strings.Contains(line, "]:") != named {
				continue
			}
			if tries == 0 {
				return nil, false
			}
			tries--
			if spans, ok := placeFrom(body, from, hashes); ok {
				return spans, true
			}
		}
	}
	return nil, false
}

// PlaceIndexed is Place for the blocks that an index holds of body. ok is false too where the index
// is owed, or holds the blocks of another body: bodySHA256 is that of the body it was written from.
func PlaceIndexed(body string, owed bool, bodySHA256 *string, hashes []string) (spans []Span, ok bool) {
	if owed || bodySHA256 == nil || *bodySHA256 != BodySHA256(body) {
		return nil, false
	}
	return Place(body, hashes)
}

// startsUnderDefinitions is each line that the first block of body can start on below its first
// line: the definition of a link is in no block, and can be all that stands before that block.
func startsUnderDefinitions(body string) []int {
	var starts []int
	from, definition := 0, false
	for {
		from = lineOfWords(body, from)
		definition = definition || strings.HasPrefix(strings.TrimLeft(body[from:], "\ufeff \t"), "[")
		ending := strings.IndexAny(body[from:], "\r\n")
		if !definition || ending < 0 {
			return starts
		}
		from += ending
		next := strings.TrimLeft(strings.TrimPrefix(strings.TrimPrefix(body[from:], "\r"), "\n"), " \t")
		definition = next != "" && !strings.ContainsAny(next[:1], "\r\n")
		starts = append(starts, lineOfWords(body, from))
	}
}

func lineOfWords(body string, from int) int {
	words := len(body) - len(strings.TrimLeft(body[from:], " \t\r\n"))
	return from + strings.LastIndexAny(body[from:words], "\r\n") + 1
}

func placeFrom(body string, from int, hashes []string) ([]Span, bool) {
	spans := make([]Span, 0, len(hashes))
	for _, hash := range hashes {
		from = lineOfWords(body, from)
		to, ok := blockEnd(body, from, hash)
		if !ok {
			return nil, false
		}
		spans = append(spans, Span{From: from, To: to})
		from = to
	}
	return spans, strings.TrimSpace(body[from:]) == ""
}

func blockEnd(body string, from int, hash string) (int, bool) {
	want, err := hex.DecodeString(hash)
	if err != nil {
		return 0, false
	}
	read := sha256.New()
	var sum [sha256.Size]byte
	for from < len(body) {
		end := len(body)
		if ending := strings.IndexAny(body[from:], "\r\n"); ending >= 0 {
			end = from + ending
		}
		words := from + len(strings.TrimRight(body[from:end], " \t"))
		for _, to := range []int{words, end} {
			if to == from {
				continue
			}
			_, _ = io.WriteString(read, body[from:to])
			if bytes.Equal(read.Sum(sum[:0]), want) {
				return to, true
			}
			from = to
		}
		if strings.HasPrefix(body[end:], "\r\n") {
			end++
		}
		if end < len(body) {
			_, _ = io.WriteString(read, body[end:end+1])
		}
		from = end + 1
	}
	return 0, false
}
