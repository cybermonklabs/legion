package docs

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asks/askstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestClosedVersionBlocksCountsOnlyTheFirstHolderOfAnID(t *testing.T) {
	t.Parallel()
	for name, pasted := range map[string]string{"paste": "Foo.", "edited paste": "Bar."} {
		t.Run(name, func(t *testing.T) {
			live, liveBlocks, err := documentBlocks(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
				paragraphNode("p1", "Foo."), paragraphNode("p1", pasted), paragraphNode("p2", "Foo."),
			}})
			if err != nil {
				t.Fatalf("render the live document: %v", err)
			}
			sum := refs.BlockTextSum(live[liveBlocks[0].From:liveBlocks[0].To])
			indexed := []indexedBlock{{id: "p1", typ: "paragraph", sum: sum}, {id: "p2", typ: "paragraph", sum: sum}, {id: "gone", typ: "paragraph", sum: refs.BlockTextSum("Gone.")}}
			markdown, blocks, _, err := closedVersionBlocks("Foo.\n\nFoo.\n", live, blockOffsetsOf(liveBlocks), indexed)
			if err != nil {
				t.Fatalf("match the version's blocks: %v", err)
			}
			var ids []string
			for _, block := range blocks {
				if markdown[block.From:block.To] != live[liveBlocks[0].From:liveBlocks[0].To] {
					t.Fatalf("block %s holds %q, want \"Foo.\"", block.ID, markdown[block.From:block.To])
				}
				ids = append(ids, block.ID)
			}
			if want := []string{"p1", "p2"}; !slices.Equal(ids, want) {
				t.Fatalf("the version's blocks take %v, want %v", ids, want)
			}
		})
	}
}

func heldBlocksOf(t *testing.T, service *Service, artifactID string) (string, []pmdoc.BlockOffset) {
	t.Helper()
	ctx := context.Background()
	source, err := service.lockWindowSource(ctx, artifactID, "", false)
	if err != nil {
		t.Fatalf("lock and read %s: %v", artifactID, err)
	}
	defer source.tx.Rollback(ctx)
	if source.live == source.stored {
		t.Fatalf("the live text of %s is its latest version's, want it ahead: %q", artifactID, source.live)
	}
	if source.text.err != nil {
		t.Fatalf("render the latest version of %s: %v", artifactID, source.text.err)
	}
	return source.text.markdown, source.text.blocks
}

func heldParagraphs(markdown string, blocks []pmdoc.BlockOffset) (ids, texts []string) {
	for _, block := range blocks {
		if block.Type == "paragraph" {
			ids = append(ids, block.ID)
			texts = append(texts, markdown[block.From:block.To])
		}
	}
	return ids, texts
}

func paragraphNode(id, body string) *pmdoc.Node {
	return &pmdoc.Node{Type: "paragraph", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some(id)}, Children: []*pmdoc.Node{{Type: "text", Text: body}}}
}

const closedSpec = "Ship it after dispatch://CORE-2.\n\n:::ask{#region urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"

// TestClosedVersionBlocksGivesEqualParagraphsTheirRowsBesideALiveDeletion: the live text has lost the first of two equal
// paragraphs, so its order alone would give the second one's ID to the first.
func TestClosedVersionBlocksGivesEqualParagraphsTheirRowsBesideALiveDeletion(t *testing.T) {
	t.Parallel()
	const stored = "## First part\n\nThe same paragraph.\n\n## Second part\n\nThe same paragraph.\n"
	live, liveBlocks := namedBlocks(t, "## First part\n\nThe same paragraph.\n", "h1", "p2")
	want := []string{"h1", "p1", "h2", "p2"}
	text, blocks := namedBlocks(t, stored, want...)
	var rows []indexedBlock
	for _, block := range blocks {
		rows = append(rows, indexedBlock{id: block.ID, typ: block.Type, sum: refs.BlockTextSum(text[block.From:block.To])})
	}
	_, named, unnamed, err := closedVersionBlocks(stored, live, liveBlocks, rows)
	if err != nil || unnamed != 0 {
		t.Fatalf("%d blocks have no ID (%v), want none", unnamed, err)
	}
	var got []string
	for _, block := range named {
		got = append(got, block.ID)
	}
	if !slices.Equal(got, want) {
		t.Errorf("the version's blocks take the IDs %v, want %v", got, want)
	}
}

