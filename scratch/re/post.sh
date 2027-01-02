cd $TMPDIR/re; name=$1
python3 - "$name" <<'P'
import base64,gzip,re,sys
s=open(sys.argv[1]+".log",errors="replace").read()
for word,out in (("FIXTURE","nb/server-text.json"),("GODUMP","dump/go.jsonl")):
    m=re.search(word+" ([A-Za-z0-9+/=]{100,})",s)
    if m: open(out,"wb").write(gzip.decompress(base64.b64decode(m[1]))); print(word,"written")
s=re.sub(r"\x1b\[[0-9;]*m","",s); s=re.sub(r"(FIXTURE|GODUMP) [A-Za-z0-9+/=]{100,}",r"\1",s)
open(sys.argv[1]+".txt","w").write(s)
P
tail -2 $name.run | cut -c1-200; sed -n '/^UPDATE/,/^FIXTURE/p' $name.txt | cut -c1-200 | head -50; grep -n "error TS\|^--- FAIL\|^FAIL\|^ok\|(fail)\| pass$\| fail$\|vet: \|^#\|\.go:[0-9]*:[0-9]*:" $name.txt | cut -c1-260 | head -60
sed -n '/^CAUSES/,$p' $name.txt | grep "^ *[0-9][0-9]* [a-z]" | grep -v "^ *[0-9]* \(sent\|stored\) " | cut -c1-120
