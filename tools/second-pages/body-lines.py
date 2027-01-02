p='/legion/scratch/tmp/edit-size.EMSQLO/join48/second-body.in.md'
s=open(p).read()
o='- The Verification and Plan tabs now say "Edits typed now will not survive a reload."'
assert s.count(o)==1
n='''- When a document is open in more than one tab, an edit that Dispatch refused is sent again only when the person applies it. It stands once under Kept edits, and the edits that were not refused are saved without it.
- The sentence that says that an edit was not saved stays while the browser still holds an unsent edit of the document, also when another tab applies the edit and is refused.
- In a browser that cannot store edits, a read-only document says "kept only in this tab" about unsent edits, and no longer "saved in this browser".
'''
if n not in s: s=s.replace(o,n+o)
open(p,'w').write(s)
