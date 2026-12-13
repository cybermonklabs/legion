package docs

// The settlement of a browser edit (R1 of INFRA-4848, the browser path's rule): the live repair
// judges each tree it tries by what it changes in the room's tree, so a heading's `id`, a list
// item's label, list type and `spread` and the editor's `proofAuthored` mark, which no rendering
// writes, stop no repair; and it adds no link on a run R1's rule links whole, which the browser
// editor links itself once the person ends it.

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// requireSettledAsItReadsBack fails unless a settlement of a live room reads back as R1's browser
// rows say (section 5, item 6 of INFRA-4848's plan): pmdoc.NewMisread of the room's tree before
// the settlement and after it names no block, the version is the rendering of the tree after, and
// the block of the version that holds address reads back with one link on the whole address to
// its mailto: URL, and no other link on any of it. An address of "" asks the first two alone.
func requireSettledAsItReadsBack(t *testing.T, before, after *pmdoc.Node, version, address string) {
	t.Helper()
	if misread, err := pmdoc.NewMisread(before, after); err != nil || misread != "" {
		t.Errorf("the settled room %s reads back otherwise where the room before the settlement, %s, did not: %q (%v)", linkSummary(after), linkSummary(before), misread, err)
	}
	if rendering, err := pmdoc.Render(after); err != nil || rendering != version {
		t.Errorf("the version stores %q, where the settled room renders to %q (%v)", version, rendering, err)
	}
	if address == "" {
		return
	}
	back, err := pmdoc.ParseRendering(version)
	if err != nil {
		t.Errorf("the version %q reads back as no document: %v", version, err)
		return
	}
	block := textblockHolding(back, address)
	if block == nil {
		t.Errorf("the version %q holds no block with %s", version, address)
		return
	}
	text := blockText(block)
	at := strings.Index(text, address)
	var over []blockLink
	for _, link := range blockLinks(block) {
		if link.from < at+len(address) && at < link.to {
			over = append(over, link)
		}
	}
	if len(over) != 1 || over[0] != (blockLink{from: at, to: at + len(address), href: "mailto:" + address}) {
		t.Errorf("the version's block %s holds the links %+v over %s, not one whole link to it", linkSummary(block), over, address)
	}
}

// blockLink is a run of a textblock's inline nodes under one link: its offsets in the block's text
// (blockText) and its href.
type blockLink struct {
	from, to int
	href     string
}

// blockText is the text of textblock's inline nodes, each node that is no text one byte.
func blockText(textblock *pmdoc.Node) string {
	var text strings.Builder
	for _, node := range textblock.Children {
		if node.Type == "text" {
			text.WriteString(node.Text)
		} else {
			text.WriteByte(0)
		}
	}
	return text.String()
}

// blockLinks is each longest run of textblock's inline nodes under one link, in order.
func blockLinks(textblock *pmdoc.Node) []blockLink {
	var links []blockLink
	offset := 0
	open := ""
	for _, node := range textblock.Children {
		length := 1
		if node.Type == "text" {
			length = len(node.Text)
		}
		href := linkHrefOf(node)
		switch {
		case href != "" && href == open:
			links[len(links)-1].to = offset + length
		case href != "":
			links = append(links, blockLink{from: offset, to: offset + length, href: href})
		}
		open = href
		offset += length
	}
	return links
}

// textblockHolding is the first textblock of tree whose text holds text, or nil.
func textblockHolding(tree *pmdoc.Node, text string) *pmdoc.Node {
	var found *pmdoc.Node
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if found == nil && (node.Type == "paragraph" || node.Type == "heading") && strings.Contains(blockText(node), text) {
			found = node
		}
		return found == nil
	})
	return found
}

// typedByEditor puts the browser editor's own mark (typedMark) on every text node under node
// beside its marks, in the marks' order by type, as the editor leaves what a person typed.
func typedByEditor(node *pmdoc.Node) {
	if node.Type == "text" {
		node.Marks = append(node.Marks, typedMark("typed"))
		slices.SortStableFunc(node.Marks, func(a, b pmdoc.Mark) int { return strings.Compare(a.Type, b.Type) })
	}
	for _, child := range node.Children {
		typedByEditor(child)
	}
}

