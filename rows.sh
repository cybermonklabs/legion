set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
t() { w=$1 d=$2; shift 2; (cd packages/$d; timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline "$@" > /work/tmp/o 2>&1; s=$?; echo "CTL $w $d $1 exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"; [ $s = 0 ] || grep -E '^\(fail\)|^error:' /work/tmp/o | cut -c1-300 | sort -u | head -12); }
cat > dbg.py <<'P'
p="packages/claude-envoy/tests/claude-native-mail.test.ts"; s=open(p).read()
a="    expect(await saved(ELSEWHERE)).toEqual([\n"
assert s.count(a)==1
s=s.replace(a,"    console.log('DBG new', JSON.stringify(await machine.texts(ELSEWHERE)), 'DBG old', JSON.stringify(await machine.texts(SESSION)), 'DBG recs', JSON.stringify([(await machine.completions(ELSEWHERE)).map(({identity, outcome}) => [identity.eventId, outcome.kind]), (await machine.completions(SESSION)).map(({identity, outcome}) => [identity.eventId, outcome.kind]), (await machine.owed()).map(({identity, debt}) => [identity.eventId, debt.kind])]))\n"+a); open(p,"w").write(s)
P
python3 -I dbg.py
(cd packages/claude-envoy; timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline tests/claude-native-mail.test.ts -t "in the session after a /clear" > /work/tmp/o 2>&1; echo "CTL dbg exit $?"; grep -aE 'DBG|^\(|error|Expected|Received|^ *[-+] ' /work/tmp/o | cut -c1-1800 | sed 's/^/CTL /')
