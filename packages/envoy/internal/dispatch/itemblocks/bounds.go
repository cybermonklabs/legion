package itemblocks

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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

func Check(field, body string) error {
	blocks, doc := split(body)
	if err := checkMeasuredBlocks(field, blocks); err != nil {
		return err
	}
	if doc == nil && len(blocks) == 0 {
		return nil
	}
	return checkDecisionBlocks(field, body, doc)
}

// CheckMeasured checks source bounds on measured and decision semantics on submitted.
func CheckMeasured(field, measured, submitted string) error {
	blocks, doc := split(measured)
	if err := checkMeasuredBlocks(field, blocks); err != nil {
		return err
	}
	if measured == submitted {
		return checkDecisionBlocks(field, submitted, doc)
	}
	return CheckDecisionBlocks(field, submitted)
}

func checkMeasuredBlocks(field string, blocks []Block) error {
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
	return nil
}

// CheckDecisionBlocks checks decision semantics without imposing source bounds.
func CheckDecisionBlocks(field, body string) error {
	if !strings.Contains(body, ":::") {
		return nil
	}
	doc, err := pmdoc.Parse(body)
	if err != nil {
		doc = nil
	}
	return checkDecisionBlocks(field, body, doc)
}

func checkDecisionBlocks(field, body string, doc *pmdoc.Node) error {
	if !strings.Contains(body, ":::") {
		return nil
	}
	if card, holds := decisionCard(body, doc); holds {
		return &DecisionBlock{Field: field, Position: card.Position, Type: card.Type}
	}
	asTheReaderReadsIt, readDifferently := readerCopy(body)
	if !readDifferently {
		return nil
	}
	reread, err := pmdoc.Parse(asTheReaderReadsIt)
	if err != nil {
		reread = nil
	}
	if card, holds := decisionCard(asTheReaderReadsIt, reread); holds {
		return &DecisionBlock{Field: field, Position: card.Position, Type: card.Type}
	}
	return nil
}

func decisionCard(body string, doc *pmdoc.Node) (pmdoc.DecisionCard, bool) {
	if doc == nil {
		return pmdoc.FindDecisionCard(body)
	}
	for index, child := range doc.Children {
		if pmdoc.HoldsAskBlock(child) {
			return pmdoc.DecisionCard{Position: index + 1, Type: child.Type}, true
		}
	}
	return pmdoc.DecisionCard{}, false
}

func readerCopy(body string) (string, bool) {
	marked := strings.HasPrefix(body, text.ByteOrderMark)
	if firstLoneCarriageReturn(body) < 0 {
		return body, marked
	}
	return pmdoc.LineFeeds(body), true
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
