#!/usr/bin/env bash
# The native upgrade proof of pull request 22884: the old release ac7fa22f writes its own stores
# (TestUpgradeLeave, one subtest for each store the rows read), then the daemon and Dispatch of this
# checkout take each store over, one TestUpgradeTake row at a time, each in its own process.
# Rows: the arguments, else $ROWS, else the default below. Stores: $STORES, else the stores the rows
# name in zz_upgrade_take_test.go. Every output (builds, old.out, u<row>.out, new.out, the daemon's
# log of each row, the stores the old half left, summary.tsv) goes to $ZZ_OUT, default
# $ZZ_ROOT/mainwatch with $ZZ_ROOT default /work/tmp: give that directory to --artifacts.
PROOF=$(cd "$(dirname "$0")" && pwd); cd "$PROOF/.." || exit 9
set -u
TIP=$(git rev-parse HEAD); W=${ZZ_ROOT:-/work/tmp}; OUT=${ZZ_OUT:-$W/mainwatch}; D=packages/daemon/internal/daemon
OLD=ac7fa22f5f91a093b3e3db3c2ef527756c24d5a1
rows=${*:-${ROWS:-7 8 10 10b 10c 10d 12 12b 12c}}
mkdir -p "$W" "$OUT" "$W/upg" "$OUT/daemonlogs" "$OUT/stores"
echo "=== TIP $TIP $(git log -1 --format=%s)"; echo "=== ROWS $rows"; date -u +"=== START %Y-%m-%dT%H:%M:%SZ"
[ -s $D/zz_upgrade_take_test.go ] || { echo "=== zz_upgrade_take_test.go is missing beside the code under test"; exit 9; }
[ -s "$PROOF/old/zz_upgrade_leave_test.go.txt" ] || { echo "=== zz-move-proof/old/zz_upgrade_leave_test.go.txt is missing"; exit 9; }
stores=${STORES:-}
[ -n "$stores" ] || stores=$(python3 -I - $D/zz_upgrade_take_test.go $rows <<'PY'
import re, sys
text = open(sys.argv[1]).read()
table = dict(re.findall(r'\{name: "(\S+) [^"]*", store: "(\w+)"', text))
missing = [r for r in sys.argv[2:] if r not in table]
if missing:
    print("=== NO ROW", " ".join(missing), "in zz_upgrade_take_test.go; it names", " ".join(table), file=sys.stderr)
    sys.exit(9)
print(" ".join(sorted({table[r] for r in sys.argv[2:]})))
PY
) || exit 9
[ -n "$stores" ] || { echo "=== NO STORE for rows $rows"; exit 9; }
echo "=== STORES $stores"
git cat-file -e $OLD 2>/dev/null || git fetch -q --depth 1 https://github.com/cybermonklabs/legion $OLD || git fetch -q --depth 1 origin $OLD || { echo "=== NO OLD COMMIT"; exit 3; }
[ -d "$W/old" ] || git worktree add -q --detach "$W/old" $OLD || { echo "=== NO WORKTREE"; exit 9; }
[ "$(git -C "$W/old" rev-parse HEAD)" = $OLD ] || { echo "=== $W/old is not at $OLD"; exit 9; }; echo "=== OLD $OLD"
cp "$PROOF/old/zz_upgrade_leave_test.go.txt" "$W/old/$D/zz_upgrade_leave_test.go"
RIG=$W/old/$D/outbox_scratch_dispatch_test.go
python3 -I - "$RIG" <<'PY'
import sys
s = open(sys.argv[1]).read()
for o, n in (('fmt.Sprintf(`msg="dispatch: listening" addr=127.0.0.1:%d`, d.port)', 'fmt.Sprintf("127.0.0.1:%d", d.port)'),
             ('bus = "NATS_URLS=" + d.natsURL\n', 'bus = "NATS_URLS=" + d.natsURL\n\t\tcommand.Env = append(command.Env, "ENVOY_MACHINE_ID=dispatch-local")\n')):
    if s.count(n) == 1 and s.count(o) == 0:
        continue
    assert s.count(o) == 1, o
    s = s.replace(o, n)
