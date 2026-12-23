package itemblocks

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type Block struct {
	Type     string
	Text     string
	Hash     string
	From, To int
}

// A body whose parse holds a content element (pmdoc.ContentSince), such as a requirement holding a
// list, splits at blank lines too, as a body the parser refuses: a build that reads no such shape
// refuses the body and cuts it so, and the two builds serve one database during a roll. The release
// that makes the shape creatable decides when the cut follows the wider read.
func Split(body string) []Block {
	blocks, _ := split(body)
	return blocks
}

func split(body string) ([]Block, *pmdoc.Node) {
	if strings.TrimSpace(body) == "" {
		return nil, nil
	}
	var blocks []Block
	ok := false
	doc, starts, err := pmdoc.ParseWithSourceStarts(body)
	if err != nil || pmdoc.ContentSince(doc) > 0 {
		doc = nil
	} else {
		blocks, ok = bySourceStarts(body, doc, starts)
	}
	if !ok {
		blocks = byBlankLines(body)
	}
	for index := range blocks {
		blocks[index].Hash = Hash(blocks[index].Text)
	}
	return blocks, doc
}

func bySourceStarts(body string, doc *pmdoc.Node, starts []int) ([]Block, bool) {
	if len(starts) != len(doc.Children) {
		return nil, false
	}
	blocks := make([]Block, len(starts))
	for index, start := range starts {
		if start < 0 || start > len(body) {
			return nil, false
		}
		start = strings.LastIndexAny(body[:start], "\r\n") + 1
		if index > 0 && start <= blocks[index-1].From {
			return nil, false
		}
		blocks[index] = Block{Type: doc.Children[index].Type, From: start}
	}
	for index := range blocks {
		end := len(body)
		if index+1 < len(blocks) {
			end = blocks[index+1].From
		}
		text := strings.TrimRight(body[blocks[index].From:end], " \t\r\n")
		if text == "" {
			return nil, false
		}
		blocks[index].Text = text
		blocks[index].To = blocks[index].From + len(text)
	}
	return blocks, true
}

func byBlankLines(body string) []Block {
	var blocks []Block
	from := -1
	to := 0
	for start := 0; start < len(body); {
		end := strings.IndexAny(body[start:], "\r\n")
		if end < 0 {
			end = len(body)
		} else {
			end += start
		}
		if strings.Trim(body[start:end], " \t") == "" {
			blocks = appendText(blocks, body, from, to)
			from = -1
		} else {
			if from < 0 {
				from = start
			}
			to = end
		}
		start = end + 1
		if end+1 < len(body) && body[end] == '\r' && body[end+1] == '\n' {
			start++
		}
	}
	return appendText(blocks, body, from, to)
}

func appendText(blocks []Block, body string, from, to int) []Block {
	if from < 0 {
		return blocks
	}
	return append(blocks, Block{Type: "text", Text: body[from:to], From: from, To: to})
}

func Hash(text string) string {
	return BodySHA256(strings.ReplaceAll(text, "\r\n", "\n"))
}

func BodySHA256(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}
