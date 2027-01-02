import subprocess, sys
sys.path.insert(0, __import__('os').environ['TMPDIR'] + '/st')
from gitw import *
B = git('rev-parse', 'origin/main').decode().strip()
F, FT, ET, AT = D + 'pmdoc/find.go', D + 'pmdoc/find_test.go', D + 'docs/edits_test.go', D + 'api/tests/documents/anchors_test.go'
find = sub(show(B, F), [
 ("!hasInlineMarkup(rendered.marks) && !holdsCharacterReference(quote) {", "!hasInlineMarkup(rendered.marks) && !holdsCharacterReference(quote) && !holdsEscape(quote) {"),
 ("func hasInlineMarkup(marks []inlineMarkup) bool {", '''func holdsEscape(value string) bool {
	for index := range len(value) - 1 {
		if value[index] == '\\\\' && isASCIIPunctuation(value[index+1]) {
			return true
		}
	}
	return false
}

func hasInlineMarkup(marks []inlineMarkup) bool {'''),
])
ft = sub(show(B, FT), [
 ('''			quote:    "See <https://example.com>",
			want:     Range{From: 1, To: 24},
		},
''', '''			quote:    "See <https://example.com>",
			want:     Range{From: 1, To: 24},
		},
		{
			name:     "escaped underscore",
			markdown: "The foo\\\\_bar flag.\\n",
			quote:    `foo\\_bar`,
			want:     Range{From: 5, To: 12},
		},
		{
			name:     "escaped bracket",
			markdown: "\\\\[x] marks a done item.\\n",
			quote:    `\\[x] marks`,
			want:     Range{From: 1, To: 10},
		},
		{
			name:     "escaped list marker",
			markdown: "1\\\\. July is first.\\n",
			quote:    `1\\. July`,
			want:     Range{From: 1, To: 8},
		},
		{
			name:     "escaped backslash",
			markdown: "Open C:\\\\\\\\dir now.\\n",
			quote:    `C:\\\\dir`,
			want:     Range{From: 6, To: 12},
		},
		{
			name:     "escaped underscore inside bold text",
			markdown: "The **foo\\\\_bar** flag.\\n",
			quote:    `foo\\_bar`,
			want:     Range{From: 5, To: 12},
		},
		{
			name:     "escaped underscore in a heading quoted with its marker",
			markdown: "# foo\\\\_bar flag\\n\\nThe foo\\\\_bar flag.\\n",
			quote:    `# foo\\_bar flag`,
			want:     Range{From: 1, To: 13},
		},
'''),
 ('''		{name: "code block", markdown: "```text\\ncode\\n```\\n", quote: "`code`"},
''', '''		{name: "code block", markdown: "```text\\ncode\\n```\\n", quote: "`code`"},
		{name: "backslash before a letter", markdown: "C:temp\\n", quote: `C:\\temp`},
'''),
 ('''func TestFindQuoteMissNamesThreeNearestBlocksInOrder(t *testing.T) {
''', '''func TestFindQuoteTakesTheBackslashesOfTheTextBeforeThoseOfMarkdown(t *testing.T) {
	t.Parallel()
	doc, err := Parse("Write `foo\\\\_bar` for foo\\\\_bar.\\n")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := FindQuote(doc, `foo\\_bar`, nil); err != nil || got != (Range{From: 7, To: 15}) {
		t.Fatalf("FindQuote = %v, %v; want the code, which holds the backslash", got, err)
	}
}

func TestFindQuoteWithBackslashesCountsEachPlace(t *testing.T) {
	t.Parallel()
	doc, err := Parse("Set foo\\\\_bar or foo\\\\_bar.\\n")
	if err != nil {
		t.Fatal(err)
	}
	var ambiguous *ErrTargetAmbiguous
	if _, err := FindQuote(doc, `foo\\_bar`, nil); !errors.As(err, &ambiguous) || len(ambiguous.Candidates) != 2 {
		t.Fatalf("FindQuote = %v, want two candidates", err)
	}
	if got, err := FindQuote(doc, `foo\\_bar`, new(1)); err != nil || got != (Range{From: 16, To: 23}) {
		t.Fatalf("FindQuote at occurrence 1 = %v, %v; want the second place", got, err)
	}
}

func TestFindQuoteMissWithBackslashesRanksBlocksByTheTextItReads(t *testing.T) {
	t.Parallel()
	doc, err := Parse("Other words.\\n\\nfoo\\\\_bar stays.\\n")
	if err != nil {
		t.Fatal(err)
	}
	var missing *ErrQuoteNotFound
	if _, err := FindQuote(doc, `foo\\_bar is gone`, nil); !errors.As(err, &missing) {
		t.Fatalf("FindQuote = %v, want *ErrQuoteNotFound", err)
	}
	if want := []string{"foo_bar stays.", "Other words."}; !reflect.DeepEqual(missing.Nearest, want) {
		t.Fatalf("nearest = %q, want %q", missing.Nearest, want)
	}
}

func TestFindQuoteMissNamesThreeNearestBlocksInOrder(t *testing.T) {
'''),
])
et = sub(show(B, ET), [('''func TestApplyOperationExplainsRenderedQuoteMatching(t *testing.T) {
''', '''func TestApplyOperationFindsAQuoteThatHoldsTheStoredBackslashes(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, markdown string
		op             model.EditOp
		want           string
	}{
		{
			name: "a replace in a paragraph", markdown: "Set foo\\\\_bar to 1.\\n",
			op: model.EditOp{Op: "replace", Find: `foo\\_bar to 1`, With: "it to 2"}, want: "Set it to 2.\\n",
		},
		{
			name: "a replace inside bold text", markdown: "Set **foo\\\\_bar** to 1.\\n",
			op: model.EditOp{Op: "replace", Find: `foo\\_bar`, With: "it"}, want: "Set **it** to 1.\\n",
		},
		{
			name: "a delete of a list item by its marker", markdown: "1. \\\\[x] ships\\n2. \\\\[y] waits\\n",
			op: model.EditOp{Op: "delete", Find: `2. \\[y] waits`}, want: "1. \\\\[x] ships\\n",
		},
		{
			name: "an insert after a quote", markdown: "Set foo\\\\_bar.\\n\\nThen stop.\\n",
			op: model.EditOp{Op: "insert", After: `Set foo\\_bar.`, Markdown: "Wait."}, want: "Wait.\\n\\nThen stop.\\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			next, err := applyAlone(tree, test.op)
			if err != nil {
				t.Fatal(err)
			}
			markdown, err := renderTree(next)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasSuffix(markdown, test.want) {
				t.Fatalf("the document reads %q, want it to end with %q", markdown, test.want)
			}
		})
	}
}

func TestApplyOperationExplainsRenderedQuoteMatching(t *testing.T) {
''')])
at = sub(show(B, AT), [('''type unknownMarkDocs struct{ docs.API }
''', '''func TestAQuoteThatHoldsTheStoredBackslashesTakesItsMark(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Stored backslashes", "Set foo\\\\_bar to 1.\\n")
	for _, test := range []struct {
		name, route string
		body        map[string]any
	}{
		{"comment", "/comments", map[string]any{"body": "Why 1?"}},
		{"suggestion", "/comments", map[string]any{"body": "Say what it is.", "suggestion": map[string]string{"replace_with": "the flag"}}},
		{"question", "/asks", map[string]any{"question": "Which flag?"}},
	} {
		created := postOnQuote(t, handler, "/api/v1/issues/"+issue.Key+test.route, `foo\\_bar`, test.body)
		if created.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d body=%s, want 201", test.name, created.Code, created.Body.String())
		}
		anchor := apitest.DecodeBody[struct {
			Anchor *model.Anchor `json:"anchor"`
		}](t, created).Anchor
		if anchor == nil || anchor.Quote != "foo_bar" {
			t.Fatalf("%s is anchored at %#v, want the words as the document shows them", test.name, anchor)
		}
	}
}

type unknownMarkDocs struct{ docs.API }
''')])
frag = '''kind: Fixed
body: |-
  An edit, a comment, a suggestion or a question finds its words also when the quote is copied from the
  document's Markdown with its backslashes, such as `foo\\_bar` for `foo_bar` or `\\[x]` for `[x]`. Dispatch
  answered that it did not find such a quote, unless the quote also held bold, italic, code, a link or a
  character reference. Words that hold the backslash themselves are still found first.
time: 2027-01-02T11:55:00Z
custom:
  Issue: INFRA-8402
'''.encode()
files = {F: find, FT: ft, ET: et, AT: at, 'packages/envoy/.changes/unreleased/quotes-with-stored-backslashes-Fixed-20270102-115500.yaml': frag}
for p, b in files.items():
    if p.endswith('.go'):
        r = subprocess.run(['gofmt', '-d'], input=b, capture_output=True)
        if r.returncode or r.stdout: sys.exit(p + '\n' + (r.stderr + r.stdout).decode()[:1500])
c = commit(B, files, '''fix(dispatch): a quote with the document's backslashes finds its words

A document is stored as Markdown, so a word such as foo_bar can stand there as
foo\\_bar. Whoever copied such words into an edit, a comment, a suggestion or a
question was told that they are not in the document. The search already reads a
quote as Markdown when nothing matches it as written, but counted that reading
only when it held formatting or a character reference. It now counts it also
when the quote holds a backslash before a punctuation mark.''')
open(S + '/q.head', 'w').write(c)
print(B, c); print(git('diff', '--stat', B, c).decode())