open(sys.argv[1], 'w').write(s)
PY
[ $? = 0 ] || { echo "=== NO EDIT of the old rig"; exit 9; }
export UPGRADE_OUT=$W/upg UPGRADE_DISPATCH=$W/dispatch-new UPGRADE_DAEMON_LOGS=$OUT/daemonlogs
export LEGION_TEST_PG_DSN="${LEGION_TEST_PG_DSN:-${DISPATCH_TEST_DATABASE_URL:-}}"
echo "=== PG ${LEGION_TEST_PG_DSN:+set}"
( cd packages/envoy && go build -tags testhooks -o "$UPGRADE_DISPATCH" ./cmd/dispatch ) > "$OUT/dispatch.build" 2>&1 || { echo "=== DOES NOT BUILD dispatch"; tail -20 "$OUT/dispatch.build"; exit 9; }; echo "=== DISPATCH built from $TIP"
build() { ( cd "$1/packages/daemon" && go test -vet=off -c -o "$W/$2.test" ./internal/daemon ) > "$OUT/$2.build" 2>&1; echo "=== BUILD $2 exit $?"; }
rm -f "$W/old.test" "$W/new.test"
build "$W/old" old & build "$PWD" new & wait
[ -x "$W/old.test" ] && [ -x "$W/new.test" ] || { for h in old new; do [ -x "$W/$h.test" ] || { echo "=== DOES NOT BUILD $h"; grep -aE '\.go:[0-9]+' "$OUT/$h.build" | head -40; }; done; echo "=== END no result, a half does not build"; exit 5; }
s=$(date +%s)
( cd "$W/old/$D" && "$W/old.test" -test.v -test.count=1 -test.timeout 50m -test.run "^TestUpgradeLeave\$/^($(echo $stores | tr ' ' '|'))\$" > "$OUT/old.out" 2>&1 ); echo "=== OLD HALF exit $? in $(( $(date +%s) - s ))s"
grep -aE '^OLD |^ *--- (FAIL|PASS)|^panic|_test.go:[0-9]+: ' "$OUT/old.out" | cut -c1-1200 | head -200
for st in $stores; do
  [ -s "$W/upg/$st.json" ] && grep -aq "^OLD $st LEFT " "$OUT/old.out" || { echo "=== NO STORE LEFT: $st"; tail -60 "$OUT/old.out" | cut -c1-400; echo "=== END"; exit 6; }
  cp "$W/upg/$st.json" "$OUT/stores/$st.json"
done
: > "$OUT/new.out"
for n in $rows; do
  s=$(date +%s)
  ( cd $D && "$W/new.test" -test.v -test.count=1 -test.timeout 20m -test.run "^TestUpgradeTake\$/^$n\$" > "$OUT/u$n.out" 2>&1 ); rc=$?
  echo "=== ROW $n exit $rc in $(( $(date +%s) - s ))s"; echo "$rc" > "$OUT/u$n.rc"
  grep -aE '^NEW |^ *--- (FAIL|PASS)|^panic|_test.go:[0-9]+: ' "$OUT/u$n.out" | cut -c1-1500 | head -200
  cat "$OUT/u$n.out" >> "$OUT/new.out"
done
python3 -I - "$OUT" "$TIP" $rows <<'PY'
import re, sys, os, json
out, tip, rows = sys.argv[1], sys.argv[2], sys.argv[3:]
old = open(os.path.join(out, 'old.out'), errors='replace').read()
left = sorted(set(re.findall(r'(?m)^OLD (\S+) LEFT ', old)))
print('=== STORES LEFT', left)
complete, tsv = True, []
for n in rows:
    text = open(os.path.join(out, f'u{n}.out'), errors='replace').read()
    rc = open(os.path.join(out, f'u{n}.rc')).read().strip()
    verdicts = [l for l in text.splitlines() if re.match(r'NEW \[' + re.escape(n) + r'\] .* VERDICT ', l)]
    result = re.search(r'^ *--- (PASS|FAIL|SKIP): TestUpgradeTake/' + re.escape(n) + r' ', text, re.M)
    if len(verdicts) != 1:
        complete = False
        print(f'=== ROW {n}: NO SINGLE VERDICT ({len(verdicts)}), exit {rc}')
        tsv.append([n, f'NO SINGLE VERDICT ({len(verdicts)})', '', '', '', result.group(1) if result else '-', rc])
        continue
    line = verdicts[0]
    m = re.search(r'VERDICT (.*?); failed (\[.*?\]); not proven (\[.*?\]); known faults (\[.*?\]); ran to its end (\w+); error of the rig or a stop (\w+)', line)
    verdict = m.group(1) if m else '?'
    ended = m and m.group(5) == 'true'
    complete = complete and bool(ended)
    checks = [re.sub(r'^NEW \[[^]]+\] \S+ CHECK ', '', l)[:600] for l in text.splitlines() if re.match(r'NEW \[' + re.escape(n) + r'\] \S+ CHECK (FAIL|NOT PROVEN) ', l)]
    print(f'=== ROW {n}: {verdict}')
    print('   ', line[:1500])
    for c in checks:
        print('    CHECK', c)
    tsv.append([n, verdict, m.group(2) if m else '', m.group(3) if m else '', m.group(4) if m else '', result.group(1) if result else '-', rc])
with open(os.path.join(out, 'summary.tsv'), 'w') as f:
    f.write('row\tverdict\tfailed\tnot proven\tknown faults\tgo test\texit\n')
    for r in tsv:
        f.write('\t'.join(r) + '\n')
print(f'=== SUMMARY {tip}')
for r in tsv:
    print('ROW\t' + '\t'.join(r))
for l in open(os.path.join(out, 'new.out'), errors='replace').read().splitlines():
    if 'FINDING to read' in l:
        print('=== FINDING', l[:900])
print('=== COMPLETE' if complete and left else '=== INCOMPLETE: this run is no whole result')
PY
ls -la "$OUT/daemonlogs"
date -u +"=== END %Y-%m-%dT%H:%M:%SZ"; exit 0
