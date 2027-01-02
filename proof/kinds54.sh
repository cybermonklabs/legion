set -u
echo "$PATCH" | base64 -d | gzip -d > /tmp/kinds54.py; echo "$MODEL" | base64 -d | gzip -d > /tmp/model_test.go
S=packages/envoy/internal/dispatch/store
git fetch -q --depth 1 https://github.com/cybermonklabs/legion "$BEFORE" || exit 1
build() { # name
	python3 -I /tmp/kinds54.py && (cd packages/envoy && go test -c -tags testhooks -o /tmp/$1.test ./internal/dispatch/store) > /tmp/build.out 2>&1 || tail -5 /tmp/build.out; git checkout -qf .; echo "=== built $1 $(date +%T)"
}
cp /tmp/model_test.go $S/turn_order_test.go; build after
cp /tmp/model_test.go $S/turn_order_test.go; sed -i 's/^\t\tq.placeStepsAnew(t)$/\t\t_ = 0/' $S/turn_queue.go; git diff --stat -- $S/turn_queue.go | cat; build after-without-anew
git checkout -qf "$BEFORE"; build before
sed -n '/^func (p \*queuePlay) heldUpElsewhere/,/^}/p' /tmp/model_test.go > /tmp/held.txt
python3 -I - <<'E'
import re
S='packages/envoy/internal/dispatch/store/turn_order_test.go'; s=open(S).read(); h=open('/tmp/held.txt').read()
s,n=re.subn(r'func \(p \*queuePlay\) heldUpElsewhere\(.*?\n}\n',lambda m:h,s,flags=re.S); assert n==1
s=s.replace('import (\n','import (\n\t"cmp"\n',1); open(S,'w').write(s)
E
build before-model-by-number
cd $S
for k in after after-without-anew before before-model-by-number; do
	(timeout 40m /tmp/$k.test -test.v -test.timeout 39m -test.run '^TestEachTurnGoesInAnyOrderOfWritesAndSteps$' > /tmp/$k.out 2>&1; echo "=== $k exit $? $(date +%T)") &
done; wait
for k in after after-without-anew before before-model-by-number; do echo "##### $k"; grep -hE 'KIND|^panic|^--- ' /tmp/$k.out | sed 's/^ *[a-z_]*_test.go:[0-9]*: //' | cut -c1-260; done
for k in after after-without-anew before; do echo "##### $k, the plays"; grep -hE 'PLAY|KIND' /tmp/$k.out | sed 's/^ *[a-z_]*_test.go:[0-9]*: //' | cut -c1-170 | head -130; done
echo "=== all ran $(date +%T)"
