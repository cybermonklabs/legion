"""body-last.py <head> <tested commit>: join47/body-last.md from body-next.md; runs from fixes-runs.txt (dead vetlinux static web) and other-runs.txt (gazelle norace previous shard)."""
import re,sys
S='/legion/scratch/tmp/edit-size.EMSQLO/join47/'; t=open(S+'body-next.md').read(); head,tested=sys.argv[1:3]  # and the commit of the Job
def one(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:90]); t=t.replace(a,b)
ids=lambda f:re.findall(r'runs/(\d+)',open(S+f).read())
for a,b in zip('53247309918 53247319323 53247325224 53247333043 53247342602 53247350328 53247358031 53247365212'.split(),ids('fixes-runs.txt')+ids('other-runs.txt'),strict=True): one('runs/'+a,'runs/'+b)
same=sys.argv[3]==tested==head
one('Those runs were made at `32944415`; the head differs from it in one line of one test.','Unless a line says otherwise, each of those runs was made at the head, `32944415`.' if same else 'The runs of that workflow were made at the head, `32944415`. The runs on a build machine were made at `%s`, the same change before its last merge with `main`.'%sys.argv[3][:8])
t=t.replace('`32944415`','`%s`'%tested[:8]); assert '32944415' not in t
one('22fdb3696a7a26d1d81387593abbfb2dacf44ac5',head,2)
one('with the words of the dot and a link to the kept edits. Until now such an edit went away there without a word.','with the words of the dot and a link to the kept edits. Until now such an edit went away there without a word. They also tell an edit that Dispatch has not confirmed after 30 seconds.')
one('- An edit counts as saved only once','- The page of kept edits says why an edit that a person applied again was refused. A tab no longer says that an edit could not be kept where another tab has kept it.\n- When a message needs too much work, an edit that waits in the document goes with it only where the message repeats all of that edit.\n- An edit that makes a text render again is held to the real size of the text before it.\n- Before the server stores a refusal, it asks whether the page may still write the document.\n- An edit counts as saved only once')
one('The Verification tab shows no "not confirmed" mark for an edit made there; the document\'s own page does. The sentence','In a browser that cannot store edits, the document\'s own page says so, and the Verification and Plan tabs do not yet. The sentence')
one('and the size check of an edit that waits, which the second pull request turns on and proves.','the size check of an edit that waits, which the second pull request turns on and proves; and one part of the size rule that the architect left for the second pull request (INFRA-7364, comment `5a0b75ee`).')
one('- **A database from before the two migrations:**','- **The rules of the last commit:** each has a test that fails when the rule is taken out. The functions that replace nested loops gave the same answers as those loops in 700,000 random cases.\n- **A database from before the two migrations:**')
open(S+'body-last.md','w').write(t); print(len(t))
