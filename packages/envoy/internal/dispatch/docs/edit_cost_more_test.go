package docs

// Extra replay, index and recorder fixtures: crafted content, unknown elements, repeated ids,
// anchors, asks, parents and caches. replayMoreShapes, editIndexMoreRows and editWorkMoreRows
// append each case to its owning test's list.

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// editCostMoreAlpha and editCostMoreBravo are the two paragraphs a crafted shape holds: the
// crafted content goes in the first, and the edit of a row that edits the untouched one names
// the second.
const (
	editCostMoreAlpha = "Alpha paragraph holds the words the edit rewrites."
	editCostMoreBravo = "Bravo paragraph stands untouched beside it."
	editCostMoreBody  = editCostMoreAlpha + "\n\n" + editCostMoreBravo + "\n"
)

// replayMoreShapes adds crafted text contents, uncreatable elements, repeated or missing ids,
// a paragraph sharing its id with a typed block, list replacements beside readable and
// misread neighbours, answered ask copies and unchanged text under different renderer spellings.
func replayMoreShapes() []replayShape {
	first := 0
	editBravo := []model.EditOp{{Op: "replace", Find: "Bravo paragraph stands", With: "Bravo paragraph still stands", Occurrence: &first}}
	stringEmbed := func(txn *crdt.Transaction, text *crdt.YXmlText) {
		text.InsertEmbed(txn, 0, "an embedded string", nil)
	}
	formatNotAnObject := func(txn *crdt.Transaction, text *crdt.YXmlText) {
		text.Format(txn, 0, 5, crdt.Attributes{"strong": "not an object"})
	}
	deleteAlpha := func(seed *pmdoc.Node) []replayEdit {
		ids := replayTopLevelIDs(seed)
		return []replayEdit{{name: "delete-the-crafted-paragraph", ops: []model.EditOp{{Op: "delete", Block: ids[0]}}}}
	}
	craftedRows := func(content editCostContentRow) []replayShape {
		name := strings.ReplaceAll(content.name, " ", "-")
		return []replayShape{
			{
				// An unconditional edit of the untouched paragraph beside the crafted one: the
				// base's refusal, its text a replay column, and no new version.
				name:     "crafted/" + name + "-edit-the-neighbour",
				markdown: editCostMoreBody,
				craft:    content.craft,
				craftDoc: content.craftDoc,
				edits:    func(*pmdoc.Node) []replayEdit { return []replayEdit{{name: "edit-the-neighbour", ops: editBravo}} },
			},
			{
				// Deleting the crafted paragraph must store the same bytes in both checkouts.
				name:     "crafted/" + name + "-delete-the-crafted-paragraph",
				markdown: editCostMoreBody,
				craft:    content.craft,
				craftDoc: content.craftDoc,
				edits:    deleteAlpha,
			},
		}
	}
	// One pair of rows for each text content kind the inventory lists (editCostContentRows): an
	// edit of the untouched paragraph beside the crafted one, and a write that deletes the
	// crafted paragraph. A content ygo refuses a text to hold at all is left out: no document
	// can carry it.
	var shapes []replayShape
	for _, content := range editCostContentRows() {
		if content.refused {
			continue
		}
		shapes = append(shapes, craftedRows(content)...)
	}
	shapes = append(shapes,
		replayShape{
			// An empty code block beside the edit exercises the guarded whole-render path.
			name:     "guarded/a-blank-empty-code-block",
			markdown: "```\n\n```\n\n" + editCostMoreBody,
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{name: "edit-the-paragraph", ops: editCostMoreEditAlpha(first)}}
			},
		},
		replayShape{
			// A conditional ApplyOps with a valid document-token precondition on a document
			// whose one block holds a string embed and another lacks its id.
			name:  "crafted/string-embed-conditional-beside-a-block-with-no-id",
			craft: stringEmbed,
			tree:  func() *pmdoc.Node { return editCostMoreTwoParagraphs(false) },
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{name: "conditional", ops: editBravo, precondition: replayValidToken}}
			},
		},
		replayShape{
			// The repair is in a later untouched block, not the edited neighbour.
			// The strict reader still reports the earlier untouched embed first.
			name:  "crafted/earlier-untouched-embed-before-a-later-id-repair",
			craft: stringEmbed,
			tree: func() *pmdoc.Node {
				tree := editCostMoreTwoParagraphs(true)
				tree.Children = append(tree.Children, &pmdoc.Node{
					Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Charlie paragraph lacks its id."}},
				})
				return tree
			},
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{name: "conditional", ops: editBravo, precondition: replayValidToken}}
			},
		},
		replayShape{
			// A format whose value is not an object in an untouched paragraph.
			name:  "crafted/format-not-an-object-conditional",
			craft: formatNotAnObject,
			tree:  func() *pmdoc.Node { return editCostMoreTwoParagraphs(true) },
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{name: "conditional", ops: editBravo, precondition: replayValidToken}}
			},
		},
		replayShape{
			// A block replacement writing an element this build reads but cannot create, with an
			// untouched block holding that element.
			name:     "named/unknown-element-held",
			markdown: editCostMoreBody,
			inject:   true,
			edits:    func(*pmdoc.Node) []replayEdit { return []replayEdit{{name: "edit-the-neighbour", ops: editBravo}} },
		},
		replayShape{
			// With no block holding that element, both checkouts must give the same refusal.
			name:     "named/unknown-element-absent",
			markdown: editCostMoreBody,
			edits:    func(*pmdoc.Node) []replayEdit { return []replayEdit{{name: "edit-the-neighbour", ops: editBravo}} },
		},
		replayShape{
			// An edit of a paragraph beside a typed block a browser left with a repeated id,
			// compared before any settlement runs (the service's settle delay holds it off).
			name: "named/typed-block-with-a-repeated-id",
			tree: func() *pmdoc.Node { return editCostMoreTypedBlock("seed-90000021") },
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{name: "edit-the-paragraph", ops: editCostMoreEditAlpha(first)}}
			},
		},
		replayShape{
			// The same beside a typed block a browser left with no id.
			name: "named/typed-block-with-no-id",
			tree: func() *pmdoc.Node { return editCostMoreTypedBlock("seed-90000023") },
			prepare: func(t *testing.T, service *Service, artifactID string) {
				t.Helper()
				editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
					tree.Children[1].Attrs.BlockID = pmdoc.Attr[string]{}
					return tree
				})
			},
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{name: "edit-the-paragraph", ops: editCostMoreEditAlpha(first)}}
			},
		},
		replayShape{
			// Stamp a fresh id on the later typed block before deleting the paragraph that
			// shared its id. The version must retain the renamed block.
			name: "named/paragraph-sharing-its-id-with-a-typed-block",
			tree: func() *pmdoc.Node { return editCostMoreTypedBlock("seed-90000021") },
			edits: func(seed *pmdoc.Node) []replayEdit {
				ids := replayTopLevelIDs(seed)
				return []replayEdit{{name: "delete-the-paragraph", ops: []model.EditOp{{Op: "delete", Block: ids[0]}}}}
			},
		},
		replayShape{
			// A list replacement beside an untouched tree whose rendering reads back differently.
			name:     "named/item-replacement-beside-an-unparseable-tree",
			markdown: "- foo one bar\n- two\n\n> [^n]: -\n> -\n",
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{name: "replace-inside-the-item", ops: []model.EditOp{{Op: "replace", Find: "one", With: "- a\n- b", Occurrence: &first}}}}
			},
		},
		replayShape{
			// The same replacement beside blocks that parse.
			name:     "named/item-replacement-beside-blocks-that-parse",
			markdown: "- foo one bar\n- two\n\nAn untouched paragraph that parses back.\n",
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{name: "replace-inside-the-item", ops: []model.EditOp{{Op: "replace", Find: "one", With: "- a\n- b", Occurrence: &first}}}}
			},
		},
		replayShape{
			// A neighbouring paragraph edited beside an answered copy of another document's ask
			// with no local row: both checkouts must store identical markdown.
			name: "named/answered-copy-of-another-documents-ask",
			markdown: editCostMoreAlpha + "\n\n" +
				":::ask{#copied urgency=\"low\" multiple=\"false\" state=\"answered\" copied_from=\"own-ask\" copied_from_document=\"11111111-1111-4111-8111-111111111111\"}\n" +
				"Which cache TTL?\n\n- Short: 60 seconds\n- Long: one hour\n:::\n",
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{name: "edit-the-paragraph", ops: editCostMoreEditAlpha(first)}}
			},
		},
		replayShape{
			// Two edits that each leave the markdown as it was, orphaning an anchor, on another
			// renderer's latest version: no version from either.
			name:     "named/two-anchor-only-edits-on-another-renderers-version",
			markdown: editCostMoreBody,
			prepare:  editCostMoreAnchoredUnderRenderer(pmdoc.RendererVersion + 1),
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{
					name:   "the-second-anchor-only-edit",
					before: editCostMoreRewriteMarked(first),
					ops:    editCostMoreRewriteMarked(first),
				}}
			},
		},
		replayShape{
			// The same on a version this renderer stored in another spelling.
			name:     "named/two-anchor-only-edits-on-a-respelled-version",
			markdown: editCostMoreBody,
			prepare:  editCostMoreAnchoredRespelled(),
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{
					name:   "the-second-anchor-only-edit",
					before: editCostMoreRewriteMarked(first),
					ops:    editCostMoreRewriteMarked(first),
				}}
			},
		},
		replayShape{
			// A leading empty paragraph renders no bytes. The replay checks that the edit's
			// version decision agrees despite this alternate tree spelling.
			name: "named/a-leading-empty-paragraph",
			tree: editCostMoreLeadingEmptyParagraph,
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{name: "edit-the-paragraph", ops: editCostMoreEditAlpha(first)}}
			},
		},
		replayShape{
			name:     "named/an-edit-whose-bytes-differ-on-another-renderers-version",
			markdown: editCostMoreBody,
			prepare: func(t *testing.T, service *Service, artifactID string) {
				t.Helper()
				stampVersionRenderer(t, service, artifactID, 1, pmdoc.RendererVersion-1)
			},
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{name: "edit-the-paragraph", ops: editCostMoreEditAlpha(first), mustApply: true}}
			},
		},
		replayShape{
			name:     "named/an-unchanging-edit-on-this-renderers-respelled-version",
			markdown: editCostMoreBody,
			prepare:  editCostMoreRespelledByThisRenderer,
			edits: func(*pmdoc.Node) []replayEdit {
				return []replayEdit{{name: "the-anchor-only-edit", ops: []model.EditOp{{Op: "replace", Find: editCostMoreAlpha, With: editCostMoreAlpha}}, mustApply: true}}
			},
		},
	)
	return shapes
}

