package docs

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// compareTheBlockCarryToWhole also runs each original attribute, answer and reading table row
// against the block implementation, without changing those tables' expected verdicts or reasons.
func compareTheBlockCarryToWhole(t testing.TB, input carryInput) (string, bool, error) {
	t.Helper()
	if input.context.Identity() == (pmdoc.StoredTaskContext{}) {
		input.context = pmdoc.CurrentSchemaContext()
	}
	want, carried, wantErr := carryVerdictOver(input, carryCases[:])
	production := pmdoc.BeginSchemaProduction()
	entry, err := rereadFactsOfProduction(t.Context(), 0, input.approvedText, "", production)
	production.Close()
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
	var got string
	var gotCarry bool
	var gotErr error
	wholeRenders, blockRenders, parses := pmdoc.RenderActivityForTest(func() {
		got, gotCarry, gotErr = carryVerdictFromBlocks(input, carryCases[:])
	})
	if wholeRenders != 0 || blockRenders != 0 || parses != 0 {
		t.Fatalf("carryVerdictFromBlocks rendered/parsed (whole=%d block=%d parse=%d)", wholeRenders, blockRenders, parses)
	}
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
		":::::callout{#holder kind=\"note\"}\n" + decision + ":::::\n",
		":::::callout{#holder kind=\"note\"}\n" + readDecision + ":::::\n",
		"::::callout{#holder kind=\"note\"}\n" + check + "::::\n",
		"::::callout{#holder kind=\"note\"}\n" + marked + "::::\n",
		"- One\n\n" + oldAsk + "\n- Two\n",
		"- One\n\n- Two\n",
		"- One\n\n" + ask + "\n- ***\n",
		"- One\n\n- ***\n",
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
					_, _, _ = compareTheBlockCarryToWhole(t, carryInput{approved: approved, approvedText: texts[ai], version: version,
						approverAnswered: map[string]bool{"q1": subset&1 != 0}, answered: map[string]bool{"q1": subset&2 != 0}, carriedTo: carriedTo})
					trials++
				}
			}
		}
	}
	t.Logf("%d exact verdict and reason comparisons over changing answer sets and carried origins", trials)

	// Each pair of what a check holds when approved and what it holds now: no mark, either, both,
	// an empty program, a changed subject, and a null mark, which reads as none; top-level, nested
	// in a callout, a quote and a list item, and two checks of one callout holding different marks.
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
	for _, form := range checkForms {
		tree, err := pmdoc.ParseRendering(form)
		if err != nil {
			t.Fatal(err)
		}
		checkTrees = append(checkTrees, tree)
	}
	nullSubject, err := pmdoc.ParseRendering(checkOf(` program="worker"`))
	if err != nil {
		t.Fatal(err)
	}
	nullSubject.Children[0].Attrs.Block["subject"] = nil
	nullProgram, err := pmdoc.ParseRendering(pair(` subject="code"`, ` subject="code"`))
	if err != nil {
		t.Fatal(err)
	}
	nullProgram.Children[0].Children[0].Attrs.Block["program"] = nil
	checkTrees = append(checkTrees, nullSubject, nullProgram)
	carries, refusals := 0, 0
	for _, approved := range checkTrees {
		approvedText, err := pmdoc.Render(approved)
		if err != nil {
			t.Fatal(err)
		}
		for _, version := range checkTrees {
			if _, carried, _ := compareTheBlockCarryToWhole(t, carryInput{approved: approved, approvedText: approvedText, version: version}); carried {
				carries++
			} else {
				refusals++
			}
		}
	}
	if carries == 0 || refusals == 0 {
		t.Fatalf("the check pairs carried %d and refused %d, want both", carries, refusals)
	}
	t.Logf("%d check-mark pairs carried and %d refused, the block carry equal to the whole one in each", carries, refusals)

	t.Run("a guarded sparse version fills only its unread blocks", func(t *testing.T) {
		paragraph := func(text string) *pmdoc.Node {
			return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: text}}}
		}
		emptyCode := &pmdoc.Node{Type: "code_block", Attrs: pmdoc.Attrs{Core: pmdoc.CodeBlockAttrs{Language: pmdoc.Null[string]()}}}
		callout := &pmdoc.Node{Type: "callout", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some("c1"), Block: pmdoc.BlockValues{"kind": "note", "title": ""}}, Children: []*pmdoc.Node{emptyCode}}
		item := &pmdoc.Node{Type: "list_item", Attrs: pmdoc.Attrs{Core: pmdoc.ListItemAttrs{
			Checked: pmdoc.Null[bool](), Label: pmdoc.Some("•"), ListType: pmdoc.Some("bullet"), Spread: pmdoc.Some(true),
		}}, Children: []*pmdoc.Node{paragraph("item"), callout}}
		list := &pmdoc.Node{Type: "bullet_list", Attrs: pmdoc.Attrs{Core: pmdoc.BulletListAttrs{Spread: pmdoc.Some(false)}}, Children: []*pmdoc.Node{item}}
		approved := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{paragraph("Context."), list}}
		pmdoc.EnsureBlockIDs(approved)
		stored, err := pmdoc.Render(approved)
		if err != nil {
			t.Fatal(err)
		}
		version := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{paragraph("Changed context."), list}}
		want, carried, wantErr := carryVerdictOver(carryInput{approved: approved, approvedText: stored, version: version}, carryCases[:])
		production := pmdoc.BeginSchemaProduction()
		entry, err := rereadFactsOfProduction(t.Context(), 1, stored, wholeCauseApprovedVersion, production)
		production.Close()
		if err != nil {
			t.Fatal(err)
		}
		markdown, offsets, layout, err := pmdoc.RenderWithLayout(version)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := layout.CarryStream(markdown, offsets, pmdoc.CarryOptions{}); err == nil {
			t.Fatal("the fixture triggered no whole-carry guard")
		}
		sparse := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{version.Children[0], pmdoc.StandIn(1, 1)}}
		reads := 0
		got, gotCarry, gotErr := carryVerdictFromBlocks(carryInput{
			approvedText: stored, version: sparse, markdown: markdown, offsets: offsets, layout: layout,
			facts: func() (*rereadEntry, error) { return entry, nil },
			read: func(tops map[int]struct{}) (map[int]*pmdoc.Node, error) {
				reads++
				if len(tops) != 1 {
					t.Fatalf("the guard requested blocks %v, want only unread block 1", tops)
				}
				if _, held := tops[1]; !held {
					t.Fatalf("the guard requested blocks %v, want unread block 1", tops)
				}
				return map[int]*pmdoc.Node{1: version.Children[1]}, nil
			},
		}, carryCases[:])
		if gotErr != nil || wantErr != nil || got != want || gotCarry != carried {
			t.Fatalf("sparse guard (%q,%v,%v), whole carry (%q,%v,%v)", got, gotCarry, gotErr, want, carried, wantErr)
		}
		if reads != 1 || !sparse.Children[1].Unfilled() {
			t.Fatalf("the guard read %d times and left the caller's stand-in unfilled=%t, want once and unchanged", reads, sparse.Children[1].Unfilled())
		}
	})
}

