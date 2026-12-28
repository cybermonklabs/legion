package docs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

// TestAStrippedVersionStoresTheTokenOfItsOwnText holds the version an agent edit writes, whose
// rendering strips stored ask attributes a browser forged onto an ask block the edit never read,
// to storing the document token of that stripped text: the token of the live tree with those
// attributes gone, not the token of the live tree that still holds them.
func TestAStrippedVersionStoresTheTokenOfItsOwnText(t *testing.T) {
	t.Parallel()
	service, artifactID := editCostRoom(t, editCostAskDocument)
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		loose := blockByID(tree, "loose")
		if loose == nil {
			t.Fatal("the document lost its ask block")
		}
		loose.Attrs.Block["state"], loose.Attrs.Block["answered_by"] = "answered", "mallory"
		return tree
	})
	if _, err := editCostApply(service, artifactID, []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"}}, nil); err != nil {
		t.Fatalf("edit: %v", err)
	}
	var live *pmdoc.Node
	if err := service.srv.Apply(context.Background(), artifactID, func(doc *crdt.Doc, _ func(func(*crdt.Transaction))) {
		var err error
		if live, err = pmdoc.Read(doc.GetXmlFragment(fragmentName)); err != nil {
			t.Errorf("read the live tree: %v", err)
		}
	}); err != nil && !errors.Is(err, websocket.ErrNoChanges) || live == nil {
		t.Fatalf("read the live tree: %v", err)
	}
	unstripped, err := nodeToken(live)
	if err != nil {
		t.Fatal(err)
	}
	loose := blockByID(live, "loose")
	delete(loose.Attrs.Block, "state")
	delete(loose.Attrs.Block, "answered_by")
	want, err := nodeToken(live)
	if err != nil {
		t.Fatal(err)
	}
	var number int
	if err := service.store.Pool.QueryRow(context.Background(), `select max(number) from artifact_versions where artifact_id = $1`, artifactID).Scan(&number); err != nil {
		t.Fatalf("read the latest version: %v", err)
	}
	markdown, got := readPointVersion(t, service, artifactID, number)
	if got != want {
		t.Errorf("version %d stores the document token %q (the unstripped live tree's is %q); want its stripped text's %q\n%s", number, got, unstripped, want, markdown)
	}
}

// TestAVersionStripLeavesTheDocumentToken holds each strip storableVersionTree chooses between to
// removing only attributes the document token leaves out, the server attributes, over every
// corpus shape holding an ask block with a stored attribute: a stripped version's token is the
// token of its unstripped tree.
func TestAVersionStripLeavesTheDocumentToken(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob("../pmdoc/testdata/corpus/*.md")
	if err != nil || len(paths) == 0 {
		t.Fatalf("the corpus: %v (%d documents)", err, len(paths))
	}
	strips := 0
	for _, path := range paths {
		source, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		tree, err := pmdoc.Parse(string(source))
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		if !holdsStoredAskAttribute(pmdoc.CurrentSchemaContext(), tree) {
			continue
		}
		want, err := nodeToken(tree)
		if err != nil {
			t.Fatalf("the token of %s: %v", path, err)
		}
		for _, strip := range []struct {
			name  string
			strip func(*pmdoc.Node) bool
		}{
			{name: "an ask block no ask names", strip: withoutStoredAskAttributes(pmdoc.CurrentSchemaContext())},
			{name: "an ask block an ask names", strip: withoutUnkeptAskAttributes},
		} {
			stripped, changed := withBlocksOfTypeChanged(tree, pmdoc.TypeWaitsOnPerson, func(node *pmdoc.Node) (*pmdoc.Node, bool) {
				taken := attributesOf(node)
				if !strip.strip(taken) {
					return node, false
				}
				copied := *node
				copied.Attrs = taken.Attrs
				return &copied, true
			})
			if !changed {
				continue
			}
			strips++
			got, err := nodeToken(stripped)
			if err != nil {
				t.Fatalf("the token of %s stripped as %s: %v", path, strip.name, err)
			}
			if got != want {
				t.Errorf("the strip of %s as %s changes its document token from %q to %q", filepath.Base(path), strip.name, want, got)
			}
		}
	}
	t.Logf("compared the tokens of %d stripped corpus trees", strips)
	if strips == 0 {
		t.Fatal("no corpus shape holds an ask block a version strip changes, so this test guards nothing")
	}
}

