"""body4.py <head> <target run of the head>: margin/body-discard.md from margin/body-two-tabs.md (head 6ca2ac6c)."""
import sys
S='/legion/scratch/tmp/edit-size.EMSQLO/margin/'; t=open(S+'body-two-tabs.md').read(); head,run=sys.argv[1:3]; old='6ca2ac6ce61089d908896996d1470100fb9e6917'; R='https://github.com/cybermonklabs/legion/actions/runs/'
def one(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:80]); t=t.replace(a,b)
one('Five commits follow it, up to the head `6ca2ac6c`. They split one test target, change the page of kept edits and its test, change when a hidden tab gives up a silent connection, and change what a tab does after the refusal of an edit that another tab has too.','Six commits follow it, up to the head `%s`. They split one test target, change the page of kept edits and its test, change when a hidden tab gives up a silent connection, change what a tab does after the refusal of an edit that another tab has too, and take away the words about a kept edit once another tab has discarded it.'%head[:8])
one('The page shows the refusal in view, keeps the edit in the browser and links to it for as long as the browser keeps it.','The page shows the refusal in view, keeps the edit in the browser and links to it for as long as the browser keeps it, also where another tab discards the edit.')
one('It reads and keeps the recorded sizes of waiting edits, and records none for a new edit. The second pull request completes the limit for edits that wait for an earlier edit.','It reads and keeps the recorded sizes of waiting edits, and records none for a new edit. This build does not yet hold an edit to the limit if that edit waits for an earlier one; the second pull request adds this.')
one('since the browser cases use Chromium; the size check of an edit that waits, which the second pull request turns on and proves; and the parts of the size rule that the second pull request completes.','since the browser cases use Chromium; and the parts of the size rule that the second pull request completes.')
one('are [green at the head](%s53286449276).'%R,'are [green at the head](%s%s).\n- **A discard in another tab:** a test in `ProofDocument.admission.test.tsx` covers an edit that the browser keeps and one that only this tab keeps. It fails without the rule, and without the exception for the second kind. It ran with the tests of the line above.'%(R,run))
one(old,head,t.count(old))
assert '6ca2ac6' not in t
open(S+'body-discard.md','w').write(t); print(len(t),t.count(head))
