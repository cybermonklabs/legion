import os, sys, re, pickle
sys.path.insert(0, os.environ['TMPDIR'] + '/st')
from gitw import *
H = '1a891fde3811ec2b67c108bcd65b278678a5613a'
heads = dict(l.split() for l in open(S + '/dist.out').read().split('\n') if re.fullmatch(r'\w+ [0-9a-f]{40}', l))
F = open(S + '/lp7.heads').read().split()[1]
files, extra = pickle.load(open(S + '/lp7.pkl', 'rb'))
j, c, t = D + 'text/testdata/cases/small-texts.json', D + 'text/smalltextcases/cases.go', D + 'itemblocks/small_text_cases_test.go'
ts = 'packages/proof-editor/tests/small-text-readers.test.ts'
P = heads['places']
# Places still divides with the old Split, so its two rows of a table under a paragraph keep what that reads
old = {
 '"go": {"why": "looks for code spans over a paragraph and the table under it", "code": ["CORE-1"]}':
 '"go": {"why": "takes the start of a paragraph for the start of the table under it, and looks for code spans over both", "blocks": [["text", "a ` b\\n| CORE-1 ` | c |\\n| --- | --- |\\n| 1 | 2 |"]], "code": ["CORE-1"]}',
 '"blocks": [["paragraph", "Lead."], ["table", "| a |\\n| --- |\\n| 1 |\\nafter"], ["paragraph", "End."]]\n':
 '"blocks": [["paragraph", "Lead."], ["table", "| a |\\n| --- |\\n| 1 |\\nafter"], ["paragraph", "End."]],\n    "go": {"why": "takes the start of a paragraph for the start of the table under it", "blocks": [["text", "Lead.\\n| a |\\n| --- |\\n| 1 |\\nafter"], ["text", "End."]]}\n'}
pj = sub(files[j], list(old.items()))
rows = lambda b: {r['name']: r for r in __import__('json').loads(b)}
h, p = rows(show(H, j)), rows(pj)
for n in h:
    if h[n] != p.get(n): print('differs from the approved row:', n)
print('rows only here:', [n for n in p if n not in h])
P3 = merge(P, H, 'Merge the approved table of small texts (INFRA-8402)', {j: pj, c: files[c], t: show(H, t), ts: files[ts]}); print('places', P3)
C2 = merge(heads['checks'], P3, 'Merge Places into the checks (INFRA-8402)', files)
C3 = commit(C2, {p: patched(C2, p, open(S + '/lp7.heads').read().split()[0], F) for p in extra}, 'dispatch: the drain of copied messages finds their blocks as they were stored\n\nIt divided each text again, and now a reader can divide a stored text\notherwise. So it finds the blocks by their stored hashes first.'); print('checks', C3)
last = C3
for name in ('references', 'excerpts', 'names', 'stored'):
    last = merge(heads[name], last, f'Merge the branch below into the {name} (INFRA-8402)', files if name == 'x' else {}); print(name, last)
ft = tree(F, {'.job.sh': None})
print('same as the scratch head:', git('rev-parse', last + '^{tree}').decode().strip() == ft); print(git('diff', '--stat', ft, last).decode()[-1500:])
