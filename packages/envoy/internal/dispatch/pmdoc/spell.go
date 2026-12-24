package pmdoc

import (
	"errors"
	"slices"
	"strings"
)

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

// The cause a Loss names: the nearest spelling of a shape no markdown spells, or a fallback the
// document byte bound took (Spell's room).
const (
	CauseNearestSpelling = "nearest-spelling"
	CauseBound           = "bound"
)

// Loss is one node a write stores otherwise than it was written: the id of the block holding it
// (the node's own, or the nearest block around it that carries one), its writer, its shape and the
// cause. Cut reports a node the work bound stopped before a reading read it back (Spell), whatever
// its cause: the byte bound may take such a node on to its fallback, which names CauseBound.
type Loss struct {
	BlockID string
	Writer  string
	Shape   string
	Cause   string
	Cut     bool
}

// DocumentSpelling is what Spell makes of a document: the tree the write stores, which is what its
// rendering reads back as (the tree given where nothing of it is lost), the losses, the rendering
// with its offsets and layout, and that rendering read back (ReadBack, ParseRendering's), which a
// write that reads its rendering again shares. Rendered is false where the tree holds no candidate
// (HoldsCandidate): nothing was rendered, and the caller renders the tree as it always does. Fits
// is whether the rendering is within the room Spell was given. Fitted is whether the room brought
// the rendering within it: the rendering with no room passed the room, and the fit
// (documentSpeller.fit) brought it within, by titles written raw again, by fallbacks, or both;
// Unbound and UnboundOffsets are then that rendering with no room and its offsets, which a render
// of the tree writes (RenderWithBlockOffsets). A spelling that is not Fitted is the spelling with
// no room: its rendering, offsets and losses are that spelling's, and its rendering is the
// render's. Work is the spelling's work in the work bound's unit, and Bound that bound (WorkBound);
// Stopped is whether the bound stopped it, each node it left unread then lost with CauseWorkBound.
// Held is set where the spelling's place reached its deadline and the hold path stored it
// (HeldSpelling).
type DocumentSpelling struct {
	Tree           *Node
	Losses         []Loss
	Rendered       bool
	Markdown       string
	Offsets        []BlockOffset
	Layout         *Layout
	Fits           bool
	Fitted         bool
	Unbound        string
	UnboundOffsets []BlockOffset
	ReadBack       WrittenReadBack
	Work           uint64
	Bound          uint64
	Stopped        bool
	Held           *HeldSpelling
}

// Spell is doc as a write stores it. Where doc holds no candidate of the five writers
// (HoldsCandidate) it renders nothing and returns doc. Otherwise each node holding a writer's
// shape goes down its ladder (rung) until its block reads back in both parses, each block on its
// own, and the tree returned is the parse of the bytes stored (documentSpeller.spelling). Where
// the rendering is longer than room (room > 0), the nodes take, from the document's end, each its
// own fallback, each block that took one no longer than the release before's bytes for it
// (BaseBytes) where a later rung makes it so, until the rendering fits (documentSpeller.fit); each
// node that took one is lost with CauseBound. Where every fallback still does not fit, it returns
// the spelling with no fallback, and Fits false. The spelling stops at its work bound
// (spellWithBudget).
func Spell(doc ValidDocument, room int) (DocumentSpelling, error) {
	tree := doc.Node()
	if tree == nil || !HoldsCandidate(tree) {
		return DocumentSpelling{Tree: tree, Fits: true}, nil
	}
	spelling, _, _, err := spellWithBudget(tree, room, newSpellBudget(nil))
	return spelling, err
}

// spellWithBudget is tree spelled within room, as Spell spells it, its search counted in budget:
// stopped at the work bound of tree's first choice (WorkBound), where budget holds no bound of its
// own, and at budget's place's deadline, past which the hold path stores it (holdSpelling). It
// answers the speller that spelled it, and the blocks that read back on their own but not in the
// document's whole reading (documentSpeller.spelling).
func spellWithBudget(tree *Node, room int, budget *spellBudget) (spelling DocumentSpelling, s *documentSpeller, missed []int, err error) {
	defer recoverPanic(&spelling, &err, "spelling a document")
	budget.slowPending = true
	if budget.bound == 0 {
		budget.boundFrom(tree)
	}
	s, err = spellWithinRoom(tree, room, budget)
	if err == nil {
		spelling, missed, err = s.spelling()
	}
	if errors.Is(err, errHoldBound) {
		missed = nil
		spelling, s, err = holdSpelling(tree, room, budget)
	}
	if err == nil {
		err = budget.finishBound()
	}
	if err != nil {
		return DocumentSpelling{}, nil, nil, err
	}
	if s.fits && s.unbound != nil {
		spelling.Fitted, spelling.Unbound, spelling.UnboundOffsets = true, s.unbound.markdown, s.unbound.offsets
	}
	spelling.Work, spelling.Bound, spelling.Stopped = budget.reported(), budget.bound, budget.stopped
	return spelling, s, missed, nil
}

