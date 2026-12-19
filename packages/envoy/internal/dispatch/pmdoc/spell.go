package pmdoc

import (
	"strings"

	"github.com/reearth/ygo/crdt"
)

// The five writers of the renderer that write their text as it stands: a front-matter node's text,
// an inline HTML node's value, a code block's language, a link's or an image's title (and a linked
// image's link title), and a code span's text. A tree that markdown spells is written so that both
// parses read it back as written (the renderer's spellings: spelledLanguage, renderer.writeTitle,
// heading's setext form). A shape no markdown spells is written in its nearest spelling:
// spelledTree replaces it, before the render, with what that spelling reads back as, so the render
// writes the replacement as it writes any tree. Spell is the write's entry: it returns the tree a
// write stores, its losses and its rendering.

// The writer a Loss names.
const (
	WriterFrontmatter = "frontmatter"
	WriterHTML        = "html"
	WriterLanguage    = "language"
	WriterTitle       = "title"
	WriterCode        = "code"
)

// The cause a Loss names: the nearest spelling of a shape no markdown spells, a fallback the
// document byte bound took (Spell's room), the decode cap a write's repair update would pass
// (Form.Unspelled), or both of the last two, for a fallback of an unspelled form's rendering.
const (
	CauseNearestSpelling   = "nearest-spelling"
	CauseBound             = "bound"
	CauseDecodeCap         = "decode-cap"
	CauseBoundAndDecodeCap = "bound+decode-cap"
)

// Loss is one node a write stores otherwise than it was written: the id of the block holding it
// (the node's own, or the nearest block around it that carries one), its writer, its shape and the
// cause.
type Loss struct {
	BlockID string
	Writer  string
	Shape   string
	Cause   string
}

// DocumentSpelling is what Spell makes of a document: the tree the write stores, which is what its
// rendering reads back as (the tree given where nothing of it is lost, and the tree as written for
// an unspelled form, Form.Unspelled), the losses, and the rendering with its offsets and layout.
// Rendered is false where the tree holds no candidate (holdsCandidate): nothing was rendered, and
// the caller renders the tree as it always does. Fits is whether the rendering is within the room
// Spell was given.
type DocumentSpelling struct {
	Tree     *Node
	Losses   []Loss
	Rendered bool
	Markdown string
	Offsets  []BlockOffset
	Layout   *Layout
	Fits     bool
}

// Spell is doc as a write stores it. Where doc holds no candidate of the five writers
// (holdsCandidate) it renders nothing and returns doc. Otherwise it replaces each shape no
// markdown spells with its nearest spelling's tree (spelledTree), keeping each other node and
// every block's id, and renders that once. Where the rendering is longer than room (room > 0), the
// nodes holding one of the five writers' shapes take, from the document's end and one node in
// turn, each its own fallback (fallbackCandidates), until the rendering fits; each node that took
// one is lost with CauseBound. Where every fallback still does not fit, it returns the spelling
// with no fallback, and Fits false.
func Spell(doc ValidDocument, room int) (DocumentSpelling, error) {
	tree := doc.Node()
	if tree == nil || !holdsCandidate(tree) {
		return DocumentSpelling{Tree: tree, Fits: true}, nil
	}
	return spellWithin(tree, room)
}

// spellWithin is tree's nearest spelling rendered (renderSpelling) within room as Spell spells it.
func spellWithin(tree *Node, room int) (DocumentSpelling, error) {
	faithful, err := renderSpelling(tree)
	if err != nil {
		return DocumentSpelling{}, err
	}
	if room <= 0 || len(faithful.Markdown) <= room {
		faithful.Fits = true
		return faithful, nil
	}
	candidates := fallbackCandidates(tree)
	current := tree
	var bound []Loss
	excess := len(faithful.Markdown) - room
	for next := len(candidates) - 1; next >= 0; {
		// The candidates are taken from the end until the bytes they can save at most cover what
		// is over, so no node is taken that a fit before it would have left alone.
		for saved := 0; next >= 0 && saved < excess; next-- {
			candidate := candidates[next]
			current = candidate.apply(current)
			saved += candidate.upper
			bound = append(bound, Loss{BlockID: candidate.blockID, Writer: candidate.writer, Shape: candidate.shape, Cause: CauseBound})
		}
		spelling, err := renderSpelling(current)
		if err != nil {
			return DocumentSpelling{}, err
		}
		if len(spelling.Markdown) <= room {
			spelling.Losses = append(spelling.Losses, bound...)
			spelling.Fits = true
			return spelling, nil
		}
		excess = len(spelling.Markdown) - room
	}
	return faithful, nil
}

