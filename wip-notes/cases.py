import sys,tarfile,re,collections
import xml.etree.ElementTree as ET
pat=re.compile(sys.argv[2]); c=collections.Counter(); seen=[]; lines=[]
with tarfile.open(sys.argv[1]) as t:
    for m in t:
        if not m.isfile(): continue
        if m.name.endswith("test.xml"):
            for k in ET.fromstring(t.extractfile(m).read().decode("utf-8","replace")).iter("testcase"):
                s="skip" if k.find("skipped") is not None else "FAIL" if (k.find("failure") is not None or k.find("error") is not None) else "pass"
                c[s]+=1
                if pat.search(k.get("name","")): seen.append((k.get("name"),s,k.get("time")))
        elif m.name.endswith("test.log"):
            for l in t.extractfile(m).read().decode("utf-8","replace").splitlines():
                if re.search(r"\bwrites\b.*(refused|slowest)|deadlock detected|40P01",l): lines.append(l.strip()[:230])
print("cases",dict(c))
for x in sorted(set(seen)): print(*x)
print("load lines",len(lines)); print("\n".join(lines[:22]))