// editCostMoreEditAlpha is the edit of the first paragraph the crafted and typed-block rows make.
func editCostMoreEditAlpha(first int) []model.EditOp {
	return []model.EditOp{{Op: "replace", Find: "holds the words", With: "now holds the words", Occurrence: &first}}
}

// editCostMoreRewriteMarked writes the marked words of the anchored rows again, which orphans the
// anchor and leaves every byte of the markdown as it was.
func editCostMoreRewriteMarked(first int) []model.EditOp {
	return []model.EditOp{{Op: "replace", Find: "holds the words", With: "holds the words", Occurrence: &first}}
}

// editCostMoreTwoParagraphs is the two-paragraph document of the crafted rows as a tree, with the
// second paragraph carrying no block id where named is false.
func editCostMoreTwoParagraphs(named bool) *pmdoc.Node {
	bravo := &pmdoc.Node{
		Type:     "paragraph",
		Children: []*pmdoc.Node{{Type: "text", Text: editCostMoreBravo}},
	}
	if named {
		bravo.SetID("seed-90000032")
	}
	return &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
		{
			Type:     "paragraph",
			Attrs:    pmdoc.Attrs{BlockID: pmdoc.Some("seed-90000031")},
			Children: []*pmdoc.Node{{Type: "text", Text: editCostMoreAlpha}},
		},
		bravo,
	}}
}

