D='/legion/scratch/tmp/t7363/look107/'
def sub(p,m):
    s=open(D+p).read()
    for a,b in m:
        assert s.count(a)==1,(p,a[:60],s.count(a)); s=s.replace(a,b)
    open(D+p,'w').write(s)
sub('observed.md',[
("**Version pass: finished, with no failed document.**","**Version pass: finished, and no document was left failed.**"),
("with 0 failed (comment 3fb7ebc6-170e-4747-9dc7-ab69ced3d0b6).","with 0 failed (comment 3fb7ebc6-170e-4747-9dc7-ab69ced3d0b6).\n- **Two attempts broke off on the way:** the workers logged `could not repack a document` with `context canceled` for one document on 31 December at 23:34:17Z and for another on 1 January at 04:41:01Z. I infer that the workers were being replaced. Both documents were finished later, since the queue was empty at 05:10:54Z. My logs of the pass have gaps, so there may have been more such attempts."),
("and 0 failed. They do not hold every run:","and 0 failed. They hold no line `could not repack` and none `version pass failed`. They do not hold every run:"),
("At 13:06:03Z 4 documents were waiting, the oldest for 15 s. At 13:12:35Z 8 were waiting, the oldest for 15 s. At neither time had one waited longer than 15 minutes.","At 13:06:03Z 4 documents were waiting, and at 13:12:35Z 8, the oldest for about 15 s each time."),
("No document had waited longer than 15 s at either reading.","At both readings the oldest had waited about 15 s."),
("so the two samples together are 2,352 versions.","which I last read on 96.0.0 and did not read again today. That the 1,061 are stored as differences was read on 31 December at 23:42Z."),
("7.7 GB larger than before the pass.","7.7 GB larger than before the pass (comment 37ed9339-8621-44b1-a794-9e7c9e57dc24)."),
("and only 4 documents were in the queue.","and at 13:06:51Z only 2 of these other whole versions belonged to documents in the queue."),
("which is 3.5 %. The middle","which is 3.5 %. That sets compressed differences against the plain length of the texts. Whole texts took about half of their length when stored, so against stored texts it is roughly 7 %. The middle"),
("2,352 of about 1.06 million older versions were read before and after the pass. Two documents","1,061 versions today and 1,291 others on 1 January, out of about 1.06 million older versions. Of the 1,291, 93.9 % were stored as differences. Two documents"),
])
sub('control.md',[("the first reading found 133,563 owed documents.","the first reading found 133,563 documents that had waited longer than 15 minutes (133,676 in all)."),
("None of my readings in production shows a failed document, so I cannot show there that one would be seen.","The workers' logs can show a document that was not finished: they did so for the two attempts that broke off. None of my readings shows a run that counted a failed document, so I cannot show in production that the count would name one.")])
