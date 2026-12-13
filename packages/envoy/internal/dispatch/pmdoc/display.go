package pmdoc

import "strings"

// DisplayMode is which of a stored text's three readings for display ReadForDisplay makes: a
// document as it stands now, a past version of one, or the body of a comment, a message or a
// reply. The three read one text into different trees, so the mode is part of every key a tree
// is kept under (displayCacheKey, texttrees).
type DisplayMode int

const (
	// DisplayLatest is the reading of a document as it stands now: every attribute the schema
	// marks `server` takes its default (StripServerOwnedAttrs), since outside a document no
	// server wrote them, so a body's `:::ask{state="answered"}` reads as the open decision its
	// author wrote. The engine's read-only reading drops the same attributes.
	DisplayLatest DisplayMode = iota
	// DisplayVersion is the reading of a past version's text, and of the baseline a change mark
	// is drawn against: the attributes the server wrote into that text are kept, since an answer
	// a version recorded is part of what that version said.
	DisplayVersion
	// DisplayBody is the reading of a comment's, a message's (a broadcast is a message) or a
	// reply's body: DisplayLatest, and then every HTML comment in the tree's raw HTML is dropped,
	// as the browser drops it when it parses a body itself (the engine's `rawHtml: 'text'`
	// policy, proof-editor's raw-html.ts). A body's author writes what they like, and an agent's
	// body ends in a `<!-- legion: … -->` footer GitHub draws as nothing, so a reader of the tree
	// the server sent must not be shown it either. A document is never read in this mode: it
	// keeps an HTML comment byte for byte and writes it back as it was written, so DisplayLatest,
	// which serves documents too, keeps the comment's node.
	DisplayBody
)

// ReadForDisplay reads markdown as the tree a reader is shown, through the editor's engine with
// mode's policy (displayPolicy), and never refuses: a document the writer would not store is still
// a document somebody has to read. A typed block the block schema refuses, one whose content
// breaks its content rule, and a container directive of a name the schema does not know are drawn
// in place as their literal fence lines, the content between them read as the markdown it is; a
// leaf directive, a text directive and a Pandoc fenced div are paragraph text. A read the engine
// cannot answer is the text's literal characters (literalDocument). No block id is minted: a block
// carries the id its markdown names and no other (readForDisplay says why).
//
// A U+FEFF the text starts with, a byte order mark, is dropped before anything else is read, as
// the browser's reader drops it (micromark's preprocess) and Parse does, so a text that starts
// with it is shown exactly as the same text without it: front matter behind it is front matter,
// and its first line opens the block it would open at the text's start; a second U+FEFF after it
// is text.
func ReadForDisplay(markdown string, mode DisplayMode) *Node {
	return readForDisplay(markdown, mode, false, false).doc
}

// displayModeSteps is doc, a tree the display read drew in mode, rewritten in place by the steps
// mode adds: every mode but DisplayVersion strips the server-owned attributes
// (StripServerOwnedAttrs), and DisplayBody reads raw HTML as a body shows it (readAsBody).
func displayModeSteps(doc *Node, mode DisplayMode) *Node {
	if mode != DisplayVersion {
		StripServerOwnedAttrs(doc)
	}
	if mode == DisplayBody {
		readAsBody(doc)
	}
	return doc
}

// textRange is the bytes [start, stop) of a text: a place of a text's display read
// (displayPlaces).
type textRange struct{ start, stop int }

// literalDocument is markdown read as nothing but its own text: one paragraph of literal text per
// part between blank lines. It answers a read the engine cannot answer without reading the
// markdown again.
func literalDocument(markdown string) *Node {
	doc := &Node{Type: "doc"}
	for _, part := range displayParts(markdown) {
		doc.Children = append(doc.Children, &Node{Type: "paragraph", Children: displayLiteral(part)})
	}
	if len(doc.Children) == 0 {
		doc.Children = []*Node{{Type: "paragraph"}}
	}
	return doc
}

func displayParts(text string) []string {
	var parts []string
	for rest := text; rest != ""; {
		line, tail, _ := strings.Cut(rest, "\n")
		rest = tail
		if strings.Trim(line, " \t\r") == "" {
			continue
		}
		part := strings.Builder{}
		part.WriteString(line)
		for rest != "" {
			line, tail, _ = strings.Cut(rest, "\n")
			if strings.Trim(line, " \t\r") == "" {
				break
			}
			rest = tail
			part.WriteByte('\n')
			part.WriteString(line)
		}
		parts = append(parts, part.String())
	}
	return parts
}

// displayLiteral preserves each line and draws a hard break between lines.
func displayLiteral(text string) []*Node {
	lines := strings.Split(text, "\n")
	room := len(lines) - 1
	for _, line := range lines {
		if line != "" {
			room++
		}
	}
	children := make([]*Node, 0, room)
	for index, line := range lines {
		if index > 0 {
			children = append(children, &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}})
		}
		if line != "" {
			children = append(children, &Node{Type: "text", Text: line})
		}
	}
	return children
}
