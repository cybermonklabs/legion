package pmdoc

// Text is a text with its origin, the grammar it is read in, which travels with it from the code
// that makes it to every reader: a reader never decides a text's grammar again, and outside this
// package a Text gets its markdown only from a constructor that names its origin. The origins are
// request input (InputText), unstamped text the server writes itself (ServerText), the flat text of
// a document's block (FlatText), renderer-written text in the grammar its render names
// (RenderedText), and a stored version's text under its stamp (StoredText). Whether a text holds a
// formula is a test of its tree, never of this origin: a build that creates math writes every line
// in the math grammar.
//
// The zero Text has no origin. It holds no markdown, so it has no tree, and every reader that takes
// a Text reads nothing for it; asking it for its grammar panics, since no origin can be read.
type Text struct {
	markdown string
	origin   textOrigin
	math     bool
	cut      bool
}

// textOrigin is where a Text's markdown came from; its zero value is no origin.
type textOrigin uint8

const (
	noOrigin textOrigin = iota
	inputOrigin
	serverOrigin
	flatOrigin
	renderedOrigin
)

// InputText is markdown a request sent with no stamp - a comment's or a message's body, an ask's
// question or answer an API request wrote, a title, a reason - read in this build's input grammar
// (DisplayGrammarNow), the one the request that wrote it was read in.
func InputText(markdown string) Text {
	return Text{markdown: markdown, origin: inputOrigin}
}

// ServerText is unstamped markdown the server or a catalogue it holds writes itself, no request's
// and no block's flat text - a component note's prose, a lens kind's words, a catalogue constraint,
// a converted premortem's text, a result's observed text it derives from CI, the prefix of an
// approval question - read, as no stamp says otherwise, in this build's input grammar.
func ServerText(markdown string) Text {
	return Text{markdown: markdown, origin: serverOrigin}
}

// FlatText is the flat text of a document's block (TextContent), which a block ask's row stores as
// its question and options, and every copy of such a text: its Markdown escapes are gone, so no
// grammar can tell a dollar written `\$` from one that opens a formula, and it reads in the base
// grammar on every build (DisplayFlatTextGrammar).
func FlatText(markdown string) Text {
	return Text{markdown: markdown, origin: flatOrigin}
}

// RenderedText is renderer-written markdown in the grammar its render names: math says whether that
// render wrote the math grammar (WritesMath, Layout.WritesMath, a kept source's or a snapshot's
// recorded grammar) (DisplayRenderingGrammar).
func RenderedText(markdown string, math bool) Text {
	return Text{markdown: markdown, origin: renderedOrigin, math: math}
}

// StoredText is a stored version's markdown, or a slice of it, under stamp, the version's
// renderer_version (nil where no renderer stamped it): a rendering in the grammar the stamp reads
// in (StampReadsMath).
func StoredText(markdown string, stamp *int) Text {
	return RenderedText(markdown, StampReadsMath(stamp))
}

// Markdown is the text's markdown.
func (t Text) Markdown() string {
	return t.markdown
}

// Cut is t read as a head or a window of the text it was cut from, which never draws part of a
// formula (DisplayGrammar.Cut).
func (t Text) Cut() Text {
	t.cut = true
	return t
}

// Piece is t read as a piece of the text it was cut from rather than as a whole text: a U+FEFF it
// starts with is the character it is there, not a byte order mark (PieceMarkdown).
func (t Text) Piece() Text {
	t.markdown = PieceMarkdown(t.markdown)
	return t
}

// WithStandInDefinitions is t with a stand-in definition of each label after its markdown
// (WithStandInDefinitions), in the label spelling of the grammar t is read in, and its origin kept:
// a block's text cut out of a document that defines labels outside the block reads their calls as
// that document does.
func (t Text) WithStandInDefinitions(labels []string) Text {
	t.markdown = WithStandInDefinitions(t.markdown, labels, t.RenderingRead().ReadsMath())
	return t
}

// Joined is t followed by more, read in t's origin: a run of pieces that read alike in t's grammar,
// drawn as the one text the run is.
func (t Text) Joined(more string) Text {
	t.markdown += more
	return t
}

// RenderingRead is how t reads back as a whole text, for a parse or a comparison: request input
// and the server's own unstamped text in this build's input grammar (the zero RenderingRead), the
// flat text of a document's block as a rendering of the base grammar (FlatTextRead), and a
// rendering in its own grammar. It carries no cut; a display read takes Grammar, which does.
func (t Text) RenderingRead() RenderingRead {
	switch t.origin {
	case inputOrigin, serverOrigin:
		return RenderingRead{}
	case flatOrigin:
		return FlatTextRead()
	case renderedOrigin:
		return RenderingRead{Rendered: true, Math: t.math}
	}
	panic("pmdoc: a Text with no origin was read; make it with InputText, ServerText, FlatText, RenderedText or StoredText")
}

// Grammar is the grammar t draws a display tree in (RenderingRead.Grammar), as a cut where t is one.
func (t Text) Grammar() DisplayGrammar {
	grammar := t.RenderingRead().Grammar()
	if t.cut {
		return grammar.Cut()
	}
	return grammar
}

// LineFeeds is t's markdown as its display read reads its line endings (DisplayGrammar.LineFeeds),
// the form a write stores a text a reader is shown in. An empty text, the zero Text among them, is
// answered as it is.
func (t Text) LineFeeds() (string, error) {
	if t.markdown == "" {
		return "", nil
	}
	return t.Grammar().LineFeeds(t.markdown)
}
