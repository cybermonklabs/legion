package pmdoc

import (
	"strings"
	"testing"
)

func TestSearchTextOutsideLinkAddresses(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		markdown string
		want     string
	}{
		{
			name:     "empty document",
			markdown: "",
			want:     "",
		},
		{
			name:     "plain literal",
			markdown: "run 6144829201 finished",
			want:     "run 6144829201 finished",
		},
		{
			name:     "longer numeric token",
			markdown: "run 161448292019 finished",
			want:     "run 161448292019 finished",
		},
		{
			name:     "underscore joined text",
			markdown: "run_6144829201_finished",
			want:     "run_6144829201_finished",
		},
		{
			name:     "italic literal",
			markdown: "run _6144829201_ finished",
			want:     "run 6144829201 finished",
		},
		{
			name:     "formatting keeps numeric fragments separate",
			markdown: "47011**001522** https://ci.example.org/run/47011001522",
			want:     "47011 001522 https://ci.example.org/run/xxxxxxxxxxx",
		},
		{
			name:     "formatting keeps fragments separate beside query URL",
			markdown: "47011**001522** https://ci.example.org?run=47011001522",
			want:     "47011 001522 https://ci.example.org?run=xxxxxxxxxxx",
		},
		{
			name:     "punctuation around formatted literal",
			markdown: "before (**6144829201**) after",
			want:     "before ( 6144829201 ) after",
		},
		{
			name:     "formatting separates negative sign",
			markdown: "-**6144829201**",
			want:     "- 6144829201",
		},
		{
			name:     "literal dotted suffix markers stay raw",
			markdown: "6144829201**.foo**",
			want:     "6144829201**.foo**",
		},
		{
			name:     "escaped punctuation stays raw",
			markdown: `6144829201\.5`,
			want:     `6144829201\.5`,
		},
		{
			name:     "character reference stays raw",
			markdown: "run &#54;144829201 finished",
			want:     "run &#54;144829201 finished",
		},
		{
			name:     "decimal stays intact",
			markdown: "run 6144829201.5 finished",
			want:     "run 6144829201.5 finished",
		},
		{
			name:     "negative stays intact",
			markdown: "run -6144829201 finished",
			want:     "run -6144829201 finished",
		},
		{
			name:     "dotted word stays intact",
			markdown: "run 6144829201.foo finished",
			want:     "run 6144829201.foo finished",
		},
		{
			name:     "word prefix stays intact",
			markdown: "run x6144829201 finished",
			want:     "run x6144829201 finished",
		},
		{
			name:     "word suffix stays intact",
			markdown: "run 6144829201x finished",
			want:     "run 6144829201x finished",
		},
		{
			name:     "repeated literal",
			markdown: "6144829201 and 6144829201",
			want:     "6144829201 and 6144829201",
		},
		{
			name:     "bare URL",
			markdown: "before https://example.test/runs/6144829201 after",
			want:     "before https://example.test/runs/xxxxxxxxxx after",
		},
		{
			name:     "query URL",
			markdown: "before https://example.test/runs?id=6144829201&attempt=2 after",
			want:     "before https://example.test/runs?id=xxxxxxxxxx&attempt=x after",
		},
		{
			name:     "literal beside URL",
			markdown: "6144829201 https://example.test/runs/6144829201 6144829201",
			want:     "6144829201 https://example.test/runs/xxxxxxxxxx 6144829201",
		},
		{
			name:     "bare link holding a quote masks the number after it",
			markdown: "before https://ci.example.org?run='47011001522' after",
			want:     "before https://ci.example.org?run='xxxxxxxxxxx' after",
		},
		{
			name:     "angle address stays between literal and word",
			markdown: "6144829201<https://example.test/runs/6144829202>finished",
			want:     "6144829201<https://example.test/runs/xxxxxxxxxx>finished",
		},
		{
			name:     "angle address stays between numeric fragments",
			markdown: "61448<https://example.test/runs/6144829202>29201",
			want:     "61448<https://example.test/runs/xxxxxxxxxx>29201",
		},
		{
			name:     "raw URL with sixteen underscore segments",
			markdown: "before https://example.test/a01_a02_a03_a04_a05_a06_a07_a08_a09_a10_a11_a12_a13_a14_a15_a16_6144829201 after",
			want:     "before https://example.test/axx_axx_axx_axx_axx_axx_axx_axx_axx_axx_axx_axx_axx_axx_axx_axx_xxxxxxxxxx after",
		},
		{
			name:     "real double whitespace after long underscore URL",
			markdown: "before https://example.test/a01_a02_a03_a04_a05_a06_a07_a08_a09_a10_a11_a12_a13_a14_a15_a16_  6144829201 after",
			want:     "before https://example.test/axx_axx_axx_axx_axx_axx_axx_axx_axx_axx_axx_axx_axx_axx_axx_axx_ 6144829201 after",
		},
		{
			name:     "real single whitespace after long underscore URL",
			markdown: "before https://example.test/a01_a02_a03_a04_a05_a06_a07_a08_a09_a10_a11_a12_a13_a14_a15_a16_ 6144829201 after",
			want:     "before https://example.test/axx_axx_axx_axx_axx_axx_axx_axx_axx_axx_axx_axx_axx_axx_axx_axx_ 6144829201 after",
		},
		{
			name:     "real whitespace after short underscore URL",
			markdown: "before https://example.test/a_ 6144829201 after",
			want:     "before https://example.test/a_ 6144829201 after",
		},
		{
			name:     "numeric Markdown label",
			markdown: "before [6144829201](https://example.test/runs/6144829202) after",
			want:     "before 6144829201 after",
		},
		{
			name:     "formatted Markdown label",
			markdown: "before [run **6144829201**](https://example.test/runs/6144829202) after",
			want:     "before run 6144829201 after",
		},
		{
			name:     "quoted link title",
			markdown: "before [report](https://example.test/runs/6144829201 \"run 6144829202\") after",
			want:     "before report after",
		},
		{
			name:     "parenthesized Markdown destination",
			markdown: "before [report](https://example.test/runs/(6144829201)) after",
			want:     "before report after",
		},
		{
			name:     "parenthesized bare URL path",
			markdown: "before https://example.test/runs/(6144829201) after",
			want:     "before https://example.test/runs/(xxxxxxxxxx) after",
		},
		{
			name:     "plain inline code",
			markdown: "before `6144829201` after",
			want:     "before 6144829201 after",
		},
		{
			name:     "dotted code call",
			markdown: "before `handlers[0](6144829201,opts.foo)` after",
			want:     "before handlers[0](6144829201,opts.foo) after",
		},
		{
			name:     "questioned code call",
			markdown: "before `handlers[0](6144829201?opts=foo)` after",
			want:     "before handlers[0](6144829201?opts=foo) after",
		},
		{
			name:     "fenced code call",
			markdown: "```go\nhandlers[0](6144829201,opts.foo)\n```\n",
			want:     "handlers[0](6144829201,opts.foo)",
		},
		{
			name:     "URI in inline code",
			markdown: "`before https://example.test/runs/6144829201?attempt=2 after`",
			want:     "before https://example.test/runs/xxxxxxxxxx?attempt=x after",
		},
		{
			name:     "URI in fenced code",
			markdown: "```text\nbefore https://example.test/runs/6144829201 after\n```\n",
			want:     "before https://example.test/runs/xxxxxxxxxx after",
		},
		{
			name:     "code URI keeps neighboring quoted literal",
			markdown: "`[\"https://example.test/runs/6144829202\",\"6144829201\"]`",
			want:     "[\"https://example.test/runs/xxxxxxxxxx\",\"6144829201\"]",
		},
		{
			name:     "bracketed query address in inline code",
			markdown: "`curl https://ci.example.org?filter[run_id]=47011001522`",
			want:     "curl https://ci.example.org?filter[run_id]=xxxxxxxxxxx",
		},
		{
			name:     "bracketed query addresses in fenced code keep the next line's literal",
			markdown: "```sh\ncurl https://ci.example.org?filter[run_id]=47011001522\ncurl https://ci.example.org?run_ids[]=47011001522\necho 6144829201\n```\n",
			want:     "curl https://ci.example.org?filter[run_id]=xxxxxxxxxxx curl https://ci.example.org?run_ids[]=xxxxxxxxxxx echo 6144829201",
		},
		{
			name:     "bracketed query address in a fenced table keeps the next cell's literal",
			markdown: "```text\n|https://ci.example.org?run_ids[]=47011001522|6144829201|\n```\n",
			want:     "|https://ci.example.org?run_ids[]=xxxxxxxxxxx |6144829201|",
		},
		{
			name:     "bracketed query address as a code index keeps the assigned literal",
			markdown: "`runs[https://ci.example.org?filter[run_id]=47011001522]=6144829201`",
			want:     "runs[https://ci.example.org?filter[run_id]=xxxxxxxxxxx ]=6144829201",
		},
		{
			name:     "unlinked address in text ends at the parenthesis around it",
			markdown: "before (dispatch://CORE-1/runs/47011001522)6144829201 after",
			want:     "before (dispatch://CORE-x/runs/xxxxxxxxxxx )6144829201 after",
		},
		{
			name:     "tag split across lines keeps its attribute inside it",
			markdown: "before <span\n data-run=6144829201>label</span> after",
			want:     "before <span data-run=6144829201>label</span> after",
		},
		{
			name:     "Dispatch URI in code",
			markdown: "`before dispatch://CORE-1/runs/6144829201 after`",
			want:     "before dispatch://CORE-x/runs/xxxxxxxxxx after",
		},
		{
			name:     "compact table keeps text after address",
			markdown: "|address|literal|\n|---|---|\n|https://example.test/runs/6144829201|6144829201|\n",
			want:     "address literal https://example.test/runs/xxxxxxxxxx 6144829201",
		},
		{
			name:     "table cells stay separate",
			markdown: "|left|right|\n|---|---|\n|61448|29201|\n",
			want:     "left right 61448 29201",
		},
		{
			name:     "blocks stay separate",
			markdown: "61448\n\n29201\n",
			want:     "61448 29201",
		},
		{
			name:     "list items stay separate",
			markdown: "- 61448\n- 29201\n",
			want:     "61448 29201",
		},
		{
			name:     "angle destination with a space",
			markdown: "before [report](<https://example.test/runs/6144829201 tail>) after",
			want:     "before report after",
		},
		{
			name:     "relative reference definition",
			markdown: "before [report][run] after\n\n[run]: ../runs/6144829201\n",
			want:     "before report after",
		},
		{
			name:     "reference definition alone",
			markdown: "[run]: ../runs/6144829201\n",
			want:     "",
		},
		{
			name:     "display refusal keeps literal code and masks URI",
			markdown: "```go&amp;x\n6144829201 https://example.test/runs/6144829202\n```\n",
			want:     "```go&amp;x 6144829201 https://example.test/runs/xxxxxxxxxx ```",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			checkSearchText(t, test.markdown, test.want)
		})
	}
	t.Run("in every place", testSearchTextInEveryPlace)
	t.Run("token context", testSearchTextTokenContext)
	t.Run("document blocks", testSearchTextDocumentBlocks)
}