// unlinked takes every link mark off the text nodes of textblock, neighbouring text nodes under
// the same marks then one: an address the editor has not linked yet.
func unlinked(textblock *pmdoc.Node) {
	var children []*pmdoc.Node
	for _, node := range textblock.Children {
		var marks []pmdoc.Mark
		for _, mark := range node.Marks {
			if mark.Type != "link" {
				marks = append(marks, mark)
			}
		}
		node.Marks = marks
		if last := len(children) - 1; node.Type == "text" && last >= 0 && children[last].Type == "text" && sameMarkSet(children[last].Marks, marks) {
			children[last].Text += node.Text
			continue
		}
		children = append(children, node)
	}
	textblock.Children = children
}

// besideHeadingAndLists is the markdown before a paragraph that a person typed into a live
// document beside a heading, a bullet list of two items and an ordered list of two items, and
// editorAttributes what the browser editor sets on them, which no rendering writes: the heading's
// `id` (setHeadingID), each ordered item's label and list type (labelOrderedListItems), and the
// first bullet item's `spread`, as a typed list item holds it.
const besideHeadingAndLists = "# Hello world\n\n- one\n- two\n\n1. first\n2. second\n\n"

func editorAttributes(tree *pmdoc.Node) {
	setHeadingID("hello-world")(tree)
	labelOrderedListItems(tree)
	item := tree.Children[1].Children[0]
	attrs := item.Attrs.Core.(pmdoc.ListItemAttrs)
	attrs.Spread = pmdoc.Some(true)
	item.Attrs.Core = attrs
}

// A person types, in a live document that holds a heading, a bullet list of two items and an
// ordered list of two items, the paragraph `Write to alice@example.com today`, and the browser
// editor links the address once the space after it is typed (the editor's property, section 5,
// item 7): a browser peer sends that tree, the editor's own attributes and its `proofAuthored`
// mark on what was typed included. The settlement writes no repair into the room, which keeps
// that one link, and versions it; the version reads back as the room's tree
// (requireSettledAsItReadsBack). The settlement's cells of item 7's state table, each typed alone
// and beside the heading and the two lists: an address at the end of the document, which no space
// or line end ends, is plain in the room and stays so, and is one whole link in the version, the
// one difference that remains; a link the editor made on the whole run, a writer's link and a run
// R1 links none of get no repair.
func TestATypedAddressSettlesWholeBesideAHeadingAndLists(t *testing.T) {
	t.Parallel()
	const address = "alice@example.com"
	const path = "projects/example-project/serviceAccounts/agent-hosts@example-project.iam.gserviceaccount.com"
	for _, cell := range []struct {
		name, paragraph string
		// address is the address the version links whole, "" for none; plain whether the room
		// holds it with no link, the editor not having linked it.
		address string
		plain   bool
	}{
		{name: "an address the editor linked once a space ended it", paragraph: "Write to " + address + " today\n", address: address},
		{name: "an address at the end of the document", paragraph: "Write to " + address + "\n", address: address, plain: true},
		{name: "a writer's link", paragraph: "Write to [us](mailto:a@b.co) today\n"},
		{name: "a run R1 links none of", paragraph: "Grant " + path + " today\n"},
	} {
		for _, beside := range []bool{false, true} {
			name := cell.name + ", alone"
			markdown := cell.paragraph
			if beside {
				name, markdown = cell.name+", beside a heading and two lists", besideHeadingAndLists+cell.paragraph
			}
			t.Run(name, func(t *testing.T) {
				typed, err := pmdoc.Parse(markdown)
				if err != nil {
					t.Fatalf("Parse(%q): %v", markdown, err)
				}
				if beside {
					editorAttributes(typed)
				}
				paragraph := typed.Children[len(typed.Children)-1]
				if cell.plain {
					unlinked(paragraph)
				}
				typedByEditor(typed)
				service, artifactID, _ := roomWithBrowserTree(t, typed, nil)
				before := liveTree(t, service, artifactID)
				versions := latestVersionNumber(t, service, artifactID)
				repairs := countRepairs(t, service, artifactID)
				settleCurrentGeneration(t, service, artifactID)
				if wrote := repairs(); wrote != 0 {
					t.Errorf("the settlement wrote %d repairs into the room, want none", wrote)
				}
				if err := service.roomFailure(artifactID); err != nil {
					t.Fatalf("the settlement failed the room: %v", err)
				}
				requireSettledAtLatestVersion(t, service, artifactID)
				if latest := latestVersionNumber(t, service, artifactID); latest != versions+1 {
					t.Fatalf("latest version = %d, want %d, the settlement's", latest, versions+1)
				}
				after := liveTree(t, service, artifactID)
				if !after.EqualWithBlockIDs(before) {
					t.Errorf("the settlement left the room holding %s, not the typed %s", linkSummary(after), linkSummary(before))
				}
				version := latestVersionMarkdown(t, service, artifactID)
				requireSettledAsItReadsBack(t, before, after, version, cell.address)
				switch {
				case cell.plain:
					if _, href := runHolding(after, address); href != "" {
						t.Errorf("the room holds %s, linking the address the editor has not linked", linkSummary(after))
					}
				case cell.address == "":
					back, err := pmdoc.ParseRendering(version)
					if err != nil {
						t.Fatalf("the version %q reads back as no document: %v", version, err)
					}
					want := blockLinks(paragraph)
					if got := blockLinks(textblockHolding(back, "today")); len(got) != len(want) || (len(want) == 1 && got[0] != want[0]) {
						t.Errorf("the version's paragraph holds the links %+v, where the typed paragraph holds %+v", got, want)
					}
				}
			})
		}
	}
}

