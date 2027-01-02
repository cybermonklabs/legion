package compare_test

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/doctext/compare"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var (
	quotedWords = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)
	anyNumber   = regexp.MustCompile(`[0-9]+`)
)

const betweenCopies = "; the editor: "

func causeOf(fault compare.Fault) string {
	server, editor, _ := strings.Cut(fault.Detail, betweenCopies)
	switch fault.Kind {
	case compare.AnotherPlace:
		return string(fault.Kind) + ": " + otherPlace(server, editor)
	case compare.AnotherOffset, compare.OtherWords, compare.AnotherStart, compare.AnotherCode, compare.AnotherQuestion:
		return string(fault.Kind)
	}
	shape := anyNumber.ReplaceAllString(quotedWords.ReplaceAllString(fault.Detail, "…"), "0")
	return string(fault.Kind) + ": " + cut(shape, 260)
}

func otherPlace(server, editor string) string {
	var given, other []pmdoc.SourceBlock
	if json.Unmarshal([]byte(server), &given) != nil || json.Unmarshal([]byte(editor), &other) != nil {
		return "no list"
	}
	if (given == nil) != (other == nil) {
		return fmt.Sprintf("no list from one copy: %t, the editor %t", given == nil, other == nil)
	}
	for index, block := range given {
		found := slices.IndexFunc(other, func(one pmdoc.SourceBlock) bool { return one.Path == block.Path })
		switch {
		case found < 0:
			return "only the server lists " + block.Type
		case other[found].Type != block.Type:
			return block.Type + " for " + other[found].Type
		case other[found].From != block.From && other[found].To != block.To:
			return fmt.Sprintf("both ends of %s: empty %t, no byte %t", block.Type, block.From == block.To, other[found].From < 0)
		case other[found].From != block.From:
			return "the start of " + block.Type
		case other[found].To != block.To:
			return fmt.Sprintf("the end of %s: further %t", block.Type, other[found].To > block.To)
		case found != index:
			return "another order"
		case other[found].SavedID != block.SavedID || (other[found].Typed == nil) != (block.Typed == nil):
			return "the id or the attributes of " + block.Type
		}
	}
	if len(other) > len(given) {
		return "only the editor lists " + other[len(given)].Type
	}
	return "the attributes of a typed block"
}
