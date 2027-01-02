# fillbody.py <values.json>: writes pr/body38.md from the template. It refuses a place without a value.
import json, re, sys
B='/legion/scratch/tmp/bc/'
t=open(B+'pr/body38.tmpl.md').read(); v=json.load(open(sys.argv[1]))
for k,x in v.items():
    assert '{'+k+'}' in t, k
    t=t.replace('{'+k+'}',x)
left=re.findall(r'\{[A-Z]+\}',t); assert not left, left
open(B+'pr/body38.md','w').write(t); print(len(t))
