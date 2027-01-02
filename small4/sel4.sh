cd /legion/scratch/tmp/impl; export LEGION_REMOTE_TEST_SRC_BUNDLE=off
python3 -I - <<'P'
t=open("alone/p2/scripts/run13.sh").read()
i=t.index("\nsel)\n"); j=t.index("\nselmain)\n"); k=t.index(";;\n",j)+3
s,m=t[i+1:j+1],t[j+1:k]
t=t[:k]+"".join(s.replace("sel)",f"sel{n})",1)+m.replace("selmain)",f"selmain{n})",1) for n in (2,3))+t[k:]
open("alone/p2/scripts/run15.sh","w").write(t)
P
w() { for i in $(seq 1 120); do grep -q 'attempt 1\|TEST_EXIT' "$1" 2>/dev/null && return; sleep 10; done; }
for c in sel2 selmain2 sel3 selmain3; do bash alone/p2/scripts/run15.sh $c & sleep 20; w alone/p2/run-$c.console; done; wait
