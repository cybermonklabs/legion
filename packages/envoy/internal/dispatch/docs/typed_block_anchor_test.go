package docs

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// typedBlockAnchorRepro is dispatch://INFRA-4345/artifact/typed-block-anchor-repro-md at version
// 1: a paragraph O at the top level, then a requirement r-a holding paragraphs A and B.
const typedBlockAnchorRepro = "# Repro: an anchor inside a typed block\n\nOutside paragraph O.\n\n:::requirement{#r-a}\nInner paragraph A.\n\nInner paragraph B.\n:::\n"

// An anchor inside a typed block places the blocks there, whatever names it: an insert whose
// before quotes a paragraph of a requirement, and a move whose anchor is that paragraph's id or a
// quote of it, put the blocks in the requirement beside the paragraph; a move of a block already
// just before the requirement moves it in, and changes the document; a move of a paragraph of the
// requirement after a top-level block puts it at the top level; a heading inserted or moved beside
// a paragraph of the requirement lands there too, as a table inserted into a check's body lands in
// the check, since this build creates both types' widened rule, block+; and an insert after the
// block: anchor of the first of a plan task's two paragraphs, in a plan whose task stands between
// a heading and a paragraph, lands in the task between the two, and the batch answers that it
// changed the document. A build that creates no widened content refuses a heading in a requirement
// and a list in a check (TestABuildThatCreatesNoWidenedContentRefusesWhatTheTypesBaseRuleCannotHold).
func TestAnAnchorInsideATypedBlockPlacesTheBlocksThere(t *testing.T) {
	t.Parallel()
	const inside = ":::requirement{#r-a}\nInner paragraph A.\n\n"
	for _, test := range []struct {
		name string
		op   func(t *testing.T, tree *pmdoc.Node) model.EditOp
		want string
	}{
		{
			name: "an insert whose before quotes B",
			op: func(*testing.T, *pmdoc.Node) model.EditOp {
				return model.EditOp{Op: "insert", Before: "Inner paragraph B.", Markdown: "Inserted paragraph Q."}
			},
			want: "# Repro: an anchor inside a typed block\n\nOutside paragraph O.\n\n" + inside + "Inserted paragraph Q.\n\nInner paragraph B.\n:::\n",
		},
		{
			name: "a move of O before block:B",
			op: func(t *testing.T, tree *pmdoc.Node) model.EditOp {
				return model.EditOp{Op: "move", Block: blockIDOfText(t, tree, "Outside paragraph O."), Before: "block:" + blockIDOfText(t, tree, "Inner paragraph B.")}
			},
			want: "# Repro: an anchor inside a typed block\n\n" + inside + "Outside paragraph O.\n\nInner paragraph B.\n:::\n",
		},
		{
			name: "a move of O whose before quotes B",
			op: func(t *testing.T, tree *pmdoc.Node) model.EditOp {
				return model.EditOp{Op: "move", Block: blockIDOfText(t, tree, "Outside paragraph O."), Before: "Inner paragraph B."}
			},
			want: "# Repro: an anchor inside a typed block\n\n" + inside + "Outside paragraph O.\n\nInner paragraph B.\n:::\n",
		},
		{
			name: "a move of O after block:A, O standing just before the requirement",
			op: func(t *testing.T, tree *pmdoc.Node) model.EditOp {
				return model.EditOp{Op: "move", Block: blockIDOfText(t, tree, "Outside paragraph O."), After: "block:" + blockIDOfText(t, tree, "Inner paragraph A.")}
			},
			want: "# Repro: an anchor inside a typed block\n\n" + inside + "Outside paragraph O.\n\nInner paragraph B.\n:::\n",
		},
		{
			name: "a move of B after the heading",
			op: func(t *testing.T, tree *pmdoc.Node) model.EditOp {
				return model.EditOp{Op: "move", Block: blockIDOfText(t, tree, "Inner paragraph B."), After: "Repro: an anchor inside a typed block"}
			},
			want: "# Repro: an anchor inside a typed block\n\nInner paragraph B.\n\nOutside paragraph O.\n\n:::requirement{#r-a}\nInner paragraph A.\n:::\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(typedBlockAnchorRepro)
			if err != nil {
				t.Fatal(err)
			}
			next, err := applyAlone(tree, test.op(t, tree))
			if err != nil {
				t.Fatal(err)
			}
			markdown, err := renderTree(next)
			if err != nil {
				t.Fatal(err)
			}
			if markdown != test.want {
				t.Fatalf("the document reads\n%q\nwant\n%q", markdown, test.want)
			}
		})
	}

	t.Run("an insert after block:P1 of a plan's plan_task", func(t *testing.T) {
		const (
			plan  = "# Plan\n\n:::plan_task{#t1 steps=\"implementer reviewer\"}\nTask paragraph P1.\n\nTask paragraph P2.\n:::\n\nOutside paragraph P.\n"
			added = "Inserted paragraph Q."
		)
		tree, err := parseInput(plan)
		if err != nil {
			t.Fatal(err)
		}
		op := model.EditOp{Op: "insert", After: "block:" + blockIDOfText(t, tree, "Task paragraph P1."), Markdown: added}
		next, outcome, err := routeAnswer(tree, op)
		if err != nil {
			t.Fatalf("%+v answered %v", op, err)
		}
		top, task := blockShape(next), typedBlockShape(t, next, "plan_task")
		if wantTop, wantTask := []string{"heading", "plan_task", "Outside paragraph P."}, []string{"Task paragraph P1.", added, "Task paragraph P2."}; !slices.Equal(top, wantTop) || !slices.Equal(task, wantTask) {
			t.Fatalf("%+v left the document's blocks %q and the task's %q, want %q and %q", op, top, task, wantTop, wantTask)
		}
		if !outcome.Changed {
			t.Fatalf("%+v answered that it changed nothing", op)
		}
	})

	t.Run("a heading lands beside a paragraph of the requirement", func(t *testing.T) {
		for _, test := range []struct {
			name string
			op   func(t *testing.T, tree *pmdoc.Node) model.EditOp
			// top is the document's blocks after the op.
			top []string
		}{
			{name: "an insert of a heading whose before quotes B", top: []string{"heading", "Outside paragraph O.", "requirement"}, op: func(*testing.T, *pmdoc.Node) model.EditOp {
				return model.EditOp{Op: "insert", Before: "Inner paragraph B.", Markdown: "## A heading"}
			}},
			{name: "a move of the heading before block:B", top: []string{"Outside paragraph O.", "requirement"}, op: func(t *testing.T, tree *pmdoc.Node) model.EditOp {
				return model.EditOp{Op: "move", Block: blockIDOfText(t, tree, "Repro: an anchor inside a typed block"), Before: "block:" + blockIDOfText(t, tree, "Inner paragraph B.")}
			}},
		} {
			t.Run(test.name, func(t *testing.T) {
				tree, err := parseInput(typedBlockAnchorRepro)
				if err != nil {
					t.Fatal(err)
				}
				next, err := applyAlone(tree, test.op(t, tree))
				if err != nil {
					t.Fatalf("%s answered %v, want the heading in the requirement", test.name, err)
				}
				inner := []string{"Inner paragraph A.", "heading", "Inner paragraph B."}
				if top, requirement := blockShape(next), typedBlockShape(t, next, "requirement"); !slices.Equal(top, test.top) || !slices.Equal(requirement, inner) {
					t.Fatalf("%s left the document's blocks %q and the requirement's %q, want %q and %q", test.name, top, requirement, test.top, inner)
				}
			})
		}
	})

	t.Run("an ask that already breaks its rule takes a move as it takes an insert", func(t *testing.T) {
		// A browser edit can leave an ask with a paragraph after its options. What the ask already
		// broke is no reason to refuse an insert in front of its question (insertDoesNotFit), nor a
		// move there: each lands beside the question, and the ask check the route runs on the batch
		// (finishBatch) then weighs the ask each leaves alike. The move was refused
		// INSERT_DOES_NOT_FIT, naming that paragraph.
		const document = "Outside paragraph O.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich database?\n\n" +
			"- Postgres\n- SQLite\n\nPick one by Friday.\n:::\n"
		for _, test := range []struct {
			name   string
			op     func(t *testing.T, tree *pmdoc.Node) model.EditOp
			landed string
		}{
			{name: "an insert whose before quotes the question", landed: "Inserted paragraph Q.", op: func(*testing.T, *pmdoc.Node) model.EditOp {
				return model.EditOp{Op: "insert", Before: "Which database?", Markdown: "Inserted paragraph Q."}
			}},
			{name: "a move of O whose before quotes the question", landed: "Outside paragraph O.", op: func(t *testing.T, tree *pmdoc.Node) model.EditOp {
				return model.EditOp{Op: "move", Block: blockIDOfText(t, tree, "Outside paragraph O."), Before: "Which database?"}
			}},
		} {
			tree, err := parseInput(document)
			if err != nil {
				t.Fatal(err)
			}
			ask := tree.Children[1]
			if _, broken := pmdoc.ContentBreak(ask, ask.Children); broken != "a paragraph after its options" {
				t.Fatalf("the ask breaks its rule with %q, want a paragraph after its options", broken)
			}
			next, err := applyAlone(tree, test.op(t, tree))
			if err != nil {
				t.Fatalf("%s answered %v, want it applied", test.name, err)
			}
			want := []string{test.landed, "Which database?", "bullet_list", "Pick one by Friday."}
			if shape := typedBlockShape(t, next, "ask"); !slices.Equal(shape, want) {
				t.Fatalf("%s left the ask holding %q, want %q", test.name, shape, want)
			}
			pmdoc.EnsureBlockIDs(next)
			if err := validateEditedAskBlocks(tree, next); err == nil || !strings.Contains(err.Error(), "holds a paragraph after its options") {
				t.Fatalf("the ask check answered %v for %s, want its refusal of the paragraph after the options", err, test.name)
			}
		}
	})

	t.Run("an insert of a table into a check's body lands in the check", func(t *testing.T) {
		const check = ":::check{#c-1 run=\"r\" when=\"before_merge\"}\nThe check body.\n:::\n"
		tree, err := parseInput(check)
		if err != nil {
			t.Fatal(err)
		}
		next, err := applyAlone(tree, model.EditOp{Op: "insert", Before: "The check body.", Markdown: "| a |\n| - |\n| b |"})
		if err != nil {
			t.Fatalf("the insert answered %v, want the table in the check", err)
		}
		if shape, want := typedBlockShape(t, next, "check"), []string{"table", "The check body."}; !slices.Equal(shape, want) {
			t.Fatalf("the check holds %q, want %q", shape, want)
		}
	})
}