// editCostMoreLeadingEmptyParagraph is the two-paragraph document behind one empty paragraph,
// which the render writes as nothing: two renderings of it differ only at their start.
func editCostMoreLeadingEmptyParagraph() *pmdoc.Node {
	return &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
		{Type: "paragraph", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some("seed-90000041")}},
		{
			Type:     "paragraph",
			Attrs:    pmdoc.Attrs{BlockID: pmdoc.Some("seed-90000042")},
			Children: []*pmdoc.Node{{Type: "text", Text: editCostMoreAlpha}},
		},
		{
			Type:     "paragraph",
			Attrs:    pmdoc.Attrs{BlockID: pmdoc.Some("seed-90000043")},
			Children: []*pmdoc.Node{{Type: "text", Text: editCostMoreBravo}},
		},
	}}
}

// editCostMoreTypedBlock is a paragraph followed by a typed block carrying id when nonempty.
// The rows seed an id. The no-id row removes it in prepare after storage.
func editCostMoreTypedBlock(id string) *pmdoc.Node {
	callout := &pmdoc.Node{
		Type:  "callout",
		Attrs: pmdoc.Attrs{Block: pmdoc.BlockValues{"kind": "note", "title": ""}},
		Children: []*pmdoc.Node{{
			Type:     "paragraph",
			Attrs:    pmdoc.Attrs{BlockID: pmdoc.Some("seed-90000022")},
			Children: []*pmdoc.Node{{Type: "text", Text: "The callout stands untouched."}},
		}},
	}
	if id != "" {
		callout.SetID(id)
	}
	return &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
		{
			Type:     "paragraph",
			Attrs:    pmdoc.Attrs{BlockID: pmdoc.Some("seed-90000021")},
			Children: []*pmdoc.Node{{Type: "text", Text: editCostMoreAlpha}},
		},
		callout,
	}}
}

// editCostMoreAnchoredUnderRenderer anchors a comment on the words the row's edits rewrite and
// stores version 1 under renderer, another renderer's version.
func editCostMoreAnchoredUnderRenderer(renderer int) func(t *testing.T, service *Service, artifactID string) {
	return func(t *testing.T, service *Service, artifactID string) {
		t.Helper()
		editCostMoreAnchor(t, service, artifactID)
		if _, err := service.store.Pool.Exec(context.Background(), `
			update artifact_versions set renderer_version = $2 where artifact_id = $1 and number = 1
		`, artifactID, renderer); err != nil {
			t.Fatalf("store version 1 under another renderer: %v", err)
		}
	}
}

// editCostMoreAnchoredRespelled anchors that comment and stores version 1 in another spelling of
// this renderer's, as an older renderer's escaping leaves it.
func editCostMoreAnchoredRespelled() func(t *testing.T, service *Service, artifactID string) {
	return func(t *testing.T, service *Service, artifactID string) {
		t.Helper()
		editCostMoreAnchor(t, service, artifactID)
		if _, err := service.store.Pool.Exec(context.Background(), `
			update artifact_versions set markdown = replace(markdown, 'Alpha paragraph', 'Alpha paragraph\')
			where artifact_id = $1 and number = 1
		`, artifactID); err != nil {
			t.Fatalf("store version 1 in another spelling: %v", err)
		}
	}
}

// editCostMoreAnchor anchors one comment on the words the anchored rows rewrite.
func editCostMoreAnchor(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	mark := MarkSpec{Kind: MarkComment, ID: "22222222-2222-4222-8222-222222222222", By: editCostBrowser}
	if _, err := joinedMarkQuote(service, artifactID, mark, "holds the words", nil); err != nil {
		t.Fatalf("anchor a comment on %s: %v", artifactID, err)
	}
}

func editCostMoreRespelledByThisRenderer(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	editCostMoreAnchor(t, service, artifactID)
	number := latestVersionNumber(t, service, artifactID)
	stored := versionMarkdown(t, service.store, artifactID, number)
	respelled := strings.Replace(stored, "rewrites.", `rewrites\.`, 1)
	if again, _, err := pmdoc.RenderingOf(respelled); err != nil || again != stored || respelled == stored {
		t.Fatalf("the respelled version %d %q renders %q (%v), want another spelling of %q", number, respelled, again, err, stored)
	}
	if _, err := service.store.Pool.Exec(context.Background(), `
		update artifact_versions
		set markdown = $3, renderer_version = $4,
			doc_update_version = (select coalesce(max(version), 0) from doc_updates where artifact_id = $1)
		where artifact_id = $1 and number = $2
	`, artifactID, number, respelled, pmdoc.RendererVersion); err != nil {
		t.Fatalf("store version %d in another spelling of this renderer's, at the document's head: %v", number, err)
	}
}

