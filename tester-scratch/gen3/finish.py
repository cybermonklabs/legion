"""finish.py: mkrec.py of the join from mkrec-draft.py: the join's own times, then tokens for what the drives give."""
import os,sys
J=os.path.dirname(os.path.abspath(__file__)); s=open(J+'/mkrec-draft.py').read()
def sub(a,b,n=1):
    global s
    assert s.count(a)==n,(a[:90],s.count(a)); s=s.replace(a,b)
sub("(tree de2df80e, on main 3ecce1a0) of cybermonklabs/legion#18690,","(tree de2df80e, the join of eaad6933 and main 3ecce1a0) of cybermonklabs/legion#18690,")
sub("0.208 s, 0.198 s and 0.195 s after the commit; the fastest counts, 0.195 s, against 1 s","0.207 s, 0.195 s and 0.193 s after the commit; the fastest counts, 0.193 s, against 1 s")
sub("the three commits take 4.29 s, 4.31 s and 4.31 s","the three commits take 4.30 s, 4.30 s and 4.31 s")
sub("recorded as sent within 0.14 s","recorded as sent within @T1@ s")
sub("within 0.15 s, again in 2 and 4 batches","within @T2@ s, again in 2 and 4 batches")
sub("#18690 has no later merge of main than 3ecce1a0.","#18690 has no later merge of main than this one.")
sub("1,052 posts over the API","@API@ posts over the API"); sub("the 181 posts of a concurrent burst","the @BURST@ posts of a concurrent burst")
sub("loses 128 posts that way and this head 132","loses @LB@ posts that way and this head @LH@")
sub("**746 cases ran by name and all pass.**","**@CASES@ cases ran by name and all pass, and nothing is carried from eaad6933.**")
sub("Beyond this check, 43 runs with the implementer's patches (the batch's waits, late copies, replies between two tries, role names, the hold's end) each fail their tests too.","Beyond this check, 43 runs with the implementer's patches (the batch's waits, late copies, replies between two tries, role names, the hold's end) each failed their tests at eaad6933. At this head 21 of them had ended when I wrote this, and each failed its test.")
for k,v in {'@T1@':'0.14','@T2@':'0.14','@API@':'1,060','@BURST@':'181','@LB@':'133','@LH@':'131','@CASES@':'746'}.items(): sub(k,v)
open(J+'/mkrec.py','w').write(s); print('written; open:',sorted(set(__import__('re').findall(r'@[A-Z0-9-]+@',s))))
