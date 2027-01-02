package itemblocks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
)

type Block struct {
	Type     string
	Text     string
	Hash     string
	From, To int
}

// Split divides body into its top-level blocks, or at its blank lines where texts cannot read it as a
// document. An error is that of doctext.Codec.Read.
func Split(ctx context.Context, texts *doctext.Texts, body string) ([]Block, error) {
	if strings.TrimSpace(body) == "" {
		return nil, nil
	}
	divided, err := texts.Divide(ctx, body)
	if err != nil {
		return nil, err
	}
	blocks, ok := bySourceStarts(body, divided[0].Blocks)
	if divided[0].Refused || !ok {
		blocks = byBlankLines(body)
	}
	for index := range blocks {
		blocks[index].Hash = Hash(blocks[index].Text)
	}
	return blocks, nil
}

func bySourceStarts(body string, tops []doctext.TopBlock) ([]Block, bool) {
	blocks := make([]Block, len(tops))
	for index, top := range tops {
		start := top.Start
		if start < 0 || start > len(body) {
			return nil, false
		}
		start = strings.LastIndexAny(body[:start], "\r\n") + 1
		if index > 0 && start <= blocks[index-1].From {
			return nil, false
		}
		blocks[index] = Block{Type: top.Type, From: start}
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