// editIndexMoreRows adds anchors, asks, parent placement, state changed by another process
// outside the index, and several index operations in one transaction.
func editIndexMoreRows() []editIndexRow {
	const anchored = "Alpha paragraph holds the words the edit rewrites.\n\n" +
		"Bravo paragraph cites dispatch://CORE-2 and stands beside it.\n\n" +
		"Charlie paragraph closes the document.\n"
	return []editIndexRow{
		{
			// A removed anchor beside an untouched one: the edit rewrites the words one anchor
			// covers and leaves the other's alone.
			name:     "an anchor removed beside an untouched one",
			markdown: anchored,
			before: func(t *testing.T, f *editIndexFixture, artifactID string) {
				editIndexAnchor(t, f, artifactID, "11111111-1111-4111-8111-000000000001", "holds the words")
				editIndexAnchor(t, f, artifactID, "11111111-1111-4111-8111-000000000002", "cites dispatch://CORE-2")
			},
			ops: editIndexReplace("Alpha paragraph holds the words the edit rewrites.", "Alpha paragraph was rewritten whole."),
		},
		{
			// An anchor spanning two paragraphs whose marked text the edit changes in the first:
			// the stored quote and the orphan flag equal the whole pass's.
			name:     "an anchor over two paragraphs whose first the edit changes",
			markdown: anchored,
			before: func(t *testing.T, f *editIndexFixture, artifactID string) {
				editIndexAnchor(t, f, artifactID, "11111111-1111-4111-8111-000000000003", "rewrites")
				editIndexAnchor(t, f, artifactID, "11111111-1111-4111-8111-000000000004", "cites")
			},
			ops: editIndexReplace("the edit rewrites", "the edit has rewritten"),
		},
		{
			// An anchor across a hard break and one across an image in untouched blocks, with an
			// edit elsewhere.
			name: "anchors across a hard break and an image in untouched blocks",
			markdown: "Alpha paragraph holds the words the edit rewrites.\n\n" +
				"Broken line one\\\nline two stands here.\n\n" +
				"Image ![alt](https://example.test/i.png) stands here.\n",
			before: func(t *testing.T, f *editIndexFixture, artifactID string) {
				editIndexAnchor(t, f, artifactID, "11111111-1111-4111-8111-000000000005", "line one")
				editIndexAnchor(t, f, artifactID, "11111111-1111-4111-8111-000000000006", "Image ")
			},
			ops: editIndexReplace("Alpha paragraph holds", "Alpha paragraph now holds"),
		},
		{
			// A browser change to another anchor's marked text before the edit: that anchor is
			// refreshed from the document's actual marked text.
			name:     "a browser change to another anchor's marked text before the edit",
			markdown: anchored,
			before: func(t *testing.T, f *editIndexFixture, artifactID string) {
				editIndexAnchor(t, f, artifactID, "11111111-1111-4111-8111-000000000007", "cites dispatch://CORE-2")
				editIndexBrowserEdit(t, f, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
					tree.Children[1].Children[0].Text = "Bravo paragraph cites dispatch://CORE-2 as the browser left it."
					return tree
				})
			},
			ops: editIndexReplace("Alpha paragraph holds", "Alpha paragraph now holds"),
		},
		{
			// A browser that checks a task item in block B and then an agent edit of block A
			// before any settlement: the index and the task counts equal the whole pass's.
			name:     "a browser checks a task item and the agent edits another block",
			markdown: "Alpha paragraph holds the words the edit rewrites.\n\n- [ ] write the plan\n- [ ] review it\n",
			before: func(t *testing.T, f *editIndexFixture, artifactID string) {
				editIndexBrowserEdit(t, f, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
					item := tree.Children[1].Children[0]
					core, _ := item.Attrs.Core.(pmdoc.ListItemAttrs)
					core.Checked = pmdoc.Some(true)
					item.Attrs.Core = core
					return tree
				})
			},
			ops: editIndexReplace("Alpha paragraph holds", "Alpha paragraph now holds"),
		},
		{
			// Two versions with CORE-3 created between them: the edit of paragraph B adds a
			// mentions link from untouched paragraph A, which holds it.
			name:     "a target created between two versions",
			markdown: "Alpha paragraph cites dispatch://CORE-3 before it exists.\n\nBravo paragraph holds the words the edit rewrites.\n",
			before: func(t *testing.T, f *editIndexFixture, artifactID string) {
				t.Helper()
				if _, err := f.database.Pool.Exec(context.Background(), `
					insert into issues (key, project_key, number, title, created_by, rank)
					values ('CORE-3', 'CORE', 3, 'Three', '{"kind":"user","id":"alice"}', 'W')
					on conflict (key) do nothing
				`); err != nil {
					t.Fatalf("create the target between the versions: %v", err)
				}
			},
			ops: editIndexReplace("Bravo paragraph holds", "Bravo paragraph now holds"),
		},
		{
			// Paragraph A says only `See #q1`; the edit removes the answered q1 ask block, so
			// A's block_refs row is removed and its graph tuple retracted. A paragraph stands
			// after the ask so that the delete leaves two blocks: a document of fewer than two
			// blocks is one the splice declines and renders whole (pmdoc.Layout.Splice's G2,
			// `fewer than two blocks`), which is not what this row is about.
			name: "the answered ask a paragraph points to removed",
			markdown: "See #q1\n\n:::ask{#q1 urgency=\"low\" multiple=\"false\" state=\"answered\"}\nWhich cache TTL?\n\n- Short: 60 seconds\n- Long: one hour\n:::\n\n" +
				"Bravo paragraph closes the document.\n",
			ops: func(t *testing.T, f *editIndexFixture, artifactID string) []model.EditOp {
				return []model.EditOp{{Op: "delete", Block: "q1"}}
			},
		},
		{
			// A room loaded holding changes since the latest version.
			name:     "a room holding changes since the latest version",
			markdown: anchored,
			before: func(t *testing.T, f *editIndexFixture, artifactID string) {
				editIndexBrowserEdit(t, f, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
					tree.Children[2].Children[0].Text = "Charlie paragraph the browser left unversioned."
					return tree
				})
			},
			ops: editIndexReplace("Alpha paragraph holds", "Alpha paragraph now holds"),
		},
		{
			// A second process reindexes the same version, unreadable and with no blocks,
			// between the cache fill and the next edit: the next edit reads the stored rows.
			name:     "a second process reindexing the version with no blocks",
			markdown: anchored,
			before: func(t *testing.T, f *editIndexFixture, artifactID string) {
				t.Helper()
				if _, err := f.database.Pool.Exec(context.Background(), `
					update document_block_versions set version = version where artifact_id = $1
				`, artifactID); err != nil {
					t.Fatalf("touch the index stand of %s: %v", artifactID, err)
				}
			},
			ops: editIndexReplace("Alpha paragraph holds", "Alpha paragraph now holds"),
		},
		{
			// Three part_of tuples retracted behind the index's back with no version or text
			// changed, then a text-only edit: each parent is asserted again
			// (editIndexRetractParents).
			name: "parents retracted behind the index's back",
			markdown: ":::callout{#outer kind=\"note\" title=\"\"}\nThe first nested paragraph.\n\nThe second nested paragraph.\n:::\n\n" +
				"Alpha paragraph holds the words the edit rewrites.\n",
			before: func(t *testing.T, f *editIndexFixture, artifactID string) {
				t.Helper()
				editIndexRetractParents(t, f, artifactID, 3)
			},
			ops: editIndexReplace("Alpha paragraph holds", "Alpha paragraph now holds"),
		},
		{
			// A container whose address is too long for the store's key holding a child whose
			// address fits, under a fitting outer block and at the top level.
			name: "a container whose address is too long holding a child that fits",
			markdown: fmt.Sprintf(":::callout{#%s kind=\"note\" title=\"\"}\nThe nested paragraph that fits.\n:::\n\n", editIndexLongID()) +
				"Alpha paragraph holds the words the edit rewrites.\n",
			ops: editIndexReplace("Alpha paragraph holds", "Alpha paragraph now holds"),
		},
		{
			// An edit beside an unchanged task that both points to a requirement block (serves)
			// and mentions it, so the rows and tuples and the serves link equal the whole
			// pass's.
			name: "a task that points to a block and mentions it",
			markdown: ":::requirement{#r-one}\nThe requirement the task serves.\n:::\n\n" +
				":::plan_task{#t-one serves=\"dispatch://CORE-2/artifact/target#b-r-one\"}\nThe task cites dispatch://CORE-2 as well.\n:::\n\n" +
				"Alpha paragraph holds the words the edit rewrites.\n",
			ops: editIndexReplace("Alpha paragraph holds", "Alpha paragraph now holds"),
		},
		{
			// Two edits of one document in one transaction, before one commit: two versions of
			// one block, the second putting back the first's text.
			name:     "two versions of one block in one transaction",
			markdown: anchored,
			custom: func(t *testing.T, f *editIndexFixture, artifactID string) {
				t.Helper()
				if err := joinedWrite(f.service, func(ctx context.Context) error {
					for _, op := range []model.EditOp{
						{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"},
						{Op: "replace", Find: "Alpha paragraph now holds", With: "Alpha paragraph holds"},
					} {
						outcome, err := f.service.ApplyOps(ctx, artifactID, []model.EditOp{op}, editCostActor, nil)
						if err != nil {
							return err
						}
						if !outcome.Changed {
							continue
						}
						if _, err := f.service.SnapshotVersion(ctx, artifactID, editCostActor); err != nil {
							return err
						}
					}
					return nil
				}); err != nil {
					t.Fatalf("the two versions in one transaction: %v", err)
				}
			},
		},
		{
			// One transaction, before one commit: a version that adds a mention and the next
			// that removes it.
			name:     "a mention added and removed in one transaction",
			markdown: anchored,
			custom: func(t *testing.T, f *editIndexFixture, artifactID string) {
				t.Helper()
				if err := joinedWrite(f.service, func(ctx context.Context) error {
					for _, op := range []model.EditOp{
						{Op: "replace", Find: "Charlie paragraph closes", With: "Charlie paragraph cites dispatch://CORE-2 and closes"},
						{Op: "replace", Find: "Charlie paragraph cites dispatch://CORE-2 and closes", With: "Charlie paragraph closes"},
					} {
						outcome, err := f.service.ApplyOps(ctx, artifactID, []model.EditOp{op}, editCostActor, nil)
						if err != nil {
							return err
						}
						if !outcome.Changed {
							continue
						}
						if _, err := f.service.SnapshotVersion(ctx, artifactID, editCostActor); err != nil {
							return err
						}
					}
					return nil
				}); err != nil {
					t.Fatalf("the mention added and removed in one transaction: %v", err)
				}
			},
		},
	}
}