func testSearchTextInEveryPlace(t *testing.T) {
	const number = "47011001522"
	places := []struct {
		name, markdown, text string
		code                 bool
	}{
		{name: "paragraph", markdown: "TEXT\n\nDEFINITION\n", text: "TEXT"},
		{name: "list", markdown: "- TEXT\n\nDEFINITION\n", text: "TEXT"},
		{name: "table cell", markdown: "|place|link|\n|---|---|\n|cell|TEXT|\n\nDEFINITION\n", text: "place link cell TEXT"},
		{name: "quote", markdown: "> TEXT\n\nDEFINITION\n", text: "TEXT"},
		{name: "heading", markdown: "## TEXT\n\nDEFINITION\n", text: "TEXT"},
		{name: "inline code", markdown: "`` TEXT DEFINITION ``\n", text: "TEXT DEFINITION", code: true},
		{name: "code block", markdown: "```text\nTEXT DEFINITION\n```\n", text: "TEXT DEFINITION", code: true},
	}
	forms := []struct {
		name, markdown, definition        string
		inProse, inCode, definitionInCode string
	}{
		{name: "bare address", markdown: "https://ci.example.org/runs/RUN", inProse: "https://ci.example.org/runs/MASKEND"},
		{name: "query address", markdown: "https://ci.example.org?run=RUN", inProse: "https://ci.example.org?run=MASKEND"},
		{name: "bracketed query address", markdown: "https://ci.example.org?filter[run_id]=RUN", inProse: "https://ci.example.org?filter[run_id]=MASKEND"},
		{name: "empty bracket query address", markdown: "https://ci.example.org?run_ids[]=RUN", inProse: "https://ci.example.org?run_ids[]=MASKEND"},
		{name: "nested bracket query address", markdown: "https://ci.example.org?filter[run[id]]=RUN", inProse: "https://ci.example.org?filter[run[id]]=MASKEND"},
		{name: "parenthesized path", markdown: "https://ci.example.org/runs/(RUN)", inProse: "https://ci.example.org/runs/(MASK)END"},
		{name: "braced path", markdown: "https://ci.example.org/runs/{RUN}", inProse: "https://ci.example.org/runs/{MASK}END"},
		{name: "IPv6 address", markdown: "http://[2001:db8::1]:8080/runs/RUN", inProse: "http://[xxxx:dbx::x]:xxxx/runs/MASKEND"},
		{name: "www address", markdown: "www.ci.example.org/runs/RUN", inProse: "www.ci.example.org/runs/MASKEND"},
		{name: "Dispatch address", markdown: "dispatch://CORE-1/runs/RUN", inProse: "dispatch://CORE-x/runs/MASKEND"},
		{name: "angle address", markdown: "<https://ci.example.org/runs/RUN>", inProse: "<https://ci.example.org/runs/MASKEND>"},
		{name: "link", markdown: "[LABEL](https://ci.example.org/runs/RUN)", inProse: "LABEL", inCode: "[LABEL](https://ci.example.org/runs/MASKEND)"},
		{name: "titled link", markdown: `[LABEL](https://ci.example.org/runs/RUN "report")`, inProse: "LABEL", inCode: `[LABEL](https://ci.example.org/runs/MASKEND "report")`},
		{name: "mail link", markdown: "[LABEL](mailto:run-RUN@ci.example.org)", inProse: "LABEL", inCode: "[LABEL](mailto:run-MASK@ci.example.orgEND)"},
		{name: "angle destination with a space", markdown: "[LABEL](<https://ci.example.org/a b?run=RUN>)", inProse: "LABEL", inCode: "[LABEL](<https://ci.example.org/aEND b?run=RUN>)"},
		{name: "relative link", markdown: "[LABEL](../runs/RUN)", inProse: "LABEL", inCode: "[LABEL](../runs/RUN)"},
		{name: "address as the label", markdown: "[https://ci.example.org/build](RUN)", inProse: "https://ci.example.org/buildEND", inCode: "[https://ci.example.org/buildEND](RUN)"},
		{name: "image", markdown: "![LABEL](https://ci.example.org/runs/RUN.png)", inProse: "LABEL", inCode: "![LABEL](https://ci.example.org/runs/MASK.pngEND)"},
		{name: "reference link", markdown: "[LABEL][run]", definition: "[run]: https://ci.example.org/runs/RUN", inProse: "LABEL", inCode: "[LABEL][run]", definitionInCode: "[run]: https://ci.example.org/runs/MASKEND"},
		{name: "relative reference link", markdown: "[LABEL][run]", definition: "[run]: ../runs/RUN", inProse: "LABEL", inCode: "[LABEL][run]", definitionInCode: "[run]: ../runs/RUN"},
		{name: "quoted tag address", markdown: `<a href="https://ci.example.org/runs/RUN">LABEL</a>`, inProse: `<a href="https://ci.example.org/runs/MASKEND">LABEL</a>`},
		{name: "unquoted tag address", markdown: "<a href=https://ci.example.org/runs/RUN>LABEL</a>", inProse: "<a href=https://ci.example.org/runs/MASKEND>LABEL</a>"},
		{name: "tag attribute", markdown: "<span data-run=RUN>LABEL</span>", inProse: "<span data-run=RUN>LABEL</span>"},
	}
	positions := []struct {
		name, around, run, label string
		codeOnly                 bool
	}{
		{name: "in the address", around: "FORM", run: number, label: "build"},
		{name: "in the label", around: "FORM", run: "latest", label: number},
		{name: "before", around: number + " FORM", run: "latest", label: "build"},
		{name: "after", around: "FORM " + number, run: "latest", label: "build"},
		{name: "after a double quote", around: `FORM"` + number, run: "latest", label: "build", codeOnly: true},
		{name: "after a single quote", around: "FORM'" + number, run: "latest", label: "build", codeOnly: true},
		{name: "after a backtick", around: "FORM`" + number, run: "latest", label: "build", codeOnly: true},
		{name: "after a less-than sign", around: "FORM<" + number, run: "latest", label: "build", codeOnly: true},
		{name: "after a greater-than sign", around: "FORM>" + number, run: "latest", label: "build", codeOnly: true},
		{name: "after a pipe", around: "FORM|" + number, run: "latest", label: "build", codeOnly: true},
		{name: "after parentheses", around: "(FORM)" + number, run: "latest", label: "build", codeOnly: true},
		{name: "after square brackets", around: "[FORM]" + number, run: "latest", label: "build", codeOnly: true},
		{name: "after braces", around: "{FORM}" + number, run: "latest", label: "build", codeOnly: true},
	}
	spaceAfterAddress := strings.NewReplacer("END)", " )", "END]", " ]", "END}", " }", "END|", " |", "END`", " `", "END", "")
	for _, place := range places {
		for _, form := range forms {
			for _, position := range positions {
				if position.codeOnly && !place.code || position.label == number && !strings.Contains(form.markdown, "LABEL") {
					continue
				}
				mask := position.run
				if position.run == number {
					mask = strings.Repeat("x", len(number))
				}
				fill := func(layout, text, definition string) string {
					filled := strings.NewReplacer("TEXT", strings.Replace(position.around, "FORM", text, 1), "DEFINITION", definition).Replace(layout)
					return strings.NewReplacer("RUN", position.run, "LABEL", position.label, "MASK", mask).Replace(filled)
				}
				visible := form.inProse
				if place.code && form.inCode != "" {
					visible = form.inCode
				}
				want := spaceAfterAddress.Replace(fill(place.text, visible, form.definitionInCode))
				t.Run(place.name+"/"+form.name+"/"+position.name, func(t *testing.T) {
					checkSearchText(t, fill(place.markdown, form.markdown, form.definition), want)
				})
			}
		}
	}
}

