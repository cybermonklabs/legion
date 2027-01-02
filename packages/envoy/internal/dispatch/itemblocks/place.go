package itemblocks

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	stdhash "hash"
	"io"
	"strings"
)

type Span struct{ From, To int }

const placeWork, hashWork = 16 << 20, 512

// Place is where the blocks stand that body was divided into when their hashes were stored, in body
// order, also where Split divides body otherwise now. It parses no Markdown: a block starts on the
// first line with words after the block before it, and ends where the hash of its text is its own.
// The Go parser reads a line of blanks that ends in a lone carriage return as the first line of
// code, so a block can start there too. Nothing but blank lines stands between two blocks, and the
// definition of a link that follows a block is in the text of that block. Above the first block two
// things can stand that are in no block: a byte order mark, and definitions. So each line after one
// that starts with `[`, up to a blank line, can be the first line too. Those without `]:` and those
// with it are tried in turn, since the first line that is no definition is most often the first one
// without. The end of body is tried after them: a body of definitions alone has no block. ok is
// false where the hashes are not those of body's blocks, or finding them takes more work than
// placeWork. A try costs the size of body, and hashWork for each of its lines. So each start of a
// small text gets its try, and of a large one, in bytes or in lines, at least the first of each
// kind.
func Place(body string, hashes []string) (spans []Span, ok bool) {
	lines := strings.Count(body, "\n") + strings.Count(body, "\r") + 1
	tries := 4 + placeWork/(len(body)+lines*hashWork)
	for try, from := range firstLines(body) {
		if try == tries {
			break
		}
		if spans, ok := placeFrom(body, from, hashes); ok {
			return spans, true
		}
	}
	return nil, false
}

// BlocksAsStored is the current blocks of stored, which lists them in body order, with the text that
// body holds of each. ok is that of Place.
func BlocksAsStored(body string, stored []Stored) (blocks []Block, ok bool) {
	var hashes []string
	for _, block := range stored {
		if block.Position >= 0 {
			blocks, hashes = append(blocks, Block{Type: block.Type, Hash: block.Hash}), append(hashes, block.Hash)
		}
	}
	spans, ok := Place(body, hashes)
	if !ok {
		return nil, false
	}
	for index, span := range spans {
		blocks[index].Text, blocks[index].From, blocks[index].To = body[span.From:span.To], span.From, span.To
	}
	return blocks, true
}

func firstLines(body string) []int {
	firsts, from := []int{0}, 0
	if rest, marked := strings.CutPrefix(body, "\ufeff"); marked {
		from = len(body) - len(rest)
		firsts = append(firsts, from)
	}
	var plain, named []int
	for _, start := range startsUnderDefinitions(body, from) {
		line := body[start:]
		if ending := strings.IndexAny(line, "\r\n"); ending >= 0 {
			line = line[:ending]
		}
		if strings.Contains(line, "]:") {
			named = append(named, start)
		} else {
			plain = append(plain, start)
		}
	}
	for index := range max(len(plain), len(named)) {
		for _, starts := range [][]int{plain, named} {
			if index < len(starts) {
				firsts = append(firsts, starts[index])
			}
		}
	}
	return firsts
}

func startsUnderDefinitions(body string, from int) []int {
	var starts []int
	definition := false
	for {
		from = lineOfWords(body, from)
		definition = definition || strings.HasPrefix(strings.TrimLeft(body[from:], " \t"), "[")
		ending := strings.IndexAny(body[from:], "\r\n")
		if !definition {
			return starts
		}
		if ending < 0 {
			return append(starts, len(body))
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
		starts := []int{lineOfWords(body, from)}
		if behindFeed := from + strings.LastIndexByte(body[from:starts[0]], '\n') + 1; behindFeed < starts[0] {
			starts = append(starts, behindFeed)
		}
		span, ok := blockOn(body, starts, hash)
		if !ok {
			return nil, false
		}
		spans = append(spans, span)
		from = span.To
	}
	return spans, strings.TrimSpace(body[from:]) == ""
}

func blockOn(body string, starts []int, hash string) (Span, bool) {
	want, err := hex.DecodeString(hash)
	if err != nil {
		return Span{}, false
	}
	reads := make([]stdhash.Hash, len(starts))
	for index, start := range starts {
		reads[index] = sha256.New()
		_, _ = io.WriteString(reads[index], body[start:starts[0]])
	}
	var sum [sha256.Size]byte
	for from := starts[0]; from < len(body); {
		end := len(body)
		if ending := strings.IndexAny(body[from:], "\r\n"); ending >= 0 {
			end = from + ending
		}
		words := from + len(strings.TrimRight(body[from:end], " \t"))
		for _, to := range []int{words, end} {
			if to == from {
				continue
			}
			for index, read := range reads {
				_, _ = io.WriteString(read, body[from:to])
				if bytes.Equal(read.Sum(sum[:0]), want) {
					return Span{From: starts[index], To: to}, true
				}
			}
			from = to
		}
		if strings.HasPrefix(body[end:], "\r\n") {
			end++
		}
		for _, read := range reads {
			_, _ = io.WriteString(read, body[end:min(end+1, len(body))])
		}
		from = end + 1
	}
	return Span{}, false
}
