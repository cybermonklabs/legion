package itemblocks

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"strings"
)

type Span struct{ From, To int }

const placeWork, hashWork = 16 << 20, 512

// Place is where the blocks stand that body was divided into when their hashes were stored, in
// body order, also where Split divides body otherwise now. It reads no Markdown: a block starts on
// the first line with words after the block before it, and ends where the hash of its text is its
// own. Two things are in no block and can stand before the first one: a byte order mark, and the
// definitions of links. So each line under a definition is tried too, one without `]:` and one with
// it in turn: the first line that is no definition is most often the first one without. ok is false
// where the hashes are not those of body's blocks, or finding them takes more work than placeWork,
// which leaves every such line of about 170 lines of text a try, and fewer of a longer text.
func Place(body string, hashes []string) (spans []Span, ok bool) {
	lines := strings.Count(body, "\n") + strings.Count(body, "\r") + 1
	tries := 3 + placeWork/(len(body)+lines*hashWork)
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

func firstLines(body string) []int {
	firsts, from := []int{0}, 0
	if rest, marked := strings.CutPrefix(body, "\ufeff"); marked {
		from = lineOfWords(body, len(body)-len(rest))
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
