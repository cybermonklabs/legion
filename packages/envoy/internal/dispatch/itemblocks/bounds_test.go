package itemblocks

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func requirePasses(t *testing.T, name, body string) {
	t.Helper()
	if err := Check("body", body); err != nil {
		t.Fatalf("Check(%s) = %v, want nil", name, err)
	}
}

func requireRefusal(t *testing.T, name, body, want string) error {
	t.Helper()
	err := Check("body", body)
	if err == nil {
		t.Fatalf("Check(%s) = nil, want %q", name, want)
	}
	if err.Error() != want {
		t.Fatalf("Check(%s) = %q, want %q", name, err.Error(), want)
	}
	return err
}

func paragraphBody(count, width int) string {
	return strings.TrimSuffix(strings.Repeat(strings.Repeat("a", width)+"\n\n", count), "\n\n")
}

func renderedUnits(t *testing.T, body string) int {
	t.Helper()
	doc, err := pmdoc.Parse(body)
	if err != nil {
		t.Fatalf("pmdoc.Parse: %v", err)
	}
	rendered, err := pmdoc.Render(doc)
	if err != nil {
		t.Fatalf("pmdoc.Render: %v", err)
	}
	return text.Units16(rendered)
}

func paddedTable(rows int) string {
	var body strings.Builder
	body.WriteString("| a | bb |\n|---|---|")
	for range rows {
		body.WriteString("\n| 1 |")
	}
	return body.String()
}

const escapedListItems = 45

func escapedList(units int) string {
	const marker = "- "
	const star = "*"
	xs := units - escapedListItems*(len(marker)+len(star)) - (escapedListItems - 1)
	items := make([]string, escapedListItems)
	for index := range items {
		width := xs / escapedListItems
		if index == 0 {
			width += xs % escapedListItems
		}
		items[index] = marker + strings.Repeat("x", width) + star
	}
	return strings.Join(items, "\n")
}

func TestCheckPassesABodyInsideBothBounds(t *testing.T) {
	requirePasses(t, "four 25,000-unit paragraphs", paragraphBody(4, 25_000))
	requirePasses(t, "the most blocks a body may hold", paragraphBody(contracts.DispatchItemBlocks, 1))
}

func TestCheckPassesABlockWithMoreMarksOpenThanTheParseReads(t *testing.T) {
	want := []string{"a " + strings.Repeat(`<span data-proof="comment">`, 101) + "b", "**after**"}
	body := strings.Join(want, "\n\n")
	if _, _, err := pmdoc.ParseWithSourceStarts(body); !errors.Is(err, pmdoc.ErrSchema) {
		t.Errorf("pmdoc.ParseWithSourceStarts = %v, want ErrSchema", err)
	}
	requirePasses(t, "101 marks open at one place", body)
	blocks := Split(body)
	if len(blocks) != len(want) || blocks[0].Text != want[0] || blocks[1].Text != want[1] {
		t.Fatalf("Split = %+v, want the two paragraphs as written", blocks)
	}

	const callout = ":::callout{kind=\"note\"}\nA note.\n:::"
	requirePasses(t, "the body and a callout behind a byte-order mark", "\ufeff"+body+"\n\n"+callout)
	requirePasses(t, "the body and a callout in lone carriage returns", strings.ReplaceAll(body+"\n\n"+callout, "\n", "\r"))
	requireRefusal(t, "the body and an ask behind a byte-order mark", "\ufeff"+theAsk+"\n\n"+body, decisionRefusal("body", 1, "ask"))
}

func TestCheckRefusesABlockOverTheBlockBound(t *testing.T) {
	body := "a\n\n" + strings.Repeat("x", contracts.DispatchBlockUnits+1)
	err := requireRefusal(t, "a second paragraph one character over", body,
		"body block 2 (paragraph) is 1 characters over the 32000-character block limit (32001/32000)")
	var capExceeded *CapExceeded
	if !errors.As(err, &capExceeded) {
		t.Fatalf("Check returned %T, want *CapExceeded", err)
	}
}

func TestCheckRefusesABodyOverTheBlockCount(t *testing.T) {
	body := paragraphBody(contracts.DispatchItemBlocks+1, 1)
	err := requireRefusal(t, "one block over the count", body,
		"body is 1 blocks over the 32768-block limit (32769/32768)")
	var countExceeded *CountExceeded
	if !errors.As(err, &countExceeded) {
		t.Fatalf("Check returned %T, want *CountExceeded", err)
	}
}

func TestCheckCountsARuneOutsideTheBasicPlaneAsTwoUnits(t *testing.T) {
	requireRefusal(t, "16,001 astral characters", strings.Repeat("🙂", 16_001),
		"body block 1 (paragraph) is 2 characters over the 32000-character block limit (32002/32000)")
	requirePasses(t, "16,000 astral characters", strings.Repeat("🙂", 16_000))
}

func TestCheckMeasuresTheTextAsWritten(t *testing.T) {
	table := paddedTable((contracts.DispatchBlockUnits - 20) / 6)
	if units := text.Units16(table); units != contracts.DispatchBlockUnits {
		t.Fatalf("the table is %d units as written, want %d", units, contracts.DispatchBlockUnits)
	}
	if rendered := renderedUnits(t, table); rendered <= contracts.DispatchBlockUnits {
		t.Fatalf("the table renders to %d units, want more than %d: it no longer pads", rendered, contracts.DispatchBlockUnits)
	}
	requirePasses(t, "a table at the bound as written", table)

	const listUnits = 31_956
	list := escapedList(listUnits)
	if units := text.Units16(list); units != listUnits {
		t.Fatalf("the list is %d units as written, want %d", units, listUnits)
	}
	if rendered := renderedUnits(t, list); rendered <= contracts.DispatchBlockUnits {
		t.Fatalf("the list renders to %d units, want more than %d: it no longer escapes a character a line", rendered, contracts.DispatchBlockUnits)
	}
	requirePasses(t, "a list under the bound as written", list)
}
