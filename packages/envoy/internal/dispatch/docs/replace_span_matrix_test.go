package docs

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// replaceSpanDocuments is the paragraph each kind of span of replaceSpanRows stands in: a span
// written with markup holds three words, so a find inside it meets a space at each inner edge, and
// the bare URL is a link written as its own text.
var replaceSpanDocuments = map[string]string{
	"bold":          "Intro **Sami said bold** end.\n",
	"italic":        "Intro *Sami said bold* end.\n",
	"strikethrough": "Intro ~~Sami said bold~~ end.\n",
	"code":          "Intro `Sami said bold` end.\n",
	"link":          "Intro [Sami said bold](https://a.example/x) end.\n",
	"bare URL":      "See https://a.example/docs/1 end.\n",
}

// replaceSpanRow is one replace of replaceSpanRows. span is the kind of span, which names the
// document (replaceSpanDocuments); place is where the find lies in the span or across its edge;
// markup is whether the find spells the span's markup over the part of the span it covers, or
// spells the link with another URL; mark is what with spells over X: the span's own mark, another
// mark, or none.
type replaceSpanRow struct {
	span, place, markup, mark, find, with string
	// main is main's answer to the replace: the document it writes, or its refusal code.
	main string
	// refuses is the sentence of the replace rules that refuses the replace (R2a to R2d), and ""
	// where none does.
	refuses string
	// want is the document the replace writes where it is taken, and why says what makes want
	// better than main where the two differ.
	want, why string
}

