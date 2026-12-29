package pmdoc

import (
	"strings"
	"testing"
)

func TestABarePersonAddressIsStoredAsWritten(t *testing.T) {
	for _, markdown := range []string{
		"Ask dispatch://person/john.doe@example.com now.\n",
		"Ask dispatch://person/person-2@example.com now.\n",
	} {
		doc, written, err := ParseWritten(markdown, nil)
		if err != nil {
			t.Fatalf("ParseWritten(%q) = %v", markdown, err)
		}
		if got, want := inlineSummaries(doc), `text "`+strings.TrimSuffix(markdown, "\n")+`"`; got != want {
			t.Errorf("%q: the write reads %s, want %s", markdown, got, want)
		}
		if written.Markdown != markdown {
			t.Errorf("%q is stored as %q", markdown, written.Markdown)
		}
	}
}

func TestNoAutolinkStartsInsideAnAddress(t *testing.T) {
	rows := []struct {
		markdown string
		want     string
	}{
		{"Ask dispatch://person/john.doe@example.com now.\n", `text "Ask dispatch://person/john.doe@example.com now."`},
		{"Ask dispatch://person/a.b-c+d@x-y.test now.\n", `text "Ask dispatch://person/a.b-c+d@x-y.test now."`},
		{"Answer dispatch://CORE-1/ask/a1?x=foo@bar.com today.\n", `text "Answer dispatch://CORE-1/ask/a1?x=foo@bar.com today."`},
		{"See dispatch://CORE-1/a_www.example.com/x first.\n", `text "See dispatch://CORE-1/a_www.example.com/x first."`},
		{"See dispatch://CORE-1/x;https://example.com/y first.\n", `text "See dispatch://CORE-1/x;https://example.com/y first."`},
		{"See dispatch://CORE-1/a_www.example.com/x&amp;y first.\n", `text "See dispatch://CORE-1/a_www.example.com/x&amp;y first."`},
		{"See dispatch://CORE-1/x&#95;www.example.com first.\n", `text "See dispatch://CORE-1/x_www.example.com first."`},
		{
			"*dispatch://person/john.doe@example.com* and **dispatch://person/person-2@example.com**\n",
			`text "dispatch://person/john.doe@example.com" | text " and " | text "dispatch://person/person-2@example.com"`,
		},
		{"| a |\n| - |\n| dispatch://person/john.doe@example.com |\n", `text "a" || text "dispatch://person/john.doe@example.com"`},
		{"See dispatch://CORE-1/x<https://a.test> now.\n", `text "See dispatch://CORE-1/x" | text "https://a.test" link https://a.test | text " now."`},
		{"See dispatch://CORE-1. Mail a@b.cc now.\n", `text "See dispatch://CORE-1. Mail " | text "a@b.cc" link mailto:a@b.cc | text " now."`},
		{"Ask dispatch://CORE-1  \na@b.cc\n", `text "Ask dispatch://CORE-1" | hardbreak "" | text "a@b.cc" link mailto:a@b.cc`},
		{"Mail [w](dispatch://ACME-1)me@example.com now.\n", `text "Mail " | text "w" link dispatch://ACME-1 | text "me@example.com" link mailto:me@example.com | text " now."`},
		{"Mail \\[w](dispatch://ACME-1)me@example.com now.\n", `text "Mail [w](dispatch://ACME-1)" | text "me@example.com" link mailto:me@example.com | text " now."`},
		{
			"https://a.test/dispatch://person/john.doe@example.com\n",
			`text "https://a.test/dispatch://person/john.doe@example.com" link https://a.test/dispatch://person/john.doe@example.com`,
		},
	}
	markdowns := make([]string, len(rows))
	docs := make([]*Node, len(rows))
	for index, row := range rows {
		doc, err := Parse(row.markdown)
		if err != nil {
			t.Fatalf("Parse(%q) = %v", row.markdown, err)
		}
		markdowns[index], docs[index] = row.markdown, doc
		if got := inlineSummaries(doc); got != row.want {
			t.Errorf("%q:\n got %s\nwant %s", row.markdown, got, row.want)
		}
	}
	readings := engineReadings(t, markdowns)
	for index, row := range rows {
		if reading := readings[index]; reading == nil || !docs[index].Equal(reading) {
			t.Errorf("%q: Go reads %s, the engine %s", row.markdown, inlineSummaries(docs[index]), inlineSummaries(reading))
		}
	}
}

