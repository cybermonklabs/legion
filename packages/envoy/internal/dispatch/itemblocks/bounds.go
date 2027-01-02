package itemblocks

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type CapExceeded struct {
	Field    string
	Position int
	Type     string
	Units    int
	Limit    int
}

func (e *CapExceeded) Error() string {
	return fmt.Sprintf("%s block %d (%s) is %d characters over the %d-character block limit (%d/%d)",
		e.Field, e.Position, e.Type, e.Units-e.Limit, e.Limit, e.Units, e.Limit)
}

type CountExceeded struct {
	Field  string
	Blocks int
	Limit  int
}

func (e *CountExceeded) Error() string {
	return fmt.Sprintf("%s is %d blocks over the %d-block limit (%d/%d)",
		e.Field, e.Blocks-e.Limit, e.Limit, e.Blocks, e.Limit)
}

type DecisionBlock struct {
	Field    string
	Position int
	Type     string
}

func (e *DecisionBlock) Error() string {
	return fmt.Sprintf("%s block %d (%s) holds an ask block, which nobody can answer where it stands: "+
		"ask the question in the issue's own document, as an ask block there, or open an ask with "+
		"`dispatch ask`; to show an ask block as an example, put it in a fenced code block",
		e.Field, e.Position, e.Type)
}

// Check refuses a body of too many blocks or with too long a block, and one that holds a question
// (DecisionBlock). Any other error is that of texts, which then read nothing.
func Check(ctx context.Context, texts *doctext.Texts, field, body string) error {
	blocks, err := Split(ctx, texts, body)
	if err != nil {
		return err
	}
	if len(blocks) > contracts.DispatchItemBlocks {
		return &CountExceeded{Field: field, Blocks: len(blocks), Limit: contracts.DispatchItemBlocks}
	}
	for index, block := range blocks {
		if units := text.Units16(block.Text); units > contracts.DispatchBlockUnits {
			return &CapExceeded{
				Field:    field,
				Position: index + 1,
				Type:     block.Type,
				Units:    units,
				Limit:    contracts.DispatchBlockUnits,
			}
		}
	}
	return CheckDecisionBlocks(ctx, texts, field, body)
}

// CheckDecisionBlocks checks decision semantics without imposing source bounds.
func CheckDecisionBlocks(ctx context.Context, texts *doctext.Texts, field, body string) error {
	if !strings.Contains(body, ":::") {
		return nil
	}
	bodies := []string{body}
	if asTheReaderReadsIt, readDifferently := readerCopy(body); readDifferently {
		bodies = append(bodies, asTheReaderReadsIt)
	}
	read, err := texts.Places(ctx, doctext.Whole, bodies...)
	if err != nil {
		return err
	}
	for _, places := range read {
		if card := places.Decision; card.Position > 0 {
			return &DecisionBlock{Field: field, Position: card.Position, Type: card.Type}
		}
	}
	return nil
}

func readerCopy(body string) (string, bool) {
	marked := strings.HasPrefix(body, text.ByteOrderMark)
	if firstLoneCarriageReturn(body) < 0 {
		return body, marked
	}
	return lineending.ToLF(body), true
}

func firstLoneCarriageReturn(body string) int {
	for from := 0; from < len(body); {
		index := strings.IndexByte(body[from:], '\r')
		if index < 0 {
			return -1
		}
		at := from + index
		if at+1 == len(body) || body[at+1] != '\n' {
			return at
		}
		from = at + 2
	}
	return -1
}