// spellWithinRoom is the documentSpeller of tree spelled within room in budget, with fits set on
// its spelling's speller and, where its rendering with no room passes room, that rendering on it
// (unbound) before the fit: where the fit still does not bring it within room, its nodes stand
// where they did before the fit. Its settle reads no room: room is first read after it
// (fitWithin). A spelling whose budget stands fresh (settlesAlike) shares its settle with the
// write's Spellings: where they keep the settle of a search of the same tree that stands for its
// own, it takes a copy of it (settledBefore); otherwise it leaves its own there for a search of the
// same tree still to come, where its own stands for that search's (leaveSettle), before its fit or
// any reading writes into it.
func spellWithinRoom(tree *Node, room int, budget *spellBudget) (*documentSpeller, error) {
	alike := budget.settlesAlike()
	var searched *searchedRender
	if alike {
		searched = budget.write.searchedOf(tree, maxSpanCells)
		if s := budget.settledBefore(searched, tree, room); s != nil {
			return s, s.fitWithin(room)
		}
	}
	s := newDocumentSpellerIn(tree, maxSpanCells, true, budget)
	if err := s.settle(); err != nil {
		return nil, err
	}
	if alike && searched == nil {
		budget.leaveSettle(s, room)
	}
	return s, s.fitWithin(room)
}

// fitWithin sets fits on s, a settled speller, and where its rendering passes room, fits it
// (spellWithinRoom).
func (s *documentSpeller) fitWithin(room int) error {
	s.fits = fitsWithin(s, room)
	if !s.fits {
		markdown := s.r.b.String()
		spellCopyWork.Add(uint64(len(markdown)))
		s.unbound = &unboundRendering{markdown: markdown, offsets: slices.Clone(s.r.blockOffsets)}
		faithful := s.save()
		fits, err := s.fit(room)
		if err != nil {
			return err
		}
		if s.fits = fits; !fits {
			s.restore(faithful)
		}
	}
	return nil
}

// fitsWithin reports whether s's rendering is within room, 0 for no bound.
func fitsWithin(s *documentSpeller, room int) bool {
	return room <= 0 || s.r.b.Len() <= room
}

// unboundRendering is a document's rendering with no room, kept where its fit runs
// (DocumentSpelling.Unbound).
type unboundRendering struct {
	markdown string
	offsets  []BlockOffset
}

// NearestLosses is what a render of doc writes otherwise than doc holds (Spell's losses): a tree a
// write spelled holds none, so a write that stores a rendering holding one names a writer that did
// not spell (docs' applyLiveOperation).
func NearestLosses(doc *Node) []Loss {
	losses, _ := nearestLossesIn(doc, nil)
	return losses
}

