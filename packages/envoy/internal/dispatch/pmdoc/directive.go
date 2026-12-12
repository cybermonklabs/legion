package pmdoc

import (
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

// colonRun is how many colons open line.
func colonRun[Line string | []byte](line Line) int {
	count := 0
	for count < len(line) && line[count] == ':' {
		count++
	}
	return count
}

// ParseTypedDirectiveOpen reads one line as the opening line of a typed block, as the parser reads
// a typed block's opening line: its name and its attributes, with the block's id under
// BlockIDAttr whichever way the line writes it (`#id` or `id="…"`, TypedBlockIDAttribute). ok is
// false for a line that opens none, the whole line refused where its attributes are. The line is
// passed past its indentation and its containers' markers and without its line ending. It reads
// the parser's syntax tree before any schema step: a name or a value the block schema does not
// declare is still read, and the document parse judges it.
func ParseTypedDirectiveOpen(line string) (string, BlockValues, bool) {
	colons := colonRun(line)
	if colons < 3 || strings.ContainsAny(line, "\n\r") {
		return "", nil, false
	}
	markdown := line + "\n" + strings.Repeat(":", colons) + "\n"
	policy := serverRead
	policy.TypedBlocks = mdengine.TypedBlocksNone
	policy.SyntaxOnly = true
	_, result, err := engineRead(markdown, policy, true)
	if err != nil || result.Syntax == nil || len(result.Syntax.Children) != 1 {
		return "", nil, false
	}
	directive := result.Syntax.Children[0]
	if directive.Type != "containerDirective" || directive.From != 0 || directive.Name == nil || !directive.TypedOpening {
		return "", nil, false
	}
	return *directive.Name, openerValues(directive.Attributes), true
}

// TypedBlockIDAttribute is how the editor's serializer writes a typed block's id on the block's
// opening line: `#id`, or `id="…"` where the shortcut cannot hold it, each value quoted and escaped
// by the serializer's directive handler (engineWriteAttributes). A browser's update can give a
// block any id (storedBlockID), and an ask row or anchor keyed on it finds the block by it only
// while its markdown reads it back. An engine failure panics rather than returning a partial id.
func TypedBlockIDAttribute(id string) string {
	written, err := engineWriteAttributes("", []writtenAttribute{{Name: "id", Value: id}})
	if err != nil {
		panic(err)
	}
	return written
}

func directiveName(name string) bool {
	if name == "" {
		return false
	}
	for _, char := range name {
		if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '_' || char == '-') {
			return false
		}
	}
	return true
}

// jsWhitespace reports whether JavaScript's String.prototype.trim / trimStart takes char off: the
// ECMAScript WhiteSpace and LineTerminator code points. Go's unicode.IsSpace is a different set:
// it takes U+0085, which trim keeps, and leaves U+FEFF, which trim takes.
func jsWhitespace(char rune) bool {
	switch char {
	case '\t', '\n', '\v', '\f', '\r', '\ufeff', '\u2028', '\u2029':
		return true
	}
	return unicode.Is(unicode.Zs, char)
}