// Changing the answer masks selects the approved version's retained carry records, not the
// untouched live decisions, asks or checks. An unrelated prose edit never carries approval.
//
//nolint:paralleltest // countRenders records every document render in this process.
func TestACarryReadsNoUntouchedBlock(t *testing.T) {
	const prose = "Context version 0."
	const content = prose + "\n\n" +
		"::::decision{#d1}\nShip on Friday.\n\n:::reading{#r1}\nFriday morning.\n:::\n::::\n\n" +
		":::ask{#q1 urgency=\"low\"}\nShip now?\n\n- Yes: Now.\n- No: Later.\n:::\n\n" +
		":::ask{#q2 urgency=\"low\"}\nShip here?\n\n- Yes: Here.\n- No: Elsewhere.\n:::\n\n" +
		":::check{#k1 subject=\"code\" program=\"worker\"}\nThe check passes.\n:::\n"
	database := storetest.Open(t)
	artifactID := createDocument(t, database, content)
	tree, err := pmdoc.Parse(content)
	if err != nil {
		t.Fatal(err)
	}
	update, err := encodeDocumentTree(tree)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewPgVersioned(database).AppendUpdate(context.Background(), artifactID, update); err != nil {
		t.Fatalf("store version 1's document: %v", err)
	}
	service := newTestServiceOn(t, database)
	service.settle = stagedAhead
	readPointLoadRoom(t, service, artifactID)
	settleCurrentGeneration(t, service, artifactID)
	reconcileBlockIndex(t, service, "")
	if number := latestVersionNumber(t, service, artifactID); number != 1 {
		t.Fatalf("the seed left version %d, want version 1", number)
	}
	stampLatestVersionRenderer(t, service, artifactID, pmdoc.RendererVersion)
	answer := func(blockID, person string) {
		t.Helper()
		ask := blockAskOn(t, service, artifactID, blockID)
		now := time.Now().UTC()
		change := asks.Answered(model.AskAnswer{User: person, Selected: []string{"Yes"}, At: now})
		change.Who, change.At = model.Actor{Kind: "user", ID: person}, now
		if err := joinedWrite(service, func(ctx context.Context) error {
			tx, _ := txFromContext(ctx)
			_, err := asks.Settle(ctx, tx, ask.ID, change)
			return err
		}); err != nil {
			t.Fatalf("answer %s as %s: %v", blockID, person, err)
		}
	}
	answer("q1", "bob")
	answer("q2", "bob")
	approveStoredVersion(t, database, artifactID, 1, "alice")
	approvedText := versionMarkdown(t, database, artifactID, 1)
	edited := editWorkBlockHolding(t, service, artifactID, prose)
	renders := countRenders(t)
	for index, row := range []struct{ block, person string }{{"q1", "alice"}, {"q2", "alice"}, {"q1", "bob"}} {
		answer(row.block, row.person)
		before, after := fmt.Sprintf("Context version %d.", index), fmt.Sprintf("Context version %d.", index+1)
		outcome, err := editCostApply(service, artifactID, []model.EditOp{{Op: "replace", Find: before, With: after}}, nil)
		if err != nil || !outcome.Changed {
			t.Fatalf("answer mask %d: changed=%t, error %v", index+1, outcome.Changed, err)
		}
		work, held := readBlockWork(t, service)
		if !held {
			t.Fatal("the service has no block-work recorder")
		}
		editWorkOnlyBlocks(t, "the edit reads", work.Read, edited)
		editWorkOnlyBlocks(t, "the edit copies", work.Copied, edited)
		editWorkOnlyBlocks(t, "the edit renders", editWorkRenderedBlocks(work), edited)
		for _, whole := range work.Whole {
			if whole.Cause != wholeCauseApprovedVersion {
				t.Errorf("answer mask %d: whole work %+v, want only the approved version's one render", index+1, whole)
			}
		}
		if len(work.Loaded) != 0 {
			t.Errorf("answer mask %d: loaded %+v, want no stored history", index+1, work.Loaded)
		}
		if count := rendersOf(renders(), approvedText); count > 1 {
			t.Fatalf("approved version A rendered %d times across %d answer masks, want at most once", count, index+1)
		}
	}
	if count := rendersOf(renders(), approvedText); count != 1 {
		t.Errorf("approved version A rendered %d times, want exactly its initial cache fill", count)
	}
	if reviews, approvals := carriedReviews(t, database, artifactID); reviews != 1 || approvals != 0 {
		t.Errorf("unrelated prose edits left %d reviews and %d carried approval events, want the original review alone", reviews, approvals)
	}
}