// renderSpelling is tree's nearest spelling (spelledTree) rendered, with its losses.
func renderSpelling(tree *Node) (DocumentSpelling, error) {
	spelled, losses := spelledTree(tree)
	r, err := renderDocumentWith(spelled, maxSpanCells, false, true, renderSpelled)
	if err != nil {
		return DocumentSpelling{}, err
	}
	return DocumentSpelling{Tree: spelled, Losses: losses, Rendered: true, Markdown: r.b.String(), Offsets: r.blockOffsets, Layout: r.layout}, nil
}

// NearestLosses is what a render of doc writes in a nearest spelling (spelledTree): a tree a writer
// spelled holds none, so a write that stores a rendering holding one names a writer that did not
// spell (docs' applyLiveOperation).
func NearestLosses(doc *Node) []Loss {
	if doc == nil || !holdsCandidate(doc) {
		return nil
	}
	_, losses := spelledTree(doc)
	return losses
}

// Within is f with room, the bytes a write's rendering may hold (Spell): 0 for no bound.
func (f Form) Within(room int) Form {
	f.room = room
	return f
}

// Room is the bytes f's writes spell their rendering within (Within), 0 for no bound.
func (f Form) Room() int { return f.room }

// Base reports whether f is the base's form (BaseForm), within a room or not.
func (f Form) Base() bool { return f.base }

// Unspelled is f writing the tree as written: Spell in it returns the tree unchanged, with the
// rendering Spell writes within f's room, whose losses of a shape no markdown spells name
// CauseDecodeCap and of a fallback CauseBoundAndDecodeCap: the store holds the fallback the bound
// took while the room and the history keep the node as written, which the decode cap leaves them.
// A write whose spelled tree's update the decode cap refuses runs again so (docs'
// recordLiveOperation), and the history keeps the written tree.
func (f Form) Unspelled() Form {
	f.unspelled = true
	return f
}

// IsUnspelled reports whether f writes the tree as written (Unspelled).
func (f Form) IsUnspelled() bool { return f.unspelled }

// Spell is Spell of f's tree of tree (Form.Tree) within f's room, or where f is Unspelled the tree
// as written beside that rendering. It validates the tree first.
func (f Form) Spell(tree *Node) (DocumentSpelling, error) {
	valid, err := ValidateDocument(f.Tree(tree), "Spell")
	if err != nil {
		return DocumentSpelling{}, err
	}
	if !f.unspelled {
		return Spell(valid, f.room)
	}
	if !holdsCandidate(valid.doc) {
		return DocumentSpelling{Tree: valid.doc, Fits: true}, nil
	}
	spelling, err := spellWithin(valid.doc, f.room)
	if err != nil {
		return DocumentSpelling{}, err
	}
	for index := range spelling.Losses {
		switch spelling.Losses[index].Cause {
		case CauseNearestSpelling:
			spelling.Losses[index].Cause = CauseDecodeCap
		case CauseBound:
			spelling.Losses[index].Cause = CauseBoundAndDecodeCap
		}
	}
	spelling.Tree = valid.doc
	return spelling, nil
}

