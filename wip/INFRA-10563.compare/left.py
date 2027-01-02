import json,sys,re,collections
rows=collections.defaultdict(set)
for l in open(sys.argv[1]):
    r=json.loads(l); rows[r["head"]["md"]].add(r["state"]+" "+r["kind"])
emo=re.compile("[\U00010000-\U0010ffff\ud800-\udfff]")
left=sorted((m for m in rows if not emo.search(m)),key=len)
print(len(rows),"texts with a fault, without letters of two code units:",len(left))
for m in left[:int(sys.argv[2])]: print(ascii(m)[:int(sys.argv[3])], sorted(rows[m]))
