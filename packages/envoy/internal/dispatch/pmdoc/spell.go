package pmdoc

import "strings"

// The five writers of the renderer that write their text as it stands: a front-matter node's text,
// an inline HTML node's value, a code block's language, a link's or an image's title (and a linked
// image's link title), and a code span's text. A tree that markdown spells is written so that both
// parses read it back as written; a shape no markdown spells is written in its nearest spelling.
// Spell is the write's entry, and proves its spelling by reading it back (spell_check.go): it
// returns the tree a write stores, which is what its rendering parses to, its losses, its
// rendering and that rendering's parse.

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
// an unspelled form, Form.Unspelled), the losses, the rendering with its offsets and layout, and
// that rendering read back (ReadBack, ParseRendering's), which a write that reads its rendering
// again shares. Rendered is false where the tree holds no candidate (holdsCandidate): nothing was
// rendered, and the caller renders the tree as it always does. Fits is whether the rendering is
// within the room Spell was given.
type DocumentSpelling struct {
	Tree     *Node
	Losses   []Loss
	Rendered bool
	Markdown string
	Offsets  []BlockOffset
	Layout   *Layout
	Fits     bool
	ReadBack WrittenReadBack
	// rounds is how many times Spell rendered the document; missed each top-level block, by its
	// index in the tree as written, that read back on its own but not in its document's reading;
	// blocks the ladders Spell stepped, which requireNoListedSpellingReadsBack walks.
	rounds int
	missed []int
	blocks []*blockSpeller
}

// Spell is doc as a write stores it. Where doc holds no candidate of the five writers
// (holdsCandidate) it renders nothing and returns doc. Otherwise each node holding a writer's
// shape goes down its ladder (rung) until its block reads back in both parses, each block on its
// own, and the tree returned is the parse of the bytes stored (documentSpeller.spelling). Where
// the rendering is longer than room (room > 0), the nodes take, from the document's end, each its
// own fallback, each block that took one no longer than main's bytes for it where a later rung
// makes it so, until the rendering fits (documentSpeller.fit); each node that took one is lost
// with CauseBound. Where every fallback still does not fit, it returns the spelling with no
// fallback, and Fits false.
func Spell(doc ValidDocument, room int) (DocumentSpelling, error) {
	tree := doc.Node()
	if tree == nil || !holdsCandidate(tree) {
		return DocumentSpelling{Tree: tree, Fits: true}, nil
	}
	return spellWithin(tree, room)
}

// spellWithin is tree spelled within room, as Spell spells it.
func spellWithin(tree *Node, room int) (spelling DocumentSpelling, err error) {
	defer recoverPanic(&spelling, &err, "spelling a document")
	s := newDocumentSpeller(tree, maxSpanCells, true)
	if err := s.settle(); err != nil {
		return DocumentSpelling{}, err
	}
	fits := room <= 0 || s.r.b.Len() <= room
	if !fits {
		faithful := s.save()
		if fits, err = s.fit(room); err != nil {
			return DocumentSpelling{}, err
		}
		if !fits {
			s.restore(faithful)
			if err := s.render(); err != nil {
				return DocumentSpelling{}, err
			}
		}
	}
	if spelling, err = s.spelling(true); err != nil {
		return DocumentSpelling{}, err
	}
	spelling.Fits, spelling.blocks = fits, s.blocks
	return spelling, nil
}

// NearestLosses is what a render of doc writes otherwise than doc holds (Spell's losses): a tree a
// write spelled holds none, so a write that stores a rendering holding one names a writer that did
// not spell (docs' applyLiveOperation).
func NearestLosses(doc *Node) []Loss {
	if doc == nil || !holdsCandidate(doc) {
		return nil
	}
	s, err := spellDocument(doc, maxSpanCells, false)
	if err != nil {
		return nil
	}
	return s.losses()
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

// LossyAsBaseBytes is the markdown tree is written as with no shape replaced by its nearest
// spelling (renderAsGiven): each node of the five writers that Spell stores lossy is written as the
// release before wrote it, which the parser refuses or reads back as another tree, and every other
// node as this build writes it, a linked image's link and each faithful spelling among them, at the
// rung Spell wrote it at. A level-one or level-two heading's code span holding a line feed is so
// written setext only where Spell wrote it faithful, and ATX, as the release before writes it,
// where it is lossy (a carriage return among them). It is only ever judged (docs' stored-text check
// of an edit), never stored: a write that leaves a node no markdown spells is refused where, and in
// the words in which, that release refuses it.
func LossyAsBaseBytes(tree *Node) (string, error) {
	rungs, err := asGivenRungs(tree, maxSpanCells)
	if err != nil {
		return "", err
	}
	r, err := renderWithRungs(tree, maxSpanCells, true, false, renderAsGiven, rungs)
	if err != nil {
		return "", err
	}
	return r.b.String(), nil
}

// asGivenRungs is the rung Spell writes each faithful node of tree at, for a render of tree as
// given (renderAsGiven); nil where tree holds no candidate, or is no valid document, which the
// render then refuses.
func asGivenRungs(tree *Node, spanCells int) (*spellRungs, error) {
	if tree == nil || tree.Type != "doc" || tree.Validate() != nil || !holdsCandidate(tree) {
		return nil, nil
	}
	s, err := spellDocument(tree, spanCells, false)
	if err != nil {
		return nil, err
	}
	rungs := &spellRungs{}
	for index, b := range s.blocks {
		if b != nil {
			b.addRungs(rungs, index, true)
		}
	}
	return rungs, nil
}

// holdsCandidate reports whether doc holds a node of the five writers that a render may write
// otherwise than as it stands (ladderNodes): a front-matter node, an HTML node, a code span holding
// a line break or a run of two backticks (which its first choice's delimiter, three, would open a
// fence with at a line start), a title holding a line break, an image's link title with no link to
// write it on (unlinkedTitle), or a language that holds whitespace, a backslash or an ampersand or
// opens with a tilde (languageCandidate). A tree holding none renders once and reads nothing back.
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
		return languageCandidate(attrsOf[CodeBlockAttrs](node.Attrs.Core).Language.Value())
	case "image":
		image := attrsOf[ImageAttrs](node.Attrs.Core)
		return holdsLineBreak(image.Title.Value()) || holdsLineBreak(image.LinkTitle.Value()) || unlinkedTitle(image)
	case "text":
		if HasMark(node, "inlineCode") && (holdsLineBreak(node.Text) || strings.Contains(node.Text, "``")) {
			return true
		}
		_, titled := titledLinkBreak(node)
		return titled
	}
	return false
}

// languageCandidate reports whether a code block's language holds a character its info string may
// write otherwise (languageCharacterSpelling) or that ends its first word: whitespace, a line
// break, a backslash, an ampersand, or a leading tilde.
func languageCandidate(language string) bool {
	return strings.ContainsAny(language, " \t\n\r\\&") || strings.HasPrefix(language, "~")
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

// unlinkedTitle reports whether an image holds a link title but no link, which no markdown writes
// it on (imageLink).
func unlinkedTitle(image ImageAttrs) bool {
	return image.LinkTitle.Value() != "" && image.Link.Value() == ""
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
