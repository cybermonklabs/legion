# mkbody9.py <sha> : body8.md -> body9.md
import sys
sha=sys.argv[1]; s=open('body8.md').read()
def r(a,b,n=1):
    global s
    assert s.count(a)==n,(s.count(a),a[:70]); s=s.replace(a,b)
r("b31ab9a33949992744ee725da157eb9d5ed66beb",sha,4)
r("holds 69 texts with","holds 71 texts with")
r("[The comment with the counts](https://github.com/cybermonklabs/legion/pull/22261#issuecomment-8299425241) has each row.","[The comment with the counts](https://github.com/cybermonklabs/legion/pull/22261#issuecomment-8299425241) has each row, and each row is the same at this head.")
a=s.index("The reviewer's generators give 15,631 texts"); b=s.index("\n",a)
s=s[:a]+"@SETS@"+s[b:]
open('body9.md','w').write(s)
