set -uo pipefail
root=$PWD
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
run() {
  local dir=$1 name=$2; shift 2
  local out="/work/tmp/o.$name.$dir"
  (cd "$root/packages/$dir" && timeout -k 2 600 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline "$@") > "$out" 2>&1
  echo "CTL $name $dir exit $? $(grep -cE '^\(pass\)' "$out") pass $(grep -cE '^\(fail\)' "$out") fail"
  grep -E '^\(fail\)|Cannot find|SyntaxError' "$out" | sort -u | head -14 | sed "s/^/  $name: /"
  [ "$name" != base ] || grep -B28 -E '^\(fail\)' "$out" | tail -120
}
each() {
  git apply "$root/ctl/$1.patch" || { echo "CTL $1 not applied"; return; }
  "$2" "$1"; git checkout -q -- packages
}
host() { run envoy-client "$1" src/host/session-mail-host.test.ts src/host/relay-alone.test.ts; }
hosts() { run claude-envoy "$1" tests/codex-native-mail.test.ts tests/envoy-channel-mcp.test.ts; run pi-envoy "$1" src/host-records-native.test.ts; }
both() { host "$1"; hosts "$1"; }
both base
(cd packages/pi-envoy && timeout -k 2 600 bun test --timeout=60000 --rerun-each=60 --preload @legion/test-fixtures/row-deadline src/host-records-native.test.ts -t "after two moves in one turn") > /work/tmp/o.again 2>&1
echo "CTL again $(grep -cE '^\(pass\)' /work/tmp/o.again) pass $(grep -cE '^\(fail\)' /work/tmp/o.again) fail"
grep -vE '^\(skip\)' /work/tmp/o.again | grep -E 'error|Received|^ *[0-9]+ (pass|fail)' | sort | uniq -c | head
each no-lines both; each no-words both