func testSearchTextTokenContext(t *testing.T) {
	for _, test := range []struct {
		name, markdown, want string
	}{
		{
			name:     "number after inline code",
			markdown: "`a <b` run 47011001522 -> passed",
			want:     "a <b | run 47011001522 -> passed",
		},
		{
			name:     "number inside inline code",
			markdown: "before `a <b 47011001522` -> passed",
			want:     "before | a <b 47011001522 | -> passed",
		},
		{
			name:     "number after a link label",
			markdown: "[a <b](https://ci.example.org/build) run 47011001522 -> passed",
			want:     "a <b | run 47011001522 -> passed",
		},
		{
			name:     "number after italics",
			markdown: "*a <b* run 47011001522 -> passed",
			want:     "a <b | run 47011001522 -> passed",
		},
		{
			name:     "number after an angle address",
			markdown: "a <b <https://ci.example.org/build> run 47011001522 -> passed",
			want:     "a <b <https://ci.example.org/build> run 47011001522 -> passed",
		},
		{
			name:     "number after an address inside code",
			markdown: "`a <b https://ci.example.org?run_ids[]=6144829201 run 47011001522 -> passed`",
			want:     "a <b https://ci.example.org?run_ids[]=xxxxxxxxxx run 47011001522 -> passed",
		},
		{
			name:     "attribute after an unquoted address",
			markdown: "<a href=https://ci.example.org/x data-run=47011001522>label</a> https://ci.example.org?run=47011001522",
			want:     "<a href=https://ci.example.org/x data-run=47011001522>label</a> https://ci.example.org?run=xxxxxxxxxxx",
		},
		{
			name:     "attribute after an unquoted bracketed address",
			markdown: "<a href=https://ci.example.org/x?f[a]=1 data-run=47011001522>label</a> https://ci.example.org?run=47011001522",
			want:     "<a href=https://ci.example.org/x?f[a]=x data-run=47011001522>label</a> https://ci.example.org?run=xxxxxxxxxxx",
		},
		{
			name:     "formatted fragments remain separate",
			markdown: "47011**001522**",
			want:     "47011 | 001522",
		},
		{
			name:     "number on the next line of a quote",
			markdown: "> a <b\n> in run 47011001522 -> passed",
			want:     "a <b | in run 47011001522 -> passed",
		},
		{
			name:     "number on the next line of code in a quote",
			markdown: "> ```text\n> a <b\n> in run 47011001522 -> passed\n> ```\n",
			want:     "a <b | in run 47011001522 -> passed",
		},
		{
			name:     "inline tag over two lines of a quote",
			markdown: "> before <span\n> data-run=47011001522>label</span> after",
			want:     "before <span | data-run=47011001522>label</span> after",
		},
		{
			name:     "HTML block over two lines of a quote",
			markdown: "> <div\n> data-run=47011001522>label</div>\n",
			want:     "<div | data-run=47011001522>label</div>",
		},
		{
			name:     "list markers separate items",
			markdown: "- 61448\n- 29201\n",
			want:     "61448 | 29201",
		},
		{
			name:     "blank line between paragraphs stays whitespace",
			markdown: "61448\n\n29201\n",
			want:     "61448 29201",
		},
		{
			name:     "indentation in a list item stays whitespace",
			markdown: "- run 47011001522\n  passed\n",
			want:     "run 47011001522 passed",
		},
		{
			name:     "ordinary soft break stays whitespace",
			markdown: "run 47011001522\npassed",
			want:     "run 47011001522 passed",
		},
		{
			name:     "raw HTML keeps its tag whitespace",
			markdown: "before <span\n data-run=47011001522>label</span> after",
			want:     "before <span data-run=47011001522>label</span> after",
		},
		{
			name:     "HTML block keeps its tag whitespace",
			markdown: "<div\n data-run=47011001522>label</div>\n",
			want:     "<div data-run=47011001522>label</div>",
		},
		{
			name:     "copied code keeps its tag whitespace",
			markdown: "```html\n<span\n data-run=47011001522>label</span>\n```\n",
			want:     "<span data-run=47011001522>label</span>",
		},
		{
			name:     "copied table bars remain beside a masked address",
			markdown: "```text\nbefore |https://ci.example.org?run_ids[]=6144829201|47011001522| after\n```\n",
			want:     "before |https://ci.example.org?run_ids[]=xxxxxxxxxx |47011001522| after",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := SearchTextOutsideLinkAddresses(test.markdown)
			if err != nil {
				t.Fatalf("SearchTextOutsideLinkAddresses(%q): %v", test.markdown, err)
			}
			normalized := strings.Trim(strings.Join(strings.Fields(got), " "), " |")
			if normalized != test.want {
				t.Errorf("SearchTextOutsideLinkAddresses(%q) = %q (raw %q), want %q", test.markdown, normalized, got, test.want)
			}
		})
	}
}