func typedLink(address, href string, marks ...Mark) *Node {
	link := Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(href), Title: Null[string]()}}}
	return typedText(address, append(marks, link)...)
}

func TestATypedAddressIsStoredWithoutABackslash(t *testing.T) {
	t.Parallel()
	var rows []typedRow
	for _, address := range []string{
		"https://en.wikipedia.org/wiki/Go_(programming_language)",
		"https://github.com/a/b/blob/main/__init__.py",
		"https://x.test/a*b*c",
	} {
		for _, place := range []struct{ name, markdown string }{
			{"a paragraph", "x\n"},
			{"a heading", "# x\n"},
			{"a table cell", "| h |\n| --- |\n| x |\n"},
			{"a quote", "> x\n"},
			{"a list item", "- x\n- next\n"},
		} {
			rows = append(rows, typedRow{
				name:   address + " in " + place.name,
				place:  place.markdown,
				typed:  []*Node{typedText("see " + address + " now")},
				stored: strings.Replace(place.markdown, "x", "see "+address+" now", 1),
				reads:  []*Node{typedText("see "), typedLink(address, address), typedText(" now")},
			})
		}
	}
	strong := Mark{Type: "strong", Attrs: MarkAttrs{Core: StrongAttrs{Marker: Some("*")}}}
	const address = "https://x.test/Go_(a)_b"
	rows = append(rows,
		typedRow{"two stars in italic text", "x\n",
			[]*Node{typedText("see https://x.test/a*b*c now", typedItalic)}, "*see https://x.test/a*b*c now*\n",
			[]*Node{typedText("see ", typedItalic), typedLink("https://x.test/a*b*c", "https://x.test/a*b*c", typedItalic), typedText(" now", typedItalic)}},
		typedRow{"two stars at the end of italic text", "x\n",
			[]*Node{typedText("https://x.test/a*b*c", typedItalic), typedText(" now")}, "*https://x.test/a*b*c* now\n",
			[]*Node{typedLink("https://x.test/a*b*c", "https://x.test/a*b*c", typedItalic), typedText(" now")}},
		typedRow{"an address without TLS", "x\n",
			[]*Node{typedText("see http://x.test/__init__.py now")}, "see http://x.test/__init__.py now\n",
			[]*Node{typedText("see "), typedLink("http://x.test/__init__.py", "http://x.test/__init__.py"), typedText(" now")}},
		typedRow{"an address without a scheme", "x\n",
			[]*Node{typedText("see www.x.test/Go_(a_b) now")}, "see www.x.test/Go_(a_b) now\n",
			[]*Node{typedText("see "), typedLink("www.x.test/Go_(a_b)", "http://www.x.test/Go_(a_b)"), typedText(" now")}},
		typedRow{"after words in brackets", "x\n",
			[]*Node{typedText("[note] " + address)}, "[note] " + address + "\n",
			[]*Node{typedText("[note] "), typedLink(address, address)}},
		typedRow{"after bold text", "x\n",
			[]*Node{typedText("bold", strong), typedText(" " + address)}, "**bold** " + address + "\n",
			[]*Node{typedText("bold", strong), typedText(" "), typedLink(address, address)}},
		typedRow{"two addresses", "x\n",
			[]*Node{typedText(address + " and " + address)}, address + " and " + address + "\n",
			[]*Node{typedLink(address, address), typedText(" and "), typedLink(address, address)}},
		typedRow{"between words marked with underscores", "x\n",
			[]*Node{typedText("_so_ " + address + " _so_")}, `\_so\_ ` + address + ` \_so\_` + "\n",
			[]*Node{typedText("_so_ "), typedLink(address, address), typedText(" _so_")}},
		typedRow{"in the name of a host", "x\n",
			[]*Node{typedText("https://a_.b.x.test/c")}, "https://a_.b.x.test/c\n",
			[]*Node{typedLink("https://a_.b.x.test/c", "https://a_.b.x.test/c")}},
	)
	storesAndReadsBack(t, rows)
}

