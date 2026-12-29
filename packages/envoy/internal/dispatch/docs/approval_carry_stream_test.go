package docs

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func blockCarryAgainstWhole(t *testing.T, approvedText string, version *pmdoc.Node, input carryInput, stamp *int) (string, bool) {
	t.Helper()
	approvedTree, err := pmdoc.ParseRendering(approvedText)
	if err != nil {
		t.Fatalf("parse the approved version: %v", err)
	}
	input.approved, input.approvedText, input.version = approvedTree, approvedText, version
	input.approvedOtherRenderer = pmdoc.OtherRenderer(stamp)
	want, carried, wantErr := carryVerdictOver(input, carryCases[:])
	approved, err := buildApprovedCarry(1, approvedText, stamp)
	if err != nil {
		t.Fatalf("the approved version's carry records: %v", err)
	}
	markdown, _, layout, err := pmdoc.RenderWithLayout(version)
	if err != nil {
		t.Fatalf("render the new version: %v", err)
	}
	input.approved, input.version = nil, nil
	got, gotCarried, gotErr := carryVerdictFromBlocks(approved, layout, markdown, input, carryCases[:])
	if carryNeedsWholeRender(gotErr) {
		t.Fatalf("the block carry asks for the whole render (%v) on a document holding no listed case", gotErr)
	}
	if got != want || gotCarried != carried || fmt.Sprint(gotErr) != fmt.Sprint(wantErr) {
		t.Fatalf("block carry (%q, %v, %v), whole carry (%q, %v, %v)\napproved: %q\nversion:  %q", got, gotCarried, gotErr, want, carried, wantErr, approvedText, markdown)
	}
	return want, carried
}

// TestTheBlockCarryEqualsTheWholeCarry decides every pair of approved and new versions, over
// changing answer sets, carried origins and renderer stamps, from the renderings' recorded carry
// writings, with the new version's tree handed to no one, and requires the verdict and reason of
// the whole-tree carry.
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
	const prose = "# Rollout\n\nThe service ships behind a flag.\n\n"
	forms := []string{
		"Context.\n", ask, oldAsk, reworded, readAsk, decision, readDecision, check, marked,
		"Context.\n\n" + oldAsk + "\n" + decision + "\n" + check,
		"Context.\n\n" + ask + "\n" + readDecision + "\n" + marked,
		"::::callout{#holder kind=\"note\"}\n" + ask + "::::\n",
		"::::callout{#holder kind=\"note\"}\n" + reworded + "::::\n",
		":::::callout{#holder kind=\"note\"}\n" + decision + ":::::\n",
		":::::callout{#holder kind=\"note\"}\n" + readDecision + ":::::\n",
		"::::callout{#holder kind=\"note\"}\n" + check + "::::\n",
		"::::callout{#holder kind=\"note\"}\n" + marked + "::::\n",
		"- One\n\n" + oldAsk + "\n- Two\n",
		"- One\n\n- Two\n",
		"- One\n\n" + ask + "\n- ***\n",
		"- One\n\n- ***\n",
		oldAsk + "\n---\n\nAfter the rule.\n",
		"---\n\nAfter the rule.\n",
		prose + ownDecided + ownBody + "\n" + openDirective + openBody,
		prose + ownBare + ownBody + "\n" + openBare + openBody,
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
	other := pmdoc.RendererVersion - 1
	trials, carries := 0, 0
	for ai := range trees {
		for _, version := range trees {
			for subset := range 4 {
				for _, carriedTo := range []int{0, 7} {
					for _, stamp := range []*int{nil, &other} {
						_, carried := blockCarryAgainstWhole(t, texts[ai], version, carryInput{
							approverAnswered: map[string]bool{"q1": subset&1 != 0}, answered: map[string]bool{"q1": subset&2 != 0}, carriedTo: carriedTo,
						}, stamp)
						trials++
						if carried {
							carries++
						}
					}
				}
			}
		}
	}
	respelled := strings.Replace(texts[len(texts)-2], "# Rollout\n\n", "Rollout\n=======\n\n", 1)
	for _, version := range trees {
		for _, stamp := range []*int{nil, &other} {
			blockCarryAgainstWhole(t, respelled, version, carryInput{}, stamp)
			trials++
		}
	}
	if carries == 0 || carries == trials {
		t.Fatalf("%d of %d verdicts carried, want both carries and refusals", carries, trials)
	}
	t.Logf("%d exact verdict and reason comparisons, %d of them carried", trials, carries)

	checkOf := func(attrs string) string { return ":::check{#k1" + attrs + "}\nThe check passes.\n:::\n" }
	var checkForms []string
	for _, attrs := range []string{"", ` subject="code"`, ` program="worker"`, ` subject="code" program="worker"`, ` program=""`, ` subject="code" program=""`, ` subject="graph"`, ` subject="graph" program="worker"`} {
		checkForms = append(checkForms, checkOf(attrs))
	}
	for _, attrs := range []string{"", ` subject="code"`, ` program=""`, ` subject="code" program="worker"`} {
		lines := strings.TrimSuffix(checkOf(attrs), "\n")
		checkForms = append(checkForms,
			"::::callout{#holder kind=\"note\"}\n"+checkOf(attrs)+"::::\n",
			"> "+strings.ReplaceAll(lines, "\n", "\n> ")+"\n",
			"- Item.\n\n  "+strings.ReplaceAll(lines, "\n", "\n  ")+"\n")
	}
	pair := func(first, second string) string {
		return "::::callout{#holder kind=\"note\"}\n:::check{#k1" + first + "}\nFirst.\n:::\n\n:::check{#k2" + second + "}\nSecond.\n:::\n::::\n"
	}
	checkForms = append(checkForms,
		pair(` subject="code" program="worker"`, ""), pair(` subject="code" program="worker"`, ` program="worker"`),
		pair(` subject="code"`, ""), pair(` subject="code"`, ` subject="code"`), pair("", ` program=""`))
	var checkTrees []*pmdoc.Node
	var checkTexts []string
	for _, form := range checkForms {
		tree, err := pmdoc.ParseRendering(form)
		if err != nil {
			t.Fatal(err)
		}
		text, err := pmdoc.Render(tree)
		if err != nil {
			t.Fatal(err)
		}
		checkTrees, checkTexts = append(checkTrees, tree), append(checkTexts, text)
	}
	checkCarries, refusals := 0, 0
	for ai := range checkTrees {
		for _, version := range checkTrees {
			if _, carried := blockCarryAgainstWhole(t, checkTexts[ai], version, carryInput{}, nil); carried {
				checkCarries++
			} else {
				refusals++
			}
		}
	}
	if checkCarries == 0 || refusals == 0 {
		t.Fatalf("the check pairs carried %d and refused %d, want both", checkCarries, refusals)
	}
	t.Logf("%d check-mark pairs carried and %d refused, the block carry equal to the whole one in each", checkCarries, refusals)
}

