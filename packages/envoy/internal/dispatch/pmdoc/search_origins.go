package pmdoc

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark/ast"
)

// SearchWindowChars is how many characters of a hit's text, from WindowStart, the search
// statement selects as the window its headline is cut from (api's searchPageAndTailReading).
// The origins read the same window back out of the source, so both take this one width.
const SearchWindowChars = 4000

// SearchSource is the source selected by the search statement alongside its normalized window.
// WindowStart is PostgreSQL's one-based character position, not a Go byte offset. Pieces are
// independently authored fields, including joining spaces, whose concatenation is Text. A
// document has one piece; an ask has question, label, description, answer and selected pieces.
// None of these values are stored in a display tree or its cache.
type SearchSource struct {
	Text        string
	WindowStart int
	Pieces      []string
}

type htmlSourceSpan struct {
	textRange
	form bool
}

// htmlSourceRead is an optional side collector on the existing display driver. It observes
// goldmark's original parent relations before drawing, then only the atoms the driver actually
// converts. It changes neither the parse nor a Node. Ordinary display reads do not construct it.
type htmlSourceRead struct {
	body       int
	qualify    bool
	candidates map[*ast.RawHTML]bool
	comments   []htmlSourceSpan
	// noTree says the display read drew the text as literal text (readForDisplay), which holds no
	// comment and, where its line endings could not be read, no line-fed text to map back.
	noTree bool
}

func (read *htmlSourceRead) spans(body int, _ []textRange) { read.body = body }

func (read *htmlSourceRead) parsed(root ast.Node, source []byte, _ int) {
	if !read.qualify {
		return
	}
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		html, ok := node.(*ast.RawHTML)
		if !entering || !ok || insideImage(html) || segmentsText(html.Segments, source) != TaskFormComment {
			return ast.WalkContinue, nil
		}
		if taskFormFirstParagraph(html) != nil {
			if read.candidates == nil {
				read.candidates = make(map[*ast.RawHTML]bool)
			}
			read.candidates[html] = true
		}
		return ast.WalkContinue, nil
	})
}

func (read *htmlSourceRead) drawn(root ast.Node, source []byte, offset int) {
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		span := htmlSourceSpan{textRange: textRange{-1, -1}}
		switch html := node.(type) {
		case *ast.RawHTML:
			if insideImage(html) || segmentsText(html.Segments, source) != TaskFormComment {
				return ast.WalkContinue, nil
			}
			span.start = html.Segments.At(0).Start
			span.stop = html.Segments.At(html.Segments.Len() - 1).Stop
			span.form = read.candidates[html]
		case *displayHTML:
			if html.value != TaskFormComment {
				return ast.WalkSkipChildren, nil
			}
			span.start = html.Pos()
			for span.start >= 0 && span.start < len(source) && (source[span.start] == ' ' || source[span.start] == '\t') {
				span.start++
			}
			span.stop = span.start + len(TaskFormComment)
		default:
			return ast.WalkContinue, nil
		}
		// A segmented atom can be untraceable; never join its source gaps into a comment.
		if span.start < 0 || span.stop > len(source) || span.stop-span.start != len(TaskFormComment) || string(source[span.start:span.stop]) != TaskFormComment {
			span.start, span.stop, span.form = -1, -1, false
		} else {
			span.start += read.body + offset
			span.stop += read.body + offset
		}
		read.comments = append(read.comments, span)
		return ast.WalkSkipChildren, nil
	})
}

func (read *htmlSourceRead) literal() { read.comments, read.noTree = nil, true }

// htmlNodeSpans associates the collector with converted nodes before highlighting. The converted
// paragraph, not a second inline parse, decides sole-content status. A highlight-created HTML
// run has no entry and is therefore untraceable, but still counts in the final ordinal walk.
func htmlNodeSpans(tree *Node, spans []htmlSourceSpan) (map[*Node]htmlSourceSpan, error) {
	var placed map[*Node]htmlSourceSpan
	index := 0
	var visit func(*Node, *Node)
	visit = func(node, parent *Node) {
		if node.Type == "html" && attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value() == TaskFormComment {
			if index < len(spans) {
				span := spans[index]
				span.form = span.form && parent != nil && parent.Type == "paragraph" && len(parent.Children) == 1
				if placed == nil {
					placed = make(map[*Node]htmlSourceSpan)
				}
				placed[node] = span
			}
			index++
		}
		for _, child := range node.Children {
			visit(child, node)
		}
	}
	visit(tree, nil)
	if index != len(spans) {
		return nil, fmt.Errorf("search snippet origin: display collected %d comment spans for %d html nodes", len(spans), index)
	}
	return placed, nil
}

