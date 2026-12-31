"""marks.py LOG: how many marks of a drive came over the API, how many from the one commits, how many in the burst."""
import re,sys,ast,collections
n=collections.Counter()
for l in open(sys.argv[1],errors='replace'):
    m=re.match(r"^tester: \S+ [\d:]+\s+(comment|mention|direct|routed|role|plaindirect) (\{.*\})\s*$",l)
    if m:
        for ph,sh in ast.literal_eval(m[2]).items(): n[ph.split()[0]]+=sum(sh.values())
print('all',sum(n.values()),'one commits',n['4b'],'over the API',sum(n.values())-n['4b'],'burst',n['5'],dict(n))
