package itemblocks

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func decisionRefusal(field string, position int, blockType string) string {
	return fmt.Sprintf("%s block %d (%s) holds an ask block, which nobody can answer where it stands: "+
		"ask the question in the issue's own document, as an ask block there, or open an ask with "+
		"`dispatch ask`; to show an ask block as an example, put it in a fenced code block",
		field, position, blockType)
}

const theQuestion = "Which transport should we expose?\n\n- REST: the platform's own\n- gRPC: streaming"

const theAsk = ":::ask{urgency=\"med\"}\n" + theQuestion + "\n:::"

func TestCheckRefusesADecisionBlockWhereverItStands(t *testing.T) {
	for _, test := range []struct {
		name, body, blockType string
		position              int
	}{
		{
			name:      "at the top of the body",
			body:      theAsk + "\n",
			position:  1,
			blockType: "ask",
		},
		{
			name:      "with a blank option",
			body:      ":::ask{urgency=\"med\"}\nWhich transport should we expose?\n\n- \n- gRPC: streaming\n:::\n",
			position:  1,
			blockType: "ask",
		},
		{
			name:      "in a quote",
			body:      "Lead text.\n\n> :::ask{urgency=\"med\"}\n> Which transport should we expose?\n> :::\n",
			position:  2,
			blockType: "blockquote",
		},
		{
			name:      "in a list item",
			body:      "Lead text.\n\n- Context for the question\n\n  :::ask{urgency=\"med\"}\n  Which transport should we expose?\n  :::\n",
			position:  2,
			blockType: "bullet_list",
		},
		{
			name:      "in a callout at the third block",
			body:      "Lead text.\n\nMore lead text.\n\n:::callout{kind=\"note\" title=\"Decide\"}\nA note.\n\n:::ask{urgency=\"med\"}\nWhich transport should we expose?\n:::\n:::\n",
			position:  3,
			blockType: "callout",
		},
		{
			name:      "written with four colons",
			body:      "::::ask{urgency=\"med\"}\nWhich transport should we expose?\n\n- REST: the platform's own\n::::\n",
			position:  1,
			blockType: "ask",
		},
		{
			name:      "the first of two, which the refusal names",
			body:      "Lead text.\n\n" + theAsk + "\n\n:::ask{urgency=\"med\"}\nAnd which protocol version?\n:::\n",
			position:  2,
			blockType: "ask",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := requireRefusal(t, test.name, test.body, decisionRefusal("body", test.position, test.blockType))
			var decision *DecisionBlock
			if !errors.As(err, &decision) {
				t.Fatalf("Check returned %T, want *DecisionBlock", err)
			}
			if decision.Field != "body" || decision.Position != test.position || decision.Type != test.blockType {
				t.Fatalf("Check = %+v, want field %q, position %d, type %q",
					decision, "body", test.position, test.blockType)
			}
			doc, err := pmdoc.Parse(test.body)
			if err != nil {
				t.Fatalf("parse the body: %v", err)
			}
			if blocks := splitOf(t, test.body); len(blocks) != len(doc.Children) {
				t.Fatalf("the body splits into %d blocks and parses into %d top-level nodes, want the two to agree",
					len(blocks), len(doc.Children))
			}
		})
	}
}

func TestTheDecisionBlockRefusalReadsAsWritten(t *testing.T) {
	const want = "body block 3 (callout) holds an ask block, which nobody can answer where it stands: " +
		"ask the question in the issue's own document, as an ask block there, or open an ask with " +
		"`dispatch ask`; to show an ask block as an example, put it in a fenced code block"
	err := &DecisionBlock{Field: "body", Position: 3, Type: "callout"}
	if err.Error() != want {
		t.Fatalf("DecisionBlock.Error() = %q, want %q", err.Error(), want)
	}
	body := "Lead text.\n\nMore lead text.\n\n:::callout{kind=\"note\" title=\"Decide\"}\nA note.\n\n" + theAsk + "\n:::\n"
	requireRefusal(t, "a callout holding an ask block at the third block", body, want)
}

func TestCheckStoresABodyTheReaderDrawsNoCardFor(t *testing.T) {
	for _, test := range []struct{ name, body string }{
		{
			name: "a fenced code block holding an ask block's text",
			body: "Write it so:\n\n```\n" + theAsk + "\n```\n",
		},
		{
			name: "an unknown container directive",
			body: "Some **bold** text\n\n:::note\nA note with **inner** words\n:::\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			requirePasses(t, test.name, test.body)
		})
	}
}

func TestCheckRefusesABodyOverABoundForTheBound(t *testing.T) {
	overTheBlock := theAsk + "\n\n" + strings.Repeat("x", contracts.DispatchBlockUnits+1)
	err := requireRefusal(t, "an ask block beside a block one character over", overTheBlock,
		"body block 2 (paragraph) is 1 characters over the 32000-character block limit (32001/32000)")
	var capExceeded *CapExceeded
	if !errors.As(err, &capExceeded) {
		t.Fatalf("Check returned %T, want *CapExceeded", err)
	}
	if _, err := pmdoc.Parse(overTheBlock); err != nil {
		t.Fatalf("the body over the block bound did not parse, so its refusal shows no order: %v", err)
	}

	overTheCount := ":::ask{urgency=\"med\"}\nWhich transport should we expose?\n:::\n\n" +
		paragraphBody(contracts.DispatchItemBlocks, 1)
	err = requireRefusal(t, "an ask block beside one block too many", overTheCount,
		"body is 1 blocks over the 32768-block limit (32769/32768)")
	var countExceeded *CountExceeded
	if !errors.As(err, &countExceeded) {
		t.Fatalf("Check returned %T, want *CountExceeded", err)
	}
}

func benchmarkBody(inner string) string {
	return "Lead text for the body.\n\n" +
		"> A quote of what was said before.\n\n" +
		"- The first point\n- The second point\n\n" +
		"A paragraph between them.\n\n" +
		":::callout{kind=\"note\" title=\"Context\"}\n" + inner + "\n:::\n"
}

func BenchmarkCheck(b *testing.B) {
	for _, body := range []struct{ name, text string }{
		{name: "a body holding an ask block", text: benchmarkBody(theAsk)},
		{name: "a clean body", text: benchmarkBody(theQuestion)},
	} {
		b.Run(body.name+"/one parse", func(b *testing.B) {
			for b.Loop() {
				if _, err := pmdoc.Parse(body.text); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(body.name+"/Check", func(b *testing.B) {
			for b.Loop() {
				_ = Check(b.Context(), nil, "body", body.text)
			}
		})
	}
	if err := Check(b.Context(), nil, "body", benchmarkBody(theAsk)); err == nil {
		b.Fatal("the body holding an ask block passed")
	}
	if err := Check(b.Context(), nil, "body", benchmarkBody(theQuestion)); err != nil {
		b.Fatalf("the clean body was refused: %v", err)
	}
}