// replaceSpanRows holds, for each kind of span, each place of a find and each markup the find
// spells there, a with that writes the span's own mark (a link to the same URL; for the bare URL,
// a new whole address), one that writes another mark, and one that writes none. A shape that
// cannot exist has no row: a find that spells strikethrough's markup, which no find spells; a find
// over the bare URL's whole text that does not spell its markup, since that text is its markup;
// and a find that spells the bare URL's markup, or another URL for it, over part of it, since it
// has no markup but its whole text. Only a link has a URL a find can spell otherwise, so only the
// link and the bare URL have rows spelled with another URL.
func replaceSpanRows() []replaceSpanRow {
	const (
		whole       = "the whole span"
		atStart     = "inside it at its start"
		atEnd       = "inside it at its end"
		inMiddle    = "inside it in its middle"
		acrossStart = "across its start"
		acrossEnd   = "across its end"
		unspelled   = "its markup unspelled"
		spelled     = "its markup spelled"
		anotherURL  = "spelled with another URL"
		sameMark    = "the same mark"
		anotherMark = "another mark"
		noMark      = "no mark"
	)
	return []replaceSpanRow{
		{span: "bold", place: whole, markup: unspelled, mark: sameMark, find: "Sami said bold", with: "**X**", main: "Intro **X** end.\n", want: "Intro **X** end.\n"},
		{span: "bold", place: whole, markup: unspelled, mark: anotherMark, find: "Sami said bold", with: "*X*", main: "Intro *X* end.\n", want: "Intro ***X*** end.\n", why: "main drops the bold span the find covers whole; R1 keeps X under it"},
		{span: "bold", place: whole, markup: unspelled, mark: noMark, find: "Sami said bold", with: "X", main: "Intro X end.\n", want: "Intro **X** end.\n", why: "main drops the bold span the find covers whole; R1 keeps X under it"},
		{span: "bold", place: atStart, markup: unspelled, mark: sameMark, find: "Sami", with: "**X**", main: "Intro **X said bold** end.\n", want: "Intro **X said bold** end.\n"},
		{span: "bold", place: atStart, markup: unspelled, mark: anotherMark, find: "Sami", with: "*X*", main: "Intro *X***&#32;said bold** end.\n", want: "Intro ***X* said bold** end.\n", why: "main writes X outside the bold span, which it cuts at a space with a character reference; R1 keeps X inside it, with none"},
		{span: "bold", place: atStart, markup: unspelled, mark: noMark, find: "Sami", with: "X", main: "Intro &#88;**&#32;said bold** end.\n", want: "Intro **X said bold** end.\n", why: "main writes X outside the bold span, which it cuts at a space with a character reference; R1 keeps X inside it, with none"},
		{span: "bold", place: atEnd, markup: unspelled, mark: sameMark, find: "bold", with: "**X**", main: "Intro **Sami said X** end.\n", want: "Intro **Sami said X** end.\n"},
		{span: "bold", place: atEnd, markup: unspelled, mark: anotherMark, find: "bold", with: "*X*", main: "Intro **Sami said&#32;***X* end.\n", want: "Intro **Sami said *X*** end.\n", why: "main writes X outside the bold span, which it cuts at a space with a character reference; R1 keeps X inside it, with none"},
		{span: "bold", place: atEnd, markup: unspelled, mark: noMark, find: "bold", with: "X", main: "Intro **Sami said&#32;**&#88; end.\n", want: "Intro **Sami said X** end.\n", why: "main writes X outside the bold span, which it cuts at a space with a character reference; R1 keeps X inside it, with none"},
		{span: "bold", place: inMiddle, markup: unspelled, mark: sameMark, find: "said", with: "**X**", main: "Intro **Sami X bold** end.\n", want: "Intro **Sami X bold** end.\n"},
		{span: "bold", place: inMiddle, markup: unspelled, mark: anotherMark, find: "said", with: "*X*", main: "Intro **Sami&#32;***X***&#32;bold** end.\n", want: "Intro **Sami *X* bold** end.\n", why: "main writes X outside the bold span, which it cuts at a space with a character reference; R1 keeps X inside it, with none"},
		{span: "bold", place: inMiddle, markup: unspelled, mark: noMark, find: "said", with: "X", main: "Intro **Sami&#32;**&#88;**&#32;bold** end.\n", want: "Intro **Sami X bold** end.\n", why: "main writes X outside the bold span, which it cuts at a space with a character reference; R1 keeps X inside it, with none"},
		{span: "bold", place: acrossStart, markup: unspelled, mark: sameMark, find: "Intro Sami", with: "**X**", main: "**X said bold** end.\n", refuses: "R2a"},
		{span: "bold", place: acrossStart, markup: unspelled, mark: anotherMark, find: "Intro Sami", with: "*X*", main: "*X***&#32;said bold** end.\n", refuses: "R2a"},
		{span: "bold", place: acrossStart, markup: unspelled, mark: noMark, find: "Intro Sami", with: "X", main: "&#88;**&#32;said bold** end.\n", refuses: "R2a"},
		{span: "bold", place: acrossEnd, markup: unspelled, mark: sameMark, find: "bold end", with: "**X**", main: "Intro **Sami said X**.\n", refuses: "R2a"},
		{span: "bold", place: acrossEnd, markup: unspelled, mark: anotherMark, find: "bold end", with: "*X*", main: "Intro **Sami said&#32;***X*.\n", refuses: "R2a"},
		{span: "bold", place: acrossEnd, markup: unspelled, mark: noMark, find: "bold end", with: "X", main: "Intro **Sami said&#32;**&#88;.\n", refuses: "R2a"},
		{span: "bold", place: whole, markup: spelled, mark: sameMark, find: "**Sami said bold**", with: "**X**", main: "Intro **X** end.\n", want: "Intro **X** end.\n"},
		{span: "bold", place: whole, markup: spelled, mark: anotherMark, find: "**Sami said bold**", with: "*X*", main: "Intro *X* end.\n", want: "Intro *X* end.\n"},
		{span: "bold", place: whole, markup: spelled, mark: noMark, find: "**Sami said bold**", with: "X", main: "Intro X end.\n", want: "Intro X end.\n"},
		{span: "bold", place: atStart, markup: spelled, mark: sameMark, find: "**Sami**", with: "**X**", main: "Intro **X said bold** end.\n", want: "Intro **X said bold** end.\n"},
		{span: "bold", place: atStart, markup: spelled, mark: anotherMark, find: "**Sami**", with: "*X*", main: "Intro *X***&#32;said bold** end.\n", refuses: "R2b"},
		{span: "bold", place: atStart, markup: spelled, mark: noMark, find: "**Sami**", with: "X", main: "Intro &#88;**&#32;said bold** end.\n", refuses: "R2b"},
		{span: "bold", place: atEnd, markup: spelled, mark: sameMark, find: "**bold**", with: "**X**", main: "Intro **Sami said X** end.\n", want: "Intro **Sami said X** end.\n"},
		{span: "bold", place: atEnd, markup: spelled, mark: anotherMark, find: "**bold**", with: "*X*", main: "Intro **Sami said&#32;***X* end.\n", refuses: "R2b"},
		{span: "bold", place: atEnd, markup: spelled, mark: noMark, find: "**bold**", with: "X", main: "Intro **Sami said&#32;**&#88; end.\n", refuses: "R2b"},
		{span: "bold", place: inMiddle, markup: spelled, mark: sameMark, find: "**said**", with: "**X**", main: "Intro **Sami X bold** end.\n", want: "Intro **Sami X bold** end.\n"},
		{span: "bold", place: inMiddle, markup: spelled, mark: anotherMark, find: "**said**", with: "*X*", main: "Intro **Sami&#32;***X***&#32;bold** end.\n", refuses: "R2b"},
		{span: "bold", place: inMiddle, markup: spelled, mark: noMark, find: "**said**", with: "X", main: "Intro **Sami&#32;**&#88;**&#32;bold** end.\n", refuses: "R2b"},
		{span: "bold", place: acrossStart, markup: spelled, mark: sameMark, find: "Intro **Sami**", with: "**X**", main: "**X said bold** end.\n", want: "**X said bold** end.\n"},
		{span: "bold", place: acrossStart, markup: spelled, mark: anotherMark, find: "Intro **Sami**", with: "*X*", main: "*X***&#32;said bold** end.\n", refuses: "R2b"},
		{span: "bold", place: acrossStart, markup: spelled, mark: noMark, find: "Intro **Sami**", with: "X", main: "&#88;**&#32;said bold** end.\n", refuses: "R2b"},
		{span: "bold", place: acrossEnd, markup: spelled, mark: sameMark, find: "**bold** end", with: "**X**", main: "Intro **Sami said X**.\n", want: "Intro **Sami said X**.\n"},
		{span: "bold", place: acrossEnd, markup: spelled, mark: anotherMark, find: "**bold** end", with: "*X*", main: "Intro **Sami said&#32;***X*.\n", refuses: "R2b"},
		{span: "bold", place: acrossEnd, markup: spelled, mark: noMark, find: "**bold** end", with: "X", main: "Intro **Sami said&#32;**&#88;.\n", refuses: "R2b"},
		{span: "italic", place: whole, markup: unspelled, mark: sameMark, find: "Sami said bold", with: "*X*", main: "Intro *X* end.\n", want: "Intro *X* end.\n"},
		{span: "italic", place: whole, markup: unspelled, mark: anotherMark, find: "Sami said bold", with: "**X**", main: "Intro **X** end.\n", want: "Intro ***X*** end.\n", why: "main drops the italic span the find covers whole; R1 keeps X under it"},
		{span: "italic", place: whole, markup: unspelled, mark: noMark, find: "Sami said bold", with: "X", main: "Intro X end.\n", want: "Intro *X* end.\n", why: "main drops the italic span the find covers whole; R1 keeps X under it"},
		{span: "italic", place: atStart, markup: unspelled, mark: sameMark, find: "Sami", with: "*X*", main: "Intro *X said bold* end.\n", want: "Intro *X said bold* end.\n"},
		{span: "italic", place: atStart, markup: unspelled, mark: anotherMark, find: "Sami", with: "**X**", main: "Intro **X***&#32;said bold* end.\n", want: "Intro ***X** said bold* end.\n", why: "main writes X outside the italic span, which it cuts at a space with a character reference; R1 keeps X inside it, with none"},
		{span: "italic", place: atStart, markup: unspelled, mark: noMark, find: "Sami", with: "X", main: "Intro &#88;*&#32;said bold* end.\n", want: "Intro *X said bold* end.\n", why: "main writes X outside the italic span, which it cuts at a space with a character reference; R1 keeps X inside it, with none"},
		{span: "italic", place: atEnd, markup: unspelled, mark: sameMark, find: "bold", with: "*X*", main: "Intro *Sami said X* end.\n", want: "Intro *Sami said X* end.\n"},
		{span: "italic", place: atEnd, markup: unspelled, mark: anotherMark, find: "bold", with: "**X**", main: "Intro *Sami said&#32;***X** end.\n", want: "Intro *Sami said **X*** end.\n", why: "main writes X outside the italic span, which it cuts at a space with a character reference; R1 keeps X inside it, with none"},
		{span: "italic", place: atEnd, markup: unspelled, mark: noMark, find: "bold", with: "X", main: "Intro *Sami said&#32;*&#88; end.\n", want: "Intro *Sami said X* end.\n", why: "main writes X outside the italic span, which it cuts at a space with a character reference; R1 keeps X inside it, with none"},
		{span: "italic", place: inMiddle, markup: unspelled, mark: sameMark, find: "said", with: "*X*", main: "Intro *Sami X bold* end.\n", want: "Intro *Sami X bold* end.\n"},
		{span: "italic", place: inMiddle, markup: unspelled, mark: anotherMark, find: "said", with: "**X**", main: "Intro *Sami&#32;***X***&#32;bold* end.\n", want: "Intro *Sami&#32;****X****&#32;bold* end.\n", why: "main writes X outside the italic span; R1 keeps X inside it, and the renderer writes that text as it writes `*Sami **X** bold*` read back, with the two character references main writes too"},
		{span: "italic", place: inMiddle, markup: unspelled, mark: noMark, find: "said", with: "X", main: "Intro *Sami&#32;*&#88;*&#32;bold* end.\n", want: "Intro *Sami X bold* end.\n", why: "main writes X outside the italic span, which it cuts at a space with a character reference; R1 keeps X inside it, with none"},
		{span: "italic", place: acrossStart, markup: unspelled, mark: sameMark, find: "Intro Sami", with: "*X*", main: "*X said bold* end.\n", refuses: "R2a"},
		{span: "italic", place: acrossStart, markup: unspelled, mark: anotherMark, find: "Intro Sami", with: "**X**", main: "**X***&#32;said bold* end.\n", refuses: "R2a"},
		{span: "italic", place: acrossStart, markup: unspelled, mark: noMark, find: "Intro Sami", with: "X", main: "&#88;*&#32;said bold* end.\n", refuses: "R2a"},
		{span: "italic", place: acrossEnd, markup: unspelled, mark: sameMark, find: "bold end", with: "*X*", main: "Intro *Sami said X*.\n", refuses: "R2a"},
		{span: "italic", place: acrossEnd, markup: unspelled, mark: anotherMark, find: "bold end", with: "**X**", main: "Intro *Sami said&#32;***X**.\n", refuses: "R2a"},
		{span: "italic", place: acrossEnd, markup: unspelled, mark: noMark, find: "bold end", with: "X", main: "Intro *Sami said&#32;*&#88;.\n", refuses: "R2a"},
		{span: "italic", place: whole, markup: spelled, mark: sameMark, find: "*Sami said bold*", with: "*X*", main: "Intro *X* end.\n", want: "Intro *X* end.\n"},
		{span: "italic", place: whole, markup: spelled, mark: anotherMark, find: "*Sami said bold*", with: "**X**", main: "Intro **X** end.\n", want: "Intro **X** end.\n"},
		{span: "italic", place: whole, markup: spelled, mark: noMark, find: "*Sami said bold*", with: "X", main: "Intro X end.\n", want: "Intro X end.\n"},
		{span: "italic", place: atStart, markup: spelled, mark: sameMark, find: "*Sami*", with: "*X*", main: "Intro *X said bold* end.\n", want: "Intro *X said bold* end.\n"},
		{span: "italic", place: atStart, markup: spelled, mark: anotherMark, find: "*Sami*", with: "**X**", main: "Intro **X***&#32;said bold* end.\n", refuses: "R2b"},
		{span: "italic", place: atStart, markup: spelled, mark: noMark, find: "*Sami*", with: "X", main: "Intro &#88;*&#32;said bold* end.\n", refuses: "R2b"},
		{span: "italic", place: atEnd, markup: spelled, mark: sameMark, find: "*bold*", with: "*X*", main: "Intro *Sami said X* end.\n", want: "Intro *Sami said X* end.\n"},
		{span: "italic", place: atEnd, markup: spelled, mark: anotherMark, find: "*bold*", with: "**X**", main: "Intro *Sami said&#32;***X** end.\n", refuses: "R2b"},
		{span: "italic", place: atEnd, markup: spelled, mark: noMark, find: "*bold*", with: "X", main: "Intro *Sami said&#32;*&#88; end.\n", refuses: "R2b"},
		{span: "italic", place: inMiddle, markup: spelled, mark: sameMark, find: "*said*", with: "*X*", main: "Intro *Sami X bold* end.\n", want: "Intro *Sami X bold* end.\n"},
		{span: "italic", place: inMiddle, markup: spelled, mark: anotherMark, find: "*said*", with: "**X**", main: "Intro *Sami&#32;***X***&#32;bold* end.\n", refuses: "R2b"},
		{span: "italic", place: inMiddle, markup: spelled, mark: noMark, find: "*said*", with: "X", main: "Intro *Sami&#32;*&#88;*&#32;bold* end.\n", refuses: "R2b"},
		{span: "italic", place: acrossStart, markup: spelled, mark: sameMark, find: "Intro *Sami*", with: "*X*", main: "*X said bold* end.\n", want: "*X said bold* end.\n"},
		{span: "italic", place: acrossStart, markup: spelled, mark: anotherMark, find: "Intro *Sami*", with: "**X**", main: "**X***&#32;said bold* end.\n", refuses: "R2b"},
		{span: "italic", place: acrossStart, markup: spelled, mark: noMark, find: "Intro *Sami*", with: "X", main: "&#88;*&#32;said bold* end.\n", refuses: "R2b"},
		{span: "italic", place: acrossEnd, markup: spelled, mark: sameMark, find: "*bold* end", with: "*X*", main: "Intro *Sami said X*.\n", want: "Intro *Sami said X*.\n"},
		{span: "italic", place: acrossEnd, markup: spelled, mark: anotherMark, find: "*bold* end", with: "**X**", main: "Intro *Sami said&#32;***X**.\n", refuses: "R2b"},
		{span: "italic", place: acrossEnd, markup: spelled, mark: noMark, find: "*bold* end", with: "X", main: "Intro *Sami said&#32;*&#88;.\n", refuses: "R2b"},
		{span: "strikethrough", place: whole, markup: unspelled, mark: sameMark, find: "Sami said bold", with: "~~X~~", main: "Intro ~~X~~ end.\n", want: "Intro ~~X~~ end.\n"},
		{span: "strikethrough", place: whole, markup: unspelled, mark: anotherMark, find: "Sami said bold", with: "**X**", main: "Intro **X** end.\n", want: "Intro **~~X~~** end.\n", why: "main drops the struck span the find covers whole; R1 keeps X under it"},
		{span: "strikethrough", place: whole, markup: unspelled, mark: noMark, find: "Sami said bold", with: "X", main: "Intro X end.\n", want: "Intro ~~X~~ end.\n", why: "main drops the struck span the find covers whole; R1 keeps X under it"},
		{span: "strikethrough", place: atStart, markup: unspelled, mark: sameMark, find: "Sami", with: "~~X~~", main: "Intro ~~X said bold~~ end.\n", want: "Intro ~~X said bold~~ end.\n"},
		{span: "strikethrough", place: atStart, markup: unspelled, mark: anotherMark, find: "Sami", with: "**X**", main: "Intro **X**~~&#32;said bold~~ end.\n", want: "Intro **~~X~~**~~&#32;said bold~~ end.\n", why: "main writes X outside the struck span; R1 keeps X inside it, and the renderer writes that text as it writes `~~**X** said bold~~` read back, with the one character reference main writes too"},
		{span: "strikethrough", place: atStart, markup: unspelled, mark: noMark, find: "Sami", with: "X", main: "Intro &#88;~~&#32;said bold~~ end.\n", want: "Intro ~~X said bold~~ end.\n", why: "main writes X outside the struck span, which it cuts at a space with a character reference; R1 keeps X inside it, with none"},
		{span: "strikethrough", place: atEnd, markup: unspelled, mark: sameMark, find: "bold", with: "~~X~~", main: "Intro ~~Sami said X~~ end.\n", want: "Intro ~~Sami said X~~ end.\n"},
		{span: "strikethrough", place: atEnd, markup: unspelled, mark: anotherMark, find: "bold", with: "**X**", main: "Intro ~~Sami said&#32;~~**X** end.\n", want: "Intro ~~Sami said&#32;~~**~~X~~** end.\n", why: "main writes X outside the struck span; R1 keeps X inside it, and the renderer writes that text as it writes `~~Sami said **X**~~` read back, with the one character reference main writes too"},
		{span: "strikethrough", place: atEnd, markup: unspelled, mark: noMark, find: "bold", with: "X", main: "Intro ~~Sami said&#32;~~&#88; end.\n", want: "Intro ~~Sami said X~~ end.\n", why: "main writes X outside the struck span, which it cuts at a space with a character reference; R1 keeps X inside it, with none"},
		{span: "strikethrough", place: inMiddle, markup: unspelled, mark: sameMark, find: "said", with: "~~X~~", main: "Intro ~~Sami X bold~~ end.\n", want: "Intro ~~Sami X bold~~ end.\n"},
		{span: "strikethrough", place: inMiddle, markup: unspelled, mark: anotherMark, find: "said", with: "**X**", main: "Intro ~~Sami&#32;~~**X**~~&#32;bold~~ end.\n", want: "Intro ~~Sami&#32;~~**~~X~~**~~&#32;bold~~ end.\n", why: "main writes X outside the struck span; R1 keeps X inside it, and the renderer writes that text as it writes `~~Sami **X** bold~~` read back, with the two character references main writes too"},
		{span: "strikethrough", place: inMiddle, markup: unspelled, mark: noMark, find: "said", with: "X", main: "Intro ~~Sami&#32;~~&#88;~~&#32;bold~~ end.\n", want: "Intro ~~Sami X bold~~ end.\n", why: "main writes X outside the struck span, which it cuts at a space with a character reference; R1 keeps X inside it, with none"},
		{span: "strikethrough", place: acrossStart, markup: unspelled, mark: sameMark, find: "Intro Sami", with: "~~X~~", main: "~~X said bold~~ end.\n", refuses: "R2a"},
		{span: "strikethrough", place: acrossStart, markup: unspelled, mark: anotherMark, find: "Intro Sami", with: "**X**", main: "**X**~~&#32;said bold~~ end.\n", refuses: "R2a"},
		{span: "strikethrough", place: acrossStart, markup: unspelled, mark: noMark, find: "Intro Sami", with: "X", main: "&#88;~~&#32;said bold~~ end.\n", refuses: "R2a"},
		{span: "strikethrough", place: acrossEnd, markup: unspelled, mark: sameMark, find: "bold end", with: "~~X~~", main: "Intro ~~Sami said X~~.\n", refuses: "R2a"},
		{span: "strikethrough", place: acrossEnd, markup: unspelled, mark: anotherMark, find: "bold end", with: "**X**", main: "Intro ~~Sami said&#32;~~**X**.\n", refuses: "R2a"},
		{span: "strikethrough", place: acrossEnd, markup: unspelled, mark: noMark, find: "bold end", with: "X", main: "Intro ~~Sami said&#32;~~&#88;.\n", refuses: "R2a"},
		{span: "code", place: whole, markup: unspelled, mark: sameMark, find: "Sami said bold", with: "`X`", main: "Intro `X` end.\n", want: "Intro `X` end.\n"},
		{span: "code", place: whole, markup: unspelled, mark: anotherMark, find: "Sami said bold", with: "**X**", main: "Intro **X** end.\n", want: "Intro **`X`** end.\n", why: "main drops the code span the find covers whole; R1 keeps X under it"},
		{span: "code", place: whole, markup: unspelled, mark: noMark, find: "Sami said bold", with: "X", main: "Intro X end.\n", want: "Intro `X` end.\n", why: "main drops the code span the find covers whole; R1 keeps X under it"},
		{span: "code", place: atStart, markup: unspelled, mark: sameMark, find: "Sami", with: "`X`", main: "Intro `X said bold` end.\n", want: "Intro `X said bold` end.\n"},
		{span: "code", place: atStart, markup: unspelled, mark: anotherMark, find: "Sami", with: "**X**", main: "Intro **X**` said bold` end.\n", want: "Intro **`X`**` said bold` end.\n", why: "main writes X outside the code span; R1 keeps X inside it"},
		{span: "code", place: atStart, markup: unspelled, mark: noMark, find: "Sami", with: "X", main: "Intro X` said bold` end.\n", want: "Intro `X said bold` end.\n", why: "main writes X outside the code span; R1 keeps X inside it"},
		{span: "code", place: atEnd, markup: unspelled, mark: sameMark, find: "bold", with: "`X`", main: "Intro `Sami said X` end.\n", want: "Intro `Sami said X` end.\n"},
		{span: "code", place: atEnd, markup: unspelled, mark: anotherMark, find: "bold", with: "**X**", main: "Intro `Sami said `**X** end.\n", want: "Intro `Sami said `**`X`** end.\n", why: "main writes X outside the code span; R1 keeps X inside it"},
		{span: "code", place: atEnd, markup: unspelled, mark: noMark, find: "bold", with: "X", main: "Intro `Sami said `X end.\n", want: "Intro `Sami said X` end.\n", why: "main writes X outside the code span; R1 keeps X inside it"},
		{span: "code", place: inMiddle, markup: unspelled, mark: sameMark, find: "said", with: "`X`", main: "Intro `Sami X bold` end.\n", want: "Intro `Sami X bold` end.\n"},
		{span: "code", place: inMiddle, markup: unspelled, mark: anotherMark, find: "said", with: "**X**", main: "Intro `Sami `**X**` bold` end.\n", want: "Intro `Sami `**`X`**` bold` end.\n", why: "main writes X outside the code span; R1 keeps X inside it"},
		{span: "code", place: inMiddle, markup: unspelled, mark: noMark, find: "said", with: "X", main: "Intro `Sami `X` bold` end.\n", want: "Intro `Sami X bold` end.\n", why: "main writes X outside the code span; R1 keeps X inside it"},
		{span: "code", place: acrossStart, markup: unspelled, mark: sameMark, find: "Intro Sami", with: "`X`", main: "`X said bold` end.\n", refuses: "R2a"},
		{span: "code", place: acrossStart, markup: unspelled, mark: anotherMark, find: "Intro Sami", with: "**X**", main: "**X**` said bold` end.\n", refuses: "R2a"},
		{span: "code", place: acrossStart, markup: unspelled, mark: noMark, find: "Intro Sami", with: "X", main: "X` said bold` end.\n", refuses: "R2a"},
		{span: "code", place: acrossEnd, markup: unspelled, mark: sameMark, find: "bold end", with: "`X`", main: "Intro `Sami said X`.\n", refuses: "R2a"},
		{span: "code", place: acrossEnd, markup: unspelled, mark: anotherMark, find: "bold end", with: "**X**", main: "Intro `Sami said `**X**.\n", refuses: "R2a"},
		{span: "code", place: acrossEnd, markup: unspelled, mark: noMark, find: "bold end", with: "X", main: "Intro `Sami said `X.\n", refuses: "R2a"},
		{span: "code", place: whole, markup: spelled, mark: sameMark, find: "`Sami said bold`", with: "`X`", main: "Intro `X` end.\n", want: "Intro `X` end.\n"},
		{span: "code", place: whole, markup: spelled, mark: anotherMark, find: "`Sami said bold`", with: "**X**", main: "Intro **X** end.\n", want: "Intro **X** end.\n"},
		{span: "code", place: whole, markup: spelled, mark: noMark, find: "`Sami said bold`", with: "X", main: "Intro X end.\n", want: "Intro X end.\n"},
		{span: "code", place: atStart, markup: spelled, mark: sameMark, find: "`Sami`", with: "`X`", main: "Intro `X said bold` end.\n", want: "Intro `X said bold` end.\n"},
		{span: "code", place: atStart, markup: spelled, mark: anotherMark, find: "`Sami`", with: "**X**", main: "Intro **X**` said bold` end.\n", want: "Intro **X**` said bold` end.\n"},
		{span: "code", place: atStart, markup: spelled, mark: noMark, find: "`Sami`", with: "X", main: "Intro X` said bold` end.\n", want: "Intro X` said bold` end.\n"},
		{span: "code", place: atEnd, markup: spelled, mark: sameMark, find: "`bold`", with: "`X`", main: "Intro `Sami said X` end.\n", want: "Intro `Sami said X` end.\n"},
		{span: "code", place: atEnd, markup: spelled, mark: anotherMark, find: "`bold`", with: "**X**", main: "Intro `Sami said `**X** end.\n", want: "Intro `Sami said `**X** end.\n"},
		{span: "code", place: atEnd, markup: spelled, mark: noMark, find: "`bold`", with: "X", main: "Intro `Sami said `X end.\n", want: "Intro `Sami said `X end.\n"},
		{span: "code", place: inMiddle, markup: spelled, mark: sameMark, find: "`said`", with: "`X`", main: "Intro `Sami X bold` end.\n", want: "Intro `Sami X bold` end.\n"},
		{span: "code", place: inMiddle, markup: spelled, mark: anotherMark, find: "`said`", with: "**X**", main: "Intro `Sami `**X**` bold` end.\n", want: "Intro `Sami `**X**` bold` end.\n"},
		{span: "code", place: inMiddle, markup: spelled, mark: noMark, find: "`said`", with: "X", main: "Intro `Sami `X` bold` end.\n", want: "Intro `Sami `X` bold` end.\n"},
		{span: "code", place: acrossStart, markup: spelled, mark: sameMark, find: "Intro `Sami`", with: "`X`", main: "`X said bold` end.\n", want: "`X said bold` end.\n"},
		{span: "code", place: acrossStart, markup: spelled, mark: anotherMark, find: "Intro `Sami`", with: "**X**", main: "**X**` said bold` end.\n", want: "**X**` said bold` end.\n"},
		{span: "code", place: acrossStart, markup: spelled, mark: noMark, find: "Intro `Sami`", with: "X", main: "X` said bold` end.\n", want: "X` said bold` end.\n"},
		{span: "code", place: acrossEnd, markup: spelled, mark: sameMark, find: "`bold` end", with: "`X`", main: "Intro `Sami said X`.\n", want: "Intro `Sami said X`.\n"},
		{span: "code", place: acrossEnd, markup: spelled, mark: anotherMark, find: "`bold` end", with: "**X**", main: "Intro `Sami said `**X**.\n", want: "Intro `Sami said `**X**.\n"},
		{span: "code", place: acrossEnd, markup: spelled, mark: noMark, find: "`bold` end", with: "X", main: "Intro `Sami said `X.\n", want: "Intro `Sami said `X.\n"},
		{span: "link", place: whole, markup: unspelled, mark: sameMark, find: "Sami said bold", with: "[X](https://a.example/x)", main: "Intro [X](https://a.example/x) end.\n", want: "Intro [X](https://a.example/x) end.\n"},
		{span: "link", place: whole, markup: unspelled, mark: anotherMark, find: "Sami said bold", with: "**X**", main: "Intro **X** end.\n", want: "Intro [**X**](https://a.example/x) end.\n", why: "main drops the link the find covers whole, so the link is lost; R1 keeps X under its URL"},
		{span: "link", place: whole, markup: unspelled, mark: noMark, find: "Sami said bold", with: "X", main: "Intro X end.\n", want: "Intro [X](https://a.example/x) end.\n", why: "main drops the link the find covers whole, so the link is lost; R1 keeps X under its URL"},
		{span: "link", place: atStart, markup: unspelled, mark: sameMark, find: "Sami", with: "[X](https://a.example/x)", main: "Intro [X said bold](https://a.example/x) end.\n", want: "Intro [X said bold](https://a.example/x) end.\n"},
		{span: "link", place: atStart, markup: unspelled, mark: anotherMark, find: "Sami", with: "**X**", main: "Intro **X**[ said bold](https://a.example/x) end.\n", want: "Intro [**X** said bold](https://a.example/x) end.\n", why: "main writes X outside the link; R1 keeps X inside it, under its URL"},
		{span: "link", place: atStart, markup: unspelled, mark: noMark, find: "Sami", with: "X", main: "Intro X[ said bold](https://a.example/x) end.\n", want: "Intro [X said bold](https://a.example/x) end.\n", why: "main writes X outside the link; R1 keeps X inside it, under its URL"},
		{span: "link", place: atEnd, markup: unspelled, mark: sameMark, find: "bold", with: "[X](https://a.example/x)", main: "Intro [Sami said X](https://a.example/x) end.\n", want: "Intro [Sami said X](https://a.example/x) end.\n"},
		{span: "link", place: atEnd, markup: unspelled, mark: anotherMark, find: "bold", with: "**X**", main: "Intro [Sami said ](https://a.example/x)**X** end.\n", want: "Intro [Sami said **X**](https://a.example/x) end.\n", why: "main writes X outside the link; R1 keeps X inside it, under its URL"},
		{span: "link", place: atEnd, markup: unspelled, mark: noMark, find: "bold", with: "X", main: "Intro [Sami said ](https://a.example/x)X end.\n", want: "Intro [Sami said X](https://a.example/x) end.\n", why: "main writes X outside the link; R1 keeps X inside it, under its URL"},
		{span: "link", place: inMiddle, markup: unspelled, mark: sameMark, find: "said", with: "[X](https://a.example/x)", main: "Intro [Sami X bold](https://a.example/x) end.\n", want: "Intro [Sami X bold](https://a.example/x) end.\n"},
		{span: "link", place: inMiddle, markup: unspelled, mark: anotherMark, find: "said", with: "**X**", main: "Intro [Sami ](https://a.example/x)**X**[ bold](https://a.example/x) end.\n", want: "Intro [Sami **X** bold](https://a.example/x) end.\n", why: "main writes X outside the link; R1 keeps X inside it, under its URL"},
		{span: "link", place: inMiddle, markup: unspelled, mark: noMark, find: "said", with: "X", main: "Intro [Sami ](https://a.example/x)X[ bold](https://a.example/x) end.\n", want: "Intro [Sami X bold](https://a.example/x) end.\n", why: "main writes X outside the link; R1 keeps X inside it, under its URL"},
		{span: "link", place: acrossStart, markup: unspelled, mark: sameMark, find: "Intro Sami", with: "[X](https://a.example/x)", main: "[X said bold](https://a.example/x) end.\n", refuses: "R2a"},
		{span: "link", place: acrossStart, markup: unspelled, mark: anotherMark, find: "Intro Sami", with: "**X**", main: "**X**[ said bold](https://a.example/x) end.\n", refuses: "R2a"},
		{span: "link", place: acrossStart, markup: unspelled, mark: noMark, find: "Intro Sami", with: "X", main: "X[ said bold](https://a.example/x) end.\n", refuses: "R2a"},
		{span: "link", place: acrossEnd, markup: unspelled, mark: sameMark, find: "bold end", with: "[X](https://a.example/x)", main: "Intro [Sami said X](https://a.example/x).\n", refuses: "R2a"},
		{span: "link", place: acrossEnd, markup: unspelled, mark: anotherMark, find: "bold end", with: "**X**", main: "Intro [Sami said ](https://a.example/x)**X**.\n", refuses: "R2a"},
		{span: "link", place: acrossEnd, markup: unspelled, mark: noMark, find: "bold end", with: "X", main: "Intro [Sami said ](https://a.example/x)X.\n", refuses: "R2a"},
		{span: "link", place: whole, markup: spelled, mark: sameMark, find: "[Sami said bold](https://a.example/x)", with: "[X](https://a.example/x)", main: "Intro [X](https://a.example/x) end.\n", want: "Intro [X](https://a.example/x) end.\n"},
		{span: "link", place: whole, markup: spelled, mark: anotherMark, find: "[Sami said bold](https://a.example/x)", with: "**X**", main: "Intro **X** end.\n", want: "Intro **X** end.\n"},
		{span: "link", place: whole, markup: spelled, mark: noMark, find: "[Sami said bold](https://a.example/x)", with: "X", main: "Intro X end.\n", want: "Intro X end.\n"},
		{span: "link", place: atStart, markup: spelled, mark: sameMark, find: "[Sami](https://a.example/x)", with: "[X](https://a.example/x)", main: "Intro [X said bold](https://a.example/x) end.\n", want: "Intro [X said bold](https://a.example/x) end.\n"},
		{span: "link", place: atStart, markup: spelled, mark: anotherMark, find: "[Sami](https://a.example/x)", with: "**X**", main: "Intro **X**[ said bold](https://a.example/x) end.\n", want: "Intro **X**[ said bold](https://a.example/x) end.\n"},
		{span: "link", place: atStart, markup: spelled, mark: noMark, find: "[Sami](https://a.example/x)", with: "X", main: "Intro X[ said bold](https://a.example/x) end.\n", want: "Intro X[ said bold](https://a.example/x) end.\n"},
		{span: "link", place: atEnd, markup: spelled, mark: sameMark, find: "[bold](https://a.example/x)", with: "[X](https://a.example/x)", main: "Intro [Sami said X](https://a.example/x) end.\n", want: "Intro [Sami said X](https://a.example/x) end.\n"},
		{span: "link", place: atEnd, markup: spelled, mark: anotherMark, find: "[bold](https://a.example/x)", with: "**X**", main: "Intro [Sami said ](https://a.example/x)**X** end.\n", want: "Intro [Sami said ](https://a.example/x)**X** end.\n"},
		{span: "link", place: atEnd, markup: spelled, mark: noMark, find: "[bold](https://a.example/x)", with: "X", main: "Intro [Sami said ](https://a.example/x)X end.\n", want: "Intro [Sami said ](https://a.example/x)X end.\n"},
		{span: "link", place: inMiddle, markup: spelled, mark: sameMark, find: "[said](https://a.example/x)", with: "[X](https://a.example/x)", main: "Intro [Sami X bold](https://a.example/x) end.\n", want: "Intro [Sami X bold](https://a.example/x) end.\n"},
		{span: "link", place: inMiddle, markup: spelled, mark: anotherMark, find: "[said](https://a.example/x)", with: "**X**", main: "Intro [Sami ](https://a.example/x)**X**[ bold](https://a.example/x) end.\n", want: "Intro [Sami ](https://a.example/x)**X**[ bold](https://a.example/x) end.\n"},
		{span: "link", place: inMiddle, markup: spelled, mark: noMark, find: "[said](https://a.example/x)", with: "X", main: "Intro [Sami ](https://a.example/x)X[ bold](https://a.example/x) end.\n", want: "Intro [Sami ](https://a.example/x)X[ bold](https://a.example/x) end.\n"},
		{span: "link", place: acrossStart, markup: spelled, mark: sameMark, find: "Intro [Sami](https://a.example/x)", with: "[X](https://a.example/x)", main: "[X said bold](https://a.example/x) end.\n", want: "[X said bold](https://a.example/x) end.\n"},
		{span: "link", place: acrossStart, markup: spelled, mark: anotherMark, find: "Intro [Sami](https://a.example/x)", with: "**X**", main: "**X**[ said bold](https://a.example/x) end.\n", want: "**X**[ said bold](https://a.example/x) end.\n"},
		{span: "link", place: acrossStart, markup: spelled, mark: noMark, find: "Intro [Sami](https://a.example/x)", with: "X", main: "X[ said bold](https://a.example/x) end.\n", want: "X[ said bold](https://a.example/x) end.\n"},
		{span: "link", place: acrossEnd, markup: spelled, mark: sameMark, find: "[bold](https://a.example/x) end", with: "[X](https://a.example/x)", main: "Intro [Sami said X](https://a.example/x).\n", want: "Intro [Sami said X](https://a.example/x).\n"},
		{span: "link", place: acrossEnd, markup: spelled, mark: anotherMark, find: "[bold](https://a.example/x) end", with: "**X**", main: "Intro [Sami said ](https://a.example/x)**X**.\n", want: "Intro [Sami said ](https://a.example/x)**X**.\n"},
		{span: "link", place: acrossEnd, markup: spelled, mark: noMark, find: "[bold](https://a.example/x) end", with: "X", main: "Intro [Sami said ](https://a.example/x)X.\n", want: "Intro [Sami said ](https://a.example/x)X.\n"},
		{span: "link", place: whole, markup: anotherURL, mark: sameMark, find: "[Sami said bold](https://b.example/9)", with: "[X](https://a.example/x)", main: "Intro [X](https://a.example/x) end.\n", refuses: "R2c"},
		{span: "link", place: whole, markup: anotherURL, mark: anotherMark, find: "[Sami said bold](https://b.example/9)", with: "**X**", main: "Intro **X** end.\n", refuses: "R2c"},
		{span: "link", place: whole, markup: anotherURL, mark: noMark, find: "[Sami said bold](https://b.example/9)", with: "X", main: "Intro X end.\n", refuses: "R2c"},
		{span: "link", place: atStart, markup: anotherURL, mark: sameMark, find: "[Sami](https://b.example/9)", with: "[X](https://a.example/x)", main: "Intro [X said bold](https://a.example/x) end.\n", want: "Intro [X said bold](https://a.example/x) end.\n"},
		{span: "link", place: atStart, markup: anotherURL, mark: anotherMark, find: "[Sami](https://b.example/9)", with: "**X**", main: "Intro **X**[ said bold](https://a.example/x) end.\n", want: "Intro **X**[ said bold](https://a.example/x) end.\n"},
		{span: "link", place: atStart, markup: anotherURL, mark: noMark, find: "[Sami](https://b.example/9)", with: "X", main: "Intro X[ said bold](https://a.example/x) end.\n", want: "Intro X[ said bold](https://a.example/x) end.\n"},
		{span: "link", place: atEnd, markup: anotherURL, mark: sameMark, find: "[bold](https://b.example/9)", with: "[X](https://a.example/x)", main: "Intro [Sami said X](https://a.example/x) end.\n", want: "Intro [Sami said X](https://a.example/x) end.\n"},
		{span: "link", place: atEnd, markup: anotherURL, mark: anotherMark, find: "[bold](https://b.example/9)", with: "**X**", main: "Intro [Sami said ](https://a.example/x)**X** end.\n", want: "Intro [Sami said ](https://a.example/x)**X** end.\n"},
		{span: "link", place: atEnd, markup: anotherURL, mark: noMark, find: "[bold](https://b.example/9)", with: "X", main: "Intro [Sami said ](https://a.example/x)X end.\n", want: "Intro [Sami said ](https://a.example/x)X end.\n"},
		{span: "link", place: inMiddle, markup: anotherURL, mark: sameMark, find: "[said](https://b.example/9)", with: "[X](https://a.example/x)", main: "Intro [Sami X bold](https://a.example/x) end.\n", want: "Intro [Sami X bold](https://a.example/x) end.\n"},
		{span: "link", place: inMiddle, markup: anotherURL, mark: anotherMark, find: "[said](https://b.example/9)", with: "**X**", main: "Intro [Sami ](https://a.example/x)**X**[ bold](https://a.example/x) end.\n", want: "Intro [Sami ](https://a.example/x)**X**[ bold](https://a.example/x) end.\n"},
		{span: "link", place: inMiddle, markup: anotherURL, mark: noMark, find: "[said](https://b.example/9)", with: "X", main: "Intro [Sami ](https://a.example/x)X[ bold](https://a.example/x) end.\n", want: "Intro [Sami ](https://a.example/x)X[ bold](https://a.example/x) end.\n"},
		{span: "link", place: acrossStart, markup: anotherURL, mark: sameMark, find: "Intro [Sami](https://b.example/9)", with: "[X](https://a.example/x)", main: "[X said bold](https://a.example/x) end.\n", want: "[X said bold](https://a.example/x) end.\n"},
		{span: "link", place: acrossStart, markup: anotherURL, mark: anotherMark, find: "Intro [Sami](https://b.example/9)", with: "**X**", main: "**X**[ said bold](https://a.example/x) end.\n", want: "**X**[ said bold](https://a.example/x) end.\n"},
		{span: "link", place: acrossStart, markup: anotherURL, mark: noMark, find: "Intro [Sami](https://b.example/9)", with: "X", main: "X[ said bold](https://a.example/x) end.\n", want: "X[ said bold](https://a.example/x) end.\n"},
		{span: "link", place: acrossEnd, markup: anotherURL, mark: sameMark, find: "[bold](https://b.example/9) end", with: "[X](https://a.example/x)", main: "Intro [Sami said X](https://a.example/x).\n", want: "Intro [Sami said X](https://a.example/x).\n"},
		{span: "link", place: acrossEnd, markup: anotherURL, mark: anotherMark, find: "[bold](https://b.example/9) end", with: "**X**", main: "Intro [Sami said ](https://a.example/x)**X**.\n", want: "Intro [Sami said ](https://a.example/x)**X**.\n"},
		{span: "link", place: acrossEnd, markup: anotherURL, mark: noMark, find: "[bold](https://b.example/9) end", with: "X", main: "Intro [Sami said ](https://a.example/x)X.\n", want: "Intro [Sami said ](https://a.example/x)X.\n"},
		{span: "bare URL", place: whole, markup: spelled, mark: sameMark, find: "https://a.example/docs/1", with: "https://b.example/docs/2", main: "See https://b.example/docs/2 end.\n", want: "See https://b.example/docs/2 end.\n"},
		{span: "bare URL", place: whole, markup: spelled, mark: anotherMark, find: "https://a.example/docs/1", with: "**X**", main: "See **X** end.\n", want: "See **X** end.\n"},
		{span: "bare URL", place: whole, markup: spelled, mark: noMark, find: "https://a.example/docs/1", with: "X", main: "See X end.\n", want: "See X end.\n"},
		{span: "bare URL", place: whole, markup: anotherURL, mark: sameMark, find: "[https://a.example/docs/1](https://b.example/9)", with: "https://b.example/docs/2", main: "See https://b.example/docs/2 end.\n", refuses: "R2c"},
		{span: "bare URL", place: whole, markup: anotherURL, mark: anotherMark, find: "[https://a.example/docs/1](https://b.example/9)", with: "**X**", main: "See **X** end.\n", refuses: "R2c"},
		{span: "bare URL", place: whole, markup: anotherURL, mark: noMark, find: "[https://a.example/docs/1](https://b.example/9)", with: "X", main: "See X end.\n", refuses: "R2c"},
		{span: "bare URL", place: atStart, markup: unspelled, mark: sameMark, find: "https://a", with: "https://b.example/docs/2", main: "See <https://b.example/docs/2>[.example/docs/1](https://a.example/docs/1) end.\n", refuses: "R2d"},
		{span: "bare URL", place: atStart, markup: unspelled, mark: anotherMark, find: "https://a", with: "**X**", main: "See **X**[.example/docs/1](https://a.example/docs/1) end.\n", refuses: "R2d"},
		{span: "bare URL", place: atStart, markup: unspelled, mark: noMark, find: "https://a", with: "X", main: "See X[.example/docs/1](https://a.example/docs/1) end.\n", refuses: "R2d"},
		{span: "bare URL", place: atEnd, markup: unspelled, mark: sameMark, find: "docs/1", with: "https://b.example/docs/2", main: "See [https://a.example/](https://a.example/docs/1)https://b.example/docs/2 end.\n", refuses: "R2d"},
		{span: "bare URL", place: atEnd, markup: unspelled, mark: anotherMark, find: "docs/1", with: "**X**", main: "See [https://a.example/](https://a.example/docs/1)**X** end.\n", refuses: "R2d"},
		{span: "bare URL", place: atEnd, markup: unspelled, mark: noMark, find: "docs/1", with: "X", main: "See [https://a.example/](https://a.example/docs/1)X end.\n", refuses: "R2d"},
		{span: "bare URL", place: inMiddle, markup: unspelled, mark: sameMark, find: "example", with: "https://b.example/docs/2", main: "See [https://a.](https://a.example/docs/1)<https://b.example/docs/2>[/docs/1](https://a.example/docs/1) end.\n", refuses: "R2d"},
		{span: "bare URL", place: inMiddle, markup: unspelled, mark: anotherMark, find: "example", with: "**X**", main: "See [https://a.](https://a.example/docs/1)**X**[/docs/1](https://a.example/docs/1) end.\n", refuses: "R2d"},
		{span: "bare URL", place: inMiddle, markup: unspelled, mark: noMark, find: "example", with: "X", main: "See [https://a.](https://a.example/docs/1)X[/docs/1](https://a.example/docs/1) end.\n", refuses: "R2d"},
		{span: "bare URL", place: acrossStart, markup: unspelled, mark: sameMark, find: "See https://a", with: "https://b.example/docs/2", main: "<https://b.example/docs/2>[.example/docs/1](https://a.example/docs/1) end.\n", refuses: "R2d"},
		{span: "bare URL", place: acrossStart, markup: unspelled, mark: anotherMark, find: "See https://a", with: "**X**", main: "**X**[.example/docs/1](https://a.example/docs/1) end.\n", refuses: "R2d"},
		{span: "bare URL", place: acrossStart, markup: unspelled, mark: noMark, find: "See https://a", with: "X", main: "X[.example/docs/1](https://a.example/docs/1) end.\n", refuses: "R2d"},
		{span: "bare URL", place: acrossEnd, markup: unspelled, mark: sameMark, find: "docs/1 end", with: "https://b.example/docs/2", main: "See [https://a.example/](https://a.example/docs/1)https://b.example/docs/2.\n", refuses: "R2d"},
		{span: "bare URL", place: acrossEnd, markup: unspelled, mark: anotherMark, find: "docs/1 end", with: "**X**", main: "See [https://a.example/](https://a.example/docs/1)**X**.\n", refuses: "R2d"},
		{span: "bare URL", place: acrossEnd, markup: unspelled, mark: noMark, find: "docs/1 end", with: "X", main: "See [https://a.example/](https://a.example/docs/1)X.\n", refuses: "R2d"},
	}
}

