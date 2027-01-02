set -u
cd packages/envoy; STAMP="$(scripts/nats-server-stamp.sh)"
python3 -I - <<'PY'
import re
p="cmd/envoy-follow/follow_live_test.go"; s=open(p).read()
for name in ("TestFollow_ATopicThatEnvoyPutsOffStopsNothing","TestFollow_AGapThatIsNotTakenComesAgain"):
    i=s.index("func "+name); j=s.index("\n}\n",i); b=s[i:j].split("\n"); out=[]
    for n,l in enumerate(b):
        out.append(l)
        if n==0: out.append('\tbegun := time.Now()')
        if re.match(r"\t[^\t]",l) and l.rstrip().endswith(")") and not l.startswith("\tconst"):
            what=re.sub(r'[^A-Za-z0-9 .,-]',' ',l.strip())[:60]
            out.append(f'\tt.Logf("TIME %5.1f after {what}", time.Since(begun).Seconds())')
    s=s[:i]+"\n".join(out)+s[j:]
open(p,"w").write(s)
p="cmd/envoy-follow/follow/follow.go"; s=open(p).read()
PY
grep -n 'out:\|out  *\*\|Stdout' cmd/envoy-follow/*_live_test.go | head
GOWORK=off go test $STAMP -tags natslive -c -o /tmp/live.test ./cmd/envoy-follow || exit 1
cd cmd/envoy-follow
for round in 1 2; do
  for p in 1 2 3 4; do for t in TestFollow_ATopicThatEnvoyPutsOffStopsNothing TestFollow_AGapThatIsNotTakenComesAgain; do /tmp/live.test -test.run "^$t\$" -test.v -test.timeout 120s > /tmp/times.$round.$p.$t.log 2>&1 & done; done; wait
done
for f in /tmp/times.*.log; do echo "RESULT == $f $(grep -- '^--- ' $f)"; grep -o 'TIME .*' $f | sed 's/^/RESULT /'; done
exit 0