// TestACarryRendersNoUntouchedComplexBlock proves that unrelated prose edits over complex
// untouched blocks (nested decisions with readings, nested asks in blockquotes/list items,
// flip-opaque lists and nested check marks) drive previously unseen answer keys with zero renders
// of untouched blocks and at most one whole render of approved version A.
//
//nolint:paralleltest // countRenders records every document render in this process.
func TestACarryRendersNoUntouchedComplexBlock(t *testing.T) {
	const prose = "Complex context v0."
	const content = prose + "\n\n" +
		":::::callout{#c-dec kind=\"note\"}\n::::decision{#d1}\nShip on Friday.\n\n:::reading{#r1}\nFriday morning.\n:::\n::::\n:::::\n\n" +
		"> - First.\n>\n> :::ask{#q1 urgency=\"low\"}\n> Between lists?\n>\n> - Yes: Keep.\n> - No: Drop.\n> :::\n>\n> - Second.\n\n" +
		"- Spread item.\n\n  :::ask{#q2 urgency=\"low\"}\n  Drop in list?\n\n  - Yes: Keep.\n  - No: Drop.\n  :::\n\n- Other item.\n\n" +
		"- Opaque before.\n\n" +
		":::ask{#q3 urgency=\"low\"}\nBefore opaque list?\n\n- Yes: Keep.\n- No: Drop.\n:::\n\n" +
		"- ***\n\n" +
		"::::callout{#c-check kind=\"note\"}\n:::check{#k1 subject=\"code\" program=\"worker\"}\nNested check.\n:::\n::::\n\n" +
		"Literal [^fn1] in untouched paragraph.\n"
	database := storetest.Open(t)
	tree, err := pmdoc.Parse(content)
	if err != nil {
		t.Fatal(err)
	}
	// Keep q4 valid. An ask with a footnote definition is invalid at settlement and cannot
	// reach askAgreesWithItsNode's carry verdict. The schema permits paragraphs and an
	// optional options list in an ask, and no definitions in those options.
	// CarryReading drops trailing readings, whose schema content is paragraphs alone
	// (typedContentError). Other carry actions only change attributes; carryNode.dropIDs records
	// descendants of the same removals (carryActions, carryUnit.vector).
	// No valid droppable node can hold a definition. The primitive-only counterexample and its
	// zero-render/parse proof are TestCarryDroppingDefinitionPatchesUntouchedReferenceWithoutRendering
	// in pmdoc/block_carry_test.go.
	askTree, err := pmdoc.Parse(":::ask{#q4 urgency=\"low\"}\nDrop this ask?\n\n- Yes: Drop.\n- No: Keep.\n:::\n")
	if err != nil {
		t.Fatal(err)
	}
	tree.Children = append(tree.Children, askTree.Children[0])
	fullMarkdown, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatal(err)
	}
	artifactID := createDocument(t, database, fullMarkdown)
	update, err := encodeDocumentTree(tree)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewPgVersioned(database).AppendUpdate(context.Background(), artifactID, update); err != nil {
		t.Fatalf("store version 1's document: %v", err)
	}
	service := newTestServiceOn(t, database)
	service.settle = stagedAhead
	readPointLoadRoom(t, service, artifactID)
	settleCurrentGeneration(t, service, artifactID)
	reconcileBlockIndex(t, service, "")
	if number := latestVersionNumber(t, service, artifactID); number != 1 {
		t.Fatalf("the seed left version %d, want version 1", number)
	}
	stampLatestVersionRenderer(t, service, artifactID, pmdoc.RendererVersion)
	answer := func(blockID, person string) {
		t.Helper()
		ask := blockAskOn(t, service, artifactID, blockID)
		now := time.Now().UTC()
		change := asks.Answered(model.AskAnswer{User: person, Selected: []string{"Yes"}, At: now})
		change.Who, change.At = model.Actor{Kind: "user", ID: person}, now
		if err := joinedWrite(service, func(ctx context.Context) error {
			tx, _ := txFromContext(ctx)
			_, err := asks.Settle(ctx, tx, ask.ID, change)
			return err
		}); err != nil {
			t.Fatalf("answer %s as %s: %v", blockID, person, err)
		}
	}
	if ask := blockAskOn(t, service, artifactID, "q4"); ask.Question != "Drop this ask?" {
		t.Fatalf("q4's ask row asks %q, want the valid question %q", ask.Question, "Drop this ask?")
	}
	answer("q1", "bob")
	answer("q2", "bob")
	answer("q3", "bob")
	answer("q4", "bob")
	approveStoredVersion(t, database, artifactID, 1, "alice")
	approvedText := versionMarkdown(t, database, artifactID, 1)
	edited := editWorkBlockHolding(t, service, artifactID, prose)
	renders := countRenders(t)
	steps := []struct{ block, person string }{
		{"q1", "alice"},
		{"q2", "alice"},
		{"q3", "alice"},
		{"q4", "alice"},
		{"q1", "bob"},
	}
	for index, row := range steps {
		answer(row.block, row.person)
		before, after := fmt.Sprintf("Complex context v%d.", index), fmt.Sprintf("Complex context v%d.", index+1)
		var outcome EditOutcome
		var editErr error
		wholeRenders, _, parses := pmdoc.RenderActivityForTest(func() {
			outcome, editErr = editCostApply(service, artifactID, []model.EditOp{{Op: "replace", Find: before, With: after}}, nil)
		})
		if editErr != nil || !outcome.Changed {
			t.Fatalf("step %d: changed=%t, error %v", index+1, outcome.Changed, editErr)
		}
		work, held := readBlockWork(t, service)
		if !held {
			t.Fatal("the service has no block-work recorder")
		}
		editWorkOnlyBlocks(t, "the edit reads", work.Read, edited)
		editWorkOnlyBlocks(t, "the edit copies", work.Copied, edited)
		editWorkOnlyBlocks(t, "the edit renders", editWorkRenderedBlocks(work), edited)
		for _, whole := range work.Whole {
			if whole.Cause != wholeCauseApprovedVersion {
				t.Errorf("step %d: whole work %+v, want only approved version's one render", index+1, whole)
			}
		}
		if len(work.Loaded) != 0 {
			t.Errorf("step %d: loaded %+v, want no stored history", index+1, work.Loaded)
		}
		if count := rendersOf(renders(), approvedText); count > 1 {
			t.Fatalf("approved version A rendered %d times across %d steps, want at most once", count, index+1)
		}
		// An unseen key must render no untouched block. Compare identities, not renderer.block
		// call counts: a touched block's read-back also renders readAlone's synthetic lead.
		// Any untouched id fails, however often the edited block itself was rendered.
		if index > 0 {
			rendered := map[string]bool{}
			for _, render := range work.Rendered {
				rendered[render.Block] = true
			}
			for block := range work.ReadBackRendered {
				rendered[block] = true
			}
			if len(rendered) != 1 || !rendered[edited] {
				t.Fatalf("step %d: unseen key rendered blocks %v, want the edited block %s alone", index+1, rendered, edited)
			}
			if work.ReadBackRendered[edited] == 0 {
				t.Fatalf("step %d: the recorder attributed no read-back render to the edited block %s", index+1, edited)
			}
			if wholeRenders != 0 || parses != 0 {
				t.Fatalf("step %d: unseen key triggered wholeRenders=%d parses=%d, want 0", index+1, wholeRenders, parses)
			}
		}
	}
	if count := rendersOf(renders(), approvedText); count != 1 {
		t.Errorf("approved version A rendered %d times, want exactly its initial cache fill", count)
	}
	if reviews, approvals := carriedReviews(t, database, artifactID); reviews != 1 || approvals != 0 {
		t.Errorf("unrelated prose edits left %d reviews and %d carried approval events, want the original review alone", reviews, approvals)
	}
}

