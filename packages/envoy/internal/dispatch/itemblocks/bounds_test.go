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

func TestABlockWithMoreMarksOpenThanADocumentNestsLeavesTheSplitAsItIs(t *testing.T) {
	first := func(marks int) string { return "a " + strings.Repeat(`<span data-proof="comment">`, marks) + "b" }
	const callout = ":::callout{kind=\"note\"}\nA note.\n:::"
	for name, rest := range map[string]string{
		"a paragraph":                            "**after**",
		"a callout":                              callout,
		"headings and lines with no blank lines": strings.TrimSuffix(strings.Repeat("# A heading\nA line of text.\n", 1500), "\n"),
		"four code blocks full of blank lines":   strings.TrimSuffix(strings.Repeat("```\n"+strings.Repeat("a\n\n", 10_000)+"```\n", 4), "\n"),
	} {
		t.Run(name, func(t *testing.T) {
			body := func(marks int) string { return first(marks) + "\n\n" + rest }
			requirePasses(t, "101 marks open at one place", body(101))
			requirePasses(t, "the body behind a byte-order mark", "\ufeff"+body(101))
			requirePasses(t, "the body in lone carriage returns", strings.ReplaceAll(body(101), "\n", "\r"))
			want, got := Split(body(100)), Split(body(101))
			if want[0].Text != first(100) || got[0].Text != first(101) || got[0].Type != want[0].Type {
				t.Fatalf("the first block is %s %q, want %s as it is written", got[0].Type, got[0].Text, want[0].Type)
			}
			if len(got) != len(want) {
				t.Fatalf("Split makes %d blocks with 101 marks open at one place, want the %d it makes with 100", len(got), len(want))
			}
			for index := 1; index < len(want); index++ {
				if got[index].Type != want[index].Type || got[index].Text != want[index].Text {
					t.Fatalf("block %d is %s %q, want %s %q", index+1, got[index].Type, got[index].Text, want[index].Type, want[index].Text)
				}
			}
		})
	}
	requireRefusal(t, "the body and an ask behind a byte-order mark", "\ufeff"+theAsk+"\n\n"+first(101), decisionRefusal("body", 1, "ask"))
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
