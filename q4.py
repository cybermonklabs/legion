"""q4.py: one commit on #23517's head 8da8e76e19: the line end in holdsEscape, its row, and the nearest-blocks example (takes the place of the unpushed c6453e4bce).
Before the push: add what reviewer-4's 19 forms need. After it: pushl.sh, then q3.sh with the new head (its red step takes the whole condition out), and the text of the pull request."""
import os, subprocess, sys
sys.path.insert(0, os.environ['TMPDIR'] + '/st')
from gitw import *
H = '8da8e76e1999b6f468c9b6a89fd47b1f616fa08d'
F, FT = D + 'pmdoc/find.go', D + 'pmdoc/find_test.go'
FR = 'packages/envoy/.changes/unreleased/quotes-with-stored-backslashes-Fixed-20270102-115500.yaml'
files = {
 F: sub(show(H, F), [('''		if value[index] == '\\\\' && isASCIIPunctuation(value[index+1]) {
			return true
		}
''', '''		if value[index] != '\\\\' {
			continue
		}
		if next := value[index+1]; next == '\\n' || next == '\\r' || isASCIIPunctuation(next) {
			return true
		}
''')]),
 FT: sub(show(H, FT), [
  ('Parse("Other words.\\n\\nfoo\\\\_bar stays.\\n")', 'Parse("foo is a word.\\n\\nfoo\\\\_bar stays.\\n")'),
  ('[]string{"foo_bar stays.", "Other words."}', '[]string{"foo_bar stays.", "foo is a word."}'),
  ('''		{
			name:     "escaped underscore inside bold text",
''', '''		{
			name:     "hard line break",
			markdown: "First line\\\\\\nsecond line.\\n",
			quote:    "First line\\\\\\nsecond",
			want:     Range{From: 1, To: 18},
		},
		{
			name:     "hard line break sent with a carriage return",
			markdown: "First line\\\\\\nsecond line.\\n",
			quote:    "First line\\\\\\r\\nsecond",
			want:     Range{From: 1, To: 18},
		},
		{
			name:     "escaped underscore inside bold text",
'''),
 ]),
 FR: sub(show(H, FR), [('''  document's Markdown with its backslashes, such as `foo\\_bar` for `foo_bar` or `\\[x]` for `[x]`. Dispatch
  answered that it did not find such a quote, unless the quote also held bold, italic, code, a link or a
  character reference. Words that hold the backslash themselves are still found first.
''', '''  document's Markdown with its backslashes: `foo\\_bar` for `foo_bar`, `\\[x]` for `[x]`, or the backslash
  at the end of a line that breaks it. Dispatch answered that it did not find such a quote, unless the
  quote also held bold, italic, code, a link or a character reference. Words that hold the backslash
  themselves are still found first.
''')]),
}
for p, b in files.items():
    if p.endswith('.go'):
        r = subprocess.run(['gofmt', '-d'], input=b, capture_output=True)
        if r.returncode or r.stdout: sys.exit(p + '\n' + (r.stderr + r.stdout).decode()[:1500])
c = commit(H, files, '''fix(dispatch): a quote across a hard line break finds its words

The server writes a hard line break as a backslash at the end of the line, so
words copied across one hold a backslash before a line end. That counts now as
the other backslashes of the document do.

The test of the nearest blocks gets an example that the two readings of a quote
answer differently: it passed without the change that it is about.''')
open(S + '/q.head', 'w').write(c); print(c); print(git('diff', H, c).decode())