func testSearchTextDocumentBlocks(t *testing.T) {
	const ask = ":::ask{#choice}\nRun 47011001522 passed?\n\n- Keep\n- Drop\n:::\n"
	for _, test := range []struct{ name, markdown, want string }{
		{"actual ask", ask, ":::ask{#choice} Run 47011001522 passed? Keep Drop"},
		{"actual ask between fragments", "47011\n\n" + ask + "\n001522\n", "47011 :::ask{#choice} Run 47011001522 passed? Keep Drop 001522"},
		{"actual ask in a quote", "> :::ask{#choice}\n> Run 47011001522 passed?\n>\n> - Keep\n> - Drop\n> :::\n", ":::ask{#choice} Run 47011001522 passed? Keep Drop"},
		{"actual ask in a list", "- :::ask{#choice}\n  Run 47011001522 passed?\n\n  - Keep\n  - Drop\n  :::\n", ":::ask{#choice} Run 47011001522 passed? Keep Drop"},
		{"fenced fragments", "```text\n47011:::ask{}:::001522\n```\n", "47011:::ask{}:::001522"},
		{"fenced example", "```markdown\n" + ask + "```\n", ":::ask{#choice} Run 47011001522 passed? - Keep - Drop :::"},
		{"indented example", "    :::ask{}\n    Run 47011001522 passed.\n    :::\n", ":::ask{} Run 47011001522 passed. :::"},
		{"inline example", "`:::ask{} Run 47011001522 passed. :::`", ":::ask{} Run 47011001522 passed. :::"},
		{"ask beside an address", ask + "\nhttps://ci.example.org?run=47011001522", ":::ask{#choice} Run 47011001522 passed? Keep Drop https://ci.example.org?run=xxxxxxxxxxx"},
		{"plan bindings are addresses", ":::plan_task{#choice needs=\"dispatch://CORE-1/spec#b-47011001522\" issue=\"dispatch://CORE-47011001522\"}\nKeep the harbour log.\n:::\n", ":::plan_task{#choice needs=\"dispatch://CORE-x/spec#b-xxxxxxxxxxx\" issue=\"dispatch://CORE-xxxxxxxxxxx\"} Keep the harbour log."},
		{"plan body literal", ":::plan_task{#choice needs=\"dispatch://CORE-1/spec#b-6144829201\"}\nRun 47011001522 passed.\n:::\n", ":::plan_task{#choice needs=\"dispatch://CORE-x/spec#b-xxxxxxxxxx\"} Run 47011001522 passed."},
		{"fenced plan bindings", "```markdown\n:::plan_task{#choice needs=\"47011001522\"}\nKeep the harbour log.\n:::\n```\n", ":::plan_task{#choice needs=\"47011001522\"} Keep the harbour log. :::"},
		{"indented plan bindings", "    :::plan_task{#choice needs=\"47011001522\"}\n    Keep the harbour log.\n    :::\n", ":::plan_task{#choice needs=\"47011001522\"} Keep the harbour log. :::"},
		{"inline plan bindings", "`:::plan_task{#choice needs=\"47011001522\"}`", ":::plan_task{#choice needs=\"47011001522\"}"},
	} {
		t.Run(test.name, func(t *testing.T) {
			checkSearchText(t, test.markdown, test.want)
		})
	}
	t.Run("quoted asks retain footnote context", func(t *testing.T) {
		markdown := "> :::ask{#first}\n> Run 47011001522 passed?\n>\n> - Keep\n> - Drop\n> :::\n>\n" +
			"> :::ask{#second}\n> Another question?\n>\n> [^source]: A note.\n> :::\n>\n> See this[^source].\n\n" +
			"https://ci.example.org?run=47011001522"
		got, err := SearchTextOutsideLinkAddresses(markdown)
		if err != nil {
			t.Fatal(err)
		}
		for _, visible := range []string{"Run 47011001522 passed?", "Another question?", "A note.", "See this", "https://ci.example.org?run=xxxxxxxxxxx"} {
			if !strings.Contains(got, visible) {
				t.Errorf("projection = %q, want visible text %q", got, visible)
			}
		}
	})
}