// DisplaySearchSnippetJSON returns exactly DisplaySnippetJSON's tree plus eligible ordinals among
// only its exact TaskFormComment HTML nodes. It parses the actual snippet once, in grammar cut as
// a snippet is, and each needed authored piece once per hit, in grammar itself, the grammar of the
// text the piece is. It never reconstructs task context from the cut's list shape.
func DisplaySearchSnippetJSON(cut SearchCut, window, start, stop string, mode DisplayMode, grammar DisplayGrammar, source SearchSource) (json.RawMessage, []int, error) {
	if mode == DisplayBody || source.Text == "" || !strings.Contains(cut.Markdown, TaskFormComment) {
		return DisplaySnippetJSON(cut.Markdown, start, stop, mode, grammar), nil, nil
	}
	read := htmlSourceRead{}
	doc, lineFed := readForDisplay(cut.Markdown, mode, grammar.Cut(), &read)
	tree := displayModeSteps(doc, mode)
	placed, err := htmlNodeSpans(tree, read.comments)
	if err != nil {
		return nil, nil, err
	}
	highlightSnippet(tree, start, stop, false)
	var origins *searchOrigins
	var eligible []int
	ordinal := 0
	var back []int
	var mark int
	if !read.noTree {
		back, mark = offsetsBack(cut.Markdown, lineFed)
	}
	pieces := cut.sourcePieces()
	Walk(tree, func(node *Node) bool {
		if node.Type != "html" || attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value() != TaskFormComment {
			return true
		}
		current := ordinal
		ordinal++
		span, ok := placed[node]
		if !ok || span.start < 0 || err != nil {
			return true
		}
		if back != nil {
			span.start, span.stop = back[span.start], back[span.stop]
		} else {
			span.start, span.stop = span.start+mark, span.stop+mark
		}
		at, ok := contiguousSource(pieces, span.start, span.stop)
		if !ok {
			return true
		}
		if at < 0 || at+len(TaskFormComment) > len(window) || window[at:at+len(TaskFormComment)] != TaskFormComment {
			err = fmt.Errorf("search snippet origin: placed comment does not reconstruct the SQL window")
			return true
		}
		if origins == nil {
			origins, err = newSearchOrigins(window, source, grammar)
			if err != nil {
				return true
			}
		}
		var form bool
		form, err = origins.form(at)
		if form {
			eligible = append(eligible, current)
		}
		return true
	})
	if err != nil {
		return nil, nil, err
	}
	encoded, err := json.Marshal(tree.toDisplayJSON())
	if err != nil {
		return nil, nil, fmt.Errorf("encode search snippet origin tree: %w", err)
	}
	return encoded, eligible, nil
}

func contiguousSource(pieces []sourcePiece, from, to int) (int, bool) {
	index, _ := slices.BinarySearchFunc(pieces, from, func(piece sourcePiece, offset int) int {
		if piece.to <= offset {
			return -1
		}
		return 1
	})
	if index < len(pieces) {
		piece := pieces[index]
		if piece.from <= from && to <= piece.to {
			return piece.at + from - piece.from, true
		}
	}
	return 0, false
}

type searchOriginPiece struct {
	from, to int
	read     bool
	forms    map[int]bool
}

type searchOrigins struct {
	source SearchSource
	// grammar is the grammar each authored piece is read in: the grammar of the text the hit is,
	// unless grammars names each piece's own (DisplaySearchPiecesJSON).
	grammar     DisplayGrammar
	grammars    []DisplayGrammar
	windowStart int
	alignment   []sourcePiece
	pieces      []searchOriginPiece
}

func runeByteAt(text string, character int) (int, bool) {
	if character < 0 {
		return 0, false
	}
	at := 0
	for ; character > 0 && at < len(text); character-- {
		_, width := utf8.DecodeRuneInString(text[at:])
		at += width
	}
	return at, character == 0
}