//nolint:paralleltest // It installs a same-version schema with different defaults and admission.
func TestRereadCarryKeepsOriginalSourceAndCapturedSchema(t *testing.T) {
	original := installedSchema(t)
	for ti := range original.Types {
		if original.Types[ti].Name != "callout" {
			continue
		}
		for ai := range original.Types[ti].Attributes {
			attribute := &original.Types[ti].Attributes[ai]
			if attribute.Name == "title" {
				visible := false
				attribute.Markdown, attribute.Default = &visible, "original"
			}
		}
	}
	pmdoctest.UseBlockSchema(t, original)
	const seed = "::::callout{#box kind=\"note\"}\n:::check{#check}\nKeep.\n:::\n::::\n\n:::ask{#ask urgency=\"low\" state=\"open\"}\nWhich?\n\n- One\n- Two\n:::\n"
	captured := pmdoc.CurrentSchemaContext()
	seedTree, err := captured.ParseRendering(seed)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := captured.Render(seedTree)
	if err != nil {
		t.Fatal(err)
	}
	production := pmdoc.BeginSchemaProduction()
	entry, err := rereadFactsOfProduction(t.Context(), 1, stored, wholeCauseApprovedVersion, production)
	production.Close()
	if err != nil {
		t.Fatal(err)
	}
	defer entry.schema.Discard()
	source, err := entry.originalTree()
	if err != nil || source.Children[0].Attrs.Block["title"] != "original" {
		t.Fatalf("original source = %#v, %v", source, err)
	}
	before := entry.schema.Facts()
	changed := installedSchema(t)
	for ti := range changed.Types {
		typ := &changed.Types[ti]
		if typ.Name == "callout" {
			typ.Content = pmdoc.BlockContentParagraphs
			for ai := range typ.Attributes {
				if typ.Attributes[ai].Name == "title" {
					typ.Attributes[ai].Default = "candidate"
				}
			}
		}
	}
	if err := pmdoc.Install(changed); err != nil {
		t.Fatal(err)
	}
	again, err := entry.originalTree()
	if err != nil || !source.EqualWithBlockIDs(again) || again.Children[0].Attrs.Block["title"] != "original" {
		t.Fatalf("original source changed after installation: %v", err)
	}
	if _, err := pmdoc.CurrentSchemaContext().ParseRendering(stored); err == nil {
		t.Fatal("the tightened active schema admitted the nested check")
	}
	current, err := before.Context.ParseRendering(stored)
	if err != nil {
		t.Fatal(err)
	}
	delete(current.Children[1].Attrs.Block, "state")
	markdown, offsets, layout, err := before.Context.RenderWithLayout(current)
	if err != nil {
		t.Fatal(err)
	}
	input := carryInput{
		context: before.Context, approved: source, approvedText: stored, version: current,
		markdown: markdown, offsets: offsets, layout: layout,
		facts:         func() (*rereadEntry, error) { return entry, nil },
		approvedFacts: &before,
	}
	want, carried, err := carryVerdictOver(input, carryCases[:])
	if err != nil || !carried {
		t.Fatalf("captured whole carry = %q, %t, %v", want, carried, err)
	}
	var got string
	var gotCarry bool
	var gotErr error
	whole, blocks, parses := pmdoc.RenderActivityForTest(func() {
		got, gotCarry, gotErr = carryVerdictFromBlocks(input, carryCases[:])
	})
	if got != want || gotCarry != carried || gotErr != nil || whole != 0 || blocks != 0 || parses != 0 {
		t.Fatalf("captured piece carry = %q, %t, %v; work=%d/%d/%d; want %q, %t without work", got, gotCarry, gotErr, whole, blocks, parses, want, carried)
	}
	if err := pmdoc.Install(original); err != nil {
		t.Fatal(err)
	}
	if _, err := entry.originalTree(); err != nil {
		t.Fatal(err)
	}
}