// editIndexLongID is an id longer than the store's key holds, for the container row.
func editIndexLongID() string {
	id := make([]byte, 0, 3000)
	for range 3000 {
		id = append(id, 'k')
	}
	return string(id)
}

// editIndexAnchor anchors one comment on quote in the document, as the comment route writes one.
func editIndexAnchor(t *testing.T, f *editIndexFixture, artifactID, id, quote string) {
	t.Helper()
	mark := MarkSpec{Kind: MarkComment, ID: id, By: editCostBrowser}
	if _, err := joinedMarkQuote(f.service, artifactID, mark, quote, nil); err != nil {
		t.Fatalf("anchor a comment on %q in %s: %v", quote, artifactID, err)
	}
}

// editWorkMoreRows adds recorder cases for parked browser updates, stored-prefix measures,
// loss-check loads, stamp bookkeeping and the version re-read cache.
func editWorkMoreRows() []editWorkRow {
	const body = "Alpha paragraph holds the words the edit rewrites.\n\nBravo paragraph stands untouched beside it.\n"
	rows := []editWorkRow{
		{
			name: "TestAParkedBrowserEditBetweenTwoOperationsStaysOutOfTheVersion/a browser commit between the operations",
			room: func(t *testing.T) (*Service, string) {
				t.Helper()
				return editCostRoom(t, body+"\nCharlie paragraph stands apart from the two.\n")
			},
			ops: func(*testing.T, *Service, string) []model.EditOp {
				return []model.EditOp{
					{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"},
					{Op: "replace", Find: "Bravo paragraph stands", With: "Bravo paragraph still stands"},
				}
			},
			between: func(t *testing.T, service *Service, artifactID string) {
				t.Helper()
				editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
					tree.Children[2].Children[0].Text = "Charlie paragraph the browser parked."
					return tree
				})
			},
			check: func(t *testing.T, service *Service, artifactID string, work blockWork) {
				t.Helper()
				editWorkNoWhole(t, "the two operations with a browser commit between them", work)
			},
		},
		{
			// TestAWindowCommitIsMeasuredOnTheStoredPrefix: a browser commit in the window
			// between the agent's commit and its publish, touching a block the write did not.
			name: "TestAWindowCommitIsMeasuredOnTheStoredPrefix/a browser commit in the window",
			room: func(t *testing.T) (*Service, string) {
				t.Helper()
				return editCostRoom(t, body)
			},
			ops: func(*testing.T, *Service, string) []model.EditOp {
				return []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"}}
			},
			after: func(t *testing.T, service *Service, artifactID string) {
				t.Helper()
				editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
					tree.Children[1].Children[0].Text = "Bravo paragraph the browser rewrote in the window."
					return tree
				})
				settleNow(service, artifactID)
			},
			check: func(t *testing.T, service *Service, artifactID string, work blockWork) {
				t.Helper()
				for _, render := range work.Rendered {
					if render.Tag != "" && render.Tag != "note" && render.Tag != "index" {
						t.Errorf("the window commit rendered %s tagged %q, want the commit note's tag, the index's or none", render.Block, render.Tag)
					}
				}
			},
		},
		{
			// TestAColdWritesLossVerdictLoadsNothingWhenTheHeadIsItsOwn: a warm edit with no
			// other append loads nothing.
			name: "TestAColdWritesLossVerdictLoadsNothingWhenTheHeadIsItsOwn/a warm edit with no other append",
			room: func(t *testing.T) (*Service, string) {
				t.Helper()
				service, artifactID := editCostRoom(t, body)
				// The row measures a warm write, which loads nothing: with no room resident the
				// write forks cold and its load is the cold fork's own.
				if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
					t.Fatalf("load the document's room: %v", err)
				}
				return service, artifactID
			},
			ops: func(*testing.T, *Service, string) []model.EditOp {
				return []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"}}
			},
			check: func(t *testing.T, _ *Service, _ string, work blockWork) {
				t.Helper()
				if len(work.Loaded) != 0 {
					t.Errorf("the warm edit decoded %d stored histories (%v), want none", len(work.Loaded), work.Loaded)
				}
			},
		},
		{
			// The stamp's residue: a keyed edit whose request keys the publish rebuilds, with
			// the version's own settlement run before the rows are read.
			name: "the stamp's residue/a keyed edit whose publish rebuilt its prefix",
			room: func(t *testing.T) (*Service, string) {
				t.Helper()
				return editCostRoom(t, body)
			},
			ops: func(*testing.T, *Service, string) []model.EditOp {
				return []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"}}
			},
			after: func(t *testing.T, service *Service, artifactID string) {
				t.Helper()
				settleNow(service, artifactID)
			},
			check: func(t *testing.T, _ *Service, _ string, work blockWork) {
				t.Helper()
				editWorkNoWhole(t, "the keyed edit whose publish rebuilt its prefix", work)
			},
		},
		{
			// Two edits under an approved version older than the latest one, which another
			// renderer version stored: the latest version each edit compares against is this
			// build's, and the approved version is rendered once across the two.
			name: "the re-read cache/two edits under an approved version older than the latest",
			room: editWorkApprovedBeforeTheLatest(body),
			ops: func(*testing.T, *Service, string) []model.EditOp {
				return []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"}}
			},
			before:  []model.EditOp{{Op: "replace", Find: "Bravo paragraph stands", With: "Bravo paragraph still stands"}},
			across:  true,
			rereads: true,
			check: func(t *testing.T, _ *Service, _ string, work blockWork) {
				t.Helper()
				const what = "the two edits under an approved version older than the latest"
				editWorkCausedRenders(t, what, work, "approved version", 1)
				// Which version each edit's latest compare meets is the settlement's to decide,
				// so the row holds the approved version's one render alone.
			},
		},
		{
			// The re-read cache: a latest version no renderer version stamped is read and
			// rendered once, as an older-stamped version is (wholeCauseOtherRenderer).
			name:    "the re-read cache/an edit on an unstamped latest version",
			rereads: true,
			room: func(t *testing.T) (*Service, string) {
				t.Helper()
				// createDocument stamps no renderer version on the version it writes.
				return editCostRoom(t, body)
			},
			ops: func(*testing.T, *Service, string) []model.EditOp {
				return []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"}}
			},
			check: func(t *testing.T, _ *Service, _ string, work blockWork) {
				t.Helper()
				editWorkCausedRenders(t, "the edit on an unstamped latest version", work, "other renderer", 1)
			},
		},
		{
			// The same for a latest version an older renderer version stamped.
			name:    "the re-read cache/an edit on an older-stamped latest version",
			rereads: true,
			room: func(t *testing.T) (*Service, string) {
				t.Helper()
				service, artifactID := editCostRoom(t, body)
				stampLatestVersionRenderer(t, service, artifactID, pmdoc.RendererVersion-1)
				return service, artifactID
			},
			ops: func(*testing.T, *Service, string) []model.EditOp {
				return []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"}}
			},
			check: func(t *testing.T, service *Service, artifactID string, work blockWork) {
				t.Helper()
				const what = "the edit on an older-stamped latest version"
				editWorkCausedRenders(t, what, work, "other renderer", 1)
				if number := latestVersionNumber(t, service, artifactID); number != 2 {
					t.Errorf("%s left version %d, want version 2, the version its changed bytes write", what, number)
				}
			},
		},
		{
			// A version that is both latest and approved renders once for the latest
			// comparison; the approval comparison reuses that cache entry.
			name:    "the re-read cache/an approved latest version another renderer stored",
			rereads: true,
			room:    editWorkApprovedUnderAnotherRenderer(body),
			ops: func(*testing.T, *Service, string) []model.EditOp {
				return []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"}}
			},
			check: func(t *testing.T, _ *Service, _ string, work blockWork) {
				t.Helper()
				const what = "the edit under an approved latest version another renderer stored"
				editWorkCausedRenders(t, what, work, "other renderer", 1)
				editWorkCausedRenders(t, what, work, "approved version", 0)
			},
		},
		{
			// Two edits under that same approval: the version is rendered at the first edit's
			// latest compare, and every approval compare after it is a hit, whatever version
			// each edit's own latest compare meets.
			name: "the re-read cache/two edits under an approved version another renderer stored",
			room: editWorkApprovedUnderAnotherRenderer(body),
			ops: func(*testing.T, *Service, string) []model.EditOp {
				return []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"}}
			},
			before:  []model.EditOp{{Op: "replace", Find: "Bravo paragraph stands", With: "Bravo paragraph still stands"}},
			across:  true,
			rereads: true,
			check: func(t *testing.T, _ *Service, _ string, work blockWork) {
				t.Helper()
				const what = "the two edits under an approved version another renderer stored"
				editWorkCausedRenders(t, what, work, "other renderer", 1)
				editWorkCausedRenders(t, what, work, "approved version", 0)
			},
		},
		{
			// A carry verdict reached through a marked check: the browser marks a check the
			// approved version holds unmarked and rewrites the paragraph, and the agent
			// restores the paragraph, so the version the edit writes differs from the
			// approved version only in that check's gained marks. The carry compares recorded
			// layout variants with those marks neutralised, adding no whole-document render.
			name: "the re-read cache/a carry verdict through a marked check",
			room: editWorkMarkedCheckApproved,
			ops: func(*testing.T, *Service, string) []model.EditOp {
				return []model.EditOp{{Op: "replace", Find: editWorkCheckBrowserParagraph, With: editWorkCheckApprovedParagraph}}
			},
			check: func(t *testing.T, _ *Service, _ string, work blockWork) {
				t.Helper()
				const what = "the edit whose carry verdict runs through a marked check"
				editWorkCausedRenders(t, what, work, "approved version", 1)
				for _, whole := range work.Whole {
					if whole.Cause != "approved version" {
						t.Errorf("%s read or rendered the document whole at %s (cause %q), want the approved version's one render alone", what, whole.Site, whole.Cause)
					}
				}
			},
		},
	}
	rows = append(rows, editWorkRow{
		name:    "the re-read cache/an anchor-only edit on this renderer's respelled latest version",
		rereads: true,
		room: func(t *testing.T) (*Service, string) {
			t.Helper()
			service, artifactID := editCostRoom(t, body)
			settleNow(service, artifactID)
			editCostMoreRespelledByThisRenderer(t, service, artifactID)
			return service, artifactID
		},
		ops: editWorkReplace(editCostMoreAlpha, editCostMoreAlpha),
		check: func(t *testing.T, service *Service, artifactID string, work blockWork) {
			t.Helper()
			const what = "the anchor-only edit on this renderer's respelled latest version"
			editWorkCausedRenders(t, what, work, "respelled version", 1)
			if latest := versionMarkdown(t, service.store, artifactID, latestVersionNumber(t, service, artifactID)); !strings.Contains(latest, `rewrites\.`) {
				t.Errorf("%s left a latest version holding %q, want the respelled version and no version of its own", what, latest)
			}
		},
	})
	carries := map[string]editCostCarryCase{}
	for _, carry := range editCostCarryCases() {
		carries[carry.name] = carry
	}
	for _, count := range []struct {
		name                    string
		otherRenderer, approved int
	}{
		{"a warm room under an approval another renderer stamped, two edits", 1, 0},
		{"an approval this renderer stamped and stored in another spelling, the spelling restored", 0, 0},
		{"a room opened after a newer version, a check the browser marked", 0, 1},
		{"a room opened after a newer version, the check's words changed beside the mark", 0, 1},
		{"a room opened after a newer version, answered asks and no check mark", 0, 1},
	} {
		carry := carries[count.name]
		row := editWorkRow{
			name:    "the re-read cache/" + count.name,
			rereads: true,
			room: func(t *testing.T) (*Service, string) {
				t.Helper()
				if len(carry.edits) == 0 {
					t.Fatalf("TestAnApprovalCarriesOverAnUntouchedMarkedCheck holds no carry case named %q", count.name)
				}
				service, artifactID, _ := editCostCarryRoom(t, carry)
				return service, artifactID
			},
			ops: func(*testing.T, *Service, string) []model.EditOp { return carry.edits[len(carry.edits)-1].ops },
			check: func(t *testing.T, _ *Service, _ string, work blockWork) {
				t.Helper()
				what := "the edits under " + count.name
				editWorkCausedRenders(t, what, work, "other renderer", count.otherRenderer)
				editWorkCausedRenders(t, what, work, "approved version", count.approved)
				editWorkCausedRenders(t, what, work, "respelled version", 0)
			},
		}
		if len(carry.edits) > 1 {
			row.before, row.across = carry.edits[0].ops, true
		}
		rows = append(rows, row)
	}
	return rows
}