// A real rendering can place an empty trailing child's start at its list's end. That child
// remains enclosed: the version's typed pass and ask strip must still address the next holders.
func TestAnEmptyTrailingChildKeepsTheFollowingTypedBlocksInTheirHolders(t *testing.T) {
	t.Parallel()
	tree, err := pmdoc.Parse("- One\n- Two\n\n:::ask{#after urgency=\"low\" multiple=\"false\" answer=\"Discard these words.\"}\nWhich?\n:::\n\n:::decision{#choice}\nWe chose Monday.\n:::\n")
	if err != nil {
		t.Fatal(err)
	}
	pmdoc.EnsureBlockIDs(tree)
	list := tree.Children[0]
	last := list.Children[len(list.Children)-1]
	last.Children = append(last.Children, &pmdoc.Node{Type: "paragraph", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some("empty-last")}})
	markdown, offsets, layout, err := pmdoc.RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	var boundary bool
	var listEnd int
	blocks := make([]pmdoc.BlockOffset, 0, len(offsets))
	for _, offset := range offsets {
		blocks = append(blocks, pmdoc.BlockOffset{ID: offset.ID, Type: offset.Type, From: offset.From, To: offset.To})
		if offset.ID == list.ID() {
			listEnd = offset.To
		}
		if offset.ID == "empty-last" {
			boundary = offset.From == listEnd && offset.To == listEnd
			t.Logf("REAL-ENCLOSURE list-end=%d empty-child=%d:%d equal=%t markdown=%q", listEnd, offset.From, offset.To, boundary, markdown)
		}
	}
	if !boundary {
		t.Fatalf("the real render did not produce its empty trailing child at the list's end: %+v", offsets)
	}
	sparse := sparseHolding(t, tree, 1, 2)
	ask, _ := sparse.Block(1)
	decision, _ := sparse.Block(2)
	service := &Service{}
	typed, err := service.versionTree(context.Background(), pmdoc.CurrentSchemaContext(), "", markdown, blocks, sparse, offsets, nil)
	if err != nil {
		t.Errorf("the typed-block consumer misplaced a holder: %v", err)
	} else if len(typed.Children) != 2 || typed.Children[0] != ask || typed.Children[1] != decision {
		t.Error("the typed-block consumer changed the ask or decision's holder, or read the untouched list")
	}
	rendered := renderedTree{tree: sparse, markdown: markdown, offsets: offsets, layout: layout, schema: pmdoc.CurrentSchemaContext()}
	stripped, err := service.strippedAskBlocks(context.Background(), nil, "", nil, rendered, renderedAskBlocks(rendered.schema, offsets))
	if err != nil {
		t.Fatalf("the ask-strip consumer misplaced a holder: %v", err)
	}
	if len(stripped) != 1 || stripped[1] == nil || stripped[1].ID() != "after" {
		t.Fatalf("the ask-strip consumer changed holders %v, want the ask's holder at index 1 alone", stripped)
	}
	stored, err := spliceStrippedBlocks(nil, rendered, stripped, nil)
	if err != nil {
		t.Fatal(err)
	}
	expected, err := pmdoc.WholeDocument(tree).Replacing(stripped).Whole()
	if err != nil {
		t.Fatal(err)
	}
	want, err := documentMarkdown(expected)
	if err != nil {
		t.Fatal(err)
	}
	if stored.markdown != want {
		t.Fatalf("the ask-strip consumer stored %q, want the whole stripped rendering %q", stored.markdown, want)
	}
}

// TestTheVersionStripStripsEveryWaitingType holds the strip of a version rendered under a schema
// in which a second type waits on a person beside ask: the answer of a block of that type leaves
// the version as an ask's does, over a whole tree and over a sparse one.
func TestTheVersionStripStripsEveryWaitingType(t *testing.T) {
	t.Parallel()
	schema, err := pmdoc.CompileSchemaContext(pmdoctest.BothWaitingSchema("poll"))
	if err != nil {
		t.Fatal(err)
	}
	tree, err := schema.ParseRendering("Intro paragraph.\n\n:::poll{#vote urgency=\"low\" multiple=\"false\" answer=\"Discard these words.\"}\nWhich?\n:::\n\nTail paragraph.\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, offsets, layout, err := schema.RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(markdown, "Discard these words.") {
		t.Fatalf("the poll's rendering holds no answer to strip: %q", markdown)
	}
	for name, sparse := range map[string]*pmdoc.SparseDocument{
		"whole tree":  pmdoc.WholeDocument(tree),
		"sparse tree": sparseHolding(t, tree, 1),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rendered := renderedTree{tree: sparse, markdown: markdown, offsets: offsets, layout: layout, schema: schema}
			stripped, err := (&Service{}).strippedAskBlocks(t.Context(), nil, "", nil, rendered, renderedAskBlocks(schema, offsets))
			if err != nil || len(stripped) != 1 || stripped[1] == nil {
				t.Fatalf("the strip changed holders %v (%v), want the poll's holder at index 1 alone", stripped, err)
			}
			stored, err := spliceStrippedBlocks(nil, rendered, stripped, func(tops map[int]struct{}) (map[int]*pmdoc.Node, error) {
				read := make(map[int]*pmdoc.Node, len(tops))
				for top := range tops {
					read[top] = tree.Children[top]
				}
				return read, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(stored.markdown, "Discard these words.") {
				t.Fatalf("the version kept the poll's answer: %q", stored.markdown)
			}
			expected, err := pmdoc.WholeDocument(tree).Replacing(stripped).Whole()
			if err != nil {
				t.Fatal(err)
			}
			want, _, err := documentMarkdownForSchema(schema, expected)
			if err != nil {
				t.Fatal(err)
			}
			if stored.markdown != want {
				t.Fatalf("the strip stored %q, want the whole stripped rendering %q", stored.markdown, want)
			}
		})
	}
}

