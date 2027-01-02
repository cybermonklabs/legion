import re,sys
pat=re.compile(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S)
def solve(path,choices):
    s=open(path).read(); i=iter(choices)
    def one(m):
        c=next(i)
        return m.group(1) if c=='ours' else m.group(2) if c=='theirs' else (m.group(2)+m.group(1) if c=='theirs+ours' else m.group(1)+m.group(2) if c=='ours+theirs' else c)
    n=len(pat.findall(s)); assert n==len(choices),(path,n)
    open(path,'w').write(pat.sub(one,s))
solve('bun.lock',['theirs+ours'])
solve('packages/proof-editor/package.json',['theirs+ours'])
solve('packages/proof-editor/src/lib-headless.ts',['','import { readAsStored } from "./stored-reading.js";\n'])
solve('packages/proof-editor/src/remark-plugins.ts',['  { plugin: remarkLabelEnd },\n'])
p='packages/proof-editor/tests/hard-break-before-html.test.ts'
solve(p,['','','','for (const [name, content, written] of markRows) {\n'])
s=open(p).read()
for a,b in (("      'x\\\\\\n| b <span a=\"b\\n|-|-|\\nc\">\\n',\n      delimiterHtml,\n","      'x\\\\\\n| b <span a=\"b\\n|-|-|\\nc\">\\n',\n"),("      '<span a=\"b\\n |-|-|\\nc\">',\n","")):
    print(s.count(a)); s=s.replace(a,b,1)
open(p,'w').write(s)