// Every anchor inside a typed block puts the blocks beside it, inside the typed block, for every
// typed block the installed schema declares, so a type added to blocks.json is held to the rule
// with no edit here: an insert and a move, each before and after its anchor, each anchored by
// block:<id> and by a quote, land in the typed block next to the anchor, the batch answers that it
// changed the document, and a move's read-back names the block it moved; a move out of the typed
// block puts the block where its top-level anchor names; and a heading lands beside its anchor
// where the type's content rule, or a wider one this build creates, holds one, and is refused
// naming the type's rule, with the document unchanged, where neither does. A build that creates no
// widened content refuses the heading in each type a wider rule widens
// (TestABuildThatCreatesNoWidenedContentRefusesAHeadingInEachWidenedType). A type that stands only
// inside a parent, as a reading stands in a decision, is held to the rule there. The anchors are
// the typed block's first and last paragraphs and the blocks moved in stand just outside it, where
// a write beside the typed block and one inside it part. The rows run the batch as the edit route
// does (routeAnswer), which is where its Changed and its read-back are made;
// TestDocumentEditReadBackNamesABlockMovedIntoOrOutOfATypedBlock holds the route that answers them.
func TestEveryAnchorInsideATypedBlockLandsBesideIt(t *testing.T) {
	t.Parallel()
	const (
		outside = "Outside paragraph O."
		first   = "Inner paragraph A."
		last    = "Inner paragraph B."
		closing = "Closing paragraph Z."
		added   = "Inserted paragraph Q."
		typedID = "t-1"
	)
	for _, typ := range installedSchema(t).Types {
		t.Run(typ.Name, func(t *testing.T) {
			t.Parallel()
			if typ.CreatableSince > pmdoc.SchemaVersion() {
				t.Skipf("this build reads %s and creates it from schema version %d, above its own %d, so no edit can write one", typ.Name, typ.CreatableSince, pmdoc.SchemaVersion())
			}
			// The schema marks no attribute required: each attribute a block leaves out takes its
			// default or is absent, so the block is written with its id alone. A rule that lets the
			// paragraphs end with a list (an ask's options) gets that list, so the anchors stand
			// where a real block of the type holds its paragraphs.
			list, listShape := "", []string(nil)
			switch typ.Content {
			case pmdoc.BlockContentParagraphs, pmdoc.BlockContentBlocks:
			case pmdoc.BlockContentParagraphsOptionalBulletList:
				list, listShape = "\n- Option one.\n- Option two.\n", []string{"bullet_list"}
			default:
				t.Fatalf("%s's content rule %q is one this test builds no block for: give it the blocks the rule holds", typ.Name, typ.Content)
			}
			block, holder, holderID := typedBlockMarkdown(typ, typedID, first, last, list)
			document := outside + "\n\n" + block + "\n" + closing + "\n"
			inner := func(blocks ...string) []string { return append(blocks, listShape...) }
			movedInto := func(id string) string { return id + " paragraph: moved into " + typ.Name + " " + typedID }
			movedAfter := func(id, previous string) string { return id + " paragraph: moved after " + previous }
			for _, row := range []struct {
				name string
				// op is the operation on the document's tree, and the read-back line a move's
				// answer names its block with ("" for an insert).
				op         func(t *testing.T, tree *pmdoc.Node) (model.EditOp, string)
				top, inner []string
			}{
				{
					name: "an insert before block:A",
					op: func(t *testing.T, tree *pmdoc.Node) (model.EditOp, string) {
						return model.EditOp{Op: "insert", Before: "block:" + blockIDOfText(t, tree, first), Markdown: added}, ""
					},
					top: []string{outside, holder, closing}, inner: inner(added, first, last),
				},
				{
					name: "an insert whose before quotes A",
					op: func(*testing.T, *pmdoc.Node) (model.EditOp, string) {
						return model.EditOp{Op: "insert", Before: first, Markdown: added}, ""
					},
					top: []string{outside, holder, closing}, inner: inner(added, first, last),
				},
				{
					name: "an insert after block:B",
					op: func(t *testing.T, tree *pmdoc.Node) (model.EditOp, string) {
						return model.EditOp{Op: "insert", After: "block:" + blockIDOfText(t, tree, last), Markdown: added}, ""
					},
					top: []string{outside, holder, closing}, inner: inner(first, last, added),
				},
				{
					name: "an insert whose after quotes B",
					op: func(*testing.T, *pmdoc.Node) (model.EditOp, string) {
						return model.EditOp{Op: "insert", After: last, Markdown: added}, ""
					},
					top: []string{outside, holder, closing}, inner: inner(first, last, added),
				},
				{
					name: "a move of O, just before the typed block, before block:A",
					op: func(t *testing.T, tree *pmdoc.Node) (model.EditOp, string) {
						moved := blockIDOfText(t, tree, outside)
						return model.EditOp{Op: "move", Block: moved, Before: "block:" + blockIDOfText(t, tree, first)}, movedInto(moved)
					},
					top: []string{holder, closing}, inner: inner(outside, first, last),
				},
				{
					name: "a move of O whose before quotes A",
					op: func(t *testing.T, tree *pmdoc.Node) (model.EditOp, string) {
						moved := blockIDOfText(t, tree, outside)
						return model.EditOp{Op: "move", Block: moved, Before: first}, movedInto(moved)
					},
					top: []string{holder, closing}, inner: inner(outside, first, last),
				},
				{
					name: "a move of Z, just after the typed block, after block:B",
					op: func(t *testing.T, tree *pmdoc.Node) (model.EditOp, string) {
						moved := blockIDOfText(t, tree, closing)
						return model.EditOp{Op: "move", Block: moved, After: "block:" + blockIDOfText(t, tree, last)}, movedInto(moved)
					},
					top: []string{outside, holder}, inner: inner(first, last, closing),
				},
				{
					name: "a move of Z whose after quotes B",
					op: func(t *testing.T, tree *pmdoc.Node) (model.EditOp, string) {
						moved := blockIDOfText(t, tree, closing)
						return model.EditOp{Op: "move", Block: moved, After: last}, movedInto(moved)
					},
					top: []string{outside, holder}, inner: inner(first, last, closing),
				},
				{
					name: "a move of A out, after block:O",
					op: func(t *testing.T, tree *pmdoc.Node) (model.EditOp, string) {
						moved, anchor := blockIDOfText(t, tree, first), blockIDOfText(t, tree, outside)
						return model.EditOp{Op: "move", Block: moved, After: "block:" + anchor}, movedAfter(moved, anchor)
					},
					top: []string{outside, first, holder, closing}, inner: inner(last),
				},
				{
					name: "a move of B out, whose before quotes Z",
					op: func(t *testing.T, tree *pmdoc.Node) (model.EditOp, string) {
						moved := blockIDOfText(t, tree, last)
						return model.EditOp{Op: "move", Block: moved, Before: closing}, movedAfter(moved, holderID)
					},
					top: []string{outside, holder, last, closing}, inner: inner(first),
				},
			} {
				t.Run(row.name, func(t *testing.T) {
					tree, err := parseInput(document)
					if err != nil {
						t.Fatal(err)
					}
					op, line := row.op(t, tree)
					next, outcome, err := routeAnswer(tree, op)
					if err != nil {
						t.Fatalf("%+v answered %v", op, err)
					}
					if top, typed := blockShape(next), typedBlockShape(t, next, typ.Name); !slices.Equal(top, row.top) || !slices.Equal(typed, row.inner) {
						t.Fatalf("%+v left the document's blocks %q and %s's %q, want %q and %q", op, top, typ.Name, typed, row.top, row.inner)
					}
					if !outcome.Changed {
						t.Fatalf("%+v answered that it changed nothing", op)
					}
					want := line
					if want == "" {
						want = added
					}
					if !strings.Contains(outcome.Written, want) {
						t.Fatalf("%+v read back %q, want it to hold %q", op, outcome.Written, want)
					}
				})
			}

			t.Run("an insert of a heading before block:A", func(t *testing.T) {
				tree, err := parseInput(document)
				if err != nil {
					t.Fatal(err)
				}
				before, err := renderTree(tree)
				if err != nil {
					t.Fatal(err)
				}
				op := model.EditOp{Op: "insert", Before: "block:" + blockIDOfText(t, tree, first), Markdown: "## A heading"}
				next, outcome, err := routeAnswer(tree, op)
				widened := pmdoc.Element{Kind: pmdoc.ContentElement, Block: typ.Name, Name: string(pmdoc.BlockContentBlocks)}
				if typ.Content == pmdoc.BlockContentBlocks || pmdoc.ContentCreatable(widened) {
					if err != nil {
						t.Fatalf("%s's rule, or a wider one this build creates, holds a heading, and the heading answered %v", typ.Name, err)
					}
					if typed := typedBlockShape(t, next, typ.Name); !outcome.Changed || !slices.Equal(typed, inner("heading", first, last)) {
						t.Fatalf("changed = %v and %s holds %q, want the heading before A", outcome.Changed, typ.Name, typed)
					}
					return
				}
				if err == nil {
					t.Fatalf("the heading answered no error, want a refusal naming %s's rule %q", typ.Name, typ.Content)
				}
				if !strings.Contains(err.Error(), "a heading") || !strings.Contains(err.Error(), string(typ.Content)) {
					t.Fatalf("the refusal %q names neither the heading nor %s's rule %q", err, typ.Name, typ.Content)
				}
				if after, err := renderTree(tree); err != nil || after != before {
					t.Fatalf("the document reads %q (%v), want it unchanged", after, err)
				}
			})
		})
	}
}