// TestABlockCarryOverABlankEmptyCodeBlockNamesItsWholeRenderCause composes no carry for a
// document whose rendering holds a blank empty code block, R1's listed case, and names that cause.
func TestABlockCarryOverABlankEmptyCodeBlockNamesItsWholeRenderCause(t *testing.T) {
	t.Parallel()
	paragraph := func(text string) *pmdoc.Node {
		return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: text}}}
	}
	emptyCode := &pmdoc.Node{Type: "code_block", Attrs: pmdoc.Attrs{Core: pmdoc.CodeBlockAttrs{Language: pmdoc.Null[string]()}}}
	callout := &pmdoc.Node{Type: "callout", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some("c1"), Block: pmdoc.BlockValues{"kind": "note", "title": ""}}, Children: []*pmdoc.Node{emptyCode}}
	item := &pmdoc.Node{Type: "list_item", Attrs: pmdoc.Attrs{Core: pmdoc.ListItemAttrs{
		Checked: pmdoc.Null[bool](), Label: pmdoc.Some("•"), ListType: pmdoc.Some("bullet"), Spread: pmdoc.Some(true),
	}}, Children: []*pmdoc.Node{paragraph("item"), callout}}
	list := &pmdoc.Node{Type: "bullet_list", Attrs: pmdoc.Attrs{Core: pmdoc.BulletListAttrs{Spread: pmdoc.Some(false)}}, Children: []*pmdoc.Node{item}}
	decision, err := pmdoc.ParseRendering(":::decision{#d1}\nShip on Friday.\n:::\n")
	if err != nil {
		t.Fatal(err)
	}
	approvedTree := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{paragraph("Context."), decision.Children[0], list}}
	approvedText, err := pmdoc.Render(approvedTree)
	if err != nil {
		t.Fatal(err)
	}
	approved, err := buildApprovedCarry(1, approvedText, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = approved.layout.CarryStream(approved.text, pmdoc.CarryOptions{Mask: pmdoc.CarryReading})
	if !carryNeedsWholeRender(err) || !strings.Contains(err.Error(), "a blank empty code block") {
		t.Fatalf("the approved version's carry answered %v, want the whole render with the cause a blank empty code block", err)
	}
	version := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{paragraph("Changed context."), decision.Children[0], list}}
	markdown, _, layout, err := pmdoc.RenderWithLayout(version)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := carryVerdictFromBlocks(approved, layout, markdown, carryInput{}, carryCases[:]); !carryNeedsWholeRender(err) {
		t.Fatalf("the block carry answered %v, want the whole render with the cause blank empty code", err)
	}
}