// TestTheVersionStripStripsTheWaitingTypeItsSchemaInstalled holds the strip of a version rendered
// under the schema installed when it started, in which poll waits on a person and ask does not,
// to that schema, though another is installed before the strip: the poll's answer leaves the
// version, and the answer of the ask, a type that does not wait under it, stays.
//
//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestTheVersionStripStripsTheWaitingTypeItsSchemaInstalled(t *testing.T) {
	served := servedBlockSchema(t)
	pmdoctest.UseBlockSchema(t, pmdoctest.WaitingCopySchema("poll"))
	schema := pmdoc.CurrentSchemaContext()
	tree, err := schema.ParseRendering("Intro paragraph.\n\n:::poll{#vote urgency=\"low\" multiple=\"false\" answer=\"Discard these words.\"}\nWhich?\n:::\n\n" +
		":::ask{#kept urgency=\"low\" multiple=\"false\" answer=\"Keep these words.\"}\nShip?\n:::\n\nTail paragraph.\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, offsets, layout, err := schema.RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(markdown, "Discard these words.") || !strings.Contains(markdown, "Keep these words.") {
		t.Fatalf("the rendering holds no answer of the poll or the ask: %q", markdown)
	}
	if err := pmdoc.Install(served); err != nil {
		t.Fatal(err)
	}
	if !pmdoc.CurrentSchemaContext().TypeWaitsOnPerson("ask") || pmdoc.CurrentSchemaContext().TypeWaitsOnPerson("poll") {
		t.Fatal("the install leaves poll the waiting type")
	}
	rendered := renderedTree{tree: sparseHolding(t, tree, 1), markdown: markdown, offsets: offsets, layout: layout, schema: schema}
	stripped, err := (&Service{}).strippedAskBlocks(t.Context(), nil, "", nil, rendered, renderedAskBlocks(schema, offsets))
	if err != nil || len(stripped) != 1 || stripped[1] == nil {
		t.Fatalf("the strip changed holders %v (%v), want the poll's holder at index 1 alone", stripped, err)
	}
	stored, err := spliceStrippedBlocks(nil, rendered, stripped, func(tops map[int]struct{}) (map[int]*pmdoc.Node, error) {
		read := make(map[int]*pmdoc.Node, len(tops))
		for top := range tops {
			read[top] = tree.Children[top]
		}
		return read, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored.markdown, "Discard these words.") || !strings.Contains(stored.markdown, "Keep these words.") {
		t.Fatalf("the version strip stored %q, want the poll's answer gone and the ask's kept", stored.markdown)
	}
}

