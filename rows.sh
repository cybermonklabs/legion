set -uo pipefail
root=$PWD
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
run() {
  local dir=$1 name=$2; shift 2
  (cd "$root/packages/$dir" && timeout -k 2 600 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline "$@") > "/work/tmp/o.$name.$dir" 2>&1
  echo "CTL $name $dir exit $? $(grep -cE '^\(pass\)' "/work/tmp/o.$name.$dir") pass $(grep -cE '^\(fail\)' "/work/tmp/o.$name.$dir") fail"
  grep -E '^\(fail\)|Cannot find|SyntaxError' "/work/tmp/o.$name.$dir" | sort -u | head -14 | sed "s/^/  $name: /"
  [ "$name" != base ] || grep -B28 -E '^\(fail\)' "/work/tmp/o.$name.$dir" | tail -120
}
stop() { run claude-envoy "$1" tests/claude-native-mail.test.ts; run pi-envoy "$1" src/host-records-native-stops.test.ts src/host-records-stop-returns.test.ts; }
held() { run envoy-client "$1" src/host/session-mail-host.test.ts; run pi-envoy "$1" src/host-records-native.test.ts; }
saves() { run claude-envoy "$1" tests/codex-removals.test.ts; }
each() {
  git apply "$root/ctl/$1.patch" || { echo "CTL $1 not applied"; return; }
  "$2" "$1"; git checkout -q -- packages
}
stop base; held base; saves base
each no-stop stop; each no-held held; each no-saves saves
