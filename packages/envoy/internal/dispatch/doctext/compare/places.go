package compare

import (
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type placeForm struct {
	name, reason string
	holds        func(markdown string, server, editor pmdoc.SourceBlock) bool
}

var placeForms = []placeForm{
	{
		name:   "an end before the last empty lines or link definitions of a quote, a list or an item",
		reason: "the server's Go copy ends such a block behind its last words, and the editor's code behind its last line",
		holds: func(markdown string, server, editor pmdoc.SourceBlock) bool {
			return slices.Contains([]string{"blockquote", "bullet_list", "ordered_list", "list_item"}, server.Type) &&
				0 <= server.To && server.To < editor.To && allLines(markdown[server.To:editor.To], func(line string) bool {
				return holdsNoWords(line) || definition.MatchString(line)
			})
		},
	},
	{
		name:   "an end behind the empty last lines of a code block or a footnote",
		reason: "the server's Go copy counts empty lines below such a block as its own, and the editor's code ends it at its last line",
		holds: func(markdown string, server, editor pmdoc.SourceBlock) bool {
			return slices.Contains([]string{"code_block", "footnote_definition"}, server.Type) &&
				0 <= editor.To && editor.To < server.To && allLines(markdown[editor.To:server.To], holdsNoWords)
		},
	},
}

func placeFormsIn(markdown string, server, editor []pmdoc.SourceBlock) (named []string, same bool) {
	if len(server) != len(editor) || (server == nil) != (editor == nil) {
		return nil, false
	}
	for index, block := range server {
		other := editor[index]
		if samePlace(block, other) {
			continue
		}
		withItsEnd := other
		withItsEnd.To = block.To
		form := slices.IndexFunc(placeForms, func(form placeForm) bool { return form.holds(markdown, block, other) })
		if form < 0 || !samePlace(block, withItsEnd) {
			return nil, false
		}
		if name := placeForms[form].name; !slices.Contains(named, name) {
			named = append(named, name)
		}
	}
	return named, true
}

func samePlace(a, b pmdoc.SourceBlock) bool {
	if a.Typed == nil || b.Typed == nil {
		return a == b
	}
	typed, other := *a.Typed, *b.Typed
	a.Typed, b.Typed = nil, nil
	return a == b && typed.From == other.From && typed.To == other.To && maps.Equal(attributesOf(typed), attributesOf(other))
}

func attributesOf(typed pmdoc.TypedSource) map[string]string {
	values := map[string]string{}
	for _, attribute := range typed.Attributes {
		values[attribute.Name] = attribute.Value
	}
	return values
}

func allLines(text string, holds func(line string) bool) bool {
	return !slices.ContainsFunc(strings.FieldsFunc(text, func(sign rune) bool { return sign == '\n' || sign == '\r' }),
		func(line string) bool { return !holds(line) })
}

func holdsNoWords(line string) bool { return strings.Trim(line, " \t>") == "" }