// TestADeclinedStripSpliceRendersTheSparseVersionWhole holds a version strip whose splice declines
// over an agent edit's sparse document - one holding a block the narrowed rule flags, which the
// splice declines with the cause "verbatim text" - to the whole render of the stripped document:
// the blocks the edit never read are read once, and that read and the render are counted on the
// write with the splice's cause.
func TestADeclinedStripSpliceRendersTheSparseVersionWhole(t *testing.T) {
	t.Parallel()
	tree, err := pmdoc.Parse("Intro paragraph.\n\n:::ask{#ask urgency=\"low\" multiple=\"false\" answer=\"Remove me.\"}\nWhich?\n:::\n\nTail paragraph.\n")
	if err != nil {
		t.Fatal(err)
	}
	flagged := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{
		{Type: "text", Text: "Opening "},
		{Type: "html", Attrs: pmdoc.Attrs{Core: pmdoc.HTMLAttrs{Value: pmdoc.Some("<!--")}}},
		{Type: "text", Text: " paragraph holds a leaking node."},
	}}
	tree.Children = slices.Insert(tree.Children, 0, flagged)
	pmdoc.EnsureBlockIDs(tree)
	markdown, offsets, layout, err := pmdoc.RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	sparse := sparseHolding(t, tree, 2)
	rendered := renderedTree{tree: sparse, markdown: markdown, offsets: offsets, layout: layout, schema: pmdoc.CurrentSchemaContext()}
	service := &Service{}
	stripped, err := service.strippedAskBlocks(t.Context(), nil, "", nil, rendered, renderedAskBlocks(rendered.schema, offsets))
	if err != nil || len(stripped) != 1 || stripped[2] == nil {
		t.Fatalf("the strip changed holders %v (%v), want the ask's holder at index 2 alone", stripped, err)
	}
	write := service.newLiveWrite("", rendered.schema)
	var asked []int
	stored, err := spliceStrippedBlocks(write, rendered, stripped, func(tops map[int]struct{}) (map[int]*pmdoc.Node, error) {
		read := make(map[int]*pmdoc.Node, len(tops))
		for top := range tops {
			asked = append(asked, top)
			read[top] = tree.Children[top]
		}
		return read, nil
	})
	if err != nil {
		t.Fatalf("the declined strip: %v", err)
	}
	expected, err := pmdoc.WholeDocument(tree).Replacing(stripped).Whole()
	if err != nil {
		t.Fatal(err)
	}
	want, err := documentMarkdown(expected)
	if err != nil {
		t.Fatal(err)
	}
	if stored.markdown != want {
		t.Errorf("the declined strip stored %q, want the whole stripped rendering %q", stored.markdown, want)
	}
	if slices.Sort(asked); !slices.Equal(asked, []int{0, 1, 3}) {
		t.Errorf("the declined strip read top-level blocks %v, want the unread 0, 1 and 3, each once", asked)
	}
	if write.wholeWork != 2 || !slices.Equal(write.wholeCauses, []string{"verbatim text"}) {
		t.Errorf("the write counted %d whole reads and renders with causes %q, want the read and the render with the cause %q", write.wholeWork, write.wholeCauses, "verbatim text")
	}
}

// TestAStripBesideTextWrittenAsItStandsSplices holds the version an agent edit writes, whose strip
// changes an ask block the edit never read that stands right after a block holding text the
// renderer writes as it stands, to the bytes a whole render of the stripped document writes, made
// with no whole read or render: the strip's splice decides that block's narrowed flag again, and
// reads it from the write's state to do so.
func TestAStripBesideTextWrittenAsItStandsSplices(t *testing.T) {
	t.Parallel()
	service, artifactID := editCostRoom(t, "Alpha paragraph holds the words the edit rewrites.\n\n"+
		"Press <kbd>Enter</kbd> to answer.\n\n"+
		":::ask{#loose urgency=\"low\" multiple=\"false\"}\nWhich cache TTL?\n\n- Short: 60 seconds\n- Long: one hour\n:::\n\n"+
		"Omega paragraph closes the document.\n")
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		loose := blockByID(tree, "loose")
		if loose == nil {
			t.Fatal("the document lost its ask block")
		}
		loose.Attrs.Block["state"], loose.Attrs.Block["answered_by"] = "answered", "mallory"
		return tree
	})
	indexSeededVersion(t, service, artifactID)
	stampLatestVersionRenderer(t, service, artifactID, pmdoc.RendererVersion)
	seedVersionTotals(t, service, artifactID)
	if _, err := editCostApply(service, artifactID, []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"}}, nil); err != nil {
		t.Fatalf("edit: %v", err)
	}
	work, held := readBlockWork(t, service)
	if !held {
		t.Fatal("the service holds no block-work record")
	}
	editWorkNoWhole(t, "the edit whose version strips the ask beside text written as it stands", work)
	var live *pmdoc.Node
	if err := service.srv.Apply(context.Background(), artifactID, func(doc *crdt.Doc, _ func(func(*crdt.Transaction))) {
		var err error
		if live, err = pmdoc.Read(doc.GetXmlFragment(fragmentName)); err != nil {
			t.Errorf("read the live tree: %v", err)
		}
	}); err != nil && !errors.Is(err, websocket.ErrNoChanges) || live == nil {
		t.Fatalf("read the live tree: %v", err)
	}
	loose := blockByID(live, "loose")
	delete(loose.Attrs.Block, "state")
	delete(loose.Attrs.Block, "answered_by")
	want, err := documentMarkdown(live)
	if err != nil {
		t.Fatal(err)
	}
	var number int
	if err := service.store.Pool.QueryRow(context.Background(), `select max(number) from artifact_versions where artifact_id = $1`, artifactID).Scan(&number); err != nil {
		t.Fatalf("read the latest version: %v", err)
	}
	if got, _ := readPointVersion(t, service, artifactID, number); got != want {
		t.Errorf("version %d stores\n%q\nwant the whole render of the stripped document\n%q", number, got, want)
	}
}
