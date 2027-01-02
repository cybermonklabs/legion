package itemblocks

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"slices"
	"strings"
)

type Span struct{ From, To int }

// Place is where the blocks stand that body was divided into when their hashes were stored, in
// body order, also where Split divides body otherwise now. A block starts on the first line with
// words after the block before it and ends where the hash of its text is its own. Place reads
// Markdown only where body does not start with its first block, as under a link definition. ok is
// false where the hashes are not those of body's blocks.
func Place(body string, hashes []string) (spans []Span, ok bool) {
	if spans, ok := placeFrom(body, 0, hashes); ok {
		return spans, true
	}
	split := Split(body)
	if slices.EqualFunc(split, hashes, func(block Block, hash string) bool { return block.Hash == hash }) {
		spans = make([]Span, len(split))
		for index, block := range split {
			spans[index] = Span{From: block.From, To: block.To}
		}
		return spans, true
	}
	if len(split) == 0 {
		return nil, false
	}
	return placeFrom(body, split[0].From, hashes)
}

func placeFrom(body string, from int, hashes []string) ([]Span, bool) {
	spans := make([]Span, 0, len(hashes))
	for _, hash := range hashes {
		words := len(body) - len(strings.TrimLeft(body[from:], " \t\r\n"))
		from += strings.LastIndexAny(body[from:words], "\r\n") + 1
		to, ok := blockEnd(body, from, hash)
		if !ok {
			return nil, false
		}
		spans = append(spans, Span{From: from, To: to})
		from = to
	}
	return spans, strings.Trim(body[from:], " \t\r\n") == ""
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