// editWorkCausedRenders requires want whole renders for cause. Other whole-work causes are
// asserted by the fixtures responsible for those paths.
func editWorkCausedRenders(t *testing.T, what string, work blockWork, cause string, want int) {
	t.Helper()
	renders := 0
	for _, whole := range work.Whole {
		if whole.Cause == cause {
			renders++
		}
	}
	if renders != want {
		t.Errorf("%s recorded %d whole renders with the cause %q (%v), want %d", what, renders, cause, work.Whole, want)
	}
}

// The paragraphs of editWorkMarkedCheckApproved: the one the approved version holds, which the
// row's edit restores, and the one the browser left in its place.
const (
	editWorkCheckApprovedParagraph = "Intro paragraph stands as the approval found it."
	editWorkCheckBrowserParagraph  = "Intro paragraph stands as the browser left it."
)

// editWorkMarkedCheckApproved is a room whose document holds a paragraph and one check block,
// whose settled version alice approved with that check unmarked, and whose live document the
// browser has left with the check marked and the paragraph rewritten: an edit of it that
// restores the paragraph writes a version whose whole change since the approved one is the
// marks the check gained, which the carry weighs through checkMarksCase
// (TestAnApprovalCarriesOverAnUntouchedMarkedCheck).
func editWorkMarkedCheckApproved(t *testing.T) (*Service, string) {
	t.Helper()
	service, artifactID := editCostRoom(t, editCostChecksDocument(editWorkCheckApprovedParagraph, "", firstWords))
	settleNow(service, artifactID)
	approveStoredVersion(t, serviceStore(service), artifactID, latestVersionNumber(t, service, artifactID), "alice")
	browser, err := pmdoc.Parse(editCostChecksDocument(editWorkCheckBrowserParagraph, gainedMarks, firstWords))
	if err != nil {
		t.Fatalf("parse the browser's text: %v", err)
	}
	editLiveTree(t, service, artifactID, func(*pmdoc.Node) *pmdoc.Node { return browser })
	return service, artifactID
}

