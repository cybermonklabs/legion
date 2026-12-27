#!/usr/bin/env python3
"""fill.py <draft> <out> KEY=text...: fills @KEY@ marks; refuses to write while one is left."""
import re,sys
s=open(sys.argv[1]).read()
for a in sys.argv[3:]:
    k,v=a.split('=',1); assert f'@{k}@' in s,k; s=s.replace(f'@{k}@',v)
left=re.findall(r'@[A-Z]+@',s); assert not left,left
open(sys.argv[2],'w').write(s); print('written',len(s))