func TestHeldVersionBlocksMatchesEveryBlockOfAVersionBehindOnlyInAskStates(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	spec := createOwedDocument(t, database, service, "CORE-1", "", "spec", closedSpec, "")
	settleCurrentGeneration(t, service, spec)
	closer := model.Actor{Kind: "user", ID: "carol"}
	region := blockAskOn(t, service, spec, "region")
	if _, err := database.Pool.Exec(ctx, `update issues set closed_at = now() where key = 'CORE-1'`); err != nil {
		t.Fatalf("close CORE-1: %v", err)
	}
	if err := joinedWrite(service, func(ctx context.Context) error {
		tx, _ := txFromContext(ctx)
		if err := store.LockOwner(ctx, tx, store.IssueOwner("CORE-1")); err != nil {
			return fmt.Errorf("lock the issue: %w", err)
		}
		withdrawn := withdrawnAsk(region, closer)
		change := asks.Resolved(*withdrawn.Resolution)
		change.Who, change.At = closer, withdrawn.Resolution.At
		if _, err := askstest.SettleAtOnce(ctx, tx, region.ID, change); err != nil {
			return err
		}
		return service.WriteIssueAskStates(ctx, "CORE-1", []asks.Ask{withdrawn}, closer, &LateStates{}, CopiesNow)
	}); err != nil {
		t.Fatalf("write the closed issue's ask states: %v", err)
	}
	closeDocumentRoom(t, service, spec)
	live, liveBlocks, err := service.TextWithBlocks(ctx, spec)
	if err != nil {
		t.Fatalf("read the live document: %v", err)
	}
	if !strings.Contains(live, `state="resolved"`) {
		t.Fatalf("the sweep left live text %q, want the ask block resolved", live)
	}

	markdown, blocks := heldBlocksOf(t, service, spec)
	if len(blocks) == 0 || len(blocks) != len(liveBlocks) {
		t.Fatalf("the version's blocks %#v, want one under each of the live document's %#v", blocks, liveBlocks)
	}
	liveIDs := make(map[string]bool, len(liveBlocks))
	for _, block := range liveBlocks {
		liveIDs[block.ID] = true
	}
	var held string
	for _, block := range blocks {
		if !liveIDs[block.ID] {
			t.Fatalf("the version's block %s is under no live block's id: %#v", block.ID, liveBlocks)
		}
		if block.ID == "region" {
			held = markdown[block.From:block.To]
		}
	}
	if !strings.Contains(held, "Which region?") || strings.Contains(held, `state="resolved"`) {
		t.Fatalf("the ask block holds %q, want version 1's text of it, with no resolved state", held)
	}
}

func TestHeldVersionBlocksGivesAnEditedUntypedBlockItsRowWithTheVersionsText(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	spec := createOwedDocument(t, database, service, "CORE-1", "", "spec", "Ship it after dispatch://CORE-2.\n\nPlain paragraph.\n", "")
	if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 || tick.OwedDocuments != 0 {
		t.Fatalf("indexing version 1: tick = %#v", tick)
	}
	cited := holderOf(t, service, spec, "dispatch://CORE-2")
	edited := holderOf(t, service, spec, "Plain paragraph.")

	editLiveTree(t, service, spec, replaceRun("Plain paragraph.", "Edited paragraph."))
	waitForLandedAppends(t, service, spec)
	closeDocumentRoom(t, service, spec)
	if holder := holderOf(t, service, spec, "Edited paragraph."); holder != edited {
		t.Fatalf("the edit is in block %s, want the plain paragraph's block %s edited", holder, edited)
	}

	markdown, blocks := heldBlocksOf(t, service, spec)
	ids, texts := heldParagraphs(markdown, blocks)
	if want := []string{cited, edited}; !slices.Equal(ids, want) {
		t.Fatalf("the version's paragraphs take %v, want %v", ids, want)
	}
	if !strings.Contains(texts[1], "Plain paragraph.") {
		t.Fatalf("the edited paragraph %s holds %q, want version 1's text of it", edited, texts[1])
	}
	for _, block := range blocks {
		if strings.Contains(markdown[block.From:block.To], "Edited paragraph.") {
			t.Fatalf("block %s holds the edit, which no version holds: %q", block.ID, markdown[block.From:block.To])
		}
	}
}

