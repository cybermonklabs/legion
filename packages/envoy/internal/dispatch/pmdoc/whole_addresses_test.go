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
		doc, _, written, err := ParseWritten(markdown, nil)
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
	typedRow{"with a pipe in a table cell", "| h |\n| --- |\n| x |\n", []*Node{typedText("https://x.test/Go_(a)_b?a|b now")},
		"| h |\n| --- |\n| https://x.test/Go_(a)_b?a\\|b now |\n", nil}.stores(t)
}

func TestATypedAddressBesideABlankOrALineBreakKeepsBoth(t *testing.T) {
	t.Parallel()
	const paragraph, address, second = "x\n", "https://x.test/a", "https://x.test/a.html#object.__init__"
	see, linked, blank := typedText("see "), typedLink(address, address), typedText(" ")
	shown := strings.TrimRight(second, "_")
	www, underscored, slanted := typedLink("www.x.test/a", "http://www.x.test/a"), typedLink(shown, shown), typedLink(shown, shown, typedItalic)
	var rows []typedRow
	for _, place := range []struct{ name, markdown string }{
		{"a paragraph", paragraph},
		{"a heading", "# x\n"},
		{"a table cell", "| h |\n| --- |\n| x |\n"},
		{"a quote", "> x\n"},
		{"a list item", "- x\n- next\n"},
	} {
		stored := strings.Replace(place.markdown, "x", "see <"+address+">&#32;", 1)
		rows = append(rows,
			typedRow{"a blank in " + place.name, place.markdown, []*Node{typedText("see " + address + " ")}, stored, []*Node{see, linked, blank}},
			typedRow{"a blank and a last line break in " + place.name, place.markdown, []*Node{typedText("see " + address + " "), typedLineBreak}, stored, []*Node{see, linked, blank}})
	}
	storesAndReadsBack(t, append(rows,
		typedRow{"a blank after an address without a scheme", paragraph, []*Node{typedText("www.x.test/a ")}, "[www.x.test/a](http://www.x.test/a)&#32;\n", []*Node{www, blank}},
		typedRow{"a tab", paragraph, []*Node{typedText("see " + address + "\t")}, "see <" + address + ">&#9;\n", []*Node{see, linked, typedText("\t")}},
		typedRow{"a full stop and a blank", paragraph, []*Node{typedText("see " + address + ". ")}, "see <" + address + ">.&#32;\n", []*Node{see, linked, typedText(". ")}},
		typedRow{"a blank at the end of italic text", paragraph, []*Node{typedText(address+" ", typedItalic)}, "*<" + address + ">&#32;*\n",
			[]*Node{typedLink(address, address, typedItalic), typedText(" ", typedItalic)}},
		typedRow{"a blank after italic text", paragraph, []*Node{typedText(address, typedItalic), blank}, "*<" + address + ">*&#32;\n",
			[]*Node{typedLink(address, address, typedItalic), blank}},
		typedRow{"a line break and a word", paragraph, []*Node{typedText("see " + address), typedLineBreak, typedText("next")}, "see <" + address + ">\\\nnext\n",
			[]*Node{see, linked, typedLineBreak, typedText("next")}},
		typedRow{"a line break and a word after an address without a scheme", paragraph, []*Node{typedText("www.x.test/a"), typedLineBreak, typedText("next")},
			"[www.x.test/a](http://www.x.test/a)\\\nnext\n", []*Node{www, typedLineBreak, typedText("next")}},
		typedRow{"a line break and a second address", paragraph, []*Node{typedText(address), typedLineBreak, typedText("https://x.test/b")}, "<" + address + ">\\\nhttps://x.test/b\n",
			[]*Node{linked, typedLineBreak, typedLink("https://x.test/b", "https://x.test/b")}},
		typedRow{"a pipe in a table cell and a blank", "| h |\n| --- |\n| x |\n", []*Node{typedText("https://x.test/?a|b ")},
			"| h |\n| --- |\n| [https://x.test/?a\\|b](https://x.test/?a\\|b)&#32; |\n", []*Node{typedLink("https://x.test/?a|b", "https://x.test/?a|b"), blank}},
		typedRow{"a backslash before the address", paragraph, []*Node{typedText(`\` + address + " ")}, `\\<` + address + ">&#32;\n", []*Node{typedText(`\`), linked, blank}},
		typedRow{"loose stars that would pair beside a link", paragraph, []*Node{typedText("*(so)* " + address + " ")}, `\*(so)* <` + address + ">&#32;\n", []*Node{typedText("*(so)* "), linked, blank}},
		typedRow{"a tilde in another address", paragraph, []*Node{typedText("https://x.test/~b and " + address + " ")}, "https://x.test/~b and <" + address + ">&#32;\n",
			[]*Node{typedLink("https://x.test/~b", "https://x.test/~b"), typedText(" and "), linked, blank}},
		typedRow{"loose stars, of which one ends another address", paragraph, []*Node{typedText("*(so)* https://x.test/b* and " + address + " ")}, `\*(so)* <https://x.test/b>\* and <` + address + ">&#32;\n",
			[]*Node{typedText("*(so)* "), typedLink("https://x.test/b", "https://x.test/b"), typedText("* and "), linked, blank}},
		typedRow{"an underscore at the address's end", paragraph, []*Node{typedText(second + " ")}, "<https://x.test/a.html#object.__init>\\_\\_&#32;\n", []*Node{underscored, typedText("__ ")}},
		typedRow{"two addresses that end with underscores", paragraph, []*Node{typedText(second), typedLineBreak, typedText(second + " ")},
			"<https://x.test/a.html#object.__init>\\_\\_\\\n<https://x.test/a.html#object.__init>\\_\\_&#32;\n",
			[]*Node{underscored, typedText("__"), typedLineBreak, underscored, typedText("__ ")}},
		typedRow{"two addresses in italic text that end with underscores", paragraph, []*Node{typedText(second, typedItalic), typedLineBreak, typedText(second+" ", typedItalic)},
			"*<https://x.test/a.html#object.__init>\\_\\_*\\\n*<https://x.test/a.html#object.__init>\\_\\_&#32;*\n",
			[]*Node{slanted, typedText("__", typedItalic), typedLineBreak, slanted, typedText("__ ", typedItalic)}},
		typedRow{"an escape at the start of the address's line", paragraph, []*Node{typedText(":a{b} " + address + " ")}, `\:a{b} <` + address + ">&#32;\n", []*Node{typedText(":a{b} "), linked, blank}},
		typedRow{"escapes at the start of the address's line and after it", paragraph, []*Node{typedText(":a{b} *so* " + address), typedLineBreak, typedText(":a{b} *so* " + address + " ")},
			`\:a{b} \*so\* <` + address + ">\\\n" + `\:a{b} \*so\* <` + address + ">&#32;\n", []*Node{typedText(":a{b} *so* "), linked, typedLineBreak, typedText(":a{b} *so* "), linked, blank}},
		typedRow{"a tilde and a name with underscores", paragraph, []*Node{typedText("Copy ~/my_file_name.txt to " + address), typedLineBreak, typedText("then restart.")},
			"Copy ~/my_file_name.txt to <" + address + ">\\\nthen restart.\n", []*Node{typedText("Copy ~/my_file_name.txt to "), linked, typedLineBreak, typedText("then restart.")}},
		typedRow{"a tilde before a number", paragraph, []*Node{typedText("Takes ~5 min, see " + address + " ")}, "Takes ~5 min, see <" + address + ">&#32;\n",
			[]*Node{typedText("Takes ~5 min, see "), linked, blank}},
		typedRow{"tildes in the address and words with underscores", paragraph, []*Node{typedText("a_b and c_d: https://x.test/~me/~you ")}, "a_b and c_d: <https://x.test/~me/~you>&#32;\n",
			[]*Node{typedText("a_b and c_d: "), typedLink("https://x.test/~me/~you", "https://x.test/~me/~you"), blank}},
		typedRow{"a tilde and an underscore in an address without a scheme", paragraph, []*Node{typedText("www.x.test/~me/a_b ")}, "[www.x.test/~me/a_b](http://www.x.test/~me/a_b)&#32;\n",
			[]*Node{typedLink("www.x.test/~me/a_b", "http://www.x.test/~me/a_b"), blank}},
		typedRow{"a tilde right behind an address without a scheme", paragraph, []*Node{typedText("www.x.test/a~ ")}, "[www.x.test/a](http://www.x.test/a)~&#32;\n", []*Node{www, typedText("~ ")}},
		typedRow{"an underscore in an address without a scheme", paragraph, []*Node{typedText("see www.x.test/my_page"), typedLineBreak, typedText("next")},
			"see [www.x.test/my_page](http://www.x.test/my_page)\\\nnext\n", []*Node{see, typedLink("www.x.test/my_page", "http://www.x.test/my_page"), typedLineBreak, typedText("next")}},
		typedRow{"tildes that would pair in an address without a scheme", paragraph, []*Node{typedText("www.x.test/~a~/b ")}, "[www.x.test/&#126;a~/b](http://www.x.test/~a~/b)&#32;\n",
			[]*Node{typedLink("www.x.test/~a~/b", "http://www.x.test/~a~/b"), blank}},
		typedRow{"tildes that would pair around the address", paragraph, []*Node{typedText("~see " + address + "~ ")}, `\~see <` + address + ">~&#32;\n", []*Node{typedText("~see "), linked, typedText("~ ")}},
		typedRow{"tildes that would pair across a line break", paragraph, []*Node{typedText("~see " + address), typedLineBreak, typedText("then~ now")}, `\~see <` + address + ">\\\nthen~ now\n",
			[]*Node{typedText("~see "), linked, typedLineBreak, typedText("then~ now")}},
		typedRow{"tildes on each side of a line break that open nothing", paragraph, []*Node{typedText("Takes ~5 min, see " + address), typedLineBreak, typedText("~then")},
			"Takes ~5 min, see <" + address + ">\\\n~then\n", []*Node{typedText("Takes ~5 min, see "), linked, typedLineBreak, typedText("~then")}},
		typedRow{"tildes that would pair in the words of a link", paragraph, []*Node{typedLink("~a~", "https://y.test"), typedText(" " + address + " ")}, `[\~a~](https://y.test) <` + address + ">&#32;\n",
			[]*Node{typedLink("~a~", "https://y.test"), blank, linked, blank}},
		typedRow{"a tilde in struck text", paragraph, []*Node{typedText("a ~b "+address+" ", typedStruck)}, `~~a \~b <` + address + ">&#32;~~\n",
			[]*Node{typedText("a ~b ", typedStruck), typedText(address, linked.Marks[0], typedStruck), typedText(" ", typedStruck)}},
		typedRow{"loose stars that would pair, and a name with an underscore", paragraph, []*Node{typedText("f(a, *, b) and f(*, c) of my_name at " + address + " ")},
			`f(a, \*, b) and f(*, c) of my_name at <` + address + ">&#32;\n", []*Node{typedText("f(a, *, b) and f(*, c) of my_name at "), linked, blank}},
		typedRow{"loose underscores around words", paragraph, []*Node{typedText("_(so)_ " + address + " ")}, `\_(so)_ <` + address + ">&#32;\n", []*Node{typedText("_(so)_ "), linked, blank}},
		typedRow{"stars and underscores around words", paragraph, []*Node{typedText("*so* and _so_ " + address + " ")}, `\*so\* and \_so\_ <` + address + ">&#32;\n",
			[]*Node{typedText("*so* and _so_ "), linked, blank}},
		typedRow{"a tilde before a number and one in the address", paragraph, []*Node{typedText("Takes ~5 min, see https://x.test/a~b ")}, "Takes ~5 min, see <https://x.test/a~b>&#32;\n",
			[]*Node{typedText("Takes ~5 min, see "), typedLink("https://x.test/a~b", "https://x.test/a~b"), blank}},
		typedRow{"a tilde before a number and one in a link", paragraph, []*Node{typedText("Takes ~5 min, see "), typedLink("https://x.test/a~b", "https://x.test/a~b"), typedText(" and " + address + " ")},
			"Takes ~5 min, see https://x.test/a~b and <" + address + ">&#32;\n",
			[]*Node{typedText("Takes ~5 min, see "), typedLink("https://x.test/a~b", "https://x.test/a~b"), typedText(" and "), linked, blank}},
		typedRow{"a loose star before words between stars", paragraph, []*Node{typedText("f(a, *, b) and *so* " + address + " ")}, `f(a, *, b) and \*so\* <` + address + ">&#32;\n",
			[]*Node{typedText("f(a, *, b) and *so* "), linked, blank}},
		typedRow{"tildes that would pair in the words of a link that leads elsewhere", paragraph, []*Node{typedLink("https://x.test/~a~/b", "https://y.test"), typedText(" " + address + " ")},
			`[https://x.test/\~a~/b](https://y.test) <` + address + ">&#32;\n", []*Node{typedLink("https://x.test/~a~/b", "https://y.test"), blank, linked, blank}},
		typedRow{"stars that would pair in the words of a link that leads elsewhere", paragraph, []*Node{typedLink("https://x.test/*(a)*/b", "https://y.test"), typedText(" " + address + " ")},
			`[https://x.test/\*(a)*/b](https://y.test) <` + address + ">&#32;\n", []*Node{typedLink("https://x.test/*(a)*/b", "https://y.test"), blank, linked, blank}},
		typedRow{"loose stars that close nothing", paragraph, []*Node{typedText("f(a, *, b) and f(c, *, d) of my_name at " + address + " ")},
			"f(a, *, b) and f(c, *, d) of my_name at <" + address + ">&#32;\n", []*Node{typedText("f(a, *, b) and f(c, *, d) of my_name at "), linked, blank}},
		typedRow{"a loose star and bold text", paragraph, []*Node{typedText("so", typedBold), typedText(" f(a, *, b) " + address + " ")}, `**so** f(a, \*, b) <` + address + ">&#32;\n",
			[]*Node{typedText("so", typedBold), typedText(" f(a, *, b) "), linked, blank}},
		typedRow{"characters of more than one byte before the address and in it", paragraph, []*Node{typedText("é 😀 https://x.test/é ")}, "é 😀 <https://x.test/é>&#32;\n",
			[]*Node{typedText("é 😀 "), typedLink("https://x.test/é", "https://x.test/é"), blank}},
	))
	typedRow{"a link, a tilde and a blank right behind an address", paragraph, []*Node{typedText("see https://x.test/b"), linked, typedText("~ ")}, "see <https://x.test/b>" + address + "~&#32;\n", nil}.stores(t)
	typedRow{"a link, a tilde and a blank right behind an address in struck text", paragraph,
		[]*Node{typedText("see https://x.test/b", typedStruck), typedLink(address, address, typedStruck), typedText("~ ", typedStruck)}, "~~see <https://x.test/b>" + address + "\\~&#32;~~\n", nil}.stores(t)
	for _, row := range []typedRow{
		{"an exclamation mark right before an address in brackets", paragraph, []*Node{typedText("wow!https://x.test/a> ")}, `wow\![https://x.test/a>](https://x.test/a>)&#32;` + "\n", nil},
		{"an exclamation mark and a pipe in a table cell", "| h |\n| --- |\n| x |\n", []*Node{typedText("!https://x.test/a|b ")},
			"| h |\n| --- |\n| " + `\![https://x.test/a\|b](https://x.test/a\|b)&#32;` + " |\n", nil},
		{"an exclamation mark behind a backslash", paragraph, []*Node{typedText(`\!https://x.test/a> `)}, `\\\![https://x.test/a>](https://x.test/a>)&#32;` + "\n", nil},
		{"two addresses behind a tag that italic text completes", paragraph, []*Node{typedText(`<b a="`), typedText("x", typedItalic), typedText(`"> https://x.test/b and https://x.test/a `)},
			`\<b a="*x*"> https://x.test/b and <https://x.test/a>&#32;` + "\n", nil},
		{"tildes that would pair across a line break behind a tag that italic text completes", paragraph,
			[]*Node{typedText(`<b a="`), typedText("x", typedItalic), typedText(`"> ~see https://x.test/a`), typedLineBreak, typedText("then~ now")},
			`\<b a="*x*"> \~see <https://x.test/a>` + "\\\nthen~ now\n", nil},
		{"tildes that would pair in an address in brackets", paragraph, []*Node{typedText("[see https://x.test/~a~/b] and https://x.test/a ")},
			`[see https://x.test/\~a~/b] and <https://x.test/a>&#32;` + "\n", nil},
		{"an exclamation mark before an address in angle brackets", paragraph, []*Node{typedText("wow!https://x.test/a ")}, "wow!<https://x.test/a>&#32;\n", nil},
	} {
		row.stores(t)
	}
	typedRow{"a blank at the end of italic text before a word", paragraph, []*Node{typedText(address+" ", typedItalic), typedText("next")}, "*<" + address + ">&#32;*next\n", nil}.stores(t)
}

func TestALastBlankThatNoLinkKeepsOutOfATypedAddressIsLeftOut(t *testing.T) {
	t.Parallel()
	const address = "https://x.test/a"
	linked, blank := typedLink(address, address), typedText(" ")
	storesAndReadsBack(t, []typedRow{
		{"italic text right before the address, and a last line break", "x\n", []*Node{typedText("e", typedItalic), typedText(address + " "), typedLineBreak}, "*e*" + address + "\n", []*Node{typedText("e", typedItalic), linked}},
		{"italic text right before the address in a heading", "# x\n", []*Node{typedText("e", typedItalic), typedText(address + "\t"), typedLineBreak}, "# *e*" + address + "\n", []*Node{typedText("e", typedItalic), linked}},
		{"a word right before an address in italic text, and a last line break", "x\n", []*Node{typedText("b"), typedText(address, typedItalic), blank, typedLineBreak}, "b*" + address + "*\n",
			[]*Node{typedText("b"), typedLink(address, address, typedItalic)}},
		{"italic and bold text that meet before the address", "x\n", []*Node{typedText("so", typedItalic), typedText("see", typedBold), typedText(" " + address + " ")}, "*so***see** " + address + "\n",
			[]*Node{typedText("so", typedItalic), typedText("see", typedBold), blank, linked}},
	})
}

func TestTildesAroundATypedAddressStayText(t *testing.T) {
	t.Parallel()
	const address = "https://x.test/a"
	linked, bold := typedLink(address, address), typedLink(address, address)
	bold.Marks = append(bold.Marks, typedBold)
	storesAndReadsBack(t, []typedRow{
		{"tildes, and a last line break", "x\n", []*Node{typedText("~" + address + "~"), typedLineBreak}, `\~` + address + "~\n", []*Node{typedText("~"), linked, typedText("~")}},
		{"tildes around words and the address", "x\n", []*Node{typedText("~see " + address + "~")}, `\~see ` + address + "~\n", []*Node{typedText("~see "), linked, typedText("~")}},
		{"tildes around brackets", "x\n", []*Node{typedText("~(" + address + ")~")}, `\~(` + address + ")~\n", []*Node{typedText("~("), linked, typedText(")~")}},
		{"stars right after a bold address, and a last line break", "x\n", []*Node{typedText(address, typedBold), typedText("*b*"), typedLineBreak}, "**<" + address + `>**\*b\*` + "\n",
			[]*Node{bold, typedText("*b*")}},
	})
	typedRow{"a tilde before an address and bold text that opens with a blank", "x\n", []*Node{typedText("~www.x.test/a"), typedText(" s", typedBold)}, `~[www.x.test/a](http://www.x.test/a)**&#32;s**` + "\n", nil}.stores(t)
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
		{"after an open bracket in an address that its host ends", paragraph, []*Node{typedText("https://a_b.c_.d.e/[ https://x.test/a*b*c")}, `https://a_b.c\_.d.e/[ https://x.test/a\*b\*c` + "\n", nil},
		{"inside brackets that open in an address that its host ends", paragraph, []*Node{typedText("https://a_b.c_.d.e/[ https://x.test/a*b*c]")}, `https://a_b.c\_.d.e/[ https://x.test/a\*b\*c]` + "\n", nil},
		{"after closed brackets in an address that its host ends", paragraph, []*Node{typedText("https://a_b.c_.d.e/[x] https://x.test/a*b*c")}, `https://a_b.c\_.d.e/[x] https://x.test/a*b*c` + "\n", nil},
		{"tildes in an address that its host ends, which strike what stands between them", paragraph, []*Node{typedText("https://a_b.c_.d.e/~a~ https://x.test/a*b*c")}, `https://a_b.c\_.d.e/~a~ https://x.test/a*b*c` + "\n", nil},
		{"a host with no dot, which is no link as text", paragraph, []*Node{typedText("https://localhost/Go_(a)_b")}, `https\://localhost/Go\_(a)\_b` + "\n", nil},
		{"a pipe in a table cell", cell, []*Node{typedText("https://x.test/?a|b")}, "| h |\n| --- |\n| https://x.test/?a\\|b |\n", nil},
		{"a last blank after another word", paragraph, []*Node{typedText("https://x.test/a now ")}, "https://x.test/a now&#32;\n", nil},
		{"two last blanks", paragraph, []*Node{typedText("https://x.test/a  ")}, "https://x.test/a &#32;\n", nil},
		{"a last blank after a link", paragraph, []*Node{typedLink("https://x.test/a", "https://x.test/a"), typedText(" ")}, "<https://x.test/a>&#32;\n", nil},
		{"tildes that open nothing", paragraph, []*Node{typedText("~/a and ~/b, see https://x.test/a now")}, "~/a and ~/b, see https://x.test/a now\n", nil},
		{"a tilde before an address that holds one", paragraph, []*Node{typedText("~https://x.test/a~b")}, "~https://x.test/a~b\n", nil},
		{"one tilde before an address and two behind it", paragraph, []*Node{typedText("~https://x.test/a~~")}, "~https://x.test/a~~\n", nil},
		{"tildes right behind a mail address", paragraph, []*Node{typedText("_g@a.test~a~ and https://x.test/a now")}, `\_g@a.test~a~ and https://x.test/a now` + "\n", nil},
		{"tildes in a word that only the reader takes for an address", paragraph, []*Node{typedText("https://a.b_.test/~a~ https://x.test/a now")}, `https://a.b\_.test/~a~ https://x.test/a now` + "\n", nil},
		{"a star and a last blank behind an address that italic text touches", paragraph, []*Node{typedText("so", typedItalic), typedText("https://x.test/a* ")}, `*so*https://x.test/a\*&#32;` + "\n", nil},
		{"a star that nothing closes", paragraph, []*Node{typedText("f(a, *, b) and *so* https://x.test/a now")}, `f(a, *, b) and \*so\* https://x.test/a now` + "\n", nil},
		{"a word right before an address and a blank in italic text", paragraph, []*Node{typedText("so"), typedText("https://x.test/a ", typedItalic)}, "so*https://x.test/a&#32;*\n", nil},
		{"a word right after an address in italic text", paragraph, []*Node{typedText("https://x.test/a", typedItalic), typedText("next")}, "*https://x.test/a*next\n", nil},
		{"brackets in an address", paragraph, []*Node{typedText("https://x.test/[a](b)")}, `https://x.test/\[a]\(b)` + "\n", nil},
	} {
		row.stores(t)
	}
}