// BaseBytes is the markdown the release before linked images and the writers' spellings stores
// tree as: BaseForm's tree, each of the five writers written as that release writes it - a title's
// line feeds raw, a language's lines after its first in the code, front matter and an HTML value as
// their text, a code span's line feeds raw, and a heading setext only where it holds a hard break.
// It is only ever weighed (docs' admission of a write a bound refuses in this build's spelling),
// never stored: those bytes do not read back as the tree.
func BaseBytes(tree *Node) (string, error) {
	r, err := renderDocumentWith(BaseForm.Tree(tree), maxSpanCells, true, false, renderBase)
	if err != nil {
		return "", err
	}
	return r.b.String(), nil
}

// LossyAsBaseBytes is the markdown tree is written as with no shape replaced by its nearest
// spelling (renderAsGiven): each node of the five writers that no markdown spells is written as the
// release before wrote it, which the parser refuses or reads back as another tree, and every other
// node as this build writes it, a linked image's link and each faithful spelling among them. It is
// only ever judged (docs' stored-text check of an edit), never stored: a write that leaves a node no
// markdown spells is refused where, and in the words in which, that release refuses it.
func LossyAsBaseBytes(tree *Node) (string, error) {
	r, err := renderDocumentWith(tree, maxSpanCells, true, false, renderAsGiven)
	if err != nil {
		return "", err
	}
	return r.b.String(), nil
}

// ItemCount is the clocks a fresh write of block takes: the sum of the state vector of a new
// document once block alone is written into its fragment (Update). pmdoc.Update's diff, writing a
// tree whose block replaces another, inserts no more than that for it
// (TestItemCountBoundsWhatUpdateInserts), so a state vector's clock sum plus the item counts of
// the blocks a write replaces bounds the clocks after it.
func ItemCount(block *Node) (int, error) {
	if block == nil {
		return 0, nil
	}
	tree := &Node{Type: "doc", Children: []*Node{block}}
	doc := crdt.New()
	fragment := doc.GetXmlFragment("prosemirror")
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		return UpdateHolding(txn, fragment, tree, tree)
	}); err != nil {
		return 0, err
	}
	var clocks uint64
	for _, clock := range doc.StateVector() {
		clocks += clock
	}
	return int(clocks), nil
}

// holdsCandidate reports whether doc holds a node of the five writers that Spell may write
// otherwise than as it stands: a front-matter node, an HTML node, a code span holding a line feed
// or a carriage return, a title holding a line feed, or a language holding a character its fence
// writes escaped (spelledLanguage). A title's carriage return is written as its reference by every
// render, the base's too (titleText).
func holdsCandidate(doc *Node) bool {
	held := false
	Walk(doc, func(node *Node) bool {
		held = nodeIsCandidate(node)
		return !held
	})
	return held
}

func nodeIsCandidate(node *Node) bool {
	switch node.Type {
	case "frontmatter", "html":
		return true
	case "code_block":
		language := attrsOf[CodeBlockAttrs](node.Attrs.Core).Language.Value()
		return language != "" && spelledLanguage(language, codeBlockFence(node)[0]) != language
	case "image":
		return imageTitleLineFeed(node)
	case "text":
		if HasMark(node, "inlineCode") && holdsLineBreak(node.Text) {
			return true
		}
		_, titled := titledLink(node)
		return titled
	}
	return false
}

func holdsLineBreak(text string) bool {
	return strings.ContainsAny(text, "\n\r")
}

func holdsLineFeed(text string) bool {
	return strings.IndexByte(text, '\n') >= 0
}

// imageTitleLineFeed reports whether image node's title or link title holds a line feed.
func imageTitleLineFeed(node *Node) bool {
	image := attrsOf[ImageAttrs](node.Attrs.Core)
	return holdsLineFeed(image.Title.Value()) || holdsLineFeed(image.LinkTitle.Value())
}

// titledLink is the link mark of text node whose title holds a line feed, and whether it has one.
func titledLink(node *Node) (Mark, bool) {
	for _, mark := range node.Marks {
		if mark.Type == "link" && holdsLineFeed(attrsOf[LinkAttrs](mark.Attrs.Core).Title.Value()) {
			return mark, true
		}
	}
	return Mark{}, false
}