// typedBlockMarkdown is a block of typ, id id, holding the paragraphs first and last and then
// list, and the type and id of the block that stands at the document's level. A type that names
// parents stands only at the end of one, after that block's own content (BlockTypeSchema.Parents):
// it is written as the last block of its first parent, which stands at the document's level where
// every other type does.
func typedBlockMarkdown(typ pmdoc.BlockTypeSchema, id, first, last, list string) (block, holder, holderID string) {
	block = ":::" + typ.Name + "{#" + id + "}\n" + first + "\n\n" + last + "\n" + list + ":::\n"
	if len(typ.Parents) == 0 {
		return block, typ.Name, id
	}
	holder, holderID = typ.Parents[0], "p-1"
	return "::::" + holder + "{#" + holderID + "}\nThe parent's own paragraph.\n\n" + block + "::::\n", holder, holderID
}

// A build that creates no widened content - the shipped manifest with every content_versions
// entry's creatable_since null (useUncreatableShapes) - holds each type a wider content rule widens
// to its own rule: a heading inserted before block:A of such a block, written as
// TestEveryAnchorInsideATypedBlockLandsBesideIt writes it, is refused naming the type's rule, with
// the document unchanged, for every such type the installed schema declares.
//
//nolint:paralleltest // the manifest is the whole process's (useUncreatableShapes).
func TestABuildThatCreatesNoWidenedContentRefusesAHeadingInEachWidenedType(t *testing.T) {
	useUncreatableShapes(t)
	const first, last = "Inner paragraph A.", "Inner paragraph B."
	widened := 0
	for _, typ := range installedSchema(t).Types {
		if len(typ.ContentVersions) == 0 {
			continue
		}
		widened++
		t.Run(typ.Name, func(t *testing.T) {
			block, _, _ := typedBlockMarkdown(typ, "t-1", first, last, "")
			tree, err := parseInput(block)
			if err != nil {
				t.Fatal(err)
			}
			before, err := renderTree(tree)
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = routeAnswer(tree, model.EditOp{Op: "insert", Before: "block:" + blockIDOfText(t, tree, first), Markdown: "## A heading"})
			if err == nil || !strings.Contains(err.Error(), "a heading") || !strings.Contains(err.Error(), string(typ.Content)) {
				t.Fatalf("the heading answered %v, want a refusal naming %s's rule %q", err, typ.Name, typ.Content)
			}
			if after, err := renderTree(tree); err != nil || after != before {
				t.Fatalf("the document reads %q (%v), want it unchanged", after, err)
			}
		})
	}
	if widened == 0 {
		t.Fatal("the installed schema declares no type a wider content rule widens")
	}
}

