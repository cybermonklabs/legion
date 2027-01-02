import re
D='/legion/scratch/tmp/t7363/look107/'
def sub(p,m):
    s=open(D+p).read()
    for a,b in m:
        assert s.count(a)==1,(p,a[:60],s.count(a)); s=s.replace(a,b)
    open(D+p,'w').write(s)
def para(p,start,new):
    L=open(D+p).read().split('\n'); k=[i for i,l in enumerate(L) if l.startswith(start)]; assert len(k)==1,(start,k); L[k[0]]=new; open(D+p,'w').write('\n'.join(x for x in L if x is not None))
para('observed.md','- **Failures on this release:**','- **Failures on this release: none seen.** The workers\' logs hold 20 runs of the pass from 13:02:28Z to 13:12:36Z, with 97 changes over 132 documents and 0 failed. They do not hold every run: one worker\'s log, as I read it, began only at 13:12:22Z.\n- **For the time without a log, the queue speaks:** a document that fails stays in the queue with its time until a run finishes it or someone saves it again. No document had waited longer than 15 s at either reading.')
para('observed.md','- **The earlier figure is too low','- **Before the pass:** 65,107 was read while the pass ran. On 2 December, before it began, a version took 66,354 bytes (33,637,939,451 bytes for 506,950 versions, comment cba58f68-279f-418d-a498-b55f6e3c576e). Against that, this release takes 18.2 %.')
para('observed.md','- **Not in these figures:**','- **Not in these figures:** the search words that each version also stores. The check asks for the stored text. With them, a version took 53.8 % of before on 1 January at 21:37:15Z, and I did not read that again. R10 and its own checks (`c-words-…`) are about the search words, and they are still open.')
para('observed.md','**Every older version is stored','**Every older version is stored as a difference, apart from whole texts that the Design keeps. This is partly inferred.** At 13:06:14Z, 1,008,734 of 1,059,713 older versions were stored as differences, and 50,979 (4.8 %) were whole: 47,303 that stand at a 16th number, and 3,676 others. I did not go through the whole ones one by one. That the Design keeps them rests on this: a document leaves the queue only when the plan (`versions/plan.go`) has no change left for it, and only 4 documents were in the queue.')
L=open(D+'observed.md').read(); i=L.index('**The cost is in proportion'); L=L[:i].rstrip('\n')+'''

**The cost is in proportion to the change.**
- **Measured on this release:** I changed 123, 103 and 97 letters in one paragraph each of a document of 919,363 bytes (13:08:21Z to 13:08:31Z). At 13:10:56Z the three versions before those edits were stored as differences of 226, 206 and 202 bytes, and only the newest was whole. At 13:17:25Z those three versions read back exactly as they had been sent, and so did their downloads.
- **A large change costs more, as it should:** in the same document, the version before a wholly different text has taken 533,516 bytes since 1 January.
- **Over all documents** (13:17:24Z): 1,008,958 differences take 6.66 GB and stand for 191.1 GB of text, which is 3.5 %. The middle difference takes 996 bytes, and the middle text is 61,367 bytes long. 43,841 differences (4.3 %) take more than half of their text's length. I did not look at how much those versions had changed.

**How far the samples reach:** 2,352 of about 1.06 million older versions were read before and after the pass. Two documents supply 644 of today's 1,061.
'''
open(D+'observed.md','w').write(L)
sub('control.md',[("- Size: the same statement gave 65,107 bytes per version during the pass, so it can give a figure far above 12,052. The limit of 32,553 is half of that figure.","- Size: the same statement gave 62,503 bytes per version during the pass (1 January, 00:08:12Z), so it can give a figure far above 12,052. The limit of 32,553 is half of 65,107, which a statement with the same sum gave 22 minutes earlier."),
 ("- Old versions: with one digit of one hash changed in the new reading, the same comparison names that version and ends with exit code 1.","- Old versions: with one digit of one hash changed in today's reading, the same comparison names that version and ends with exit code 1. Unchanged, it ends with 0.")])
sub('run.md',[("which give the number of failed documents of each run.","which give the number of failed documents of each run that they still held."),("one paragraph each, and one read-only statement over that document's versions.","one paragraph each, one read-only statement over that document's versions, a second reading of the three versions that had been packed since, and one read-only statement over all stored differences.")])
