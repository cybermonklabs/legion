cd packages/envoy; T="$TMPDIR"; export GOWORK=off GOFLAGS=-p=8
show(){ echo "=== STEP $1 $2"; grep -v '^=== \(RUN\|PAUSE\|CONT\)\|^ok \|no test files\|cloned from dispatch\|go: downloading' $3 | cut -c1-${5:-700} | head -${4:-120}; }
D=./internal/dispatch
go mod download > /dev/null 2>&1
go test -vet=off -gcflags=-e -tags testhooks -run '^$' $D/docs/... $D/pmdoc $D/doctext/... > $T/types 2>&1; show TYPES $? $T/types 200
go vet -tags testhooks $D/... > $T/vet 2>&1; V=$?; show VET $V $T/vet 200
go build ./... > $T/build 2>&1; B=$?; show BUILD $B $T/build
[ $V = 0 ] && [ $B = 0 ] || { echo "=== STOPPED"; exit 0; }
go test -tags testhooks $D/docs/roomtext $D/doctext/... $D/pmdoc $D/refs $D/versions > $T/small 2>&1; show SMALL $? $T/small 260
go test -tags testhooks -c -o $T/docs.test $D/docs && cd $D/docs
timeout 2700 $T/docs.test -test.timeout 44m -test.v > $T/docs 2>&1; echo "=== STEP DOCS $?"
grep -c '^--- PASS' $T/docs; grep '^--- FAIL\|^panic\|^    --- FAIL' $T/docs | cut -c1-200 | head -300
echo "=== DETAIL"; python3 - $T/docs <<'P'
import re,sys
t=open(sys.argv[1],errors='replace').read().split('\n')
out=[];cur=None
for l in t:
    m=re.match(r'^\s*--- (FAIL|PASS|SKIP): (\S+)',l)
    if m: cur=m[1]=='FAIL'; n=0
    if l.startswith('=== ') : continue
    if cur and n<14 and 'cloned from dispatch' not in l: out.append(l[:600]); n+=1
print('\n'.join(out[:2500]))
P
tail -60 $T/docs | cut -c1-300