func TestHeldVersionBlocksGivesIdenticalParagraphsTheirOwnRows(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	spec := createOwedDocument(t, database, service, "CORE-1", "", "spec", "Same.\n\nSame.\n\nOther.\n\nSame.\n", "")
	if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 || tick.OwedDocuments != 0 {
		t.Fatalf("indexing version 1: tick = %#v", tick)
	}
	first, firstBlocks, err := service.TextWithBlocks(ctx, spec)
	if err != nil {
		t.Fatalf("read the live document: %v", err)
	}
	held, _ := heldParagraphs(first, blockOffsetsOf(firstBlocks))
	if len(held) != 4 {
		t.Fatalf("version 1's paragraphs %#v, want 4", firstBlocks)
	}
	const inserted = "5a3e0c1d-7b2f-4e6a-9c8d-1f2e3d4c5b6a"
	editLiveTree(t, service, spec, func(tree *pmdoc.Node) *pmdoc.Node {
		for index, child := range tree.Children {
			if child.ID() == held[2] {
				tree.Children = slices.Insert(tree.Children, index+1, paragraphNode(inserted, "Same."))
				return tree
			}
		}
		t.Fatalf("no paragraph %s in the live tree", held[2])
		return tree
	})
	waitForLandedAppends(t, service, spec)
	closeDocumentRoom(t, service, spec)
	live, liveBlocks, err := service.TextWithBlocks(ctx, spec)
	if err != nil {
		t.Fatalf("read the live document: %v", err)
	}
	order, _ := heldParagraphs(live, blockOffsetsOf(liveBlocks))
	if want := []string{held[0], held[1], held[2], inserted, held[3]}; !slices.Equal(order, want) {
		t.Fatalf("live paragraphs %v, want %v", order, want)
	}

	markdown, blocks := heldBlocksOf(t, service, spec)
	ids, texts := heldParagraphs(markdown, blocks)
	if !slices.Equal(ids, held) {
		t.Fatalf("the version's paragraphs take %v, want their own rows %v", ids, held)
	}
	if want := []string{"Same.", "Same.", "Other.", "Same."}; !slices.Equal(texts, want) {
		t.Fatalf("the version's paragraphs hold %q, want %q", texts, want)
	}
}

func TestClosedVersionBlocksMatchesRepeatedTextWithNoRowOnlyWhenItsCountsAgree(t *testing.T) {
	t.Parallel()
	const stored = "Same.\n\nSame.\n\nOther.\n\nSame.\n"
	for _, test := range []struct {
		name       string
		live       []*pmdoc.Node
		ids, texts []string
	}{{
		name: "counts differ",
		live: []*pmdoc.Node{
			paragraphNode("s1", "Same."), paragraphNode("s2", "Same."), paragraphNode("o", "Other."),
			paragraphNode("typed", "Same."), paragraphNode("s3", "Same."),
		},
		ids:   []string{"o"},
		texts: []string{"Other."},
	}, {
		name: "counts agree",
		live: []*pmdoc.Node{
			paragraphNode("s1", "Same."), paragraphNode("s2", "Same."), paragraphNode("o", "Other."),
			paragraphNode("s3", "Same."), paragraphNode("typed", "Typed since the version."),
		},
		ids:   []string{"s1", "s2", "o", "s3"},
		texts: []string{"Same.", "Same.", "Other.", "Same."},
	}} {
		t.Run(test.name, func(t *testing.T) {
			live, liveBlocks, err := documentBlocks(&pmdoc.Node{Type: "doc", Children: test.live})
			if err != nil {
				t.Fatalf("render the live document: %v", err)
			}
			if len(liveBlocks) != len(test.live) {
				t.Fatalf("the live document renders blocks %#v, want %d", liveBlocks, len(test.live))
			}
			markdown, blocks, _, err := closedVersionBlocks(stored, live, blockOffsetsOf(liveBlocks), nil)
			if err != nil {
				t.Fatalf("match the version's blocks: %v", err)
			}
			ids, texts := heldParagraphs(markdown, blocks)
			if !slices.Equal(ids, test.ids) || !slices.Equal(texts, test.texts) {
				t.Fatalf("the version's paragraphs take %v holding %q, want %v holding %q", ids, texts, test.ids, test.texts)
			}
		})
	}
}

