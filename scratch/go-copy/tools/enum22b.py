import json, itertools, sys
lines=["> [x]: u","- [x]: u","[x]: u","-","2. b","","p","  -","> -",">","- -","- 2. b","  [x]: u","> > [x]: u","[^1]: [x]: u","    -","1.","> 2. b",">   -","> p","- p","  p","'t'"]
n=0
with open(sys.argv[1],"w") as f:
    for k in (2,3):
        for c in itertools.product(lines,repeat=k):
            if not any("]: u" in l for l in c): continue
            f.write(json.dumps({"id":f"e22b-{n}","md":"\n".join(c)})+"\n"); n+=1
    # definitions beside task boxes
    for c in itertools.product(["- [a]: /u","-","  [x] w","   [x] w","  [a]: /u","  b","","- [x] w","  - [x] w","  > [x] w","- [","  ] w","  [","[x] w"],repeat=3):
        f.write(json.dumps({"id":f"e22b-{n}","md":"\n".join(c)})+"\n"); n+=1
print(n)
