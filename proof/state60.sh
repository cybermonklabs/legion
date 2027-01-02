set -u
echo "$STATE" | base64 -d | gzip -d > /tmp/state.py; S=packages/envoy/internal/dispatch/store
seeds='8598, 35396, 38429, 33833, 46321, 60830, 78958, 84683, 112145, 130568, 132027'
sed -i "s/\[\]uint64{[0-9, ]*}/[]uint64{$seeds}/" /tmp/state.py
# how far over the limit, when the play goes on
python3 -I - <<'P'
S='packages/envoy/internal/dispatch/store/turn_order_test.go'; s=open(S).read()
def one(s,a,b):
    assert s.count(a)==1,(a[:70],s.count(a)); return s.replace(a,b)
s=one(s,'			p.fail("%s waited %d ticks with its locks free, want %d at most: each other turn once before it", turn.name, turn.waited, turn.limit)\n','			overLimit(p.t, "wait of "+turn.name, turn.waited, turn.limit)\n')
i=s.index('			p.fail("%s waited %d ticks that no write before it'); e=s.index('\n',i)
s=s[:i]+'			overLimit(p.t, "clock of "+write.name, write.clock, limit)'+s[e:]
s=one(s,'for seed := range uint64(150) {','for _, seed := range []uint64{SEEDS} {\n	t.Run(fmt.Sprint(seed), func(t *testing.T) {')
a=s.index('func TestEachTurnGoesInAnyOrderOfWritesAndSteps('); e=s.index('\n\t}\n}\n',a); s=s[:e]+'\n\t})'+s[e:]
s+='\nfunc overLimit(t testing.TB, what string, was, limit int) { t.Logf("OVER %s: %d of %d", what, was, limit) }\n'
open(S,'w').write(s)
P
sed -i "s/SEEDS/$seeds/" $S/turn_order_test.go
T='^TestEachTurnGoesInAnyOrderOfWritesAndSteps$'
(cd packages/envoy && go test -count=1 -v -tags testhooks -run "$T" ./internal/dispatch/store) > /tmp/over.out 2>&1; echo "=== over exit $?"; grep -E 'OVER|^#|\.go:[0-9]+:[0-9]+|^ +--- ' /tmp/over.out | cut -c1-200 | head -150
git checkout -qf .; python3 -I /tmp/state.py
(cd packages/envoy && go test -count=1 -v -tags testhooks -run "$T" ./internal/dispatch/store) > /tmp/state.out 2>&1; echo "=== state exit $?"; grep -E '^#|\.go:[0-9]+:[0-9]+' /tmp/state.out | head
for n in 8598 35396 38429 33833 46321 60830 78958 84683 112145 130568 132027; do echo "##### $n"; awk -v n="$n" '$0 ~ "=== (RUN|CONT).*/"n"$"{p=1;next} /^=== /{p=0} p' /tmp/state.out > /tmp/s.$n; grep -E 'want .* at most' /tmp/s.$n | cut -c1-240; tail -${TAIL:-90} /tmp/s.$n | cut -c1-260; done