// A replace over a marked span answers as the replace rules say for each kind of span - bold,
// italic, strikethrough, code, a link, and a bare URL, a link written as its own text - with its
// find over the span's whole text, inside it at its start, at its end and in its middle, and across
// its start and its end, with and without the span's markup spelled, and under each with of
// replaceSpanRows. A row the rules refuse names the sentence that refuses it: R2a, a find across a
// span's edge that covers text inside the span and text outside it without spelling the span's
// markup; R2b, a bold or italic span whose kept part would end or start on a space beside written
// text the span's mark does not cover; R2c, a find that spells a link with another URL where the
// edit removes the link whole; R2d, a find over part of a link written as its own text. A find
// across an edge without its markup that would also leave a part on a space names R2a, the
// sentence it meets first. Such a row is refused with FIND_CROSSES_SPAN for the crossing that
// sentence names, and leaves the document as it was; where the refusal names a find, that find,
// sent with the row's with, is taken. Every other row is taken and writes want: main's answer, or
// where it is not, a document the row's why says is better.
func TestAReplaceOverEachPlaceOfEachSpanKindAnswersAsR2Says(t *testing.T) {
	t.Parallel()
	crossings := map[string][]pmdoc.Crossing{
		"R2a": {pmdoc.CrossesEdge},
		"R2b": {pmdoc.LeavesEdgeOnSpace, pmdoc.SplitsOnSpace},
		"R2c": {pmdoc.SpellsAnotherLink, pmdoc.SpellsAnotherLinkAlone, pmdoc.RemovesAnotherLink},
		"R2d": {pmdoc.CutsLinkWrittenAsItsText},
	}
	actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	for _, row := range replaceSpanRows() {
		t.Run(fmt.Sprintf("%s, %s, %s, with %s", row.span, row.place, row.markup, row.mark), func(t *testing.T) {
			markdown := replaceSpanDocuments[row.span]
			what := fmt.Sprintf("replace %q with %q in %q", row.find, row.with, markdown)
			if row.refuses == "" && row.want != row.main && row.why == "" {
				t.Fatalf("%s: want %q is not main's answer %q, and the row says no why", what, row.want, row.main)
			}
			service, artifactID := newTestService(t)
			seedServiceText(t, service, artifactID, markdown)
			before, _ := latestVersionOf(t, service.store, artifactID)
			_, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: row.find, With: row.with}}, actor, nil)
			if row.refuses == "" {
				if err != nil {
					t.Fatalf("%s: %v, want it taken", what, err)
				}
				requireDocument(t, service, artifactID, row.want, what)
				return
			}
			var crossed *ErrFindCrossesSpan
			if !errors.As(err, &crossed) || !slices.Contains(crossings[row.refuses], crossed.Crossing) {
				t.Fatalf("%s = %v, want it refused with FIND_CROSSES_SPAN as %s refuses it", what, err, row.refuses)
			}
			requireUnchanged(t, service, artifactID, before, markdown, "the refused "+what)
			if crossed.Own.Quote == "" {
				return
			}
			t.Run(crossed.Own.Quote, func(t *testing.T) {
				service, artifactID := newTestService(t)
				seedServiceText(t, service, artifactID, markdown)
				if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: crossed.Own.Quote, With: row.with, Occurrence: crossed.Own.Occurrence}}, actor, nil); err != nil {
					t.Fatalf("replace %q, which the refusal of %s names, with %q: %v, want it taken", crossed.Own.Quote, what, row.with, err)
				}
			})
		})
	}
}