// nearestLossesIn is NearestLosses making its search through q (searcher), with the search's
// failure, which NearestLosses answers as no loss.
func nearestLossesIn(doc *Node, q *searcher) ([]Loss, error) {
	if doc == nil || !HoldsCandidate(doc) {
		return nil, nil
	}
	if q != nil {
		searched, err := q.settled(doc, maxSpanCells)
		if err != nil {
			return nil, err
		}
		return searched.speller.losses(), nil
	}
	s, err := spellDocument(doc, maxSpanCells, false)
	if err != nil {
		return nil, err
	}
	return s.losses(), nil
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

// Spell is Spell of f's tree of tree (Form.Tree) within f's room. It validates the tree first. It
// spells within f's place (In): past the place's deadline the hold path stores the tree
// (HeldSpelling), and where no rendering of it reads back, the write takes the release before's
// outcome for tree (HeldSpelling.Base), or its refusal (HeldRefusal).
func (f Form) Spell(tree *Node) (DocumentSpelling, error) {
	return f.spell(tree, nil, nil)
}

// spell is Spell sharing its settle and its whole reading with write, the memo of the write's
// Spellings, where it is not nil (Spellings.SpellBeside): kept is the copy of tree the spelling's
// own Spellings keeps, which a settle it leaves in write is keyed on too where f's tree of tree is
// tree itself.
func (f Form) spell(tree *Node, write *writeMemo, kept *treeCopy) (DocumentSpelling, error) {
	valid, err := ValidateDocument(f.Tree(tree), "Spell")
	if err != nil {
		return DocumentSpelling{}, err
	}
	if !HoldsCandidate(valid.doc) {
		return DocumentSpelling{Tree: valid.doc, Fits: true}, nil
	}
	budget := newSpellBudget(f.place)
	budget.write = write
	if valid.doc == tree {
		budget.kept = kept
	}
	spelling, _, _, err := spellWithBudget(valid.doc, f.room, budget)
	if errors.Is(err, errHoldUnreadable) {
		return baseHeld(tree, f.settling, budget)
	}
	return spelling, err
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
	return lossyAsBaseBytesIn(tree, nil)
}

// lossyAsBaseBytesIn is LossyAsBaseBytes making its search through q (searcher).
func lossyAsBaseBytesIn(tree *Node, q *searcher) (string, error) {
	r, err := renderDocumentWithIn(tree, maxSpanCells, true, false, renderAsGiven, nil, q)
	if err != nil {
		return "", err
	}
	return r.b.String(), nil
}

// asGivenRungsIn is the rung Spell writes each faithful node of tree at, for a render of tree as
// given (renderAsGiven), searched through q (searcher); nil where tree holds no candidate, or is no
// valid document, which the render then refuses.
func asGivenRungsIn(tree *Node, spanCells int, q *searcher) (*spellRungs, error) {
	if tree == nil || tree.Type != "doc" || tree.Validate() != nil || !HoldsCandidate(tree) {
		return nil, nil
	}
	var s *documentSpeller
	if q != nil {
		searched, err := q.settled(tree, spanCells)
		if err != nil {
			return nil, err
		}
		s = searched.speller
	} else {
		var err error
		if s, err = spellDocument(tree, spanCells, false); err != nil {
			return nil, err
		}
	}
	rungs := &spellRungs{}
	for index, b := range s.blocks {
		if b != nil {
			b.addRungs(rungs, index, true)
		}
	}
	return rungs, nil
}

// HoldsCandidate reports whether doc holds a node of the five writers that a render may write
// otherwise than as it stands (ladderNodes): a front-matter node, an HTML node, a code span holding
// a line break or a run of two backticks (which its first choice's delimiter, three, would open a
// fence with at a line start), a title holding a line break, an image's link title with no link to
// write it on (unlinkedTitle), or a language that holds whitespace, a backslash or an ampersand or
// opens with a tilde (languageCandidate). A tree holding none renders once and reads nothing back.
func HoldsCandidate(doc *Node) bool {
	held, read := false, 0
	Walk(doc, func(node *Node) bool {
		var reach int
		held, reach = nodeIsCandidate(node)
		read += reach
		return !held
	})
	spellScanWork.Add(uint64(read))
	return held
}

// nodeIsCandidate reports whether node is one HoldsCandidate looks for, and the bytes of its text
// and attributes it read to tell, each whole.
func nodeIsCandidate(node *Node) (bool, int) {
	switch node.Type {
	case "frontmatter", "html":
		return true, 0
	case "code_block":
		language := attrsOf[CodeBlockAttrs](node.Attrs.Core).Language.Value()
		return languageCandidate(language), len(language)
	case "image":
		image := attrsOf[ImageAttrs](node.Attrs.Core)
		title, linkTitle := image.Title.Value(), image.LinkTitle.Value()
		return holdsLineBreak(title) || holdsLineBreak(linkTitle) || unlinkedTitle(image), len(title) + len(linkTitle)
	case "text":
		read := 0
		if HasMark(node, "inlineCode") {
			if read = 2 * len(node.Text); holdsLineBreak(node.Text) || strings.Contains(node.Text, "``") {
				return true, read
			}
		}
		_, titles, titled := linkTitled(node, holdsLineBreak)
		return titled, read + titles
	}
	return false, 0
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
	mark, _, titled := linkTitled(node, holdsLineFeed)
	return mark, titled
}