func TestAnUnderscoreThatEndsATypedAddressIsStoredAsTyped(t *testing.T) {
	t.Parallel()
	const address, second = "https://x.test/a.html#object.__init__", "https://x.test/a.html#object.__del__"
	linked := func(address string, marks ...Mark) *Node {
		shown := strings.TrimRight(address, "_")
		return typedLink(shown, shown, marks...)
	}
	storesAndReadsBack(t, []typedRow{
		{"alone", "x\n", []*Node{typedText(address)}, address + "\n", []*Node{linked(address), typedText("__")}},
		{"before a blank and words", "x\n", []*Node{typedText(address + " now")}, address + " now\n", []*Node{linked(address), typedText("__ now")}},
		{"before a full stop", "x\n", []*Node{typedText("see " + address + ".")}, "see " + address + ".\n", []*Node{typedText("see "), linked(address), typedText("__.")}},
		{"at the end of italic text", "x\n", []*Node{typedText("see "+address, typedItalic), typedText(" now")}, "*see " + address + "* now\n",
			[]*Node{typedText("see ", typedItalic), linked(address, typedItalic), typedText("__", typedItalic), typedText(" now")}},
		{"inside italic text", "x\n", []*Node{typedText("see "+address+" now", typedItalic)}, "*see " + address + " now*\n",
			[]*Node{typedText("see ", typedItalic), linked(address, typedItalic), typedText("__ now", typedItalic)}},
		{"before a second one", "x\n", []*Node{typedText(address + " and " + second + " too")}, address + " and " + second + " too\n",
			[]*Node{linked(address), typedText("__ and "), linked(second), typedText("__ too")}},
	})
	typedRow{"after an underscore that it could pair with", "x\n", []*Node{typedText(`"_" ` + address + " now")},
		`"_" https://x.test/a.html#object.__init\_\_ now` + "\n", nil}.stores(t)
}

func TestTextBesideATypedAddressKeepsItsBackslash(t *testing.T) {
	t.Parallel()
	const paragraph, cell = "x\n", "| h |\n| --- |\n| x |\n"
	for _, row := range []typedRow{
		{"a star on each side", paragraph, []*Node{typedText("*https://x.test/a* now")}, `\*https://x.test/a\* now` + "\n", nil},
		{"stars around words and an address", paragraph, []*Node{typedText("*see https://x.test/a*")}, `\*see https://x.test/a\*` + "\n", nil},
		{"an underscore before an address", paragraph, []*Node{typedText("_https://x.test/a now")}, `\_https://x.test/a now` + "\n", nil},
		{"a line break inside a paragraph", paragraph, []*Node{typedText("a"), typedLineBreak, typedText("b")}, "a\\\nb\n", nil},
		{"text that only looks like an address", paragraph, []*Node{typedText("xhttps://x.test/Go_(a_b)_c")}, `xhttps://x.test/Go\_(a_b)\_c` + "\n", nil},
		{"an address of a mailbox", paragraph, []*Node{typedText("a@www.x.test/Go_(a)_b")}, `a@www.x.test/Go\_(a)\_b` + "\n", nil},
		{"after a bracket that nothing closes", paragraph, []*Node{typedText("[see https://x.test/Go_(a)_b now")}, `[see https://x.test/Go\_(a)\_b now` + "\n", nil},
		{"a host with no dot, which is no link as text", paragraph, []*Node{typedText("https://localhost/Go_(a)_b")}, `https\://localhost/Go\_(a)\_b` + "\n", nil},
		{"a pipe in a table cell", cell, []*Node{typedText("https://x.test/?a|b")}, "| h |\n| --- |\n| https://x.test/?a\\|b |\n", nil},
		{"a last blank after another word", paragraph, []*Node{typedText("https://x.test/a now ")}, "https://x.test/a now&#32;\n", nil},
		{"two last blanks, of which the first ends the address", paragraph, []*Node{typedText("https://x.test/a  ")}, "https://x.test/a &#32;\n", nil},
		{"brackets in an address", paragraph, []*Node{typedText("https://x.test/[a](b)")}, `https://x.test/\[a]\(b)` + "\n", nil},
	} {
		row.stores(t)
	}
}