// routeAnswer runs op on tree as the edit route runs a batch of one (finishBatch): the batch, the
// block ids its tree still lacks, its verdict and, where it changed the document, its read-back.
// It returns the tree the route would store.
func routeAnswer(tree *pmdoc.Node, op model.EditOp) (*pmdoc.Node, EditOutcome, error) {
	batch, err := applyBatch(newBatchTree(tree), []model.EditOp{op}, nil, "")
	if err != nil {
		return nil, EditOutcome{}, err
	}
	pmdoc.EnsureBlockIDs(batch.tree)
	outcome, written, err := batch.outcome(1)
	if err != nil {
		return nil, EditOutcome{}, err
	}
	if outcome.Changed {
		markdown, offsets, err := documentMarkdownValidWithOffsets(written)
		if err != nil {
			return nil, EditOutcome{}, err
		}
		outcome.Written = batch.readBack(written.Node(), markdown, offsets)
	}
	return written.Node(), outcome, nil
}

// blockShape names each block node holds: a paragraph by its text and any other block by its
// type.
func blockShape(node *pmdoc.Node) []string {
	shape := make([]string, 0, len(node.Children))
	for _, child := range node.Children {
		if child.Type != "paragraph" {
			shape = append(shape, child.Type)
			continue
		}
		shape = append(shape, pmdoc.TextContent(child))
	}
	return shape
}

// typedBlockShape is the blockShape of the one block of type name among tree's own blocks, or,
// where none is, among the blocks of one of them: a type that stands only inside a parent, such as
// a reading in a decision, is read there.
func typedBlockShape(t *testing.T, tree *pmdoc.Node, name string) []string {
	t.Helper()
	for _, child := range tree.Children {
		if child.Type == name {
			return blockShape(child)
		}
	}
	for _, child := range tree.Children {
		for _, inner := range child.Children {
			if inner.Type == name {
				return blockShape(inner)
			}
		}
	}
	t.Fatalf("the document holds no %s block", name)
	return nil
}