func TestClosedVersionBlocksKeepsRepeatedTextInItsPlaceWhenALiveRepeatIsGone(t *testing.T) {
	t.Parallel()
	version := []*pmdoc.Node{
		paragraphNode("a", "First."), paragraphNode("s1", "Same."), paragraphNode("b", "Second."),
		paragraphNode("s2", "Same."), paragraphNode("c", "Third."),
	}
	stored, _, err := documentBlocks(&pmdoc.Node{Type: "doc", Children: version})
	if err != nil {
		t.Fatalf("render the version: %v", err)
	}
	live, liveBlocks, err := documentBlocks(&pmdoc.Node{Type: "doc", Children: slices.Delete(slices.Clone(version), 1, 2)})
	if err != nil {
		t.Fatalf("render the live document: %v", err)
	}
	markdown, blocks, _, err := closedVersionBlocks(stored, live, blockOffsetsOf(liveBlocks), rowsOfTree(t, version))
	if err != nil {
		t.Fatalf("match the version's blocks: %v", err)
	}
	ids, texts := heldParagraphs(markdown, blocks)
	if want := []string{"a", "s1", "b", "s2", "c"}; !slices.Equal(ids, want) {
		t.Fatalf("the version's paragraphs take %v holding %q, want %v", ids, texts, want)
	}
}

// The rows hold the markers that the lists had before a list was added above them.
func TestClosedVersionBlocksFindsAListWhoseMarkerChanged(t *testing.T) {
	t.Parallel()
	list := func(id, item, body string) *pmdoc.Node {
		return &pmdoc.Node{Type: "bullet_list", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some(id)}, Children: []*pmdoc.Node{
			{Type: "list_item", Children: []*pmdoc.Node{paragraphNode(item, body)}},
		}}
	}
	document := func(nodes ...*pmdoc.Node) *pmdoc.Node {
		return &pmdoc.Node{Type: "doc", Children: append(nodes, paragraphNode("end", "The end."))}
	}
	stored, _, err := documentBlocks(document(list("added", "p0", "Added."), list("one", "p1", "Same."), list("two", "p2", "Same.")))
	if err != nil {
		t.Fatalf("render the version: %v", err)
	}
	live, liveBlocks, err := documentBlocks(document(list("one", "p1", "Another."), list("two", "p2", "Yet another.")))
	if err != nil {
		t.Fatalf("render the live document: %v", err)
	}
	rows := rowsOfTree(t, document(list("one", "p1", "Same."), list("two", "p2", "Same.")).Children)
	_, blocks, _, err := closedVersionBlocks(stored, live, blockOffsetsOf(liveBlocks), rows)
	if err != nil {
		t.Fatalf("match the version's blocks: %v", err)
	}
	var ids []string
	for _, block := range blocks {
		ids = append(ids, block.ID)
	}
	if want := []string{"one", "p1", "two", "p2", "end"}; !slices.Equal(ids, want) {
		t.Fatalf("the version's blocks take %v, want %v", ids, want)
	}
}

func headingNode(id, body string) *pmdoc.Node {
	return &pmdoc.Node{
		Type:     "heading",
		Attrs:    pmdoc.Attrs{BlockID: pmdoc.Some(id), Core: pmdoc.HeadingAttrs{Level: pmdoc.Some(2.0)}},
		Children: []*pmdoc.Node{{Type: "text", Text: body}},
	}
}

func nodesOf(count int, node func(at int) *pmdoc.Node) []*pmdoc.Node {
	nodes := make([]*pmdoc.Node, count)
	for at := range nodes {
		nodes[at] = node(at)
	}
	return nodes
}

func rowsOfTree(t *testing.T, nodes []*pmdoc.Node) []indexedBlock {
	t.Helper()
	markdown, blocks, err := documentBlocks(&pmdoc.Node{Type: "doc", Children: nodes})
	if err != nil {
		t.Fatalf("render the indexed document: %v", err)
	}
	rows := make([]indexedBlock, len(blocks))
	for at, block := range blocks {
		rows[at] = indexedBlock{id: block.ID, typ: block.Type, sum: refs.BlockTextSum(markdown[block.From:block.To])}
	}
	slices.SortFunc(rows, func(a, b indexedBlock) int { return cmp.Compare(a.id, b.id) })
	return rows
}

