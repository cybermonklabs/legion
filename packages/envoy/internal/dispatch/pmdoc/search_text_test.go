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
			want:     "47011 001522",
		},
		{
			name:     "formatting keeps fragments separate beside query URL",
			markdown: "47011**001522** https://ci.example.org?run=47011001522",
			want:     "47011 001522",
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
			want:     "before after",
		},
		{
			name:     "query URL",
			markdown: "before https://example.test/runs?id=6144829201&attempt=2 after",
			want:     "before after",
		},
		{
			name:     "literal beside URL",
			markdown: "6144829201 https://example.test/runs/6144829201 6144829201",
			want:     "6144829201 6144829201",
		},
		{
			name:     "removed address separates literal from word",
			markdown: "6144829201<https://example.test/runs/6144829202>finished",
			want:     "6144829201 finished",
		},
		{
			name:     "removed address separates numeric fragments",
			markdown: "61448<https://example.test/runs/6144829202>29201",
			want:     "61448 29201",
		},
		{
			name:     "raw URL with sixteen underscore segments",
			markdown: "before https://example.test/a01_a02_a03_a04_a05_a06_a07_a08_a09_a10_a11_a12_a13_a14_a15_a16_6144829201 after",
			want:     "before after",
		},
		{
			name:     "real double whitespace after long underscore URL",
			markdown: "before https://example.test/a01_a02_a03_a04_a05_a06_a07_a08_a09_a10_a11_a12_a13_a14_a15_a16_  6144829201 after",
			want:     "before _ 6144829201 after",
		},
		{
			name:     "real single whitespace after long underscore URL",
			markdown: "before https://example.test/a01_a02_a03_a04_a05_a06_a07_a08_a09_a10_a11_a12_a13_a14_a15_a16_ 6144829201 after",
			want:     "before _ 6144829201 after",
		},
		{
			name:     "real whitespace after short underscore URL",
			markdown: "before https://example.test/a_ 6144829201 after",
			want:     "before _ 6144829201 after",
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
			want:     "before after",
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
			want:     "before after",
		},
		{
			name:     "URI in fenced code",
			markdown: "```text\nbefore https://example.test/runs/6144829201 after\n```\n",
			want:     "before after",
		},
		{
			name:     "code URI keeps neighboring quoted literal",
			markdown: "`[\"https://example.test/runs/6144829202\",\"6144829201\"]`",
			want:     "[\" \",\"6144829201\"]",
		},
		{
			name:     "Dispatch URI in code",
			markdown: "`before dispatch://CORE-1/runs/6144829201 after`",
			want:     "before after",
		},
		{
			name:     "compact table keeps text after address",
			markdown: "|address|literal|\n|---|---|\n|https://example.test/runs/6144829201|6144829201|\n",
			want:     "address literal 6144829201",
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
			name:     "display refusal keeps literal code and removes URI",
			markdown: "```go&amp;x\n6144829201 https://example.test/runs/6144829202\n```\n",
			want:     "```go&amp;x 6144829201 ```",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := SearchTextOutsideLinkAddresses(test.markdown)
			if err != nil {
				t.Fatalf("SearchTextOutsideLinkAddresses(%q): %v", test.markdown, err)
			}
			if normalized := strings.Join(strings.Fields(got), " "); normalized != test.want {
				t.Errorf("SearchTextOutsideLinkAddresses(%q) = %q (raw %q), want %q", test.markdown, normalized, got, test.want)
			}
		})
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
