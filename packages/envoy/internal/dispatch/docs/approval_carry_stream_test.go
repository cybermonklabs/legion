package docs

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// compareTheBlockCarryToWhole also runs each original attribute, answer and reading table row
// against the block implementation, without changing those tables' expected verdicts or reasons.
func compareTheBlockCarryToWhole(t testing.TB, input carryInput) (string, bool, error) {
	t.Helper()
	want, carried, wantErr := carryVerdictOver(input, carryCases[:])
	entry, err := rereadFactsOf(0, input.approvedText, input.approved, "")
	if err != nil {
		t.Fatalf("approved carry records: %v", err)
	}
	text, offsets, layout, err := pmdoc.RenderWithLayout(input.version)
	if err != nil {
		t.Fatalf("new carry records: %v", err)
	}
	input.approved = nil
	input.facts = func() (*rereadEntry, error) { return entry, nil }
	input.markdown, input.offsets, input.layout = text, offsets, layout
	// The verdict is deliberately handed no readable live block. Only the render records may
	// supply the agreement facts and the bytes of untouched decisions, asks and checks.
	children := make([]*pmdoc.Node, len(input.version.Children))
	for index := range children {
		children[index] = pmdoc.StandIn(index, 1)
	}
	input.version = &pmdoc.Node{Type: "doc", Children: children}
	got, gotCarry, gotErr := carryVerdictFromBlocks(input, carryCases[:])
	if got != want || gotCarry != carried || fmt.Sprint(gotErr) != fmt.Sprint(wantErr) {
		t.Fatalf("block carry (%q,%v,%v), whole carry (%q,%v,%v)", got, gotCarry, gotErr, want, carried, wantErr)
	}
	return want, carried, wantErr
}

func TestTheBlockCarryEqualsTheWholeCarry(t *testing.T) {
	t.Parallel()
	const reading = ":::reading{#r1}\nFriday morning.\n:::\n"
	const decision = ":::decision{#d1}\nShip on Friday.\n:::\n"
	const readDecision = "::::decision{#d1}\nShip on Friday.\n\n" + reading + "::::\n"
	const ask = ":::ask{#q1 urgency=\"low\"}\nWhich day?\n\n- Friday\n- Monday\n:::\n"
	const oldAsk = ":::ask{#q1 urgency=\"low\" state=\"open\"}\nWhich day?\n\n- Friday\n- Monday\n:::\n"
	const reworded = ":::ask{#q1 urgency=\"low\"}\nWhich day goes first?\n\n- Friday\n- Monday\n:::\n"
	const readAsk = "::::ask{#q1 urgency=\"low\"}\nWhich day?\n\n- Friday\n- Monday\n\n" + reading + "::::\n"
	const check = ":::check{#k1}\nThe check passes.\n:::\n"
	const marked = ":::check{#k1 subject=\"code\" program=\"worker\"}\nThe check passes.\n:::\n"
	forms := []string{
		"Context.\n", ask, oldAsk, reworded, readAsk, decision, readDecision, check, marked,
		"Context.\n\n" + oldAsk + "\n" + decision + "\n" + check,
		"Context.\n\n" + ask + "\n" + readDecision + "\n" + marked,
		"::::callout{#holder kind=\"note\"}\n" + ask + "::::\n",
		"::::callout{#holder kind=\"note\"}\n" + reworded + "::::\n",
		"- One\n\n" + oldAsk + "\n- Two\n",
		"- One\n\n- Two\n",
	}
	var trees []*pmdoc.Node
	var texts []string
	for _, form := range forms {
		tree, err := pmdoc.ParseRendering(form)
		if err != nil {
			t.Fatal(err)
		}
		text, err := pmdoc.Render(tree)
		if err != nil {
			t.Fatal(err)
		}
		trees = append(trees, tree)
		texts = append(texts, text)
	}
	trials := 0
	for ai, approved := range trees {
		for _, version := range trees {
			for subset := range 4 {
				for _, carriedTo := range []int{0, 7} {
					compareTheBlockCarryToWhole(t, carryInput{approved: approved, approvedText: texts[ai], version: version,
						approverAnswered: map[string]bool{"q1": subset&1 != 0}, answered: map[string]bool{"q1": subset&2 != 0}, carriedTo: carriedTo})
					trials++
				}
			}
		}
	}
	t.Logf("%d exact verdict and reason comparisons over changing answer sets and carried origins", trials)
}
