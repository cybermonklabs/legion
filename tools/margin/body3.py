"""body3.py <head> <target run>: margin/body-two-tabs.md from margin/body-next.md."""
import sys
S='/legion/scratch/tmp/edit-size.EMSQLO/margin/'; t=open(S+'body-next.md').read(); head,run=sys.argv[1:3]; old='3049876b1407152ecc0d1182d88b7487453bee12'; R='https://github.com/cybermonklabs/legion/actions/runs/'
def one(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:80]); t=t.replace(a,b)
one('Four commits follow it, up to the head `3049876b`. They split one test target, change the page of kept edits and its test, and change when a hidden tab gives up a silent connection.','Five commits follow it, up to the head `%s`. They split one test target, change the page of kept edits and its test, change when a hidden tab gives up a silent connection, and change what a tab does after the refusal of an edit that another tab has too.'%head[:8])
one('- When a message needs too much work, an edit that waits','- Where two tabs hold the same refused edit, the text that the edit replaced stays in the document, and each tab says that the edit was not saved and is kept. An edit that the browser could not store is then not sent again by itself: it stays under the kept edits.\n- When a message needs too much work, an edit that waits')
one('are [green at the head](%s53283315498).'%R,'are [green at `3049876b`](%s53283315498).'%R)
one('- **Documents at their full size:**','- **A refused edit in two tabs:** two tests in the editor\'s `pending-sync.test.ts` refuse the same edit in both tabs, one after the other, and a page opened afterwards changes nothing in the document. Each fails without its part of the change. The page tests, the editor tests, the type checks and the lint are [green at the head](%s%s).\n- **Documents at their full size:**'%(R,run))
one('In the larger run of the head before this one, ','In [an earlier larger run](%s53236145820), '%R)
one(old,head,t.count(old))
assert '3049876b1407' not in t
open(S+'body-two-tabs.md','w').write(t); print(len(t),t.count(head))