// Each of the two tester shapes, pasted into a live room after a heading with the `id` the
// editor's heading plugin sets, or after an ordered list item the editor labelled `1.` and typed
// ordered, is repaired in one repair, which gives `smith@example.com` the base's link, and
// versioned so that it reads back (requireSettledAsItReadsBack): the heading and the item read back
// otherwise as they did before the settlement, which stops no repair. At the pre-split commit
// neither was repaired (the planner's probe, the second control).
func TestSettlementRepairsAnAddressBesideAPastedHeadingOrOrderedListItem(t *testing.T) {
	t.Parallel()
	for _, shape := range unwritableAddresses {
		for _, before := range []struct {
			name, markdown string
			edit           func(*pmdoc.Node) *pmdoc.Node
		}{
			{name: "after a heading with an id", markdown: "# Hello world\n\n", edit: setHeadingID("hello-world")},
			{name: "after an ordered list item labelled 1.", markdown: "1. a\n\n", edit: labelOrderedListItems},
		} {
			t.Run(before.name+": "+shape, func(t *testing.T) {
				pasted, err := pmdoc.Parse(before.markdown + shape + "\n")
				if err != nil {
					t.Fatalf("Parse(%q): %v", before.markdown+shape, err)
				}
				pasted = before.edit(pasted)
				service, artifactID, browser := roomWithBrowserTree(t, pasted, nil)
				roomBefore := liveTree(t, service, artifactID)
				repairs := countRepairs(t, service, artifactID)
				settleCurrentGeneration(t, service, artifactID)
				if wrote := repairs(); wrote != 1 {
					t.Errorf("the settlement wrote %d repairs into the room, want 1", wrote)
				}
				if err := service.roomFailure(artifactID); err != nil {
					t.Fatalf("the settlement failed the room: %v", err)
				}
				requireSettledAtLatestVersion(t, service, artifactID)
				settled := liveTree(t, service, artifactID)
				requireBaseLink(t, "the settled room", settled)
				requireSettledAsItReadsBack(t, roomBefore, settled, latestVersionMarkdown(t, service, artifactID), laterAddress)
				if stored := persistedProofTree(t, service.store, artifactID); !stored.EqualWithBlockIDs(settled) {
					t.Errorf("the store holds %s, not the settled room's %s", linkSummary(stored), linkSummary(settled))
				}
				waitFor(t, roomWait(t), "the browser to hold the settled room's tree", func() bool {
					held := browserTree(browser)
					return held != nil && held.EqualWithBlockIDs(settled)
				})
			})
		}
	}
}
