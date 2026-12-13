package pmdoc

import (
	"fmt"
	"testing"
)

func TestZZWriteProbe(t *testing.T) {
	for _, row := range []struct{ name, md string }{
		{"top", "    code\n- -\n\n  text\n"},
		{"top-ordered-inner", "    code\n- 2.\n\n  text\n"},
		{"quote", ">     code\n> - -\n>\n>   text\n"},
		{"bullet-item", "- a\n\n      code\n  - -\n\n    text\n"},
		{"ordered-item", "1. a\n\n       code\n   - -\n\n     text\n"},
		{"ordered-item-quote", "1. a\n\n       code\n   > - -\n   >\n   >   text\n"},
		{"footnote", "x[^f]\n\n[^f]: a\n\n        code\n    - -\n\n      text\n"},
		{"typed", ":::callout{kind=\"note\" title=\"T\"}\n    code\n- -\n\n  text\n:::\n"},
		{"typed-in-quote", "> :::callout{kind=\"note\" title=\"T\"}\n>     code\n> - -\n>\n>   text\n> :::\n"},
		{"upstream-2", "    code\n\n2. word\n"},
		{"upstream-blank", "    code\n-\n  word\n"},
	} {
		_, perr := Parse(row.md)
		_, werr := ParseForWrite(row.md, nil)
		fmt.Printf("%s\tParse=%v\tParseForWrite=%v\n", row.name, perr == nil, werr)
	}
}
