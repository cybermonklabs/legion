package mentions

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// headNode is a node of the editor's document as its ProseMirror JSON writes it, the part a
// written head reads and changes: an inline node's text, marks and attributes, and a block's
// children.
type headNode struct {
	Type    string         `json:"type"`
	Attrs   map[string]any `json:"attrs,omitempty"`
	Content []headNode     `json:"content,omitempty"`
	Text    string         `json:"text,omitempty"`
	Marks   []headMark     `json:"marks,omitempty"`
}

type headMark struct {
	Type  string         `json:"type"`
	Attrs map[string]any `json:"attrs,omitempty"`
}

// writtenHead is the editor's writer's writing of the longest start of the inline content source
// writes - a link or a picture - whose writing holds at most room runes: source read
// into its paragraph (text.ReadDocument), the paragraph cut at a place between two characters (a
// picture's caption cut as its text), and written (text.WriteDocument), its marks and its address
// kept. It is false where nothing of it fits. The dashboard's serializedHead (`head-refs.ts`)
// writes a head the same way.
//
// A cut of a link's words never splits a reference its words write, and never ends in whitespace,
// which the writer would write otherwise. A cut whose words alone hold more than room runes is not
// written: no writing of words is shorter than they are.
func writtenHead(source string, room int) (string, bool, error) {
	raw, err := text.ReadDocument(source)
	if err != nil {
		return "", false, err
	}
	var doc headNode
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", false, fmt.Errorf("mentions: decode the Markdown engine's tree: %w", err)
	}
	if len(doc.Content) == 0 || doc.Content[0].Type != "paragraph" || len(doc.Content[0].Content) == 0 {
		return "", false, nil
	}
	paragraph := doc.Content[0]
	if len(paragraph.Content) == 1 && paragraph.Content[0].Type == "image" {
		return writtenCaption(paragraph, room)
	}
	var references [][2]int
	if slices.ContainsFunc(paragraph.Content[0].Marks, func(mark headMark) bool { return mark.Type == "link" }) {
		references = textReferences(textContent(paragraph.Content))
	}
	for size := min(contentSize(paragraph.Content)-1, 2*room); size > 0; size-- {
		shortened, whole := cutContent(paragraph.Content, size)
		if !whole {
			continue
		}
		words := textContent(shortened)
		if strings.TrimRightFunc(words, isWhitespace) != words || utf8.RuneCountInString(words) > room {
			continue
		}
		at := len(words)
		if slices.ContainsFunc(references, func(reference [2]int) bool {
			return reference[0] < at && at < reference[1]
		}) {
			continue
		}
		paragraph.Content = shortened
		written, err := writtenParagraph(paragraph, 0)
		if err != nil {
			return "", false, err
		}
		if utf8.RuneCountInString(written) <= room {
			return written, true, nil
		}
	}
	return "", false, nil
}

// writtenCaption is writtenHead of a paragraph holding one picture: the picture with the longest
// start of its caption whose writing holds at most room runes.
func writtenCaption(paragraph headNode, room int) (string, bool, error) {
	picture := paragraph.Content[0]
	alt, _ := picture.Attrs["alt"].(string)
	caption := []rune(alt)
	for size := min(len(caption)-1, room); size > 0; size-- {
		attrs := make(map[string]any, len(picture.Attrs))
		for key, value := range picture.Attrs {
			attrs[key] = value
		}
		attrs["alt"] = string(caption[:size])
		shortened := picture
		shortened.Attrs = attrs
		paragraph.Content = []headNode{shortened}
		written, err := writtenParagraph(paragraph, 0)
		if err != nil {
			return "", false, err
		}
		if utf8.RuneCountInString(written) <= room {
			return written, true, nil
		}
	}
	return "", false, nil
}

// writtenParagraph is what the editor's writer writes for a document of paragraph alone, less the
// line endings it ends with.
func writtenParagraph(paragraph headNode, codeFenceWidth int) (string, error) {
	raw, err := json.Marshal(headNode{Type: "doc", Content: []headNode{paragraph}})
	if err != nil {
		return "", err
	}
	written, err := text.WriteDocumentWithCodeFence(raw, codeFenceWidth)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(written, "\n"), nil
}

// contentSize is the size of inline content as ProseMirror counts it: a text's UTF-16 code units,
// and one for each inline leaf.
func contentSize(content []headNode) int {
	size := 0
	for _, node := range content {
		size += nodeSize(node)
	}
	return size
}

func nodeSize(node headNode) int {
	if node.Type == "text" {
		return len(utf16.Encode([]rune(node.Text)))
	}
	return 1
}

// cutContent is inline content up to size as ProseMirror counts it, each node kept with its marks
// and attributes, and false where size falls between the two halves of a character outside the
// Basic Multilingual Plane.
func cutContent(content []headNode, size int) ([]headNode, bool) {
	var kept []headNode
	at := 0
	for _, node := range content {
		if at >= size {
			break
		}
		length := nodeSize(node)
		if at+length <= size {
			kept = append(kept, node)
			at += length
			continue
		}
		units := utf16.Encode([]rune(node.Text))[:size-at]
		if last := units[len(units)-1]; utf16.IsSurrogate(rune(last)) && last < 0xdc00 {
			return nil, false
		}
		node.Text = string(utf16.Decode(units))
		kept = append(kept, node)
		break
	}
	return kept, true
}

// textContent is the characters inline content holds: its texts', in order.
func textContent(content []headNode) string {
	var words strings.Builder
	for _, node := range content {
		words.WriteString(node.Text)
	}
	return words.String()
}

// textReferences is where each reference words, a link's characters, writes stands in them, as
// Mentions reads a text: each reference span cut as a span is (text.SpanReference), and each bare
// key and `#id`.
func textReferences(words string) [][2]int {
	spans := text.ReferenceSpans(words)
	var references [][2]int
	for _, span := range spans {
		if raw := text.SpanReference(words, span[0], span[1], text.Syntax{}); raw != "" {
			references = append(references, [2]int{span[0], span[0] + len(raw)})
		}
	}
	candidates, _, _ := bareCandidates(words, spans)
	for _, candidate := range candidates {
		end := candidate.offset + len(candidate.key)
		if candidate.key == "" {
			end = candidate.offset + 1 + len(candidate.id)
		}
		references = append(references, [2]int{candidate.offset, end})
	}
	return references
}

// isWhitespace is the whitespace JavaScript's trimEnd drops, which the dashboard's copy reads: a
// cut that ends in it is never written.
func isWhitespace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}