func checkSearchText(t *testing.T, markdown, want string) {
	t.Helper()
	got, err := SearchTextOutsideLinkAddresses(markdown)
	if err != nil {
		t.Fatalf("SearchTextOutsideLinkAddresses(%q): %v", markdown, err)
	}
	withoutSeparators := func(value string) string {
		var words []string
		for _, word := range strings.Fields(value) {
			if word != "|" {
				words = append(words, word)
			}
		}
		return strings.Join(words, " ")
	}
	if normalized := withoutSeparators(got); normalized != withoutSeparators(want) {
		t.Errorf("SearchTextOutsideLinkAddresses(%q) = %q (raw %q), want %q", markdown, normalized, got, want)
	}
}

func BenchmarkSearchTextOutsideLinkAddresses(b *testing.B) {
	paragraph := strings.Repeat("The run 6144829201 finished with a visible result. ", 128) +
		"[report](https://example.test/runs/6144829202)\n\n" +
		"`handlers[0](6144829201,opts.foo)` https://example.test/runs/6144829202\n\n"
	for _, bench := range []struct {
		name     string
		markdown string
	}{
		{name: "PlainField", markdown: "run 6144829201 finished"},
		{name: "MarkdownLarge", markdown: strings.Repeat(paragraph, 256)},
	} {
		b.Run(bench.name, func(b *testing.B) {
			b.SetBytes(int64(len(bench.markdown)))
			b.ReportAllocs()
			for b.Loop() {
				if _, err := SearchTextOutsideLinkAddresses(bench.markdown); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
