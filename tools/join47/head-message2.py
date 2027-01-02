"""head-message2.py <head> <fifth commit>: join47/head-message-final.md from head-message.md."""
import sys
S='/legion/scratch/tmp/edit-size.EMSQLO/join47/'; t=open(S+'head-message.md').read(); head=sys.argv[1]
def one(a,b):
    global t
    assert t.count(a)==1,(t.count(a),a[:80]); t=t.replace(a,b)
one('@HEAD@',head)
a=t.index('It is three commits on top of'); b=t.index('**The merge:** I solved')
t=t[:a]+'''It is six commits on top of `46153a4415aadbd447b753dd2e9ee654da720c54`:
1. `047891c4`, the repairs of the first run. One rule of the server changes there; the rest is tests and build files.
2. `32944415`, a merge of `main`, because `main` conflicted in two places.
3. `22fdb369`, one line in the charge test.
4. `01ac680a`, a second merge of `main`. Only `docs/site/src/content/docs/dispatch/server/processes.md` conflicted: `main` had raised the oldest release to which a server may be rolled back. I kept `main`'s line and this change's paragraph.
5. `%s`, the answers to reviewer-4's review. This is the one to read.
6. `%s`, a third merge of `main`, because `main` conflicted once more. Only the file list of `docs/BUILD.bazel` conflicted, and the names of both sides stay.

**What the fifth commit changes:**
- **The size of a text that renders again.** An edit that makes a broken text render again is held to the real size of the text, before and after it. A small edit that does so passes until the text is 64 KiB past the limit, as each small edit does.
- **What the text does not show.** More of it counts as hidden: names of elements, keys of marks, the link title of an image without a link, and marks on the front matter.
- **A message that needs too much work** takes a waiting edit with it only where it repeats all of that edit. Each waiting edit is looked at once, so many of them do not make it slow.
- **The store of a refusal** asks for the same access as the store of an edit. A refusal that follows from another one is stored only after the refusals before it have ended, and not at all if one of them could not be stored.
- **The page:** the Plan and Verification tabs say when an edit is not confirmed after 30 seconds. The page of kept edits says why an edit that was applied again was refused. A tab counts an edit as kept where another tab kept it.
- Each of these has a test, and each test fails when its rule is taken out.

'''%(sys.argv[2][:8],head[:8])+t[b:]
one('**The merge:** I solved two conflicts by hand','**The first merge:** I solved two conflicts by hand')
open(S+'head-message-final.md','w').write(t); print(len(t))