// editWorkApprovedUnderAnotherRenderer is a room whose document holds markdown, whose settled
// version alice approved, and whose every stored version another renderer version stamped: an
// edit of it reaches the carry over an approved version this build must render to compare.
func editWorkApprovedUnderAnotherRenderer(markdown string) func(t *testing.T) (*Service, string) {
	return func(t *testing.T) (*Service, string) {
		t.Helper()
		service, artifactID := editCostRoom(t, markdown)
		settleNow(service, artifactID)
		approveStoredVersion(t, serviceStore(service), artifactID, latestVersionNumber(t, service, artifactID), "alice")
		stampLatestVersionRenderer(t, service, artifactID, pmdoc.RendererVersion-1)
		return service, artifactID
	}
}

// editWorkApprovedBeforeTheLatest is a fresh room whose document holds markdown, whose approved
// version another renderer version stored, and whose latest version is a later one this
// renderer version wrote, stored before the room opened: an edit of it compares its own latest
// version byte for byte and renders the approved version for the carry. The room is opened
// again after the setup, so the settlement that wrote the later version leaves its own re-read
// of the approved version in a room nothing of the rows meets.
func editWorkApprovedBeforeTheLatest(markdown string) func(t *testing.T) (*Service, string) {
	return func(t *testing.T) (*Service, string) {
		t.Helper()
		service, artifactID := editCostRoom(t, markdown)
		settleNow(service, artifactID)
		approved := latestVersionNumber(t, service, artifactID)
		approveStoredVersion(t, serviceStore(service), artifactID, approved, "alice")
		stampVersionRenderer(t, service, artifactID, approved, pmdoc.RendererVersion-1)
		editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
			tree.Children = append(tree.Children, &pmdoc.Node{
				Type:     "paragraph",
				Children: []*pmdoc.Node{{Type: "text", Text: "A paragraph the browser wrote after the approval."}},
			})
			return tree
		})
		settleNow(service, artifactID)
		if latest := latestVersionNumber(t, service, artifactID); latest <= approved {
			t.Fatalf("the document's latest version is %d, want one past the approved version %d", latest, approved)
		}
		closeDocumentRoom(t, service, artifactID)
		if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatalf("open the document's room again: %v", err)
		}
		return service, artifactID
	}
}

