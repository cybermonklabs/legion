package itemblocks

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type Block struct {
	Type     string
	Text     string
	Hash     string
	From, To int
}

const overBudgetEntryBytes = 256

const overBudgetCacheBytes = 1 << 20

var overBudgetBodies = bytelru.New[[sha256.Size]byte, string](overBudgetCacheBytes)

func Split(body string) []Block {
	blocks, _ := split(body)
	for index := range blocks {
		blocks[index].Hash = Hash(blocks[index].Text)
	}
	return blocks
}

func split(body string) ([]Block, *pmdoc.Node) {
	if strings.TrimSpace(body) == "" {
		return nil, nil
	}
	sum := sha256.Sum256([]byte(body))
	if _, over := overBudgetBodies.Get(sum); over {
		return byBlankLines(body), nil
	}
	var blocks []Block
	ok := false
	doc, starts, err := pmdoc.ParseWithSourceStarts(body)
	if err != nil {
		doc = nil
		if overBudgetInEveryManifest(body, err) {
			overBudgetBodies.PutSize(sum, "", overBudgetEntryBytes)
		}
	} else {
		blocks, ok = bySourceStarts(body, doc, starts)
	}
	if !ok {
		blocks = byBlankLines(body)
	}
	return blocks, doc
}

func overBudgetInEveryManifest(body string, err error) bool {
	return errors.Is(err, pmdoc.ErrTooManyElements) && !strings.Contains(body, ":::") && !strings.Contains(body, "\r")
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