//nolint:paralleltest // it holds the match of two large texts to a wall-clock bound
func TestTwoLargeTextsAreMatchedInSeconds(t *testing.T) {
	const bound, giveUp = 2 * time.Second, 10 * time.Second
	const count = 21_845
	id := func(at int) string { return fmt.Sprintf("b%05d", at) }
	changed := func(at int) bool { return at%2 == 1 }
	paragraphs := func(unchanged, edited string) []*pmdoc.Node {
		return nodesOf(count, func(at int) *pmdoc.Node {
			body := unchanged
			if changed(at) {
				body = edited
			}
			if strings.Contains(body, "%d") {
				body = fmt.Sprintf(body, at)
			}
			return paragraphNode(id(at), body)
		})
	}
	headings := nodesOf(count, func(at int) *pmdoc.Node { return headingNode(id(at), "Same.") })
	for _, test := range []struct {
		name                  string
		stored, live, indexed []*pmdoc.Node
		kept                  func(at int) bool
	}{{
		name:    "equal headings between two new paragraphs",
		stored:  headings,
		live:    slices.Concat([]*pmdoc.Node{paragraphNode("top", "Typed at the top.")}, headings, []*pmdoc.Node{paragraphNode("end", "Typed at the end.")}),
		indexed: headings,
		kept:    func(int) bool { return true },
	}, {
		name:   "different paragraphs of which every second one changed since the version",
		stored: paragraphs("Paragraph %d.", "Paragraph %d of the version."),
		live:   paragraphs("Paragraph %d.", "Paragraph %d of the live text."),
		kept:   func(at int) bool { return !changed(at) },
	}, {
		name:    "different paragraphs of which every second one changed since the index",
		stored:  paragraphs("Paragraph %d.", "Paragraph %d of the version."),
		live:    paragraphs("Paragraph %d.", "Paragraph %d of the live text."),
		indexed: paragraphs("Paragraph %d.", "Paragraph %d of the index."),
		kept:    func(at int) bool { return !changed(at) },
	}, {
		name:    "equal paragraphs of which every second one changed since the index",
		stored:  paragraphs("Same.", "Paragraph %d of the version."),
		live:    paragraphs("Same.", "Paragraph %d of the live text."),
		indexed: paragraphs("Same.", "Paragraph %d of the index."),
		kept:    func(at int) bool { return !changed(at) },
	}} {
		t.Run(test.name, func(t *testing.T) {
			stored, _, err := documentBlocks(&pmdoc.Node{Type: "doc", Children: test.stored})
			if err != nil {
				t.Fatalf("render the version: %v", err)
			}
			live, liveBlocks, err := documentBlocks(&pmdoc.Node{Type: "doc", Children: test.live})
			if err != nil {
				t.Fatalf("render the live document: %v", err)
			}
			var indexed []indexedBlock
			if test.indexed != nil {
				indexed = rowsOfTree(t, test.indexed)
			}
			type match struct {
				blocks []pmdoc.BlockOffset
				took   time.Duration
				err    error
			}
			matched := make(chan match, 1)
			go func() {
				start := time.Now()
				_, blocks, _, err := closedVersionBlocks(stored, live, blockOffsetsOf(liveBlocks), indexed)
				matched <- match{blocks: blocks, took: time.Since(start), err: err}
			}()
			got, ended := testwait.Within(matched, giveUp)
			switch {
			case !ended:
				t.Fatalf("the match of two texts of %d blocks had not ended after %s, want it within %s", count, giveUp, bound)
			case got.err != nil:
				t.Fatalf("match the version's blocks: %v", got.err)
			}
			t.Logf("matched %d blocks in %s", count, got.took)
			if got.took > bound {
				t.Errorf("the match of two texts of %d blocks took %s, want it within %s", count, got.took, bound)
			}
			ids := make([]string, 0, count)
			for _, block := range got.blocks {
				ids = append(ids, block.ID)
			}
			var want []string
			for at := range count {
				if test.kept(at) {
					want = append(want, id(at))
				}
			}
			if !slices.Equal(ids, want) {
				t.Errorf("the version's blocks take %d ids, want the %d of the unchanged blocks in their order", len(ids), len(want))
			}
		})
	}
}