// stampVersionRenderer writes renderer as the renderer version of version number alone.
func stampVersionRenderer(t *testing.T, service *Service, artifactID string, number, renderer int) {
	t.Helper()
	if _, err := service.store.Pool.Exec(context.Background(), `
		update artifact_versions set renderer_version = $3 where artifact_id = $1 and number = $2
	`, artifactID, number, renderer); err != nil {
		t.Fatalf("stamp version %d with renderer version %d: %v", number, renderer, err)
	}
}

// editIndexRetractParents retracts the part_of tuple each of the document's first count blocks
// now holds, through the graph store's own writer (graphstore.Write, the call a backfill or a
// seed makes when it has no write phase to queue on), so the rows carry the seq and the cause
// columns the store fills rather than any this test writes. It is how a row leaves the parents
// retracted outside the index, with no version or text change, as refs' retractParents does.
func editIndexRetractParents(t *testing.T, f *editIndexFixture, artifactID string, count int) {
	t.Helper()
	ctx := context.Background()
	rows, err := f.database.Pool.Query(ctx, `
		select node_id from document_blocks where artifact_id = $1 order by block_id limit $2
	`, artifactID, count)
	if err != nil {
		t.Fatalf("read the blocks of %s: %v", artifactID, err)
	}
	var nodes []string
	for rows.Next() {
		var node string
		if err := rows.Scan(&node); err != nil {
			rows.Close()
			t.Fatalf("scan a block of %s: %v", artifactID, err)
		}
		nodes = append(nodes, node)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the blocks of %s: %v", artifactID, err)
	}
	if len(nodes) < count {
		t.Fatalf("the document %s holds %d indexed blocks, want %d to retract", artifactID, len(nodes), count)
	}
	var tuples []graphstore.Tuple
	for _, node := range nodes {
		held, err := graphstore.CurrentOut(ctx, f.database.Pool, refs.BlockNodeKind, node, []string{graphstore.TuplePartOf})
		if err != nil {
			t.Fatalf("read the parent of %s: %v", node, err)
		}
		if len(held) != 1 {
			t.Fatalf("block node %s holds %d current part_of tuples, want one", node, len(held))
		}
		tuples = append(tuples, graphstore.Tuple{
			FromKind: refs.BlockNodeKind,
			FromID:   node,
			Kind:     graphstore.TuplePartOf,
			ToKind:   held[0].ToKind,
			ToID:     held[0].ToID,
			At:       time.Now().UTC(),
			Who:      editCostBrowser,
		})
	}
	tx, err := f.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the retraction of %s's parents: %v", artifactID, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := graphstore.Write(ctx, tx, nil, tuples); err != nil {
		t.Fatalf("retract the parents of %s: %v", artifactID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the retraction of %s's parents: %v", artifactID, err)
	}
}
