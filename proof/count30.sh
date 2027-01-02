# Runs inside the Job: the test of the writes that go before a step, (1) at main with a pause before the mark, (2) with the repaired count and the same
# pause, (3) with the repaired count 40 times beside other load, (4) the control: no write passes a step, so the repaired test must fail.
set -u
M=ea013dd97fa45b46fcac7b610d68de8ce00c802c; top=$(git rev-parse --show-toplevel); C=$(git rev-parse HEAD); P=./internal/dispatch/store; F=packages/envoy/internal/dispatch/store
R='^TestAStepThatGivesItsLocksBackLetsEachWaitingWriteGoFirst$'
run() { (cd packages/envoy && go test -tags testhooks -count="$2" -v -timeout 15m -run "${3:-$R}" $P) > /tmp/out 2>&1; echo "=== $1 exit $?: $(grep -cE '^--- PASS' /tmp/out) pass, $(grep -cE '^--- FAIL' /tmp/out) fail"; grep -E 'background_test.go:[0-9]+:|\.go:[0-9]+:[0-9]+' /tmp/out | sort | uniq -c | sort -rn | head -6 | cut -c1-200; }
edit() { python3 -I - "$1" "$2" "$3" <<'PY'
import sys
p,a,c=sys.argv[1:]; s=open(p).read(); assert s.count(a)==1,(s.count(a),a); open(p,'w').write(s.replace(a,c))
PY
}
cd "$top"
edit $F/background_test.go '				sight.note([]any{waits})' '				time.Sleep(100 * time.Millisecond)
				sight.note([]any{waits})'
run "2 repaired count, a pause before the mark" 5; git checkout -q -- .
for n in $(seq 24); do (timeout 400 sh -c 'while :; do :; done') & done
run "3 repaired count under load" 40; kill $(jobs -p) 2>/dev/null
edit $F/turn_order.go 'func (o *turnOrder) passes(t, step *turn) bool {' 'func (o *turnOrder) passes(t, step *turn) bool {
	if step.step {
		return false
	}'
run "4 control: no write passes a step" 2; git checkout -q -- .
git fetch -q --depth 1 https://github.com/cybermonklabs/legion $M && git checkout -qf $M
edit $F/background_test.go '				sight.note([]any{mark})' '				time.Sleep(100 * time.Millisecond)
				sight.note([]any{mark})'
run "1 main, a pause before the mark" 5