func newSearchOrigins(window string, source SearchSource, grammar DisplayGrammar) (*searchOrigins, error) {
	start, ok := runeByteAt(source.Text, source.WindowStart-1)
	if !ok {
		return nil, fmt.Errorf("search snippet origin: invalid PostgreSQL character start %d", source.WindowStart)
	}
	// The window is the bounded one, SearchWindowChars from start, or the whole text from start
	// where the statement keeps the whole source for a reading that may hold math (api's
	// searchSnippetSourceSQL). It is matched against the bounded text first, so a space search_text
	// inserted at the bounded window's end is not taken for a space of the source after it, and
	// then against the whole text.
	bounded, _ := runeByteAt(source.Text[start:], SearchWindowChars)
	raw := source.Text[start:]
	origins := &searchOrigins{source: source, grammar: grammar, windowStart: start}
	alignment, err := alignedWindow(window, raw[:bounded])
	if err != nil {
		if alignment, err = alignedWindow(window, raw); err != nil {
			return nil, err
		}
	}
	origins.alignment = alignment
	texts := source.Pieces
	if texts == nil {
		origins.pieces = []searchOriginPiece{{to: len(source.Text)}}
		return origins, nil
	}
	origins.pieces = make([]searchOriginPiece, 0, len(texts))
	at := 0
	for _, text := range texts {
		if at+len(text) > len(source.Text) || source.Text[at:at+len(text)] != text {
			return nil, fmt.Errorf("search snippet origin: authored pieces do not reconstruct the statement's source")
		}
		origins.pieces = append(origins.pieces, searchOriginPiece{from: at, to: at + len(text)})
		at += len(text)
	}
	if at != len(source.Text) {
		return nil, fmt.Errorf("search snippet origin: authored pieces leave source bytes over")
	}
	return origins, nil
}

// alignedWindow is where the bytes of window, search_text's reading of raw, came from in raw:
// search_text inserts spaces only, so the bytes of raw are matched in order and each run of bytes
// that came from raw is recorded, and an unmatched space maps nowhere. A window that holds a byte
// raw does not, or that leaves a byte of raw unmatched, is no reading of raw.
func alignedWindow(window, raw string) ([]sourcePiece, error) {
	var alignment []sourcePiece
	rawAt, run, rawRun := 0, 0, 0
	for at := range len(window) {
		if rawAt < len(raw) && window[at] == raw[rawAt] {
			rawAt++
			continue
		}
		if window[at] != ' ' {
			return nil, fmt.Errorf("search snippet origin: normalized SQL window is not an insertion-only reading at byte %d", at)
		}
		alignment = appendPiece(alignment, run, at, rawRun)
		run, rawRun = at+1, rawAt
	}
	if rawAt != len(raw) {
		return nil, fmt.Errorf("search snippet origin: normalized SQL window lost source bytes")
	}
	return appendPiece(alignment, run, len(window), rawRun), nil
}

func (origins *searchOrigins) form(at int) (bool, error) {
	rawAt, ok := contiguousSource(origins.alignment, at, at+len(TaskFormComment))
	if !ok {
		return false, nil
	}
	fullAt := origins.windowStart + rawAt
	for index := range origins.pieces {
		piece := &origins.pieces[index]
		if fullAt < piece.from || fullAt+len(TaskFormComment) > piece.to {
			continue
		}
		if !piece.read {
			piece.read = true
			text := origins.source.Text
			if origins.source.Pieces != nil {
				text = origins.source.Pieces[index]
			}
			read := htmlSourceRead{qualify: true}
			grammar := origins.grammar
			if origins.grammars != nil {
				grammar = origins.grammars[index]
			}
			doc, lineFed := readForDisplay(text, DisplayLatest, grammar, &read)
			tree := displayModeSteps(doc, DisplayLatest)
			placed, err := htmlNodeSpans(tree, read.comments)
			if err != nil {
				return false, err
			}
			if read.noTree {
				return false, nil
			}
			back, mark := offsetsBack(text, lineFed)
			for _, span := range placed {
				if span.form && span.start >= 0 {
					if piece.forms == nil {
						piece.forms = make(map[int]bool)
					}
					position := span.start + mark
					if back != nil {
						position = back[span.start]
					}
					piece.forms[position] = true
				}
			}
		}
		return piece.forms[fullAt-piece.from], nil
	}
	// The comment crosses authored fields. Joining them cannot create an occurrence.
	return false, nil
}
