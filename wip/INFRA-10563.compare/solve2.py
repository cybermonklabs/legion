import re,runpy,os
src=open(os.environ['TMPDIR']+'/impl/solve1.py').read().split("solve('bun.lock'")[0]; exec(src)
solve('bun.lock',['ours+theirs']); solve('packages/proof-editor/package.json',['ours+theirs'])
solve('packages/proof-editor/src/lib-headless.ts',['','import { readAsStored } from "./stored-reading.js";\n','ours'])
p='packages/proof-editor/src/lib.ts'; solve(p,['','ours'])
s=open(p).read()
for l in ('import { rootHandlers } from "./root-writer";\n','import { tableHandlers } from "./table-writer";\n'):
    print(s.count(l)); s=s.replace(l,'')
open(p,'w').write(s)
p='packages/proof-editor/ARCHITECTURE.md'; s=open(p).read(); m=pat.search(s); ours,theirs=m.group(1),m.group(2)
o=[l for l in ours.split('\n') if l.startswith('- The editor and the headless engine share one spec object')]; t=[l for l in theirs.split('\n') if l.startswith('- The editor and the headless engine share one spec object')]
assert len(o)==len(t)==1; solve(p,[ours.replace(o[0],t[0])])
p='packages/proof-editor/src/markdown-writer.ts'; s=open(p).read()
for a,b in (('import { nonInterruptingSublistJoin } from "./empty-list-paragraph.js";\n','import { nonInterruptingSublistJoin } from "./empty-list-paragraph.js";\nimport { footnoteHandlers, noteFootnoteReferences } from "./footnote-writer.js";\n'),
 ('import { asHeld,','import { tableHandlers } from "./table-writer.js";\nimport { asHeld,'),
 ('    const document = withoutEmptyTexts(node);\n','    const document = withoutEmptyTexts(node);\n    noteFootnoteReferences(document, state);\n'),
 ('    ...wholeCharacterHandlers,\n','    ...wholeCharacterHandlers,\n    ...footnoteHandlers,\n    ...tableHandlers,\n')):
    assert s.count(a)==1,a; s=s.replace(a,b)
open(p,'w').write(s)