func TestHeldVersionBlocksMatchesAVersionAcrossCrossedEdits(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"rows", "deploy"} {
		t.Run(mode, func(t *testing.T) {
			database, service := blockIndexService(t)
			ctx := context.Background()
			spec := createOwedDocument(t, database, service, "CORE-1", "", "spec",
				"Intro.\n\nMoved.\n\nSame.\n\nSame.\n\nRetyped.\n\nMiddle.\n\nSame.\n\nEnd.\n", "")
			if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 || tick.OwedDocuments != 0 {
				t.Fatalf("indexing version 1: tick = %#v", tick)
			}
			first, firstBlocks, err := service.TextWithBlocks(ctx, spec)
			if err != nil {
				t.Fatalf("read the live document: %v", err)
			}
			held, _ := heldParagraphs(first, blockOffsetsOf(firstBlocks))
			if len(held) != 8 {
				t.Fatalf("version 1's paragraphs %#v, want 8", firstBlocks)
			}
			firstTexts := map[string]string{}
			for _, id := range held {
				var firstText string
				if err := database.Pool.QueryRow(ctx, `
					select text from document_block_texts where artifact_id = $1 and block_id = $2 and version = 1
				`, spec, id).Scan(&firstText); err != nil || firstText == "" {
					t.Fatalf("read block %s's text at version 1: %q (%v)", id, firstText, err)
				}
				firstTexts[id] = firstText
			}
			moved, retyped, middle := held[1], held[4], held[5]
			const retypedAgain = "0b6f2c4e-8a1d-4f3b-9e7c-2d5a6b8c9e01"
			const typedAfter = "7c9d1e2f-3a4b-4c5d-8e6f-9a0b1c2d3e4f"
			editLiveTree(t, service, spec, func(tree *pmdoc.Node) *pmdoc.Node {
				var movedNode *pmdoc.Node
				children := make([]*pmdoc.Node, 0, len(tree.Children)+1)
				for _, child := range tree.Children {
					id := child.ID()
					switch id {
					case moved:
						movedNode = child
						continue
					case retyped:
						child = paragraphNode(retypedAgain, "Retyped.")
					}
					children = append(children, child)
					if id == middle {
						children = append(children, paragraphNode(typedAfter, "Typed since the version."))
					}
				}
				if movedNode == nil {
					t.Fatalf("no paragraph %s in the live tree", moved)
				}
				tree.Children = append(children, movedNode)
				return tree
			})
			waitForLandedAppends(t, service, spec)
			closeDocumentRoom(t, service, spec)
			if mode == "deploy" {
				for _, statement := range []string{
					`delete from block_refs where artifact_id = $1`,
					`delete from document_block_texts where artifact_id = $1`,
					`delete from document_blocks where artifact_id = $1`,
					`delete from document_indexed_versions where artifact_id = $1`,
					`update document_block_versions set version = null where artifact_id = $1`,
				} {
					if _, err := database.Pool.Exec(ctx, statement, spec); err != nil {
						t.Fatalf("clear the document's index (%s): %v", statement, err)
					}
				}
			}
			live, liveBlocks, err := service.TextWithBlocks(ctx, spec)
			if err != nil {
				t.Fatalf("read the live document: %v", err)
			}
			order, orderTexts := heldParagraphs(live, blockOffsetsOf(liveBlocks))
			liveTexts := make(map[string]string, len(order))
			for index, id := range order {
				liveTexts[id] = orderTexts[index]
			}
			if want := []string{held[0], held[2], held[3], retypedAgain, middle, typedAfter, held[6], held[7], moved}; !slices.Equal(order, want) {
				t.Fatalf("live paragraphs %v, want %v", order, want)
			}

			markdown, blocks := heldBlocksOf(t, service, spec)
			ids, texts := heldParagraphs(markdown, blocks)
			if mode == "rows" {
				if !slices.Equal(ids, held) {
					t.Fatalf("the version's paragraphs take %v, want their own rows %v", ids, held)
				}
				for index, id := range ids {
					if texts[index] != firstTexts[id] {
						t.Errorf("the version's paragraph %s holds %q, want its row's text %q", id, texts[index], firstTexts[id])
					}
				}
				return
			}
			if want := []string{held[0], moved, held[2], held[3], retypedAgain, middle, held[6], held[7]}; !slices.Equal(ids, want) {
				t.Fatalf("the version's paragraphs take %v, want the live ids holding their texts %v", ids, want)
			}
			for index, id := range ids {
				if texts[index] == "" || texts[index] != liveTexts[id] {
					t.Errorf("the version's paragraph %q is under live id %s, which holds %q", texts[index], id, liveTexts[id])
				}
			}
		})
	}
}
